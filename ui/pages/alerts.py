"""Alerts: rule states with filters, a rule editor (Go validates and
persists), and breach/recovery history linked to windows."""

from __future__ import annotations

import pandas as pd
import streamlit as st

import client
import components as c

STATE_LABEL = {"breach": ("err", "FIRING"), "ok": ("ok", "OK"), "unknown": ("muted", "UNKNOWN")}
COMPARATOR_WORDS = {">": "is greater than", ">=": "is at least", "<": "is less than", "<=": "is at most"}

c.page_header("Alerts", "Get notified in the GUI when a metric crosses a threshold you choose.")
st.markdown(
    '<div class="pm-panel">An <b>alert rule</b> says: <i>“when &lt;metric&gt;’s &lt;field&gt; &lt;comparison&gt; '
    '&lt;threshold&gt;, the alert is firing.”</i> The daemon checks every rule once per window, right after the '
    'window is sealed. <br><span class="pm-muted"><b>FIRING</b> — the last window broke the rule. '
    '<b>OK</b> — the last window was within the rule. <b>UNKNOWN</b> — no window with this metric has been seen since '
    'the rule was added. A window without data for the metric changes nothing (it is not treated as recovery). '
    'Each change is recorded with the window that caused it, so you can check the evidence in Metric History.</span></div>',
    unsafe_allow_html=True)
# STATUS — Current states and saved events share the alerts response.
alerts = client.get("/api/v1/alerts", **{"from": client.since(24 * 60)})
# RULES — Definitions and permitted fields come from a separate route.
rules_res = client.get("/api/v1/rules")
if not (alerts.ok and rules_res.ok):
    st.stop()

rules = rules_res.data.get("rules") or []  # older daemons sent null for "no rules"
schema = rules_res.data["fields_by_type"]
comparators = rules_res.data["comparators"]
# JOIN — Match each live state with its definition by rule ID.
states = {s["rule_id"]: s for s in alerts.data["states"]}

# --- Current states ---------------------------------------------------------
st.subheader("Current status of each rule")
# FILTER — Limit the visible rows without modifying any rules.
show = st.multiselect("Show", ["breach", "ok", "unknown"], default=["breach", "ok", "unknown"],
                      format_func=lambda s: {"breach": "Firing", "ok": "OK", "unknown": "Unknown"}[s],
                      key="alert_filter")
rows = []
for r in rules:
    s = states.get(r["id"], {})
    if s.get("state", "unknown") not in show:
        continue
    rows.append({
        # EVIDENCE — Include the window that last changed the state.
        "State": STATE_LABEL[s.get("state", "unknown")][1] + (" · missing data" if s.get("missing_data") else ""),
        "Rule": r["id"], "Fires when": f'{r["metric"]} {r["field"]} {r["comparator"]} {r["threshold"]:g} {r["unit"]}',
        "Last checked value": c.fmt_num(s.get("last_value"), 2), "In this state since": c.fmt_time(s.get("since_utc")),
        "Window that changed it": s.get("last_change_window_id") or "—",
    })
if rows:
    st.dataframe(pd.DataFrame(rows), hide_index=True, use_container_width=True)
elif not rules:
    c.empty_state("No alert rules yet. Add one below — for example, fire when fixture.latency_ms p95 is greater than 200 ms.")
else:
    c.empty_state("No rules in the selected states.")
st.caption("'missing data' means the most recent window had no value for the rule's metric; the state is kept as it was.")

# --- Rule editor ------------------------------------------------------------
st.divider()
st.subheader("Add a rule")
st.caption("Pick the metric to watch, which of its values to check, and the limit. The sentence below the form "
           "shows exactly what the rule will do before you save it.")
# OPTIONS — Offer known names while allowing an explicitly typed metric.
metric_list = client.get("/api/v1/metrics")
known = {m["name"]: m["type"] for m in (metric_list.data["metrics"] if metric_list.ok else [])}

c1, c2, c3 = st.columns([2, 2, 1])
rule_id = c1.text_input("Rule name", key="rule_id", placeholder="cpu-high",
                        help="A short unique name for this rule. Letters, digits, _ . - (max 64). Reusing a name replaces that rule.")
