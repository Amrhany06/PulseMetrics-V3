# PulseStore storage format

PulseStore is a specialised, append-only time-series store written from
scratch in Go (`internal/store`). It is not a relational database and uses no
database library. JSON is only the payload encoding.

## Directory layout

```text
<data_dir>/
  rules.json            alert rules (separate file, written atomically; not part of the store)
  store/
    LOCK                OS-locked while a daemon owns the directory
    seg-00000001.pmx    sealed segment
    seg-00000002.pmx    sealed segment
    seg-00000003.pmx    active segment (the only one ever written)
```

## Segment file

```text
offset 0   "PMX1"                         4 bytes, magic
offset 4   format version (uint32 LE)     4 bytes, currently 1
offset 8   frame, frame, frame, …
```

## Frame

```text
+--------------------+---------------------------+----------------------+
| length uint32 LE   | payload: UTF-8 JSON       | CRC-32 IEEE uint32 LE|
| (payload bytes)    | one model.WindowBatch     | over length+payload  |
+--------------------+---------------------------+----------------------+
```

- Maximum payload: 1 MiB, checked before writing and before allocating on read.
- **Change from plan Rev 2 (agreed in the review):** the CRC covers the
  length field as well as the payload, so a damaged length is detected as a
  checksum failure instead of sending the reader to a random offset.
- Frames are never rewritten. A frame is written with a single `Write` call
  and followed by `file.Sync()`.

## Payload (schema version 1)

One sealed window: `schema_version`, `id` (`<session>-<sequence>`),
`session_id`, `sequence`, `start_utc`, `end_utc`, `duration_seconds`
(monotonic), `partial`, `metrics[]` (per-metric summaries with explicit
nulls), `alert_transitions[]`, `cardinality{…}`, `ingest{…}`. Raw timer
samples are never stored. See `internal/model/batch.go` for every field.

Example frame from a live run (`GET /api/v1/windows/{id}` shows the location):

```text
window ab2ba807ebc4c215-70 → seg-00000001.pmx, offset 214,871, 2,071 bytes of JSON
```

## Write path (durability boundary)

1. Encode JSON outside the lock; reject if > 1 MiB.
2. Take the write lock. Refuse if closed, degraded, or the ID already exists.
3. Rotate if the active segment has frames and the new frame would pass
   8 MiB or the UTC date changed: sync, close, create the next file with
   `O_EXCL`, write and sync the header, sync the directory (Linux/macOS).
4. Make room: delete oldest **sealed** segments while over the disk cap or
   the index frame limit (2,000,000). If only the active segment is left,
   return `ErrStorageFull` (status `storage_full`).
5. Write the whole frame, check the byte count, `Sync()`.
6. Only after a successful sync: update the in-memory index.

On any write or sync error the store becomes **degraded**: it refuses all
further writes and never retries the same frame, because the frame may be
partly on disk. Restarting runs recovery, which truncates the partial tail.
Committed frames stay readable while degraded.

A successful `Sync()` is the application's durability boundary. It is not a
guarantee against every hardware or firmware failure.

## Recovery (startup)

Segments are scanned in creation order. Each frame is checked in this order:
(1) are the 4 length bytes present, (2) is the length possible (≤ the 1 MiB
frame limit), (3) are all `length + 8` bytes present, (4) does the CRC match.

Two kinds of damage are treated differently:

* **Incomplete** — the frame runs past the end of the file. This is what an
  interrupted write leaves behind (`Append` writes one frame at the end of
  the newest segment, then fsyncs). Only the newest segment can be mid-write.
* **Corrupt** — the frame is complete, but its CRC is wrong, or its length
  field is impossible. The bytes changed after they were written; this is
  never reported as a normal interrupted write.

| Finding | Newest segment | Older segment |
|---|---|---|
| file shorter than the 8-byte header | removed (it held no frames), logged | fail closed |
| bad magic or version | fail closed | fail closed |
| incomplete last frame (length is plausible, bytes run past EOF) | truncate to last good frame, logged as "interrupted write" | fail closed |
| impossible length field on the last frame | **quarantine**: back up, truncate, log `CORRUPTION` | fail closed |
| bad CRC on a complete frame that ends exactly at EOF | **quarantine**: back up, truncate, log `CORRUPTION` | fail closed |
| bad CRC (or impossible length) anywhere else | fail closed | fail closed |
| unknown schema version / undecodable JSON | fail closed | fail closed |
| duplicate window ID | fail closed | fail closed |

**Quarantine** (`quarantineTail` in `internal/store/store.go`): the whole
segment, exactly as found, is first copied to
`seg-NNNNNNNN.pmx.corrupt-<UTC timestamp>` in the store directory. Only then
is the damaged final frame cut off. All earlier frames were verified, so no
valid history is lost, and the damaged bytes remain available for
inspection. If the backup cannot be written, startup fails instead. The
backup does not end in `.pmx`, so later startups ignore it. Quarantined
files are listed in `GET /health` → `store.quarantined_files`, and the event
appears in `store.events` and the daemon log.

Mid-file corruption is never repaired automatically, because cutting there
would also delete the valid frames after it.

"Fail closed" means the daemon refuses to start and prints the file and
offset. History is never deleted silently. After recovery a new active
segment is always started; old segments are never appended to again.

## Index (in memory, rebuilt at startup)

- `frames`: every committed frame in append order (segment, offset, payload
  length, start/end UTC, window ID). Global frame numbers never change while
  the process runs; retention removes from the front.
- `byName`: metric name → ascending frame numbers containing that metric.
- `alerts`: frame numbers that contain alert transitions.
- `byID`: window ID → frame number.

Memory is about 8 bytes per (metric, window) pair plus ~100 bytes per frame.
At 64 metrics and 10 s windows that is roughly 8,640 frames and 550,000
name references per day.

## Queries

`Scan(name | alerts-only | all, from, to, limit ≤ 1000, cursor)`:

- Results are in **append order**, which a single writer makes strictly
  monotonic even if the wall clock jumps. UTC times are only a filter
  (overlap: `end ≥ from` and `start ≤ to`).
- The cursor is `"<segment>:<offset>"` of the next frame, so it stays valid
  across restarts. A cursor into deleted history resumes at the oldest frame.
- Each frame is read with `ReadAt`; length and CRC are verified before decoding.

## Retention

Once a minute and before each write:

1. Delete sealed segments whose newest frame ended more than
   `retention_hours` ago (default 24 h).
2. While total bytes exceed `storage_cap_mib` (default 256 MiB), delete the
   oldest sealed segment.

The active segment is never deleted. Index entries are removed only after
the file deletion succeeded. Each deletion is logged as an event shown in
`/health` and on the Settings page.

Expected volume at defaults: about 2–16 KB per window depending on the
number of metrics, so 8,640 windows a day is roughly 20–140 MB a day,
inside the 256 MiB cap.

## Locking

- Linux/macOS: `flock(LOCK_EX | LOCK_NB)` on `store/LOCK`.
- Windows: `LockFileEx(EXCLUSIVE | FAIL_IMMEDIATELY)` through
  `syscall.NewLazyDLL("kernel32.dll")` (standard library, no extra module).

The OS releases the lock when the process exits, so a crash never leaves a
stale lock. A second daemon on the same directory fails with
"data directory is in use by another PulseMetrics instance".

Windows limitation: Go cannot fsync a directory on Windows, so the creation
or deletion of a segment file is not guaranteed durable at the same moment
as its contents.
