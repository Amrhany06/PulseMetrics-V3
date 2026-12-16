# Ten-minute local rehearsal

Build and install first using the [README](../README.md). Open three PowerShell terminals in the project root.

1. **0–1 min** • Start `.\bin\pulsemetrics.exe` in A. Show [/health](http://127.0.0.1:8080/health) before opening the console.
2. **1–2 min** • Send `.\bin\pulse-send.exe -mode fixture` in B. In C run `cd ui` then `..\.venv\Scripts\python.exe -m streamlit run app.py`. Allow a window to seal and refresh.
3. **2–3 min** • [Dashboard](http://127.0.0.1:8501) shows dequeued observations and OS gauges. Explore Metrics shows requests sum 8, gauge mean 50 and fixture timer mean 100 ms, P50 60 ms.
4. **3–5 min** • In a private demo instance add a unique rule for fixture.latency_ms, p95 > 80 ms. Confirm the replacement and send one more fixture. Wait for a seal and refresh. In Alerts read the FIRING event and select its ID as Window A in Metric History.
5. **5–7 min** • Run `.\bin\pulse-send.exe -mode workload -duration 120s` in B. Show the segment and offset, two workload windows and a B minus A comparison. Point to sender heap and machine RAM as different readings.
6. **7–9 min** • Algorithms shows stored runs. Explain rank error versus value error and the 256-byte register payload. Settings shows live OS and storage information. Optional after B finishes, send `.\bin\pulse-send.exe -mode invalid` and compare rejection totals.
7. **9–10 min** • Stop A with Ctrl+C once. Start it again from the same folder. Retrieve the earlier window with `http://127.0.0.1:8080/api/v1/windows/ID`, substituting your ID. Check the restored alert. Remove only your temporary rule if desired and stop cleanly.

If a screen fails, show JSON from the API. If the daemon cannot run, use the [saved screens](screenshots/) and identify them as prior evidence. Do not modify segment bytes. On Linux use the executable paths in the README.
