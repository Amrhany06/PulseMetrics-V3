"""PulseMetrics V3 Streamlit GUI — entry point and navigation.

Run from the ui/ directory so .streamlit/config.toml is picked up:

    cd ui
    streamlit run app.py

The GUI is a replaceable client of the Go HTTP API. It never starts the
daemon, never reads PulseStore files, and computes no analytical values:
closing it does not affect collection.
"""

from __future__ import annotations

import streamlit as st

import client
import components
import styles

# SETUP — Configure the Streamlit shell before rendering page content.
st.set_page_config(page_title="PulseMetrics", layout="wide", initial_sidebar_state="auto")
st.markdown(styles.CSS, unsafe_allow_html=True)  # our own static stylesheet

# Monochrome Material line icons are bundled with Streamlit (no network fetch).
# Visible titles describe what each page is for; the file names are kept so
# existing links, tests and docs that mention them still work.
# ROUTES — Keep visible screen labels separate from Python filenames.
pages = [
    st.Page("pages/overview.py", title="Dashboard", icon=":material/monitoring:", default=True),
    st.Page("pages/explorer.py", title="Explore Metrics", icon=":material/query_stats:"),
    st.Page("pages/time_machine.py", title="Metric History", icon=":material/history:"),
    st.Page("pages/alerts.py", title="Alerts", icon=":material/notifications:"),
    st.Page("pages/algorithm_lab.py", title="Algorithms", icon=":material/science:"),
    st.Page("pages/settings.py", title="Settings", icon=":material/tune:"),
]

# Compact wordmark at the top of the sidebar (local SVG, no network).
st.logo("assets/wordmark.svg", size="large")

# NAVIGATION — Streamlit selects the script to run for the active page.
nav = st.navigation(pages)

with st.sidebar:
    st.divider()
    # STATUS — The sidebar checks the daemon independently of the selected page.
    health = client.get("/health")
    if health.ok:
        kind = "ok" if health.data.get("status") == "ok" else "warn"
        label = "Daemon running" if kind == "ok" else "Daemon degraded"
        version = health.data.get("version", "?")
    else:
        kind, label, version = "err", "Daemon unreachable", "—"
    st.markdown(components.status_html(kind, label), unsafe_allow_html=True)
    st.markdown(f'<div class="pm-footer">v{version} · API {client.API_BASE}</div>', unsafe_allow_html=True)
    st.caption("PulseMetrics collects metrics from applications over UDP, summarises them every window, "
               "stores them on disk, and shows them here. Start on the Dashboard.")

# DISPATCH — Execute the selected page in the shared application shell.
nav.run()
