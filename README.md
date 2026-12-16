# PulseMetrics V3

A StatsD-inspired metrics collector daemon in Go. It receives counters,
gauges and timers over UDP, aggregates them in 10-second windows, stores
every window in **PulseStore** (a custom append-only file store with CRC
checks, recovery and retention), and serves a JSON API used by a Streamlit
console. It includes two post-2023 research algorithms: the **GK–KG
quantile sketch** (PODS 2024) for timer percentiles and **HyperTwoBits**
(AofA 2024 / TCS 2025) for estimating how many distinct metric names arrive.

All backend logic is Go with the standard library only (`go.mod` has no
dependencies). Python is used only for the GUI, which is a replaceable API
client: the daemon runs without it.

## Start here

Use the folder containing `go.mod` as the working directory. This distribution contains source, curated benchmarks and documentation. Build the binaries locally. The daemon creates a new data directory. Keep it between restarts when demonstrating persistence.

![Live dashboard](docs/screenshots/overview-1440x900.png)

### Windows PowerShell

Install Go 1.22 or later and Python 3.12 with pip. Check `go version` and `python --version`. In PowerShell use these commands once from the project root.

```powershell
go build -o bin/ ./cmd/...
python -m venv .venv
.\.venv\Scripts\python.exe -m pip install -r ui\requirements.txt
```

Open three terminals at the same root. Keep the first and third running.

| Terminal | Commands |
|---|---|
| A · daemon | `.\bin\pulsemetrics.exe` |
| B · one known sample | `.\bin\pulse-send.exe -mode fixture` |
| C · interface | `cd ui` then `..\.venv\Scripts\python.exe -m streamlit run app.py` |

### Linux shell

```sh
go build -o bin/ ./cmd/...
python3 -m venv .venv
.venv/bin/python -m pip install -r ui/requirements.txt
# A
./bin/pulsemetrics
# B in another terminal
./bin/pulse-send -mode fixture
# C in a third terminal
cd ui
../.venv/bin/python -m streamlit run app.py
```

Check [health](http://127.0.0.1:8080/health) and open the [dashboard](http://127.0.0.1:8501). Wait about 11 seconds, refresh and search Explore Metrics for `requests`. Expect 8 events if the fixture arrives once in one window. For continuous data use `.\bin\pulse-send.exe -mode workload -duration 120s` in B or `./bin/pulse-send -mode workload -duration 120s` on Linux.

The UI reads the loopback API. Start the daemon from the root so it finds `benchmarks/`. Start Streamlit from `ui/` so it finds `.streamlit/config.toml`. Stop the sender, then use Ctrl+C once in A and wait for the final save message. Stop C separately. See [the demo](docs/demo-script.md) and [screen guide](docs/ui-design.md).

## Commands

| Command | Purpose |
|---|---|
| `pulsemetrics [-config file.json]` | the daemon |
| `pulse-send -mode fixture\|workload\|invalid\|names` | test traffic (see `-h`) |
| `pulse-bench -out benchmarks [-max N] [-seeds N] [-commit REV]` | reproducible algorithm benchmarks |

## Configuration

Every field is optional; unknown keys are an error. Defaults:

```json
{
  "udp_addr": "127.0.0.1:8125", "http_addr": "127.0.0.1:8080", "data_dir": "data",
  "window_seconds": 10, "queue_capacity": 4096, "max_active_metrics": 64,
  "max_timer_samples_per_window": 100000, "cardinality_registers": 1024,
  "retention_hours": 24, "storage_cap_mib": 256, "registry_idle_windows": 360,
  "timer_mode": "sketch", "quantile_epsilon": 0.005,
  "cardinality_hash_seed": 5797659338185978625, "monitor_enabled": true,
  "monitor_interval_seconds": 2, "bench_dir": "benchmarks", "shutdown_timeout_seconds": 10
}
```

These are engineering defaults, not measured capacities.

## Go client

```go
c, _ := client.Dial("127.0.0.1:8125")
defer c.Close()
c.Count("requests", 1)
c.Gauge("queue.depth", 17)
start := time.Now(); doWork(); c.TimingSince("work_ms", start)
c.Flush()
```

## Tests

```sh
gofmt -l . ; go vet ./...
go test ./...                 # unit + live loopback UDP + store + API
go test -short ./...          # skips live UDP and statistical tests
go test -race ./...           # needs CGO (on Windows: a C toolchain, or use WSL)
go test -run='^$' -fuzz=FuzzParseDatagram -fuzztime=60s ./internal/protocol
cd ui && python tests/test_pages.py  # print smoke results in the UI environment
```

For assertions, use the same Python environment as Streamlit, install pytest as an optional test tool and run `python -m pytest tests` inside `ui/`.

## Documentation

| File | Contents |
|---|---|
| `docs/contracts.md` | wire format, interfaces, all design decisions |
| `docs/storage-format.md` | PulseStore files, frames, recovery, index, retention |
| `docs/api.md` | every route |
| `docs/quantile-design.md` | GK–KG explained, worked example, deviations, results |
| `docs/cardinality-design.md` | HyperTwoBits explained, packing, worked example, results |
| `docs/ui-design.md` | Current console layout, screenshots and presentation notes |
| `docs/code-walkthrough.md` | architecture diagram, metric lifecycle, windows, concurrency, file map, storage traces, glossary, TA questions, what to study |
| `docs/audit.md` | December 2026 audit: problems found, fixes, what was verified |
| `docs/demo-script.md` | step-by-step defense demo |
| `docs/stage-log.md` | what was run, real outputs, limitations |
| `benchmarks/*-report.md` | measured benchmark results (JSON alongside) |

## Layout

```text
cmd/pulsemetrics  cmd/pulse-send  cmd/pulse-bench   executables
client/                                             public Go client
internal/protocol receiver aggregate model          ingestion and aggregation
internal/quantile cardinality                       research algorithms + baselines
internal/store                                      PulseStore
internal/alerts monitor api config                  product features
ui/                                                 Streamlit (presentation only)
docs/  benchmarks/
```

## Evidence and attribution

The audit, stage log and research reports describe earlier development runs. See the separate Verification_Report.md for this submission. The supplied project included the following disclosure. This edition adds presentation, packaging and educational work.

This code was generated with an AI assistant (Claude) from the team's plan
(Rev 2.0). The team must review, understand and be able to explain every
file before submission (plan section 9), and should record that honestly.
