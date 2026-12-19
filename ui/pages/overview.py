"""Dashboard: answers "is PulseMetrics working, and what is happening?" at a
glance, then shows a getting-started guide, live figures, trends, collector
health and recent alerts. Every value is read from the Go API; this page
computes nothing itself."""

from __future__ import annotations

import pandas as pd
import streamlit as st

import client
import components as c

# How much history the trend charts request (a query parameter, not a computation).
TREND_MINUTES = 30


def latest_value(metrics: list[dict], name: str, field: str):
    """Return (value, freshness) of a field of a metric's latest sealed summary."""
    # LOOKUP — Find the requested gauge in the live metric registry.
    for m in metrics:
        if m["name"] == name:
            # EMPTY — A registered metric may not have a sealed value yet.
            s = m.get("latest_sealed") or {}
            return s.get(field), m.get("freshness")
    return None, "never"


def status_row(label: str, kind: str, state: str, detail: str) -> str:
    """One line of the system-status checklist: a labelled status plus an explanation."""
    return (f'<div class="pm-row">{c.status_html(kind, state)} '
            f'<b>{label}</b> <span class="pm-muted">{detail}</span></div>')


def system_status(health: client.Result, metrics: client.Result, last_win: dict | None, window_s) -> None:
    """The checklist at the top of the Dashboard: daemon/API, collector, storage, metrics."""
    rows = []
    if not health.ok:
        rows.append(status_row("Daemon and API", "err", "DOWN", "the GUI cannot reach the daemon's HTTP API"))
        st.markdown(f'<div class="pm-panel pm-checks">{"".join(rows)}</div>', unsafe_allow_html=True)
        return
    h = health.data
    # UNITS — Convert daemon uptime from seconds to minutes for the checklist.
    uptime_min = h.get("uptime_seconds", 0) / 60
    rows.append(status_row("Daemon and API", "ok", "RUNNING",
                           f"reachable at {client.API_BASE}, up {uptime_min:,.0f} min"))

    # Collector: did the last sealed window receive anything at all?
    if last_win is None:
        rows.append(status_row("Collector (UDP)", "muted", "WAITING",
                               f"no window has been sealed yet; the first one ends {window_s or '?'} s after start"))
    else:
        # ACTIVITY — Dequeued work can include internal host gauges as well as UDP.
        received = last_win["ingest"]["dequeued"]
        if received > 0:
            rows.append(status_row("Collector (UDP)", "ok", "RECEIVING",
                                   f"{received:,} observations in the last {last_win['duration_seconds']:.0f} s window"))
        else:
            rows.append(status_row("Collector (UDP)", "warn", "IDLE",
                                   "listening, but nothing arrived in the last window — send metrics (see below)"))

    store = h.get("store") or {}
    # STORAGE — Display the store's current state independently of UDP reception.
    if store.get("state") == "ok":
        rows.append(status_row("Storage (PulseStore)", "ok", "OK",
                               f"{store.get('frames', 0):,} windows saved, {c.fmt_bytes(store.get('bytes'))} on disk"))
    else:
        rows.append(status_row("Storage (PulseStore)", "err", (store.get("state") or "unavailable").upper(),
                               store.get("reason") or "windows are not being saved; see Settings"))

    if metrics.ok:
        # SLOTS — Exclude system series from the count of application names.
        user = [m for m in metrics.data["metrics"] if not m.get("system")]
        reg = h.get("registry") or {}
        rows.append(status_row("Metrics", "ok" if user else "muted", f"{len(user)} ACTIVE",
                               f"application metrics being tracked (limit {reg.get('cap', '?')}), "
                               "plus the daemon's own system.* CPU/RAM gauges"))
    st.markdown(f'<div class="pm-panel pm-checks">{"".join(rows)}</div>', unsafe_allow_html=True)


def getting_started(window_s, expanded: bool) -> None:
    """Step-by-step guide with the project's real commands."""
    # HELP — Use the configured interval in the fixture instructions.
    w = f"{window_s:g}" if window_s else "10"
    with st.expander("Getting started: send your first metrics", expanded=expanded):
        st.markdown(f"""
Run these from the project folder (containing `go.mod`) in a terminal. Commands are for Windows; on Linux/macOS use `./bin/...`.

1. **Start the daemon** (leave it running; Ctrl+C stops it cleanly):
   `bin\\pulsemetrics.exe` — listens for metrics on UDP `127.0.0.1:8125` and serves this GUI's data on `127.0.0.1:8080`.
2. **Send sample metrics** from a second terminal:
   `bin\\pulse-send.exe -mode fixture` — sends a counter `requests` (1, 5, 2), a gauge `fixture.gauge` (30, 75, 45)
   and a timer `fixture.latency_ms` (20, 40, 60, 80, 300 ms) once.
   For continuous traffic: `bin\\pulse-send.exe -mode workload -duration 60s`.
3. **Wait up to {w} seconds.** Values appear only after the current {w}-second window is sealed.
4. Open **Explore Metrics** and pick `requests`: the window shows sum 8. `fixture.latency_ms` shows mean 100 ms and median 60 ms.
5. Open **Metric History** to browse saved windows, and **Alerts** to add a threshold rule.

If the binaries are missing, build them first: `go build -o bin/ ./cmd/...`
""")
    c.explain_metric_types()


