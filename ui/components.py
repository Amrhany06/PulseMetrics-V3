"""Reusable presentation components: page header, status labels, empty
states, formatting and chart helpers.

Formatting (rounding for display, unit suffixes) is presentation. No function
here aggregates, averages or compares data; those values come from Go.
"""

from __future__ import annotations

from datetime import datetime, timezone
from html import escape
from typing import Any

import plotly.graph_objects as go
import streamlit as st

import client
import styles

# Status kinds -> (CSS class, monochrome icon). Status always shows a text
# label next to the icon; colour is never the only signal.
_STATUS = {
    "ok": ("pm-ok", "●"),
    "warn": ("pm-warn", "▲"),
    "err": ("pm-err", "■"),
    "muted": ("pm-muted", "○"),
}


def status_html(kind: str, label: str) -> str:
    """Return an inline status label like '● LIVE'."""
    # BADGE — Pair a text label with an icon so status survives color loss.
    cls, icon = _STATUS.get(kind, _STATUS["muted"])
    return f'<span class="pm-status {cls}">{icon} {escape(label)}</span>'


def page_header(title: str, description: str, health: client.Result | None = None) -> None:
    """Title, one-line description and connection state, on every page."""
    # HEALTH — Reuse a supplied response to avoid a redundant API call.
    if health is None:
        health = client.get("/health")
    if not health.ok:
        state = status_html("err", "DISCONNECTED")
    # DEGRADED — A reachable daemon may still report storage problems.
    elif health.data.get("status") != "ok":
        state = status_html("warn", "DEGRADED")
    else:
        state = status_html("ok", "LIVE")
    # TIME — This is the UI refresh time, separate from metric timestamps.
    stamp = datetime.now(timezone.utc).strftime("%H:%M:%S UTC")
    st.markdown(
        f'<div class="pm-header"><div><h1>{escape(title)}</h1><p class="pm-sub">{escape(description)}</p></div>'
        f'<div>{state} <span class="pm-mono pm-muted">last update {stamp}</span></div></div>',
        unsafe_allow_html=True,  # only our own escaped strings are injected
    )
    if not health.ok:
        # OFFLINE — Show recovery instructions without attempting to start processes.
        st.error(
            f"{health.error}. The PulseMetrics daemon is not running (or not at this address). "
            "Start it from the project folder with `bin\\pulsemetrics.exe` (Windows) or `./bin/pulsemetrics`, "
            "then refresh this page. The GUI only displays data; it never starts the daemon itself."
        )


def empty_state(message: str) -> None:
    """Neutral empty state, used instead of fake or zero data."""
    st.markdown(f'<div class="pm-panel pm-muted">○ {escape(message)}</div>', unsafe_allow_html=True)


def fmt_num(v: Any, digits: int = 2, unit: str = "") -> str:
    """Format a number for display; None becomes an em dash (no value)."""
    # MISSING — Preserve the distinction between no reading and a measured zero.
    if v is None:
        return "—"
    if isinstance(v, bool):
        return str(v)
    # DISPLAY — Keep whole counts integral and round only displayed decimals.
    if isinstance(v, int):
        text = f"{v:,}"
    else:
        text = f"{v:,.{digits}f}"
    return f"{text} {unit}".strip()


def fmt_bytes(n: Any) -> str:
    """Human-readable bytes (display only)."""
    if n is None:
        return "—"
    # UNITS — Pick binary units by dividing by 1024 at each step.
    for unit in ("B", "KiB", "MiB", "GiB"):
        if abs(n) < 1024 or unit == "GiB":
            return f"{n:,.0f} {unit}" if unit == "B" else f"{n:,.1f} {unit}"
        n /= 1024
    return str(n)


def fmt_time(ts: str | None) -> str:
    """Show an RFC 3339 timestamp as HH:MM:SS UTC (date omitted for today)."""
    if not ts:
        return "—"
    try:
        # TIME — Convert the server timestamp to UTC before formatting it.
        dt = datetime.fromisoformat(ts.replace("Z", "+00:00")).astimezone(timezone.utc)
    except ValueError:
        return ts
    if dt.date() == datetime.now(timezone.utc).date():
        return dt.strftime("%H:%M:%S UTC")
    return dt.strftime("%Y-%m-%d %H:%M:%S UTC")


def parse_time(ts: str) -> datetime:
    """Parse an RFC 3339 timestamp for chart axes."""
    return datetime.fromisoformat(ts.replace("Z", "+00:00"))


