> Historical project notes. For the current interface and rehearsal use [UI design](ui-design.md) and [demo](demo-script.md). The current [storage format](storage-format.md) distinguishes incomplete tails from corrupt final frames. Earlier tasks and verification statements refer to the supplied version.

# Code walkthrough and defense guide

Every contributor should be able to trace a packet from sender to disk to
dashboard, and explain their own files. If something here cannot be
explained without an AI's help, simplify the code or fix this document
before moving on (plan section 9).

## Architecture at a glance

```text
 your application                      Go daemon (cmd/pulsemetrics)                         Streamlit GUI (ui/)
 ───────────────                       ────────────────────────────                         ──────────────────
 client.Count(...)  ──UDP :8125──▶  receiver ──▶ bounded queue (channel) ──▶ engine          client.py
 pulse-send                          (parse,      ▲                         (one goroutine:   │  HTTP GET/PUT
                                     validate)    │                          registry,        │
                     system monitor ──────────────┘ (CPU/RAM gauges,         windows,         ▼
                                                     Internal=true)          GK–KG,         internal/api :8080
                                                                             HyperTwoBits)    ▲
                                                                                │ seal every   │ reads snapshot
                                                                                ▼ window       │ + PulseStore
                                                              alerts.Evaluate ─▶ store.Append ─┘
                                                                               (data/store/seg-*.pmx)
```

The daemon never depends on the GUI. The GUI only calls the HTTP API.

## The metric lifecycle in plain words

1. **Generate.** An application (or `pulse-send`) creates a line such as
   `requests:1|c` (counter), `fixture.gauge:30|g` (gauge) or
   `fixture.latency_ms:20|ms` (timer). `client/client.go` validates it with
   the same rules the daemon uses (`protocol.AppendLine`) and sends it in a
   UDP datagram. UDP is fire-and-forget: the app never waits for the daemon.
2. **Receive.** `receiver.Run` (`internal/receiver/receiver.go`) blocks in
   `ReadFrom` until a datagram arrives.
3. **Parse and validate.** `protocol.ParseDatagram` splits it into lines and
   checks each one (name characters, length, type suffix, number format,
   ranges). Bad lines are counted by reason, never crash anything.
4. **Queue.** Valid observations go into a buffered channel. If it is full
   the observation is dropped and counted (the receiver must keep reading).
5. **Aggregate.** `Engine.Observe` (`internal/aggregate/engine.go`) adds the
   observation to that metric's `series` (`series.go`): counters add to a
   sum, gauges update last/min/max/sum, timers update min/max/sum and feed
   the GK–KG sketch. Every name is also fed to HyperTwoBits.
6. **Seal the window.** Every `window_seconds` (default 10) `Engine.seal`
   turns each series into a `MetricSummary` (`internal/model/batch.go`),
   computes P50/P95/P99 and the cardinality estimate, and resets the
   accumulators for the next window.
7. **Alert and persist.** Inside `OnSeal` (`cmd/pulsemetrics/main.go`) the
   alert rules are checked, then `store.Append` writes the whole window as
   one checksummed frame and fsyncs it.
8. **Serve.** `internal/api/handlers.go` answers `/health`,
   `/api/v1/metrics`, `/api/v1/history`, … from the engine snapshot and the
   store.
9. **Display.** The Streamlit pages call those routes (`ui/client.py`) and
   draw tables/charts. Python never computes a metric value.

## Aggregation windows

A window is a fixed time slice (processing time, not sender time). The
engine checks "is the window due?" before every observation and on a 200 ms
ticker, so windows close on time even with no traffic, and empty windows are
saved too (empty ≠ daemon down). Counter values are **per window** (events
in that window), not running totals. On Ctrl+C the open window is sealed
early and marked `partial`.

## Goroutines, channels and mutexes — why each exists

* **Channel (bounded queue).** Hands observations from the receiver and the
  monitor to the engine. Because only the engine goroutine touches the
  registry and sketches, aggregation needs **no lock**.
* **`atomic.Pointer[Snapshot]`.** The engine publishes a new read-only
  snapshot after each change; HTTP handlers load it without blocking the
  engine.
* **`sync.RWMutex` in the store.** Appends and retention (writers) exclude
  each other and readers; many HTTP reads can run in parallel.
