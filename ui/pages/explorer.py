"""Explore Metrics: find a metric (search + type filter), then see what its
latest window contains and how it changed over a chosen time range. Every
figure is explained in plain language; timer percentiles are labelled with
the algorithm and ε that produced them. All values come from the Go API."""

from __future__ import annotations

import pandas as pd
import streamlit as st

import client
import components as c

RANGES = {"Last 15 min": 15, "Last hour": 60, "Last 6 hours": 360, "Last 24 hours": 1440}


def headline(m: dict) -> str:
    """The most useful single figure of a metric's latest sealed summary."""
    # SUMMARY — The headline comes from the latest in-memory sealed value.
    s = m.get("latest_sealed")
    if not s:
        return "—"
    # TYPE — A counter headline combines an event total and a rate.
    if m["type"] == "counter":
        return c.fmt_num(s.get("counter_sum"), 0) + " events (" + c.fmt_num(s.get("rate_per_second"), 2, "/s") + ")"
    if m["type"] == "gauge":
        return "last " + c.fmt_num(s.get("last"), 2)
    return "p95 " + c.fmt_num(s.get("p95"), 2, "ms")


FRESHNESS = {
    "fresh": "fresh — data arrived within the last two windows",
    "stale": "stale — no data for more than two windows",
    "never": "never — registered but no accepted data yet",
}

c.page_header("Explore Metrics", "Find a metric, read its latest values, and see how it changed over time.")
# REGISTRY — Start from available names before loading one metric's history.
res = client.get("/api/v1/metrics")
if not res.ok:
    st.stop()
metrics = res.data["metrics"]
window_s = res.data.get("window_seconds") or c.window_seconds()
if not metrics:
    c.empty_state("No metrics yet. Send some with `bin\\pulse-send.exe -mode fixture` and wait one window "
                  f"({window_s or 10:g} s). The Dashboard has a step-by-step guide.")
    st.stop()

st.caption(f"Every value below summarises one **{window_s or '?'}-second window** — the daemon groups incoming "
           "measurements into windows and saves one summary per metric per window. Metrics starting with "
           "`system.` are the daemon's own CPU/RAM measurements.")
c.explain_metric_types()

# FILTER — Both name and type filters operate on the downloaded list.
f1, f2 = st.columns([3, 1])
query = f1.text_input("Search metric names", key="explorer_query", placeholder="e.g. latency")
kind = f2.selectbox("Type", ["all", "counter", "gauge", "timer"], key="explorer_type",
                    help="Counter = counts events; gauge = a reading that goes up and down; timer = durations in ms.")
shown = [m for m in metrics if (query.lower() in m["name"].lower()) and (kind == "all" or m["type"] == kind)]

# TABLE — Format each matching metric without changing stored values.
table = pd.DataFrame([{
    "Name": m["name"], "Type": m["type"], "Unit": m["unit"], "Latest window": headline(m),
    "Freshness": m["freshness"], "Last data received": c.fmt_time(m["last_observed_utc"]),
} for m in shown])
st.dataframe(table, hide_index=True, use_container_width=True, height=min(38 * (len(shown) + 1) + 2, 360),
             column_config={
                 "Latest window": st.column_config.TextColumn(
                     width="medium", help="Headline figure of the most recent completed window: counter = events in "
                                          "that window and events/s; gauge = last reading; timer = 95th percentile."),
                 "Freshness": st.column_config.TextColumn(help=" · ".join(FRESHNESS.values())),
                 "Unit": st.column_config.TextColumn(help="count = number of events; value = whatever the sender "
                                                          "measures (e.g. %, MiB); ms = milliseconds."),
             })

# EMPTY — Stop before constructing a selector with no choices.
if not shown:
    c.empty_state("No metric matches the filter.")
    st.stop()

st.divider()
st.subheader("Inspect one metric")
names = [m["name"] for m in shown]
sel_col, range_col = st.columns([3, 1])
# SELECTION — The name and time range determine the next HTTP request.
name = sel_col.selectbox("Metric", names, key="explorer_metric")
rng = range_col.selectbox("Time range", list(RANGES), index=1, key="explorer_range")
meta = next(m for m in shown if m["name"] == name)
st.markdown(f'<div class="pm-panel"><b>{name}</b> is a <b>{meta["type"]}</b> (unit: {meta["unit"]}). '
            f'{c.TYPE_SUMMARY.get(meta["type"], "")}<br><span class="pm-muted">Status: '
            f'{FRESHNESS.get(meta["freshness"], meta["freshness"])}.</span></div>', unsafe_allow_html=True)

# HISTORY — Fetch persisted records only for the selected metric.
hist = client.get("/api/v1/history", name=name, **{"from": client.since(RANGES[rng])})
if not hist.ok:
    st.error(hist.error)
    st.stop()
recs = hist.data["records"]
if not recs:
    c.empty_state(f"No saved windows contain {name} in this range. Choose a longer range, or wait until the "
                  "current window is sealed.")
    st.stop()

