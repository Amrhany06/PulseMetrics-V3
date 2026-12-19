"""Settings: live component status (storage, input rejections, monitoring)
and the effective configuration, grouped and explained. Configuration is
read-only here: it comes from a JSON file and needs a daemon restart."""

from __future__ import annotations

import pandas as pd
import streamlit as st

import client
import components as c

# Configuration keys grouped by purpose, each with a plain description.
# Keys not listed here (for example ones added later) appear under "Other".
# GROUPS — Labels organize effective settings. They do not change the daemon.
CONFIG_GROUPS = {
    "Network": {
        "udp_addr": "Address where applications send metrics (UDP).",
        "http_addr": "Address of the HTTP API this GUI reads from.",
    },
    "Aggregation": {
        "window_seconds": "Length of one window. Values appear in the GUI after each window ends.",
        "queue_capacity": "How many measurements may wait for processing; beyond this they are dropped and counted.",
        "max_active_metrics": "Most application metric names tracked at once. Extra new names are refused.",
        "registry_idle_windows": "A name with no data for this many windows is forgotten, freeing its slot.",
        "timer_mode": "How timer percentiles are computed: 'sketch' (GK–KG, small memory) or 'exact' (store and sort).",
        "quantile_epsilon": "GK–KG accuracy: percentile rank error at most ε × number of samples.",
        "max_timer_samples_per_window": "Exact mode only: most durations kept per timer per window.",
    },
    "Distinct-name estimate (HyperTwoBits)": {
        "cardinality_registers": "Number of 2-bit registers M (memory = M/4 bytes). More = more accurate.",
        "cardinality_hash_seed": "Seed of the name hash; fixed so results are reproducible.",
    },
    "Storage (PulseStore)": {
        "data_dir": "Folder holding the store's segment files and alert rules.",
        "retention_hours": "Windows older than this are deleted.",
        "storage_cap_mib": "Disk limit; the oldest segments are deleted first when exceeded.",
    },
    "System monitoring and other": {
        "monitor_enabled": "Whether the daemon measures this machine's CPU and RAM (system.* metrics).",
        "monitor_interval_seconds": "How often CPU and RAM are sampled.",
        "bench_dir": "Folder the Algorithms page reads benchmark reports from.",
        "shutdown_timeout_seconds": "How long Ctrl+C waits for the final window to be saved.",
    },
}

# SOURCES — Use health for changing status and config for startup values.
health = client.get("/health")
c.page_header("Settings", "Current status of each component, and the configuration the daemon is running with.", health)
cfg = client.get("/api/v1/config")
if not (health.ok and cfg.ok):
    st.stop()

h, conf = health.data, cfg.data
st.markdown(
    '<div class="pm-panel"><b>What can be changed here?</b> Only alert rules can be changed while the daemon runs '
    '(on the Alerts page). Every setting below is <b>read-only</b>: to change one, put it in a JSON file '
    '(for example <code>{"window_seconds": 5}</code>), then restart the daemon with '
    '<code>bin\\pulsemetrics.exe -config myconfig.json</code>. Go validates the file at startup and refuses '
    'unknown keys or invalid values.</div>', unsafe_allow_html=True)

left, right = st.columns(2, gap="medium")
with left:
    st.subheader("Configuration (restart required)")
    st.markdown(f'<span class="pm-mono pm-muted">PulseMetrics {conf["version"]} · {conf["go_version"]} · {conf["os"]}</span>',
                unsafe_allow_html=True)
    # COPY — Remove displayed fields from a local copy to find unfamiliar settings.
    values = dict(conf["config"])
    for group, keys in CONFIG_GROUPS.items():
        rows = [{"Setting": k, "Value": str(values.pop(k)), "Meaning": desc} for k, desc in keys.items() if k in values]
        if rows:
            st.markdown(f"**{group}**")
            st.dataframe(pd.DataFrame(rows), hide_index=True, use_container_width=True,
                         column_config={"Meaning": st.column_config.TextColumn(width="large")})
    # FALLBACK — Show new configuration keys even before labels are available.
    if values:  # anything the GUI does not know yet
        st.markdown("**Other**")
        st.dataframe(pd.DataFrame([{"Setting": k, "Value": str(v)} for k, v in values.items()]),
                     hide_index=True, use_container_width=True)

with right:
    st.subheader("Storage status (live)")
    # STORAGE — Report disk usage, capacity and retained window boundaries.
    s = h.get("store") or {}
    state = s.get("state", "unknown")
    kind = "ok" if state == "ok" else "err"
    st.markdown(c.status_html(kind, state.upper()) + (f' <span class="pm-muted">{s.get("reason")}</span>' if s.get("reason") else ""),
                unsafe_allow_html=True)
    st.dataframe(pd.DataFrame([
        ("Bytes on disk", c.fmt_bytes(s.get("bytes"))), ("Cap", c.fmt_bytes(s.get("cap_bytes"))),
        ("Segments", s.get("segments")), ("Windows stored", s.get("frames")),
        ("Oldest retained", c.fmt_time(s.get("oldest_retained_utc"))), ("Newest", c.fmt_time(s.get("newest_end_utc"))),
        ("Retention", f'{s.get("retention_hours")} h'), ("Segments deleted by retention", s.get("deleted_segments")),
        ("Last committed window", s.get("last_committed_id") or "—"),
    ], columns=["Item", "Value"]).astype(str), hide_index=True, use_container_width=True)
    # REPAIR — A quarantine name points to the backup of a damaged tail.
    if s.get("quarantined_files"):
        st.markdown(c.status_html("warn", "Corruption repaired at startup"), unsafe_allow_html=True)
        st.caption("A damaged final record was found and cut off; the original file was kept as a backup: "
                   + ", ".join(s["quarantined_files"]))

    st.subheader("Refused input by reason (since start)")
    st.caption("Lines a sender got wrong, e.g. `malformed_line` = missing ':' or '|', `unsupported_type` = not c, g or ms.")
    # COUNTERS — These are receiver rejections, separate from engine refusals.
    rej = h["receiver"]["rejections"]
    st.dataframe(pd.DataFrame([{"Reason": k, "Count": v} for k, v in sorted(rej.items())]),
                 hide_index=True, use_container_width=True)
    st.caption(h["network_loss_note"])

    st.subheader("System monitoring (live)")
    # MONITOR — Show the active OS adapter and sampling availability.
    m = h.get("monitor") or {}
    st.markdown(c.status_html("ok" if m.get("available") else "warn", f'{m.get("platform", "—")} · {"available" if m.get("available") else "unavailable"}')
                + f' <span class="pm-muted">{m.get("last_error") or ""}</span>', unsafe_allow_html=True)

st.subheader("Recovery and retention events")
# EVENTS — Read the current process's recovery and retention messages.
events = s.get("events") or []
if events:
    st.code("\n".join(events), language=None)
else:
    c.empty_state("No recovery or retention events since start.")