* **`sync.Mutex` in alerts and monitor.** Rules are changed by HTTP and
  read by the engine; monitor status is written by the monitor and read by
  HTTP.
* **Atomic counters in the receiver.** Written by one goroutine, read by
  HTTP; each counter is independent, so atomics are enough.

## Reserved `system.` names

The monitor sends `system.cpu_percent`, `system.mem_used_percent` and
`system.mem_used_mib` with `Observation.Internal = true`. Only such internal
observations may use the `system.` prefix; they need no registry slot and are
never evicted. A UDP sender using that prefix is refused and counted as
`reserved_name_rejected` (`Engine.Observe`). Without this check, any sender
could bypass `max_active_metrics` by naming metrics `system.*`.

## Source tree

| Path | Role |
|---|---|
| `cmd/pulsemetrics/main.go` | Daemon entry. Loads config, opens PulseStore (fails fast if locked or corrupt), loads and rehydrates alerts, binds UDP and HTTP, runs monitor, receiver, engine, retention. Ordered shutdown. |
| `cmd/pulse-send/main.go` | Test traffic: `fixture` (release-checklist values), `workload` (real SHA-256 timings), `invalid` (one datagram per rejection reason), `names` (high-cardinality burst). |
| `cmd/pulse-bench/*.go` | Reproducible benchmarks for both algorithms; writes JSON + Markdown. |
| `client/client.go` | Public Go client: validates, batches into ≤1,400-byte datagrams, mutex for concurrent use. |
| `internal/config` | JSON config, defaults, validation (all problems at once; unknown keys are errors). |
| `internal/protocol` | Wire grammar: `ParseDatagram`, `AppendLine`, 12 rejection reasons. Hand-written decimal scanner. |
| `internal/receiver` | Owns the UDP socket; non-blocking hand-off to the bounded queue; atomic counters; closes the queue on shutdown. |
| `internal/model` | `WindowBatch` and its parts: the immutable record shared by engine, store, alerts and API. |
| `internal/aggregate` | Single-owner engine: registry, per-window accumulators, sealing, eviction, snapshots. |
| `internal/quantile` | Exact nearest-rank baseline and the GK–KG sketch. |
| `internal/cardinality` | HyperTwoBits (packed and reference registers), hasher, exact baseline. |
| `internal/store` | PulseStore: format, write path, recovery, index, queries, retention, OS locks. |
| `internal/alerts` | Rule validation, state machine, atomic rules file, rehydration. |
| `internal/monitor` | CPU% from consecutive OS readings, RAM; Windows (kernel32) and Linux (/proc) adapters. |
| `internal/api` | HTTP routes, hardening middleware, error envelope. |
| `ui/` | Streamlit presentation: `client.py` (HTTP), `styles.py` (tokens), `components.py`, six pages. |

## Packet trace: `requests:1|c` from sender to screen

1. **Client** `client.Count("requests", 1)` → `protocol.AppendLine` validates
   and writes `requests:1|c` into the buffer; `Flush` sends one UDP datagram.
2. **Receiver** `Run` returns from `ReadFrom` (64 KiB buffer so oversized
   datagrams are detected, not truncated), increments `datagrams`.
3. **Parser** `ParseDatagram`: size check → split on `\n` → `parseLine`:
   cut at `:`, cut at `|`, name bytes in `[A-Za-z0-9_.-]`, type `c`, digits,
   `ParseUint`, ≤ 1e12. The name is copied out of the read buffer.
4. **Queue** `select { case out <- obs: … default: drops++ }` — never blocks.
5. **Engine** `Observe`: seal first if the window is due; feed the name's
   hash to HyperTwoBits; look up the registry (type conflict? registry full?
   system name?); `series.add` does checked `uint64` addition.
6. **Seal** (ticker or next observation after 10 s): `summarize` →
   `CounterSum`, `Rate = sum / monotonic duration`; cardinality estimate;
   `OnSeal` adds network totals, evaluates alerts, calls `store.Append`.
7. **Store** encodes JSON, writes `len | payload | crc`, `Sync`, then indexes
   it under "requests".
8. **Snapshot** published through an atomic pointer.
9. **API** `GET /api/v1/history?name=requests` → `Store.Scan` → `ReadAt`,
   CRC check, decode → JSON.