# REFRESH — Only this fragment reruns every five seconds.
@st.fragment(run_every=5)
def live_strip() -> None:
    """Live figures, refreshed every 5 s without rerunning the whole page."""
    # SOURCES — Fetch current health, live summaries and recent stored windows.
    health = client.get("/health")
    metrics = client.get("/api/v1/metrics")
    windows = client.get("/api/v1/windows", **{"from": client.since(2)})
    if not (health.ok and metrics.ok):
        c.empty_state("No live data: the daemon is not reachable.")
        return
    h, ms = health.data, metrics.data["metrics"]
    # LATEST — Select the last returned window only if one exists.
    last_win = windows.data["windows"][-1] if windows.ok and windows.data["windows"] else None

    cols = st.columns(5)
    # THROUGHPUT — Go already divided dequeued observations by elapsed seconds.
    rate = last_win["ingest"]["dequeued_per_second"] if last_win else None
    cols[0].metric("Observations / sec", c.fmt_num(rate, 1, "/s"),
                   help="Measurements processed per second during the last completed window.")
    # CPU — Last sealed host usage needs two valid OS samples.
    cpu, cpu_f = latest_value(ms, "system.cpu_percent", "last")
    cols[1].metric("Machine CPU", c.fmt_num(cpu, 1, "%"), help=f"Whole-machine CPU use measured by the daemon, last completed window ({cpu_f}).")
    # RAM — Use the percent gauge here, not the separate MiB reading.
    ram, ram_f = latest_value(ms, "system.mem_used_percent", "last")
    cols[2].metric("RAM used", c.fmt_num(ram, 1, "%"), help=f"Physical memory in use, last completed window ({ram_f}).")
    # DROPS — The card includes both producers. Its tooltip uses the UDP total.
    drops_win = last_win["ingest"]["queue_drops_window"] if last_win else None
    cols[3].metric("Queue drops", c.fmt_num(drops_win),
                   help=f"Observations discarded in the last window because the daemon's queue was full. "
                        f"Total since start: {h['receiver']['queue_drops']:,}. Loss on the network before the daemon is unknown, not zero.")
    # DISK — Show live store bytes and the configured cap in human units.
    store = h.get("store") or {}
    cols[4].metric("Data on disk", c.fmt_bytes(store.get("bytes")), help=f"PulseStore state {store.get('state', '—')}, cap {c.fmt_bytes(store.get('cap_bytes'))}")

    # FRESHNESS — A stored value can remain visible after measurements stop.
    if cpu_f == "stale" or ram_f == "stale":
        st.markdown(c.status_html("warn", "System metrics are stale"), unsafe_allow_html=True)


# PAGE — These requests run outside the automatic five-second fragment.
health = client.get("/health")
c.page_header("Dashboard", "Follow incoming measurements, machine usage and stored windows.", health)
window_s = c.window_seconds() if health.ok else None
metrics_res = client.get("/api/v1/metrics") if health.ok else client.Result(error="unreachable")
recent = client.get("/api/v1/windows", **{"from": client.since(2)}) if health.ok else client.Result(error="unreachable")
last_window = recent.data["windows"][-1] if recent.ok and recent.data["windows"] else None

st.subheader("Latest window")
st.caption(f"Figures from the last completed {window_s or '?'}-second window. Refreshes every 5 seconds.")
live_strip()

st.subheader("System status")
system_status(health, metrics_res, last_window, window_s)
# HELP — Expand the demonstration steps when no user metrics exist yet.
has_user_metrics = metrics_res.ok and any(not m.get("system") for m in metrics_res.data["metrics"])
getting_started(window_s, expanded=not has_user_metrics)

