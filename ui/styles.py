from __future__ import annotations

# Design tokens (shared).
# PALETTE — Shared UI colors keep pages and charts visually consistent.
CANVAS = "#F5F8FC"
SURFACE = "#FFFFFF"
RAISED = "#EAF1FA"
BORDER = "#D8E3EE"
COPPER = "#205BC8"
TEAL = "#007766"
CHALK = "#102743"
ASH = "#49627B"
AMBER = "#965007"
TERRACOTTA = "#B43846"

SANS = "'Segoe UI', Arial, sans-serif"
MONO = "'Cascadia Mono', Consolas, monospace"

# Scoped stylesheet. Selectors target stable data-testid attributes or our
# own pm-* classes, never generated class names, and nothing hides errors
# or focus outlines.
# STYLE — The following string is inserted as one stylesheet by app.py.
CSS = f"""
<style>
html, body, [data-testid="stAppViewContainer"] {{ font-family: {SANS}; }}
[data-testid="stAppViewContainer"] {{ background: {CANVAS}; }}
[data-testid="stSidebar"] {{ background: {SURFACE}; border-right: 1px solid {BORDER}; }}
[data-testid="stHeader"] {{ background: transparent; }}
/* Streamlit's default multicolour gradient strip conflicts with the
   no-gradient rule. It is decoration only, so hiding it hides no state. */
[data-testid="stDecoration"] {{ display: none; }}
[data-testid="stLogo"] {{ height: 2rem; max-width: 15rem; }}
.block-container {{ padding-top: 1.5rem; padding-left: 24px; padding-right: 24px; max-width: 1600px; }}
@media (max-width: 900px) {{
  .block-container {{ padding-left: 16px; padding-right: 16px; }}
  /* Narrow screens: let column rows wrap so values are never truncated. */
  [data-testid="stHorizontalBlock"] {{ flex-wrap: wrap; gap: 12px; }}
  [data-testid="stColumn"] {{ min-width: calc(50% - 12px) !important; flex: 1 1 calc(50% - 12px) !important; }}
}}

h1 {{ font-size: 28px !important; font-weight: 600 !important; letter-spacing: 0; }}
h2, h3 {{ font-size: 18px !important; font-weight: 600 !important; }}
p, li, label, .stMarkdown {{ font-size: 15px; }}

/* Visible keyboard focus in blue (3:1+ against every surface). */
*:focus-visible {{ outline: 2px solid {COPPER} !important; outline-offset: 2px; }}

/* Large metric values: monospace, tabular numerals. */
[data-testid="stMetricValue"] {{ font-family: {MONO}; font-variant-numeric: tabular-nums; font-size: 30px; color: {CHALK}; }}
[data-testid="stMetricLabel"] p {{ font-size: 12.5px; color: {ASH}; }}
[data-testid="stMetric"] {{ background: {SURFACE}; border: 1px solid {BORDER}; border-radius: 6px; padding: 12px 16px; }}

/* Primary buttons: blue fill with dark text (7.0:1), never white text. */
.stButton button[kind="primary"], .stFormSubmitButton button[kind="primary"] {{
  background: {COPPER}; color: {CANVAS}; border: 1px solid {COPPER}; font-weight: 600; }}
.stButton button[kind="secondary"] {{ background: {SURFACE}; color: {CHALK}; border: 1px solid {ASH}; }}

/* Our own components. */
.pm-wordmark {{ font-family: {MONO}; font-size: 15px; letter-spacing: .12em; color: {CHALK}; font-weight: 600; }}
.pm-wordmark span {{ color: {COPPER}; }}
.pm-sub {{ color: {ASH}; font-size: 13px; margin-top: -6px; }}
.pm-mono {{ font-family: {MONO}; font-variant-numeric: tabular-nums; }}
.pm-status {{ display: inline-block; font-size: 12.5px; padding: 2px 8px; border-radius: 4px;
  border: 1px solid currentColor; font-family: {MONO}; }}
.pm-ok {{ color: {TEAL}; }}
.pm-warn {{ color: {AMBER}; }}
.pm-err {{ color: {TERRACOTTA}; background: {SURFACE}; }}
.pm-muted {{ color: {ASH}; }}
.pm-panel {{ background: {SURFACE}; border: 1px solid {BORDER}; border-radius: 6px; padding: 12px 16px; margin-bottom: 12px; }}
.pm-header {{ display: flex; justify-content: space-between; align-items: baseline; border-bottom: 1px solid {BORDER};
  padding-bottom: 8px; margin-bottom: 16px; gap: 16px; flex-wrap: wrap; }}
.pm-header h1 {{ margin: 0; padding: 0; }}
.pm-footer {{ color: {ASH}; font-size: 12px; font-family: {MONO}; }}

[data-testid="stSidebar"] {{background:#eaf1fa}}
[data-testid="stSidebarNavLink"] {{padding:9px 12px; border-radius:9px; margin:2px 0}}
[data-testid="stSidebarNavLink"][aria-current="page"] {{background:#174ba9}}
[data-testid="stSidebarNavLink"][aria-current="page"] span {{color:white;font-weight:600}}
[data-testid="stSidebarNavLink"]:hover:not([aria-current="page"]) {{background:#dae6f7}}
[data-testid="stSidebarNav"] {{padding-top:0.35rem}}
[data-testid="stLogo"] {{height:37px;max-width:100%}}
[data-testid="stHeader"] {{background:#f5f8fc;height:38px}}
.block-container {{padding-top:3.25rem; padding-inline:clamp(16px,3vw,52px);max-width:1550px}}
.pm-header {{background:#102b4f;color:white; border:0; border-radius:14px; padding:21px 26px; align-items:center; margin:0}}
.pm-header h1 {{color:white;letter-spacing:-.8px;font-size:31px!important;line-height:1.2}}
.pm-header .pm-muted {{color:#d6e4fa;font-size:12px}}
.pm-header .pm-status {{background:white;margin-right:5px}}
.pm-sub {{color:#c8dbf1;font-size:14px;margin:6px 0 0;line-height:1.45}}
.pm-status {{font:600 12px 'Segoe UI',sans-serif; letter-spacing:.25px;padding:4px 9px;border:none;border-radius:7px;white-space:nowrap}}
.pm-ok {{background:#dcf6ee;color:#006451}}
.pm-warn {{background:#fff1d4}}
.pm-err {{background:#ffeaed}}
.pm-status.pm-muted {{background:#e9f0fa}}
.pm-panel,[data-testid="stMetric"],[data-testid="stPlotlyChart"],[data-testid="stExpander"] details {{background:white;border:1px solid #dbe4ef;border-radius:12px;box-shadow:0 2px 4px #10325205}}
.pm-panel {{margin:0;overflow-wrap:anywhere}}
.pm-checks {{display:grid;grid-template-columns:1fr 1fr;gap:12px 24px;padding:17px 20px}}
.pm-row {{display:grid;grid-template-columns:auto 1fr;column-gap:10px;align-items:start;font-size:14px}}
.pm-row .pm-status {{grid-row:span 2;min-width:100px;text-align:center}}
.pm-row .pm-muted {{grid-column:2;line-height:1.42;font-size:13px}}
[data-testid="stMetric"] {{padding:12px 11px;border-top:3px solid #3676da}}
[data-testid="stMetricLabel"] p {{font-size:13px;font-weight:600;white-space:normal;line-height:1.2}}
[data-testid="stMetricValue"] {{font:700 clamp(19px,1.82vw,28px) 'Segoe UI',Arial,sans-serif;letter-spacing:-.5px;font-variant-numeric:tabular-nums}}
[data-testid="stMetricValue"] div {{white-space:normal;overflow-wrap:anywhere}}
[data-testid="stHorizontalBlock"]:has([data-testid="stMetric"]) {{flex-wrap:wrap;gap:12px}}
[data-testid="stColumn"]:has([data-testid="stMetric"]) {{flex:1 0 126px!important;min-width:0!important}}
[data-testid="stPlotlyChart"] {{overflow:hidden;padding:5px 0}}
[data-testid="stExpander"] summary {{color:#205bc8;font-weight:600}}
[data-testid="stCaptionContainer"] p {{color:#49627b;font-size:14px;line-height:1.5}}
h2,h3 {{font-weight:700!important;letter-spacing:-.35px;font-size:20px!important;padding:6px 0 0!important}}
.pm-footer {{overflow-wrap:anywhere;line-height:1.7}}
div[data-baseweb="select"]>div,div[data-baseweb="input"] {{background:white;border-color:#aebed3}}
@media(max-width:1100px){{.pm-checks{{grid-template-columns:1fr}}.pm-header{{gap:10px;padding:16px}} [data-testid="stHorizontalBlock"]{{flex-wrap:wrap}} [data-testid="stColumn"]:has([data-testid="stPlotlyChart"]){{flex:1 1 100%!important}}}}
@media(max-width:550px){{.pm-row .pm-muted{{grid-column:1/-1;margin-top:4px}}.pm-header h1{{font-size:25px!important}}.pm-header .pm-muted{{font-size:11px}}.pm-checks{{padding:14px}}.pm-row{{align-items:center}} [data-testid="stColumn"]{{flex:1 1 100%!important}}}}
.pm-header {{margin-bottom:15px}}
.pm-panel {{margin:6px 0 10px}}
h2,h3 {{padding:12px 0 7px!important}}
[data-testid="stMarkdownContainer"] code {{color:#12569d;background:#eaf1fa}}
[data-testid="stSidebarNav"] ul {{padding-inline:14px}}
[data-testid="stPlotlyChart"] {{margin:5px 0}}
@media(min-width:901px) and (max-width:1160px) {{[data-testid="stColumn"]:has([data-testid="stMetric"]) {{flex:1 0 28%!important}}}}
@media(max-width:540px) {{[data-testid="stPlotlyChart"] .gtitle {{font-size:11px!important}} [data-testid="stMetricLabel"] p {{font-size:12px}}}}
</style>
"""


