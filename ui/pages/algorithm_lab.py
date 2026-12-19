"""Algorithms: plain-language explanations of the two research algorithms,
then, their exact baselines and the
measured benchmark results produced by cmd/pulse-bench. Shows an empty state
until genuine Go reports exist; nothing here is computed in Python."""

from __future__ import annotations

import pandas as pd
import plotly.graph_objects as go
import streamlit as st

import client
import components as c
import styles


def latest(algorithm: str):
    """Return the newest report for an algorithm (by run ID), or None."""
    # REPORT — Load saved benchmark JSON for one algorithm.
    res = client.get("/api/v1/benchmarks", algorithm=algorithm)
    if not res.ok:
        st.error(res.error)
        return None
    reports = res.data["reports"]
    # REJECTIONS — Show that some report files could not be used.
    if res.data.get("rejected"):
        st.markdown(c.status_html("warn", f"{len(res.data['rejected'])} report file(s) rejected as invalid"), unsafe_allow_html=True)
    # LATEST — Timestamp-based run IDs sort in chronological order.
    return max(reports, key=lambda r: r["run_id"]) if reports else None


def meta(rep: dict) -> None:
    """Run metadata panel."""
    # CONTEXT — Report the machine that produced these results.
    m = rep["machine"]
    st.markdown(f'<div class="pm-panel pm-mono pm-muted">run {rep["run_id"]} · {rep["go_version"]} · {m["goos"]}/{m["goarch"]} · '
                f'{m["num_cpu"]} CPU ({m["cpu_model"]}) · commit {rep["commit"]}</div>', unsafe_allow_html=True)


def bar_chart(groups: list[str], series: list[tuple[str, list]], title: str, y_title: str, log_y=False, hline=None, key=None):
    """Grouped bars with token colours; an optional dashed reference line."""
    fig = go.Figure()
    # BARS — Add one Plotly trace per measurement for each workload.
    for i, (name, ys) in enumerate(series):
        fig.add_trace(go.Bar(x=groups, y=ys, name=name, marker_color=styles.SERIES[i % 4]["color"]))
    # REFERENCE — An optional dashed line marks the comparison value.
    if hline is not None:
        fig.add_hline(y=hline[1], line_dash="dash", line_color=styles.AMBER, annotation_text=hline[0],
                      annotation_font_color=styles.AMBER)
    layout = styles.plotly_layout(title=title, y_title=y_title, x_title="", height=320)
    # SCALE — A logarithmic axis makes very different memory sizes visible.
    if log_y:
        layout["yaxis"]["type"] = "log"
    fig.update_layout(**layout, barmode="group")
    st.plotly_chart(fig, use_container_width=True, config={"displaylogo": False}, key=key)


c.page_header("Algorithms", "The two research algorithms inside PulseMetrics: what they do, why, and how accurate they are.")
st.caption("Both are *sketches*: small data structures that answer a question approximately using far less memory "
           "than storing everything. Each tab first explains the idea, then shows results measured by "
           "`bin\\pulse-bench.exe -out benchmarks` (Go code in cmd/pulse-bench). Nothing on this page is computed in Python.")
# TABS — Separate percentile results from distinct-name accuracy.
q_tab, k_tab = st.tabs(["Percentiles: GK–KG (2024)", "Distinct counting: HyperTwoBits (2024/2025)"])

