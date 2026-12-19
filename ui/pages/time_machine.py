"""Metric History: browse the windows saved in PulseStore, open one to see
every metric it contains, and compare two windows side by side.
Comparison values (differences, relative change) are computed by the Go
API; this page only displays them. Gaps and partial windows are shown as
such, never interpolated."""

from __future__ import annotations

import pandas as pd
import streamlit as st

import client
import components as c

RANGES = {"Last 15 min": 15, "Last hour": 60, "Last 6 hours": 360, "Last 24 hours": 1440}

# HEALTH — Obtain store availability before requesting history.
health = client.get("/health")
c.page_header("Metric History", "Browse saved windows, see what one window contained, and compare two windows.", health)
if not health.ok:
    st.stop()
st.caption("Every row below is one **window**: a fixed time slice (normally 10 s) after which the daemon summarised "
           "all metrics and saved the summary to disk. *Partial* marks the last window before a shutdown, which is "
           "shorter than normal. A window with 0 observations means the daemon was running but nothing arrived; "
           "a time with *no* row means the daemon was not running.")

store = health.data.get("store") or {}
# RETENTION — The available date range comes from the store's index.
st.markdown(f'<div class="pm-panel pm-muted">Retained range: {c.fmt_time(store.get("oldest_retained_utc"))} → '
            f'{c.fmt_time(store.get("newest_end_utc"))} (retention {store.get("retention_hours", "—")} h). '
            f'Older data has been deleted by retention.</div>', unsafe_allow_html=True)

rng = st.selectbox("Time range", list(RANGES), index=1, key="tm_range")
# LIST — Request lightweight window summaries for the selected time range.
res = client.get("/api/v1/windows", **{"from": client.since(RANGES[rng])})
if not res.ok:
    st.error(res.error)
    st.stop()
ws = res.data["windows"]
if not ws:
    c.empty_state("No saved windows in this range. Start the daemon and wait one window, or choose a longer range.")
    st.stop()

# TABLE — One row represents one sealed batch, including partial windows.
table = pd.DataFrame([{
    "Window": w["window_id"], "Start": c.fmt_time(w["start_utc"]), "End": c.fmt_time(w["end_utc"]),
    "Seconds": round(w["duration_seconds"], 2), "Partial": "yes" if w["partial"] else "",
    "Metrics with data": w["metric_count"], "Observations": w["ingest"]["dequeued"],
    "Dropped (overload)": w["ingest"]["queue_drops_window"], "Alert events": w["alert_transitions"],
} for w in reversed(ws)])
st.dataframe(table, hide_index=True, use_container_width=True, height=320,
             column_config={
                 "Seconds": st.column_config.NumberColumn(format="%.2f", help="Actual window length."),
                 "Window": st.column_config.TextColumn(help="<daemon session>-<sequence number>; unique across restarts."),
                 "Observations": st.column_config.NumberColumn(help="Measurements the engine processed in this window."),
                 "Alert events": st.column_config.NumberColumn(help="Alert rules that started or stopped firing at the end of this window."),
             })
# PAGE — A cursor indicates that the response stopped at the page limit.
if res.data.get("next_cursor"):
    st.caption("Showing the first 1,000 windows of this range; narrow the range to see later ones.")

ids = [w["window_id"] for w in reversed(ws)]
st.divider()
a_col, b_col = st.columns(2)
st.subheader("Inspect and compare windows")
st.caption("Window A is shown in detail. Pick a Window B to compare one metric between the two (newest windows first).")
# CHOICES — Start with two recent IDs when at least two windows are available.
a = a_col.selectbox("Window A", ids, index=min(1, len(ids) - 1), key="tm_a")
b = b_col.selectbox("Window B", ids, index=0, key="tm_b")

# DETAIL — Load the full batch only for the selected Window A.
detail = client.get(f"/api/v1/windows/{a}")
if detail.ok:
    batch = detail.data["batch"]
    # LOCATION — The API also provides the on-disk segment and byte offset.
    loc = detail.data["storage"]
    st.subheader(f"Window A details")
    st.markdown(f'<span class="pm-mono pm-muted">{batch["id"]} · {c.fmt_time(batch["start_utc"])} → {c.fmt_time(batch["end_utc"])}'
                f'{" · PARTIAL" if batch["partial"] else ""} · stored in {loc["segment_file"]} at byte {loc["offset"]:,} '
                f'({loc["payload_bytes"]:,} B JSON)</span>', unsafe_allow_html=True)
    rows = []
    for m in batch["metrics"]:
        # "Main value": counter = events in the window, gauge = last reading, timer = average duration.
        # SUMMARY — Show a counter sum, gauge last reading or timer mean.
        main = {"counter": m.get("counter_sum"), "gauge": m.get("last"), "timer": m.get("mean")}.get(m["type"])
        rows.append({"Name": m["name"], "Type": m["type"], "Observations": m["count"],
                     "Main value": c.fmt_num(main),
                     "Average": c.fmt_num(m.get("mean")), "P95": c.fmt_num(m.get("p95")), "Max": c.fmt_num(m.get("max"))})
    if rows:
        st.dataframe(pd.DataFrame(rows), hide_index=True, use_container_width=True)
        st.caption("Main value = counter: events in the window · gauge: last reading · timer: average duration (ms). "
                   "— means the field does not apply to that type.")
    else:
        c.empty_state("This window had no observations (it was sealed empty, so the daemon was running).")

st.subheader("Compare A and B")
names = sorted(set(next(w for w in ws if w["window_id"] == a)["metric_names"]) |
               set(next(w for w in ws if w["window_id"] == b)["metric_names"]))
if not names:
    c.empty_state("Neither window has metric data.")
    st.stop()
name = st.selectbox("Metric", names, key="tm_metric")
# COMPARE — Go computes the differences and handles missing or zero baselines.
cmp = client.get("/api/v1/compare", a=a, b=b, name=name)
if not cmp.ok:
    st.error(cmp.error)
    st.stop()
for side in ("a", "b"):
    # MISSING — A window may exist without containing this metric.
    if not cmp.data[side]["has_data"]:
        st.markdown(c.status_html("warn", f"{name} has no data in window {side.upper()}: shown as missing, not zero"), unsafe_allow_html=True)
rows = [{"Field": r["field"], "A": c.fmt_num(r["a"], 3), "B": c.fmt_num(r["b"], 3),
         "B − A": c.fmt_num(r["difference"], 3),
         "Change": "—" if r["relative_change"] is None else f'{r["relative_change"] * 100:+.1f} %'} for r in cmp.data["rows"]]
st.dataframe(pd.DataFrame(rows), hide_index=True, use_container_width=True)
st.caption("B − A is the difference; Change is that difference relative to A. — means a value is missing "
           "(not zero) in one window, so no difference can be computed. Computed by the Go API (GET /api/v1/compare).")

# GAPS — Retrieve omitted intervals for the selected comparison metric.
gaps = client.get("/api/v1/history", name=name, **{"from": client.since(RANGES[rng])})
if gaps.ok and gaps.data["gaps"]:
    st.subheader(f"Periods with no data for {name}")
    st.caption("No saved window contains this metric here: either the daemon was not running, or the metric "
               "received nothing. The value is unknown (missing), not zero. Compare with the window table above: "
               "if windows exist in this period, the daemon was running.")
    st.dataframe(pd.DataFrame([{"From": c.fmt_time(g["from_utc"]), "To": c.fmt_time(g["to_utc"]), "Seconds": g["seconds"]}
                               for g in gaps.data["gaps"]]), hide_index=True, use_container_width=True)
