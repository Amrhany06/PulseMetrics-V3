# Console presentation

The six Streamlit pages share a navy heading, pale background, blue action color and teal status styling. Text and line dashes supplement color. The wordmark is a local SVG. Start from `ui/` to use the theme. The shared style module retains legacy token names so existing chart calls continue to work.

| Page | Read it from top to bottom |
|---|---|
| [Dashboard](screenshots/overview-1440x900.png) | Five latest cards, status checks, two independent help panels, trends, name coverage, receiver counters, recent events and retention. The five-second fragment refreshes the cards. |
| [Explore Metrics](screenshots/explorer-1440x900.png) | Filter by name and type. Choose the time range, read the series, check latest values and inspect the cardinality diagnostic. |
| [Metric History](screenshots/time_machine-1440x900.png) | Choose A for the stored location, then B and a shared metric to compare. |
| [Alerts](screenshots/alerts-1440x900.png) | Filter states, preview the rule, confirm changes, check the history ID. |
| [Algorithms](screenshots/algorithm_lab-1440x900.png) | Compare saved research runs across the two tabs. |
| [Settings](screenshots/settings-1440x900.png) | Read configuration, storage, invalid input, platform and recovery evidence. |

Additional [screenshots](screenshots/) include scrolled views and smaller Dashboard and Explore layouts. All are from a Linux rehearsal. Values are local observations. The API, data requests and computation remain in the existing modules. The user-slot count excludes internal series. The sealed cardinality chart's exact registry includes them.

Older audit, stage-log and contract notes refer to earlier visual tokens and earlier runs. Use this file for the current presentation.