with q_tab:
    st.markdown("""
#### In plain language
**The problem.** A timer receives many durations per window, and we want P50, P95 and P99. The exact way is to keep
*every* duration, sort them, and pick the value at position 0.99·n. That needs memory for all n values.

**Why it matters.** Percentiles show what slow users experience: an average of 100 ms can hide a P99 of 2 seconds.

**The idea.** GK–KG keeps only a small, sorted set of *representative* values. Each one remembers how many discarded
values it stands for. Neighbours are merged only while the uncertainty stays below ε·n, so (the paper's guarantee)
any percentile it reports is within **ε·n positions** of the true one; the benchmark below checks this. With
ε = 0.005 and 100,000 durations, the reported P99 is within 500 positions of the true 99,000th value.

**Trade-off.** Smaller ε → more accurate, more retained values. Exact sorting: perfect accuracy, memory grows with n.

**How the benchmark works.** The same stream (fixed seed) goes into the sketch and into an exact sorted list. For many
percentiles it measures the *rank error* (how many positions off the sketch's answer is) divided by n, and compares
it to ε. Note: rank error is not the same as error in milliseconds.
""")
    st.markdown(
        "**Simple & Optimal Quantile Sketch: Combining Greenwald-Khanna with Khanna-Greenwald** — "
        "Gribelyuk, Sawettamalya, Wu, Yu, PODS 2024 ([DOI 10.1145/3651610](https://doi.org/10.1145/3651610)).  \n"
        "Keeps a short sorted list of representative samples. Each remembers how many deleted samples it stands for "
        "on its left and right. Neighbours merge (always keeping the older one) only while the counts stay within ε·n, "
        "so every rank estimate is within ε·n of the truth. PulseMetrics uses one sketch per timer per window; "
        "the exact baseline sorts every sample.")
    # GK — Read the existing Go report without running a benchmark.
    rep = latest("gk-kg-2024")
    if not rep:
        c.empty_state("No quantile benchmark reports yet. Run: pulse-bench -out benchmarks")
    else:
        meta(rep)
        p = rep["parameters"]
        st.markdown(f'ε = **{p["epsilon"]}** · seed {p["seed"]} · {p["quantiles_checked"]} · {p["rank_convention"]}')
        res = rep["results"]
        # SIZE — Compare workloads at the largest reported sample count.
        largest = max(r["n"] for r in res)
        big = [r for r in res if r["n"] == largest]
        wl = [r["workload"] for r in big]
        # SPACE — Plot measured retained elements against the theoretical term.
        bar_chart(wl, [("Sketch retained elements", [r["retained_elements"] for r in big]),
                       ("Theory term (2/ε)·log2(εn)", [r["theory_leading_term"] for r in big])],
                  f"Retained elements at n = {largest:,} (exact keeps all {largest:,})", "elements", key="q_ret")
        # ERROR — Compare rank distance divided by n with the epsilon reference.
        bar_chart(wl, [("Max normalised rank error", [r["max_normalized_rank_error"] for r in big]),
                       ("Mean normalised rank error", [r["mean_normalized_rank_error"] for r in big])],
                  "Measured rank error vs ε", "error / n", hline=(f"ε = {p['epsilon']}", p["epsilon"]), key="q_err")
        st.subheader("Baseline vs sketch (all sizes)")
        # TABLE — Include all tested sizes, even those omitted from the chart.
        st.dataframe(pd.DataFrame([{
            "Workload": r["workload"], "n": r["n"], "Retained": r["retained_elements"],
            "Sketch bytes": r["sketch_bytes_estimated"], "Exact bytes": r["exact_bytes"],
            "Sketch insert ns/item": round(r["sketch_insert_ns_per_item"]), "Exact append ns/item": round(r["exact_append_ns_per_item"], 1),
            "Exact sort ms": r["exact_sort_ms"], "Query µs": round(r["sketch_query_us"], 1),
            "Max rank err": r["max_normalized_rank_error"], "Merges": r["merges"],
        } for r in res]), hide_index=True, use_container_width=True)
        st.subheader("Tail quantiles: rank error vs value error")
        # TAIL — Separate rank error from relative error in the duration itself.
        st.dataframe(pd.DataFrame([{
            "Workload": r["workload"], "n": r["n"], "p": h["p"], "Exact": h["exact_value"], "Sketch": h["sketch_value"],
            "Rank error": h["rank_error"], "Certified bound": h["certified_rank_bound"], "Relative value error": h["relative_value_error"],
        } for r in big for h in r["headline"] if h["p"] >= 0.95]), hide_index=True, use_container_width=True)
        st.caption(rep["notes"] + " Memory method: " + rep["memory_method"])