metric = c2.selectbox("Metric to watch", sorted(known) + ["(type a name)"], key="rule_metric",
                      help="Choose a metric the daemon has seen, or type the name of one you will send later.")
if metric == "(type a name)":
    metric = c2.text_input("Metric name", key="rule_metric_free")
mtype = c3.selectbox("Metric type", ["counter", "gauge", "timer"],
                     index=["counter", "gauge", "timer"].index(known.get(metric, "gauge")), key="rule_type",
                     disabled=metric in known)
# TYPE — Prefer the currently registered type for an existing metric.
if metric in known:
    mtype = known[metric]

options = schema.get(mtype, [])
c4, c5, c6 = st.columns([2, 1, 2])
# SCHEMA — Restrict choices to fields supplied for this metric type.
field = c4.selectbox("Value to check", [o["field"] for o in options], key="rule_field",
                     format_func=lambda f: f"{f} — {c.field_help(f)}" if c.field_help(f) else f,
                     help="Which per-window value of the metric is compared with the threshold.")
unit = next((o["unit"] for o in options if o["field"] == field), "")
comp = c5.selectbox("Comparison", comparators, key="rule_comp", format_func=lambda x: f"{x}  ({COMPARATOR_WORDS.get(x, x)})")
threshold = c6.number_input(f"Threshold ({unit})", value=80.0, step=1.0, key="rule_threshold")

# PREVIEW — Explain the proposed comparison before any write.
if metric and field:
    st.markdown(
        f'<div class="pm-panel">This rule will <b>fire</b> at the end of any window in which '
        f'<b>{metric}</b>’s <b>{field}</b> {COMPARATOR_WORDS.get(comp, comp)} <b>{threshold:g} {unit}</b>, '
        f'and return to <b>OK</b> at the end of the first later window in which it does not.</div>',
        unsafe_allow_html=True)

confirm_add = st.checkbox("I want to replace the active rule set with the current rules plus this one", key="confirm_add")
# CONFIRM — Wait for explicit confirmation before replacing definitions.
if st.button("Save rule", type="primary", disabled=not confirm_add, key="save_rule"):
    new = [r for r in rules if r["id"] != rule_id] + [
        {"id": rule_id, "metric": metric, "metric_type": mtype, "field": field,
         "comparator": comp, "threshold": threshold, "unit": unit}]
    # PUT — Send the complete updated list, including existing rules.
    res = client.put("/api/v1/rules", {"rules": new})
    if res.ok:
        st.success(f"Saved. {len(res.data['rules'])} rules active.")
        # RELOAD — Fetch the saved definitions after a successful update.
        st.rerun()
    else:
        # Go's validation message lists every problem.
        st.error(f"Not saved: {res.error}")

if rules:
    st.subheader("Remove rules")
    remove = st.multiselect("Rules to remove", [r["id"] for r in rules], key="rule_remove")
    confirm_rm = st.checkbox("Confirm removal", key="confirm_remove")
    # REMOVE — Require a selection and confirmation before sending the remainder.
    if st.button("Remove selected", disabled=not (remove and confirm_rm), key="remove_rules"):
        res = client.put("/api/v1/rules", {"rules": [r for r in rules if r["id"] not in remove]})
        if res.ok:
            st.success("Removed.")
            st.rerun()
        else:
            st.error(f"Not saved: {res.error}")

# --- History ------------------------------------------------------------------
st.divider()
st.subheader("Alert history (last 24 h)")
st.caption("BREACH = the rule started firing; RECOVERY = it went back to OK. Value is what the window measured.")
# EVENTS — Display stored transitions with their supporting window IDs.
ts = alerts.data["transitions"]
if ts:
    st.dataframe(pd.DataFrame([{
        "Time": c.fmt_time(t["at_utc"]), "Rule": t["rule_id"], "Event": t["kind"].upper(),
        "Value": c.fmt_num(t["value"], 2), "Condition": f'{t["metric"]}.{t["field"]} {t["comparator"]} {t["threshold"]:g}',
        "Supporting window": t["window_id"],
    } for t in reversed(ts)]), hide_index=True, use_container_width=True)
    st.caption("Find the supporting window in Metric History to see all its values.")
else:
    c.empty_state("No transitions recorded in the last 24 hours.")