def line_chart(series: list[tuple[str, list, list]], title: str, y_title: str, height: int = 280,
               gaps: list[dict] | None = None, key: str | None = None) -> None:
    """Draw one or more series [(name, x, y)]. None values break the line, so
    missing windows appear as gaps rather than interpolated values. Optional
    gaps (from the API) are shaded."""
    fig = go.Figure()
    # SERIES — Give each line its own color and dash pattern.
    for i, (name, xs, ys) in enumerate(series):
        style = styles.SERIES[i % len(styles.SERIES)]
        fig.add_trace(go.Scatter(
            # GAPS — Plotly leaves missing points disconnected.
            x=xs, y=ys, name=name, mode="lines+markers", connectgaps=False,
            line=dict(color=style["color"], dash=style["dash"], width=2),
            marker=dict(size=4, color=style["color"]),
            hovertemplate="%{x|%H:%M:%S} UTC<br>%{y:,.3f}<extra>" + name + "</extra>",
        ))
    for g in gaps or []:
        # SHADE — Draw the no-data intervals returned by the history route.
        fig.add_vrect(x0=parse_time(g["from_utc"]), x1=parse_time(g["to_utc"]),
                      fillcolor=styles.RAISED, opacity=0.6, line_width=0,
                      annotation_text="no data", annotation_font_color=styles.ASH,
                      annotation_position="top left")
    layout = styles.plotly_layout(title=title, y_title=y_title, height=height)
    # Whole seconds only: a single point would otherwise get sub-second ticks.
    layout["xaxis"]["tickformat"] = "%H:%M:%S"
    fig.update_layout(**layout)
    st.plotly_chart(fig, use_container_width=True, config={"displaylogo": False}, key=key)


# ---------------------------------------------------------------------------
# Plain-language explanations shared by several pages. Keeping the wording in
# one place means the Dashboard, Explore Metrics and Alerts pages always
# describe a field the same way.
# ---------------------------------------------------------------------------

TYPE_SUMMARY = {
    "counter": "Counts events, e.g. requests received. Each window reports how many happened "
               "*during that window* (not a running total since start).",
    "gauge": "A reading that can go up or down, e.g. memory in use. Each window keeps the last, "
             "lowest, highest and average reading it received.",
    "timer": "A duration in milliseconds, e.g. API response time. Each window summarises all "
             "durations it received with an average and percentiles.",
}

# Field name (as used by the API and alert rules) -> human explanation.
FIELD_HELP = {
    "count": "How many observations arrived in the window.",
    "sum": "Counter: total of all increments in the window (events in that window, not since start).",
    "counter_sum": "Total of all increments in the window (events in that window, not since start).",
    "rate_per_second": "Window total divided by the window length: average events per second.",
    "last": "The most recent reading received in the window.",
    "min": "The smallest value received in the window.",
    "max": "The largest value received in the window.",
    "mean": "The average of all values received in the window.",
    "p50": "Median: half of the measurements were at or below this value.",
    "p95": "95 % of measurements were at or below this value; only 1 in 20 was slower.",
    "p99": "99 % of measurements were at or below this value; only 1 in 100 was slower. "
           "Shows the worst cases users notice, which the average hides.",
}


def field_help(field: str) -> str:
    """Return the explanation for a field, or an empty string."""
    return FIELD_HELP.get(field, "")


def window_seconds() -> float | None:
    """The daemon's aggregation window length, read from the API (None if unavailable)."""
    # CONFIG — Read the actual window length instead of assuming ten seconds.
    cfg = client.get("/api/v1/config")
    if cfg.ok:
        return cfg.data.get("config", {}).get("window_seconds")
    return None


def explain_metric_types(expanded: bool = False) -> None:
    """A collapsible explanation of counters, gauges and timers with examples."""
    with st.expander("What do counters, gauges and timers mean?", expanded=expanded):
        st.markdown(
            "PulseMetrics groups incoming measurements into fixed **windows** (for example 10 seconds). "
            "When a window ends it is *sealed*: one summary per metric is computed, saved to disk, and shown here.\n\n"
            f"**Counter** — {TYPE_SUMMARY['counter']}  \n"
            "Shown as *sum* (events in the window) and *rate* (events per second). Sending `requests:1|c` "
            "three times in one 10 s window gives sum 3 and rate 0.3/s.\n\n"
            f"**Gauge** — {TYPE_SUMMARY['gauge']}  \n"
            "*Last* is the newest reading, *min*/*max* the extremes, *mean* the average of the readings in that window.\n\n"
            f"**Timer** — {TYPE_SUMMARY['timer']}  \n"
            "*Mean* is the average. *P50* (median), *P95* and *P99* are percentiles: P99 = 250 ms means about "
            "99 out of 100 requests took 250 ms or less. Percentiles reveal slow outliers that an average hides: "
            "durations 20, 40, 60, 80 and 300 ms have mean 100 ms but median 60 ms."
        )