# AXIS — Align each point with its window end time.
xs = [c.parse_time(r["end_utc"]) for r in recs]
def col(field):  # values per window; None where the window has no value
    return [(r["summary"] or {}).get(field) for r in recs]

# GAPS — Missing periods are supplied by the Go handler.
gaps = hist.data["gaps"]
unit = meta["unit"]
st.caption(f"Each point is one {window_s or '?'}-second window, placed at the time the window ended. "
           "Shaded 'no data' areas are periods with no saved value for this metric: either the daemon was not "
           "running, or it ran but this metric received nothing. Either way the value is missing, not zero.")
# COUNTER — Show total events separately from duration-normalized rates.
if meta["type"] == "counter":
    c.line_chart([("Events in window", xs, col("counter_sum"))], f"{name} — events per window", "events", gaps=gaps, key="c_sum")
    c.line_chart([("Events per second", xs, col("rate_per_second"))], f"{name} — average rate in each window", "events / s", gaps=gaps, key="c_rate")
elif meta["type"] == "gauge":
    # GAUGE — Compare the latest reading with that window's range.
    c.line_chart([("Last reading", xs, col("last")), ("Lowest", xs, col("min")), ("Highest", xs, col("max"))],
                 f"{name} — readings per window", "value", gaps=gaps, key="g")
else:
    # TIMER — Compare the latency distribution with its arithmetic mean.
    c.line_chart([("P50 (median)", xs, col("p50")), ("P95", xs, col("p95")), ("P99", xs, col("p99")), ("Mean", xs, col("mean"))],
                 f"{name} — durations per window", "milliseconds", gaps=gaps, key="t")

# SAVED — Use the last returned record for the selected range.
latest = recs[-1]["summary"] or {}
st.subheader("Latest saved window")
st.markdown(f'<span class="pm-mono pm-muted">{recs[-1]["window_id"]} · {c.fmt_time(recs[-1]["start_utc"])} → '
            f'{c.fmt_time(recs[-1]["end_utc"])} · {recs[-1]["duration_seconds"]:.2f} s'
            f'{" · PARTIAL" if recs[-1]["partial"] else ""}</span>', unsafe_allow_html=True)

# FIELDS — Choose meaningful labels and units for each metric type.
fields = {
    "counter": [("Observations", "count", ""), ("Events (sum)", "counter_sum", ""), ("Rate", "rate_per_second", "/s")],
    "gauge": [("Observations", "count", ""), ("Last", "last", ""), ("Lowest", "min", ""), ("Highest", "max", ""), ("Average", "mean", "")],
    "timer": [("Observations", "count", ""), ("Average", "mean", "ms"), ("Fastest", "min", "ms"), ("Slowest", "max", "ms"),
              ("P50 (median)", "p50", "ms"), ("P95", "p95", "ms"), ("P99", "p99", "ms")],
}[meta["type"]]
cols = st.columns(len(fields))
# CARDS — Format the saved fields without recomputing statistics.
for col_, (label, key, u) in zip(cols, fields):
    col_.metric(label, c.fmt_num(latest.get(key), 2, u), help=c.field_help(key) or None)
st.caption("Hover the ⓘ next to each figure for its meaning. Values cover only this window, not all time.")

if meta["type"] == "timer":
    mode = latest.get("quantile_mode")
    if mode == "exact":
        st.markdown(c.status_html("ok", "Exact percentiles (sorted samples, nearest rank)"), unsafe_allow_html=True)
    elif mode:
        # BOUNDS — Error certificates describe rank positions, not elapsed time.
        bounds = latest.get("quantile_rank_bounds") or []
        st.markdown(
            c.status_html("warn", f"Approximate: {mode}, ε = {latest.get('quantile_epsilon')}")
            + f' <span class="pm-muted">Certified rank-error bounds for P50/P95/P99: {", ".join(map(str, bounds))} '
              f'positions out of {latest.get("count"):,}. Retained {latest.get("quantile_retained")} samples. '
              f'Rank error is not latency error.</span>', unsafe_allow_html=True)
    # CAP — Show how many exact-mode samples could not be retained.
    if latest.get("samples_rejected"):
        st.markdown(c.status_html("err", f"{latest['samples_rejected']:,} samples refused by the exact-mode cap"), unsafe_allow_html=True)

st.divider()
st.subheader("How many different names were sent? (diagnostic)")
# SCOPE — This second chart covers all names, independent of the selected series.
card = client.get("/api/v1/cardinality", **{"from": client.since(RANGES[rng])})
if card.ok and card.data["history"]:
    hs = card.data["history"]
    c.line_chart([("Estimated distinct names", [c.parse_time(h["end_utc"]) for h in hs], [h["cardinality"]["estimate"] for h in hs])],
                 card.data["label"], "names", key="card_explorer")
    st.caption(card.data["coverage"] + ". This is a collector diagnostic, not a metric type.")
else:
    c.empty_state("No cardinality history in this range.")