with k_tab:
    st.markdown("""
#### In plain language
**The problem.** *Cardinality* = the number of **different** items. Here: how many different metric names were
sent in a window. Sending `requests` 1,000 times counts as 1.

**Why it matters.** A buggy client that puts user IDs into metric names can create thousands of new names (a "name
explosion"). The registry only tracks a limited number (default 64) and refuses the rest, so without this estimate
you could not see how big the explosion really is.

**The idea.** Each name is hashed to a random-looking 64-bit number. The first bits choose one of M = 1024 tiny
2-bit registers. A long run of 1-bits at the end of the hash is rare (a run of r happens with probability 2^−r), so
seeing one means many different names have been hashed. Registers remember how rare a pattern they have seen
(level 0–3). The estimate comes from how many registers are still empty. Repeated names produce the same hash, so
they never change anything — that is why it counts *distinct* names.

**Trade-off.** 1024 registers fit in **256 bytes**, whatever the number of names. An exact hash set needs memory for
every name (about 56 MB for a million names), but is always exact. Expected error ≈ 1.46/√M ≈ 4.6 % for large counts;
for very small counts the sketch is unreliable (it may even answer 0), which is why few-register estimates are
flagged *low confidence*.

**How to read the benchmark.** Each row runs the same stream 30 times with different hash seeds and compares every
estimate with the exact count. *Bias* = average signed error (negative = underestimate). *RMSE* = typical error size.
*Zero-estimate rate* = how often the sketch answered 0; those trials are **included** in the errors.
""")
    st.markdown(
        "**Bit-Array-Based Alternatives to HyperLogLog** — Janson, Lumbroso, Sedgewick, AofA 2024 "
        "([DOI 10.4230/LIPIcs.AofA.2024.5](https://doi.org/10.4230/LIPIcs.AofA.2024.5)); journal version "
        "Theoretical Computer Science 1054 (2025) ([DOI 10.1016/j.tcs.2025.115450](https://doi.org/10.1016/j.tcs.2025.115450)).  \n"
        "HyperTwoBits hashes each name, uses the top bits to pick one of M two-bit registers and the run of trailing 1s to "
        "raise it to level 1, 2 or 3 (at thresholds T, T+4, T+8). When 98.8 % of registers are set, T grows by 4 and all "
        "registers drop one level. The estimate is M·2^T·ln(1/β), β = share of empty registers. M = 1024 needs 256 bytes; "
        "the exact baseline is a Go map whose size grows with the number of distinct names.")
    # HTB — Use the saved cardinality report and its own parameters.
    rep = latest("hypertwobits-2024")
    if not rep:
        c.empty_state("No cardinality benchmark reports yet. Run: pulse-bench -out benchmarks")
    else:
        meta(rep)
        p = rep["parameters"]
        st.markdown(f'M = **{p["m"]}** · T₀ = {p["initial_threshold"]} · hash {p["hash"]} · {p["seeds_per_config"]} seeds per row · {p["promotion_rule"]}')
        res = rep["results"]
        # VERSION — Older reports may omit the frequency of zero estimates.
        if "zero_estimate_rate" not in res[0]:
            st.markdown(c.status_html("warn", "Old report format") + ' <span class="pm-muted">This report was produced '
                        'before zero estimates were included in the error statistics; re-run pulse-bench.</span>',
                        unsafe_allow_html=True)
        # all_identical (1 distinct name) is shown with the small cardinalities:
        # its relative error is dominated by 0-or-2 estimates and would swamp the chart scale.
        # FILTER — Keep the small-count experiments for their own table.
        main = [r for r in res if not r["workload"].startswith("small_") and r["true_distinct"] > 1]
        labels = [f'{r["workload"]} ({r["true_distinct"]:,})' for r in main]
        # ACCURACY — Compare signed bias and root-mean-square relative error.
        bar_chart(labels, [("RMSE (typical relative error)", [r["rmse_relative"] for r in main]),
                           ("Bias (average signed error)", [r["bias_signed_relative"] for r in main])],
                  "Accuracy per workload (true distinct count in brackets), 0.05 = 5 %", "relative error",
                  hline=("paper 1.46/√M", main[0]["paper_rse_1_46_over_sqrt_m"]), key="k_acc")
        # MEMORY — Map heap growth and packed register payload use different measures.
        bar_chart(labels, [("Exact map heap bytes", [r["exact_map_live_heap_bytes"] for r in main]),
                           ("Sketch register bytes", [r["sketch_register_bytes"] for r in main])],
                  "Memory: exact map vs packed registers", "bytes (log)", log_y=True, key="k_mem")
        st.subheader("All configurations")
        st.dataframe(pd.DataFrame([{
            "Workload": r["workload"], "Observations": r["observations"], "True distinct": r["true_distinct"],
            "Mean estimate": round(r["mean_estimate"], 1), "Mean abs error (names)": r.get("mean_absolute_error"),
            "Zero-estimate rate": r.get("zero_estimate_rate"), "Bias": r["bias_signed_relative"], "RMSE": r["rmse_relative"],
            "Min err": r["min_signed_relative_error"], "Max err": r["max_signed_relative_error"],
            "Promotions": r["mean_promotions"], "Low-conf. rate": r["low_confidence_rate"],
            "Add ns/item": round(r["sketch_add_ns_per_item"]), "of which hash": round(r["hash_ns_per_item"]),
            "Exact ns/item": round(r["exact_map_ns_per_item"]),
        } for r in res]), hide_index=True, use_container_width=True)
        st.subheader("Small cardinalities (where the sketch is weakest)")
        st.caption("With only a few names, few registers are touched, so the estimate is noisy and can be 0. "
                   "PulseMetrics flags estimates from fewer than 32 occupied registers as low confidence.")
        # SMALL — Group experiments by actual distinct count up to 200.
        tiny = sorted({r["true_distinct"]: r for r in res if r["true_distinct"] <= 200}.values(), key=lambda r: r["true_distinct"])
        st.dataframe(pd.DataFrame([{
            "True distinct": r["true_distinct"], "Mean estimate": round(r["mean_estimate"], 2),
            "Occupied registers": r["mean_occupied_registers"], "Zero-estimate rate": r.get("zero_estimate_rate"),
            "RMSE": r["rmse_relative"], "Low-confidence rate": r["low_confidence_rate"],
        } for r in tiny]), hide_index=True, use_container_width=True)
        st.caption(rep["notes"] + " Memory method: " + rep["memory_method"])
