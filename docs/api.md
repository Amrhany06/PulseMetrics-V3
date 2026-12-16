# HTTP API (v1)

Base: `http://127.0.0.1:8080`. JSON everywhere. Timestamps are UTC RFC 3339.
Unavailable values are explicit `null`. No Prometheus exporter is
implemented (it was optional).

Errors: `{"code": "...", "message": "..."}` with

| HTTP | When |
|---|---|
| 400 | invalid parameter, cursor, JSON or rule set |
| 403 | `Host` header is not a loopback name (DNS-rebinding protection) |
| 404 | unknown route or record |
| 405 | wrong method for a route |
| 415 | `PUT` without `Content-Type: application/json` |
| 503 | store or rules file unavailable |

No CORS headers are ever sent. Request bodies are capped at 64 KiB.

Range parameters (where listed): `from`, `to` (RFC 3339), `limit` (1–1000,
default 1000), `cursor` (from `next_cursor`). Results are in append order.

## GET /health

Uptime, version, session, queue length/capacity, receiver counters
(datagrams, parsed, queued, drops, rejections by reason, `rejected_total`),
engine totals (dequeued, aggregated, type conflicts, registry full, overflow,
timer cap, `reserved_name_rejected`, windows sealed/unsaved, evicted),
registry size/cap, last sealed window, `last_seal_error`, store status
(including `quarantined_files`: backups of segments whose final frame was
found corrupt at startup, see `storage-format.md`), monitor status. `network_loss` is
always `null` with a note: loss before the socket is unknown, not zero.
`status` is `ok` or `degraded`.

## GET /api/v1/metrics

Registered names with `type`, `unit`, `system`, `last_observed_utc`,
`freshness` (`fresh` = observed within 2 windows, `stale`, `never`),
`latest_sealed` (summary) and `latest_window_id`.

## GET /api/v1/history?name=…&from&to&limit&cursor

```json
{ "name": "requests", "type": "counter", "unit": "count",
  "records": [ { "window_id": "…-3", "start_utc": "…", "end_utc": "…",
                 "duration_seconds": 10.0, "partial": false, "summary": { … } } ],
  "gaps": [ { "from_utc": "…", "to_utc": "…", "seconds": 30 } ],
  "next_cursor": null }
```

A gap is a stretch where no stored window contains the metric. The API does
not guess whether the daemon was down or the metric was quiet.

## GET /api/v1/windows?from&to&limit&cursor

Window list with `metric_names`, `metric_count`, `alert_transitions`,
`ingest` (including `dequeued_per_second`, `queue_drops_window`) and
`cardinality`, without per-metric summaries.

## GET /api/v1/windows/{id}

One full batch plus `storage: {segment_file, offset, payload_bytes}`.

## GET /api/v1/compare?a=…&b=…&name=…

For each numeric field present in either window: `a`, `b`, `difference`
(b − a) and `relative_change` ((b − a)/a, null when a = 0 or missing).
Computed in Go for the Metric History.

## GET /api/v1/alerts?from&to&limit&cursor&rule

`states` (every rule: `unknown` / `ok` / `breach`, `missing_data`,
`last_value`, `since_utc`) and stored `transitions`.

## GET /api/v1/rules · PUT /api/v1/rules

GET returns `rules`, `fields_by_type` (valid fields with their units) and
`comparators`. PUT replaces the whole set:

```json
{ "rules": [ { "id": "cpu-high", "metric": "system.cpu_percent", "metric_type": "gauge",
               "field": "last", "comparator": ">", "threshold": 80, "unit": "value" } ] }
```

Go validates every rule (all problems are returned together), writes
`rules.json` atomically, then activates it. Unchanged rules keep their state.

## GET /api/v1/benchmarks?algorithm&run_id&workload

Reports from `bench_dir` that pass validation (must have `algorithm`,
`run_id`, `baseline`, `go_version`, `results`). Invalid files are listed in
`rejected`, never shown as data.

## GET /api/v1/cardinality?from&to&limit&cursor

`label`, `coverage`, `latest` (window ID, end time, full cardinality summary:
algorithm, hash, M, T, observed inputs, estimate or null, status,
low_confidence, occupied registers, exact registry size, rejected new-name
observations) and `history` with queue-drop totals.

## GET /api/v1/config

Effective configuration, version, Go version, OS. Read-only; every field is
restart-required.