10. **GUI** `client.get(...)` → Plotly chart. Python never computes values.

## Storage trace

- **Write**: `Append(b)` → `json.Marshal` → `encodeFrame` (length,
  payload, CRC over both) → lock → maybe `rotate` → `makeRoom` → `Write` →
  `Sync` → `index`. Failure → degraded, no retry.
- **Read**: `Scan(filter)` → candidate frame numbers from `byName` → binary
  search for the cursor → overlap filter on UTC → `readFrame` (`ReadAt`,
  verify length + CRC) → `json.Unmarshal`.
- **Restart**: `Open` → lock → `recover` → `scanSegment` checks every frame
  (length present → length possible → all bytes present → CRC). An
  *incomplete* last frame of the newest segment (interrupted write) is cut
  off by `truncateTail`. A *complete* last frame with a bad CRC, or an
  impossible length, is *corruption*: `quarantineTail` saves a byte-exact
  `.corrupt-<time>` backup first, then cuts it and logs `CORRUPTION`.
  Damage anywhere else stops startup. Then a new active segment is opened.
  Details: `docs/storage-format.md`.
- **Retention**: `EnforceRetention` → `deleteOldest` (file first, then index).

## Algorithm traces

- **GK–KG**: `docs/quantile-design.md` section 6 (inserting 30, 10, 20, 40 at
  ε = 0.5), checked by `TestWorkedExampleDoc`.
- **HyperTwoBits**: `docs/cardinality-design.md` section 5 (M = 16), checked
  by `TestWorkedExample`.

## Concurrency map

| Goroutine | Owns | Talks to others via |
|---|---|---|
| receiver `Run` | UDP socket; sole sender on the queue | channel (non-blocking send), atomic counters |
| monitor `Run` | OS readings | same queue (non-blocking); mutex-protected status |
| engine `Run` | registry, accumulators, sketches, cardinality sketch | reads the queue; publishes `atomic.Pointer[Snapshot]`; calls store and alerts |
| retention ticker | nothing | store write lock |
| HTTP handlers | nothing mutable | snapshot (atomic), store read lock, alerts mutex |

Shutdown order: monitor stops (so nothing sends on a closed channel) →
receiver stops and closes the queue → engine drains, seals a partial window,
persists → retention stops → store syncs and closes → HTTP stops. Bounded by
`shutdown_timeout_seconds`.

## Complexity (as implemented)

| Operation | Time | Memory |
|---|---|---|
| parse one line | O(line length) ≤ 1,400 B | one name string per accepted line |
| engine observe | O(1) map lookup + per-type work | per series: constant (+ sketch or samples for timers) |
| GK–KG insert | O(k), k retained (≈ 200–2,500 at ε = 0.005) | 48 B × k |
| exact timer | O(1) append; O(n log n) sort at seal | 8 B × n (cap 100,000) |
| HyperTwoBits add | O(1) after hashing; promotion O(M) | M/4 bytes |
| store append | O(frame size) + fsync | index ≈ 8 B per (metric, window) |
| store scan | O(candidates) + O(limit) frame reads | ≤ 1,000 decoded frames |
| seal | O(metrics + timer sketch queries) | one batch |

## Glossary

- **Goroutine**: a lightweight thread scheduled by the Go runtime.
- **Channel**: a typed queue between goroutines; buffered channels have a
  fixed capacity (our bounded queue).
- **Mutex / RWMutex**: a lock; RWMutex allows many readers or one writer.
- **Race condition**: two goroutines touch the same memory, at least one
  writes, with no synchronisation. `go test -race` detects them.
- **CRC**: cyclic redundancy check, a checksum that detects accidental
  corruption (not tampering).
- **fsync / Sync**: ask the OS to push written data to the disk.
- **Quantile**: the value below which a fraction p of samples lie (P99 → p = 0.99).
- **Rank error**: how many positions the returned sample is from the target
  position in sorted order.
- **Cardinality**: number of distinct items.
- **Register**: one small counter cell in HyperTwoBits (2 bits).
- **Bit mask**: a constant used with AND/OR to select or clear bits.
- **Sketch**: a small summary that answers a question approximately with a
  known error, instead of keeping all data.