if health.ok:
    # HISTORY — Retrieve one timeline for ingest and two for system gauges.
    windows = client.get("/api/v1/windows", **{"from": client.since(TREND_MINUTES)})
    cpu = client.get("/api/v1/history", name="system.cpu_percent", **{"from": client.since(TREND_MINUTES)})
    ram = client.get("/api/v1/history", name="system.mem_used_percent", **{"from": client.since(TREND_MINUTES)})

    left, right = st.columns(2, gap="medium")
    with left:
        st.subheader("Ingest and system trends")
        if windows.ok and windows.data["windows"]:
            ws = windows.data["windows"]
            # TIME — Plot each summary at the completed window's end.
            xs = [c.parse_time(w["end_utc"]) for w in ws]
            c.line_chart([("Dequeued per second", xs, [w["ingest"]["dequeued_per_second"] for w in ws])],
                         f"Ingest rate, last {TREND_MINUTES} min", "observations / s", key="ingest")
        else:
            c.empty_state("No sealed windows yet in this range.")
        series = []
        # GAUGES — Include each successful series independently.
        for label, res in (("CPU %", cpu), ("RAM used %", ram)):
            if res.ok and res.data["records"]:
                recs = res.data["records"]
                series.append((label, [c.parse_time(r["end_utc"]) for r in recs],
                               [(r["summary"] or {}).get("last") for r in recs]))
        if series:
            c.line_chart(series, "System CPU and RAM (last value per window)", "percent", key="sys")
        else:
            c.empty_state("System monitoring has produced no windows yet (first CPU sample needs two readings).")

    with right:
        st.subheader("Distinct names and registry size")
        if windows.ok and windows.data["windows"]:
            ws = windows.data["windows"]
            xs = [c.parse_time(w["end_utc"]) for w in ws]
            # COMPARE — The estimate covers dequeued names. The registry can retain older names.
            c.line_chart([
                ("Estimated distinct names (HyperTwoBits)", xs, [w["cardinality"]["estimate"] for w in ws]),
                ("Exact registry size", xs, [w["cardinality"]["exact_registry_size"] for w in ws]),
            ], "Distinct names per window: estimate vs registry", "names", key="card")
            st.caption("The blue line is HyperTwoBits' estimate of how many *different* names were sent in each window "
                       "(using 256 bytes). The dashed line is how many names the registry is actually tracking. "
                       "If senders invent many new names, the estimate rises far above the registry. See the Algorithms page.")
            last = ws[-1]["cardinality"]
            # CONFIDENCE — Highlight a sparse estimate even when a number is present.
            conf = c.status_html("warn", "low confidence") if last["low_confidence"] else c.status_html("ok", last["status"])
            st.markdown(
                f'{conf} <span class="pm-muted">Scope: every valid observation the engine dequeued, before type and '
                f'registry checks. Excludes invalid syntax and queue/network drops. M={last["m"]}, T={last["threshold_t"]}. '
                f'Last window: {last["observed_inputs"]:,} inputs, {last["rejected_new_name_observations"]:,} refused by the registry.</span>',
                unsafe_allow_html=True)
        else:
            c.empty_state("No cardinality estimates yet.")

    st.divider()
    left, right = st.columns(2, gap="medium")
    with left:
        st.subheader("Collector health (since daemon start)")
        h = health.data
        # TOTALS — These counters cover the current daemon session.
        rows = [
            ("UDP packets received", h["receiver"]["datagrams_received"]),
            ("Valid measurements parsed", h["receiver"]["observations_parsed"]),
            ("Passed to the aggregation engine", h["receiver"]["observations_queued"]),
            ("Dropped: queue full (overload)", h["receiver"]["queue_drops"]),
            ("Aggregated into windows", h["engine"]["aggregated"]),
            ("Refused: name already used with another type", h["engine"]["type_conflicts"]),
            ("Refused: too many metric names", h["engine"]["registry_full"]),
            ("Refused: reserved system.* name", h["engine"].get("reserved_name_rejected", 0)),
            ("Windows sealed", h["engine"]["windows_sealed"]),
            ("Windows NOT saved to disk", h["engine"]["windows_unsaved"]),
            ("Queue length / capacity", f'{h["queue"]["length"]:,} / {h["queue"]["capacity"]:,}'),
        ]
        rows.append(("Refused: invalid format (details in Settings)", h["receiver"]["rejected_total"]))
        df = pd.DataFrame(rows, columns=["Counter", "Value"]).astype({"Value": str})
        st.dataframe(df, hide_index=True, use_container_width=True)
        st.caption("Read top to bottom: packets arrive, are parsed, queued, then aggregated. Each 'Refused' row is a reason "
                   "a measurement was not used. Network loss before the daemon's socket cannot be measured and is never shown as zero.")

    with right:
        st.subheader("Recent alerts")
        # EVENTS — Request transitions in the preceding 24 hours.
        alerts = client.get("/api/v1/alerts", **{"from": client.since(24 * 60)})
        if alerts.ok and alerts.data["transitions"]:
            # RECENT — Reverse the last ten returned records for newest-first display.
            ts = alerts.data["transitions"][-10:][::-1]
            df = pd.DataFrame([{
                "Time": c.fmt_time(t["at_utc"]), "Rule": t["rule_id"], "Event": t["kind"],
                "Value": c.fmt_num(t["value"]), "Condition": f'{t["field"]} {t["comparator"]} {t["threshold"]:g}',
                "Window": t["window_id"],
            } for t in ts])
            st.dataframe(df, hide_index=True, use_container_width=True)
        else:
            c.empty_state("No alert transitions in the last 24 hours.")

    # RETENTION — Read boundaries from store metadata, not from chart points.
    store = health.data.get("store") or {}
    st.markdown(
        f'<div class="pm-panel pm-mono pm-muted">Retention {store.get("retention_hours", "—")} h · '
        f'oldest retained {c.fmt_time(store.get("oldest_retained_utc"))} · last commit {store.get("last_committed_id") or "—"} · '
        f'{store.get("frames", 0):,} windows on disk in {store.get("segments", 0)} segments</div>',
        unsafe_allow_html=True)
