> Historical project notes. For the current interface and rehearsal use [UI design](ui-design.md) and [demo](demo-script.md). The current [storage format](storage-format.md) distinguishes incomplete tails from corrupt final frames. Earlier tasks and verification statements refer to the supplied version.

# Stage log

Per plan section 10: commands run, real outputs, limitations and unresolved
defects. Nothing here is a projection. All runs were on the cloud build
machine (Linux, Go 1.24.7, 2-core Intel Xeon @ 2.10 GHz), **not** on the
Windows demonstration machine, on 28 Nov 2026.

## Stages 0–1: setup, protocol, receiver, client, sender

Wire-format parser with 12 rejection reasons, UDP receiver with a
non-blocking bounded queue, Go client, `pulse-send`. Detail in the first
section of this log's history (kept below in summary):

- about 50 accepted/rejected line cases, mixed datagrams, exact 1,400-byte limit,
  buffer aliasing, formatter round trip, fuzzing.
- Live run: 69 datagrams, 184 observations, every number matching the hand
  calculation; each of 11 invalid datagrams counted once.

## Stage 2: aggregation engine

`internal/aggregate`. Deterministic fake-clock tests:

- release checklist in exact **and** sketch mode: counter sum 8, rate 0.8/s;
  gauge last 45, min 30, max 75, mean 50; timer count 5, mean 100, P50 60,
  max 300;
- empty windows sealed by the ticker, no zero values invented;
- late observation sealed into the next window; final window partial;
- type conflicts, registry cap with `system.*` exemption, cardinality fed
  before admission; idle eviction; counter overflow; exact-mode cap; seal
  error counted; `Run` drains a closed queue.

## Stage 3: PulseStore

`internal/store`. Tests: survives restart; overlapping range scan; cursor
paging; truncated-tail recovery; torn CRC at tail recovered; bad CRC mid-file
fails closed; damaged older segment fails closed; unknown schema fails
closed; rotation; age and cap retention; storage full; second writer
rejected; simulated write failure → degraded, no retry; duplicate ID refused.

- **Skipped here:** the read-only-directory test, because the build machine
  runs as root (permissions not enforced). Run it on a normal user account.

## Stage 4 and 6: API, alerts, monitoring, daemon

- API tests on a real engine + store: health, metrics, history with a 30 s
  gap, window + storage location, compare (sum 10 → 30: +20, +200 %),
  rules validation, cardinality, benchmark validation; 403 for a non-loopback
  Host, 415 for non-JSON PUT, no CORS header.
- Alerts: one breach event, no duplicate, missing data does not recover,
  recovery event, persisted rules, rehydration.
- Monitor: CPU% arithmetic, first sample gives no value, drop counting, real
  `/proc` readings. The Windows adapter is vetted and compiled, not run.

Live end-to-end run (5 s windows):

```text
requests sum 8 rate 1.5998 (8 / 5.0006 s)
timer {count 5, mean 100, p50 60, p95 300, p99 300, max 300, mode gk-kg-2024, rank bounds [0,0,0]}
gauge {last 45, min 30, max 75, mean 50}
alert lat-p99: breach at value 300
cardinality: 6006 inputs, estimate 2954 (true 3003 = 3000 demo names + 3 system), registry 67, refused 5878
restart: history kept, rule state "breach" restored, second instance refused
```

Overload run: queue capacity 16, four concurrent `pulse-send -mode names`
(80,000 observations) while polling the API 600 times:

```text
parsed 80000  queued 25920  drops 54080  identity parsed = queued + drops: True
engine dequeued 25920 == queued: True   status ok, no crash
```

## Stage 5: research algorithms and benchmarks

- GK–KG: invariants B2, represented mass, Observation 17 and Lemma 18
  checked against brute force on 5 stream shapes at many prefixes; quantile
  certificate checked for p = 0.01…0.99; worked example of the design doc.
- HyperTwoBits: packing across bytes, all 256 decrement patterns, packed vs
  reference parity over 200,000 names, repeats, register monotonicity,
  statuses, worked example, accuracy over 30 seeds.
- `pulse-bench -out benchmarks -max 1000000 -seeds 30` (58 s). Reports in
  `benchmarks/`. Key results in the design docs. No speed advantage is
  claimed for GK–KG; our O(k) insert is slower than sorting.

## Stage 7: final verification (commands and results)

| Command | Result |
|---|---|
| `gofmt -l .` | 0 files |
| `go vet ./...` with GOOS = linux, windows, darwin | no findings |
| `go test -race -count=1 ./...` | all 10 packages pass (Linux) |
| `go test -cover ./internal/...` | aggregate 91.1 %, alerts 72.9 %, api 73.3 %, cardinality 89.6 %, config 80.0 %, monitor 69.1 %, protocol 97.1 %, quantile 96.0 %, receiver 92.1 %, store 81.1 % |
| `go test -fuzz=FuzzParseDatagram -fuzztime=30s` | pass |
| `GOOS=windows GOARCH=amd64 go build ./cmd/...` | 3 .exe files built |
| `python -m pytest ui/tests` (daemon offline) | 2 passed |
| `python ui/tests/test_pages.py` (daemon online, live data) | all 6 pages render, no exceptions |
| Playwright screenshots at 1440×900, 1024×768, 768×1024 | no horizontal overflow; in `docs/screenshots/` |

## Must still be done on the Windows demonstration machine

1. `go test ./...` (live UDP, store locking via `LockFileEx`, monitor via
   kernel32). These Windows code paths compile but have **never run**.
2. `go test -race ./...` if a C toolchain is installed; otherwise record that
   it ran only on Linux.
3. The read-only-directory store test as a normal user.
4. Keyboard-only navigation through the GUI and the 1280×720 size.
5. `pulse-bench` again, so the Algorithms page shows numbers from that machine.
6. The full `docs/demo-script.md` rehearsal.

## Known limitations

- GK–KG uses a sorted slice: O(k) per insert, slower than the paper's
  structure and slower than sorting for one-shot use.
- HyperTwoBits is inaccurate for small cardinalities (39 % RMSE at 5 names);
  flagged as low confidence below 32 occupied registers.
- Windows cannot fsync directories; segment creation/deletion durability is
  weaker there.
- Network loss before the socket is not measurable.
- History gaps do not distinguish "daemon down" from "metric quiet"; the
  windows list does (empty windows are stored while the daemon runs).
- Window seal times are quantised to the 200 ms engine tick (durations of
  5.0–5.2 s in a 5 s configuration are visible in the Metric History).
- Design notes for both algorithms were written alongside the code in one
  session, not strictly before it as the plan asks.
- No process monitoring (P3), no Prometheus exporter, no configuration
  editing in the GUI.
