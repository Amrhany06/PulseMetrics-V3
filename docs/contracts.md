> Historical project notes. For the current interface and rehearsal use [UI design](ui-design.md) and [demo](demo-script.md). The current [storage format](storage-format.md) distinguishes incomplete tails from corrupt final frames. Earlier tasks and verification statements refer to the supplied version.

# PulseMetrics V3 contracts and decisions

Interfaces later work builds on, and the decisions taken. "Implemented"
means coded and tested. "Team action" cannot be settled by code.

## 1. Wire format (implemented)

```text
line  = name ":" value "|" type
name  = 1*80 ( ALPHA / DIGIT / "_" / "." / "-" )      case-sensitive
value = [ "-" ] 1*DIGIT [ "." 1*DIGIT ]
type  = "c" / "g" / "ms"
```

- Lines are separated by `\n`; one trailing `\n` per datagram is allowed; `\r` is not.
- Datagram payload ≤ 1,400 bytes (larger is rejected whole). Value text ≤ 32 characters.
- Counter: nonnegative integer ≤ 1e12 (`1.0` rejected). Gauge: signed, |v| ≤ 1e12.
  Timer: nonnegative ms ≤ 1e12 (`-0` rejected).
- **Deviation from StatsD:** `-5|g` is the absolute reading −5, not "subtract 5".
  `+5|g` is rejected as an unsupported relative gauge.
- Not supported (each with its own reason): sample rates, tags, relative
  gauges, exponents, NaN/Inf, hex, other StatsD types.

Rejection reasons (stable labels): `datagram_too_large`, `empty_datagram`,
`empty_line`, `malformed_line`, `invalid_name`, `name_too_long`,
`unsupported_type`, `unsupported_feature`, `invalid_value`,
`negative_value`, `non_integer_counter`, `value_out_of_range`.
Engine-side refusals are counted separately: `type_conflicts`,
`registry_full`, `counter_overflow`, `timer_cap_rejected`, `non_finite_sum`,
`reserved_name_rejected`.

Reserved prefix: names starting with `system.` belong to the daemon's own
monitor. The monitor marks its observations `Internal`; the UDP parser never
does. The engine refuses external `system.*` observations
(`reserved_name_rejected`), so a sender cannot bypass `max_active_metrics`
or overwrite the daemon's CPU/RAM series by choosing that prefix.

## 2. Receiver → engine (implemented)

Buffered `chan protocol.Observation` (capacity `queue_capacity`). The
receiver and the monitor send without blocking and count drops. Only the
receiver closes the channel, after the monitor has stopped. Identity:
`observations_parsed = observations_queued + queue_drops`. Loss before the
socket is unknown and is reported as `null`, never 0.

## 3. Window batch (implemented)

`internal/model.WindowBatch`, schema version 1. See `storage-format.md`.

## 4. Decisions

| # | Topic | Decision |
|---|---|---|
| 1 | Sealing with no traffic | Engine ticker (200 ms) seals on time; empty windows are sealed and stored. |
| 2 | Torn tail | Bad CRC on the newest segment's last frame that ends at EOF = torn write → truncate + log. Anywhere else → fail closed. CRC covers length + payload. |
| 3 | Query order | Append order (segment, offset); UTC filters only; cursor = `segment:offset`. |
| 4 | Race detector | `go test -race` needs CGO; run on Linux/WSL if Windows has no C toolchain, and record where. |
| 5 | Local API hardening | Loopback `Host` only, JSON content type for PUT, no CORS headers, 64 KiB bodies. |
| 6 | Registry eviction | A name idle for `registry_idle_windows` (360 = 1 h) is evicted with its type binding. `system.*` names use no slot and are never evicted. The registry is not persisted; it rebuilds from traffic after a restart. |
| 7 | Windows OS access | Standard-library `syscall.NewLazyDLL("kernel32.dll")` for `LockFileEx`, `GetSystemTimes`, `GlobalMemoryStatusEx`. No extra module. Cost: hand-written calls with raw pointers (commented). |
| 8 | Timer modes | Default `sketch` (GK–KG, ε = 0.005, no per-window sample cap, bounded memory). `exact` keeps sorted samples with a 100,000 cap per window; refused samples are counted. |
| 9 | Contrast fixes | Terracotta text never on Raised (4.44:1); focus rings in Copper, not Border. |
| 10 | Monitor transport | In-process: the monitor submits to the same bounded queue instead of sending UDP to itself. Same accounting, no self-addressed network traffic. |
| 11 | Process monitoring (P3) | Not implemented. The plan allows it only after P0–P2 are accepted. |
| 12 | Prometheus exporter | Not implemented (optional in the plan). |

## 5. Team actions still open

- **TA approval** of both research algorithms and of the custom file-backed
  store (plan Stage 0).
- Run everything on the Windows demo machine (see `stage-log.md`).
- Create the clean V3 repository and commit under your own names.