## Likely TA questions

**What is a daemon?** A long-running background process. Ours runs in the
foreground of a terminal for the demo and needs no GUI.

**Why Go?** Goroutines and channels make the receiver/engine split simple;
one static binary; strong standard library (net, encoding/json, hash/crc32,
os) so no database or framework is needed.

**Goroutine vs thread?** Goroutines are multiplexed onto a few OS threads by
the runtime; they start with tiny stacks, so thousands are cheap.

**Channel vs mutex?** We use a channel to hand observations to the single
owner (the engine), so aggregation state needs no lock at all. We use mutexes
where many readers share data (store index, alert rules).

**Why UDP? What can be lost?** Fire-and-forget metrics must never slow the
application. Datagrams can be lost in the network or the kernel buffer; we
cannot see that, so we report it as unknown. Everything after our socket
(rejections, queue drops) is counted.

**Counters vs gauges vs timers?** Counter: increments, we report sum and
rate. Gauge: a reading, we report last/min/max/mean. Timer: durations, we
report percentiles.

**How is rate calculated?** Sum of deltas ÷ the window's measured duration
(monotonic clock), e.g. 8 ÷ 10 s = 0.8/s.

**Why append-only?** A crash can only damage the end of the newest file, so
recovery is a simple scan; committed data is never rewritten.

**What are offsets and CRC?** The offset is the byte position of a frame in
its segment, stored in the index so a query can `ReadAt` directly. The CRC
lets us detect a frame that was damaged or half-written.

**What happens on a crash?** On restart, a half-written last frame is cut
off and logged. A complete last frame with a wrong checksum is treated as
corruption: the file is backed up, the frame removed, and the event shown in
Settings. Damage anywhere else stops startup with the exact location.

**How is the HyperTwoBits benchmark fair?** Each row compares 30 estimates
(different hash seeds) with an exact hash-set count of the same stream.
Every numeric estimate is scored, including 0, which counts as −100 %. The
zero-estimate rate is reported (47 % of trials for 1 distinct name).

**What is ε?** The sketch's error parameter: at most ε·n rank positions off.

**Why two directions in GK–KG?** The mirrored side lets the sketch always
keep the older sample when merging, which gives a simpler proof and fewer
stored elements than the original GK.

**Rank vs value error?** See the long-tail P99 result: 127 positions off,
but 1,023 ms instead of 305.6 ms, because P99 sits on a cliff in the data.

**How does HyperTwoBits work?** Hash → register index + trailing-ones run →
raise the register to level 1–3 → when nearly full, shift all levels down
and raise T → estimate from the share of empty registers.

**What did the benchmarks prove?** GK–KG: rank error always below ε, memory
68–785× smaller, but no speed advantage in our simple implementation.
HyperTwoBits: 3.4–6.6 % RMSE across 1,000–1,000,000 distinct names in
256 bytes, versus up to 55.8 MB for an exact map; small counts are much less
accurate and are flagged.

## What to study before the TA discussion (in this order)

1. `internal/protocol/types.go`, `parse.go` — the wire format and validation.
2. `internal/receiver/receiver.go` — `Run`, `handleDatagram` (non-blocking send).
3. `internal/aggregate/engine.go` — `Observe`, `seal`, `publish`; and
   `series.go` — `add`, `summarize`.
4. `cmd/pulsemetrics/main.go` — `run`: wiring, `OnSeal`, shutdown order.
5. `internal/store/format.go` and `store.go` — `encodeFrame`, `Append`,
   `scanSegment`, `truncateTail`, `quarantineTail`; `query.go` — `Scan`.
6. `internal/quantile/gkkg.go` — `Insert`, merge rule, `Quantile`; compare
   with `exact.go`. Read `docs/quantile-design.md` section 6 first.
7. `internal/cardinality/hypertwobits.go` — `Add`, `Estimate`; `registers.go`
   — packed 2-bit layout and `decrementNonzero`. Read
   `docs/cardinality-design.md` section 5 first.
8. `cmd/pulse-bench/cardinality.go` and `quantile.go` — how accuracy is measured.
9. `internal/alerts/alerts.go` — `Evaluate` state machine.
10. `internal/api/handlers.go` — `health`, `metrics`, `history`.
