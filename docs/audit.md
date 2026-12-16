> Historical project notes. For the current interface and rehearsal use [UI design](ui-design.md) and [demo](demo-script.md). The current [storage format](storage-format.md) distinguishes incomplete tails from corrupt final frames. Earlier tasks and verification statements refer to the supplied version.

# Repository audit (December 2026)

Written before making changes, then updated with what was done. It compares
the documentation with the code as it actually behaves.

## Requirement compliance

| Requirement | Status |
|---|---|
| Backend in Go, standard library only | ✔ `go.mod` has no dependencies |
| Python only for the GUI | ✔ `ui/` only calls the HTTP API; no aggregation in Python |
| No external database engine | ✔ PulseStore is hand-written (`internal/store`) |
| Daemon independent of the GUI | ✔ `cmd/pulsemetrics` never imports or starts the UI |
| UDP collection + HTTP API | ✔ `internal/receiver`, `internal/api` |
| Counters, gauges, timers | ✔ `internal/aggregate/series.go` |
| Research algorithms + evaluation | ✔ `internal/quantile`, `internal/cardinality`, `cmd/pulse-bench` |

## Implemented correctly (left alone)

- Receiver → bounded queue → single engine goroutine; non-blocking sends with
  counted drops; the receiver is the only sender that closes the queue.
- Shutdown order (monitor, then receiver, then engine drain) avoids a send on
  a closed channel.
- Engine publishes immutable snapshots through `atomic.Pointer`, so HTTP
  handlers never share mutable state with the engine.
- PulseStore: length + payload + CRC frames, fsync before indexing, degraded
  mode after an uncertain write, fail-closed on mid-file corruption.
- GK–KG and HyperTwoBits implementations match their design documents; the
  packed 2-bit registers are checked against a byte-per-register reference.
- `go vet` clean; all Go tests pass.

## Genuine problems found

1. **Registry capacity bypass (fixed).** The engine decided "system metric"
   purely from the `system.` name prefix. The UDP parser accepts that prefix,
   so any sender could register unlimited `system.*` names, each skipping the
   `max_active_metrics` cap and never being evicted. A sender could also
   overwrite the daemon's own `system.cpu_percent` series.
2. **Checksum recovery (fixed).** A *complete* final frame whose CRC did not
   match was treated exactly like an interrupted write and truncated away. The
   bytes were lost and the event was logged as a "torn write", hiding real
   corruption. A frame whose length field was impossible (bigger than any
   frame the writer can produce) was likewise treated as "incomplete".
3. **HyperTwoBits benchmark bias (fixed).** Trials whose estimate was 0
   (status `zero_occupancy`) were skipped with `continue` before the error
   statistics were computed. For 1–5 distinct names roughly half of all
   trials produce 0, so the published bias/RMSE for those rows only counted
   the lucky trials. Absolute error and zero-estimate frequency were not
   reported at all.

## Confusing but not wrong

- Workload rows such as `distinct_10pct` at n=10,000 and `distinct_1pct` at
  n=100,000 show identical numbers. That is correct (a distinct-count sketch
  only sees the *set* of names, and both rows use the same 1,000 names), but
  it was not explained.
- The `registry_overflow` benchmark row is just a 5,000-name stream; its
  comment implied it simulated the registry.
- The GUI used metaphorical page names (Time machine, Algorithm lab) and
  showed raw field names (`p95`, `dequeued`, `registry_full`) without
  explanation. There was no getting-started guide in the GUI, and no
  explanation of what a counter/gauge/timer value means.

## Not changed (deliberately)

- No API routes or storage frame layout were changed. Two additive JSON
  fields were added (see `docs/api.md`): `reserved_name_rejected` in engine
  totals and window ingest, and `quarantined_files` in store status. Old
  segment files still load.
- `go test -race` needs a C compiler (CGO). See `docs/stage-log.md`.

## Additional problem found during verification

4. **Alerts page crashed on a fresh install (fixed).** With no rules file,
   `GET /api/v1/rules` returned `"rules": null` (a nil Go slice), and the
   Alerts page failed iterating it. `Evaluator.Rules` now returns an empty
   slice (`[]`); the page also tolerates `null` from older daemons.
   Regression test: `TestNoRulesEncodesAsEmptyList`.

## Verification performed (Windows 11, go1.27.4, Python 3.13, Streamlit 1.64)

| Check | Result |
|---|---|
| `gofmt -l .` | no files |
| `go vet ./...` | clean |
| `go test -count=1 ./...` | all 10 packages pass |
| `go test -race ./...` | **not run**: needs CGO/a C compiler; none on this machine, and WSL Ubuntu has no Go |
| `pulse-bench -out benchmarks` | both reports regenerated (run `20261211T142703Z`) |
| daemon + `pulse-send -mode fixture` | counter sum 8; gauge last 45 / min 30 / max 75 / mean 50; timer mean 100, P50 60, P95/P99 300 |
| spoofed `system.*` UDP lines | refused (`reserved_name_rejected` = 2); real `system.cpu_percent` unaffected |
| forced kill + restart | all committed windows still readable, store `ok` |
| alert rule `fixture.latency_ms p95 > 200` | breach recorded with value 300 and its window ID |
| GUI pages (`ui/tests/test_pages.py`, run as a script; pytest not installed) | all 6 pages + `app.py` render with no exception, daemon online and offline |
| graceful Ctrl+C shutdown | not exercised manually (cannot send Ctrl+C to a background process here); covered by `TestRunDrainsAndSealsPartial` and receiver tests |

## Remaining items

- Optional: install a C toolchain (e.g. MSYS2 gcc) or Go inside WSL to run `go test -race`.
- Optional: Streamlit ≥1.50 prints deprecation warnings for
  `use_container_width`; `requirements.txt` pins 1.40.2, where the
  replacement `width="stretch"` does not exist, so it was left unchanged.
- Optional: screenshots in `docs/screenshots/` show the old page names.