# CHART — Share axes, margins and fonts across both line and bar charts.
def plotly_layout(title: str = "", y_title: str = "", x_title: str = "Time (UTC)", height: int = 280) -> dict:
    """Common Plotly layout: transparent paper, white plot area, ash ticks,
    subtle grid lines and consistent hover labels."""
    axis = dict(
        gridcolor=BORDER, automargin=True,
        zerolinecolor=BORDER,
        linecolor=BORDER,
        tickfont=dict(color=ASH, size=12, family=SANS),
        title_font=dict(color=ASH, size=12, family=SANS),
    )
    return dict(
        title=dict(text=title, font=dict(color=CHALK, size=14, family=SANS), x=0.025, xanchor="left", y=0.97, yanchor="top"),
        paper_bgcolor="rgba(0,0,0,0)",
        plot_bgcolor=SURFACE,
        font=dict(color=CHALK, family=SANS),
        height=height,
        margin=dict(l=64, r=26, t=80 if title else 42, b=53),
        xaxis={**axis, "title": x_title},
        yaxis={**axis, "title": y_title},
        hoverlabel=dict(bgcolor=RAISED, bordercolor=COPPER, font=dict(color=CHALK, family=MONO, size=12)),
        # Legend sits between the title and the plot area, never over data.
        legend=dict(font=dict(color=ASH, size=12), bgcolor="rgba(0,0,0,0)", orientation="h",
                    yanchor="bottom", y=1.02, x=0),
    )


# Series styles: colour plus line dash, so overlapping series are
# distinguishable without relying on colour alone.
SERIES = [
    dict(color=COPPER, dash="solid"),
    dict(color="#008476", dash="dash"),
    dict(color=ASH, dash="dot"),
    dict(color=AMBER, dash="dashdot"),
]
