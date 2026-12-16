// Route handlers. Each documents its response shape; docs/api.md has
// examples.
package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"pulsemetrics/internal/alerts"
	"pulsemetrics/internal/model"
	"pulsemetrics/internal/store"
)

// health: GET /health — uptime, queue, receipt/rejection/drop counts, last
// sealed and committed window, store status and disk bytes, monitor status.
func (s *server) health(w http.ResponseWriter, r *http.Request) {
	// LIVE — Use the published view rather than touching the working registry.
	snap := s.d.Engine.Snapshot()
	// UPTIME — Measure elapsed seconds since the daemon started.
	resp := map[string]any{
		"status":         "ok",
		"version":        Version,
		"uptime_seconds": s.d.Now().Sub(s.d.StartedAt).Seconds(),
		"session_id":     snap.SessionID,
		// DEPTH — The queue length can change as soon as this response is built.
		"queue": map[string]any{
			"capacity": s.d.Config.QueueCapacity,
			"length":   s.d.QueueLen(),
		},
		"receiver": s.d.Receiver.Stats(),
		// Loss before our socket is not measurable; say so explicitly.
		// LOSS — UDP never tells this receiver how many packets failed to arrive.
		"network_loss":      nil,
		"network_loss_note": "UDP loss before the daemon's socket cannot be observed; this is unknown, not zero",
		"engine":            snap.Totals,
		"registry":          map[string]any{"size": snap.RegistrySize, "cap": snap.RegistryCap},
		"last_seal_error":   nullableString(snap.LastSealError),
		"last_sealed":       nil,
		"store":             nil,
		"monitor":           nil,
	}
	if b := snap.LastSealed; b != nil {
		resp["last_sealed"] = map[string]any{"id": b.ID, "end_utc": b.EndUTC, "partial": b.Partial}
	}
	if s.d.Store != nil {
		// STORE — Propagate degraded storage into the overall health indication.
		st := s.d.Store.Status()
		resp["store"] = st
		if st.State != "ok" {
			resp["status"] = "degraded"
		}
	} else {
		resp["status"] = "degraded"
	}
	if s.d.Monitor != nil {
		// HOST — Include monitor availability and its most recent sampling error.
		resp["monitor"] = s.d.Monitor.Status()
	}
	if snap.LastSealError != "" {
		resp["status"] = "degraded"
	}
	writeJSON(w, http.StatusOK, resp)
}

// freshness classifies a last-observation time relative to the window.
func freshness(last *time.Time, now time.Time, window float64) string {
	// NEVER — No accepted observation means there is no last-seen time.
	if last == nil {
		return "never"
	}
	if now.Sub(*last).Seconds() <= 2*window {
		return "fresh"
	}
	return "stale"
}

// metrics: GET /api/v1/metrics — registered names with type, unit, last
// observation, latest sealed summary and freshness.
func (s *server) metrics(w http.ResponseWriter, r *http.Request) {
	// METRICS — Read the latest snapshot without scanning any segment files.
	snap := s.d.Engine.Snapshot()
	now := s.d.Now()
	out := make([]map[string]any, 0, len(snap.Metrics))
	for _, m := range snap.Metrics {
		out = append(out, map[string]any{
			"name":              m.Name,
			"type":              m.Type,
			"unit":              m.Unit,
			"system":            m.System,
			"last_observed_utc": m.LastObservedUTC,
			"freshness":         freshness(m.LastObservedUTC, now, snap.WindowSeconds),
			"latest_sealed":     m.Latest,
			"latest_window_id":  m.LatestWindowID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"generated_utc":            now.UTC(),
		"window_seconds":           snap.WindowSeconds,
		"current_window_start_utc": snap.CurrentWindowStartUTC,
		"metrics":                  out,
	})
}

// historyRecord is one persisted window for one metric.
type historyRecord struct {
	WindowID        string               `json:"window_id"`
	StartUTC        time.Time            `json:"start_utc"`
	EndUTC          time.Time            `json:"end_utc"`
	DurationSeconds float64              `json:"duration_seconds"`
	Partial         bool                 `json:"partial"`
	Summary         *model.MetricSummary `json:"summary"`
}

// gap is a period with no stored data for the metric.
type gap struct {
	FromUTC time.Time `json:"from_utc"`
	ToUTC   time.Time `json:"to_utc"`
	Seconds float64   `json:"seconds"`
}

// history: GET /api/v1/history?name=&from=&to=&limit=&cursor= — ordered
// persisted summaries for one metric, gaps between them, next cursor.
func (s *server) history(w http.ResponseWriter, r *http.Request) {
	// NAME — History requires one metric even if time bounds are omitted.
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing_name", "name is required")
		return
	}
	p, err := parseRange(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_parameter", err.Error())
		return
	}
	if !s.storeReady(w) {
		return
	}
	// HISTORY — Use the store's per-name index and page controls.
	res, err := s.d.Store.Scan(store.Filter{Name: name, From: p.from, To: p.to, Limit: p.limit, Cursor: p.cursor})
	if err != nil {
		storeError(w, err)
		return
	}

	records := make([]historyRecord, 0, len(res.Records))
	var gaps []gap
	window := float64(s.d.Config.WindowSeconds)
	var metricType, unit *string
	for i, rec := range res.Records {
		b := rec.Batch
		// EXTRACT — Keep only the requested summary from each matching batch.
		m := b.Find(name)
		records = append(records, historyRecord{b.ID, b.StartUTC, b.EndUTC, b.DurationSeconds, b.Partial, m})
		if m != nil && metricType == nil {
			metricType, unit = &m.Type, &m.Unit
		}
		// A gap: the next stored window starts noticeably after this one
		// ended. Either the daemon was down or the metric had no data; the
		// API does not guess which.
		if i > 0 {
			prevEnd := res.Records[i-1].Batch.EndUTC
			// GAP — A long separation identifies missing data without guessing its cause.
			if d := b.StartUTC.Sub(prevEnd).Seconds(); d > window/2 {
				gaps = append(gaps, gap{prevEnd, b.StartUTC, d})
			}
		}
	}
	if gaps == nil {
		gaps = []gap{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name": name, "type": metricType, "unit": unit,
		"records": records, "gaps": gaps, "next_cursor": nullableString(res.Next),
		"ordering": "append order (segment, offset); UTC is a filter only",
	})
}

// window: GET /api/v1/windows/{id} — one persisted batch, plus where it
// lives on disk (for the defense demo).
func (s *server) window(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	id := r.PathValue("id")
	// DETAIL — Retrieve the complete window by its persistent ID.
	b, err := s.d.Store.Get(id)
	if err != nil {
		storeError(w, err)
		return
	}
	// EVIDENCE — Include the exact file, offset and payload size in the response.
	path, off, n, _ := s.d.Store.Describe(id)
	writeJSON(w, http.StatusOK, map[string]any{
		"batch":   b,
		"storage": map[string]any{"segment_file": filepath.Base(path), "offset": off, "payload_bytes": n},
	})
}

// windowList: GET /api/v1/windows?from&to&limit&cursor — persisted windows
// (newest data last) with ingest and cardinality diagnostics but without
// per-metric summaries; used for trends and the Time Machine table.
func (s *server) windowList(w http.ResponseWriter, r *http.Request) {
	p, err := parseRange(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_parameter", err.Error())
		return
	}
	if !s.storeReady(w) {
		return
	}
	// LIST — Read a page of batches for the dashboard and history table.
	res, err := s.d.Store.Scan(store.Filter{From: p.from, To: p.to, Limit: p.limit, Cursor: p.cursor})
	if err != nil {
		storeError(w, err)
		return
	}
	list := make([]map[string]any, 0, len(res.Records))
	for _, rec := range res.Records {
		b := rec.Batch
		names := make([]string, 0, len(b.Metrics))
		for _, m := range b.Metrics {
			names = append(names, m.Name)
		}
		list = append(list, map[string]any{
			"window_id": b.ID, "session_id": b.SessionID, "sequence": b.Sequence,
			"start_utc": b.StartUTC, "end_utc": b.EndUTC, "duration_seconds": b.DurationSeconds,
			"partial": b.Partial, "metric_names": names, "metric_count": len(names), "alert_transitions": len(b.Alerts),
			"ingest": b.Ingest, "cardinality": b.Cardinality,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"windows": list, "next_cursor": nullableString(res.Next)})
}

// numericFields lists summary fields that comparison reports on.
var numericFields = []string{"count", "sum", "rate_per_second", "last", "min", "max", "mean", "p50", "p95", "p99"}

// fieldOf reads one numeric field from a summary (nil when absent).
// NUMBERS — Preserve a missing field so comparison can distinguish it from zero.
func fieldOf(m *model.MetricSummary, f string) *float64 {
	if m == nil {
		return nil
	}
	switch f {
	case "count":
		v := float64(m.Count)
		return &v
	case "sum":
		if m.CounterSum != nil {
			v := float64(*m.CounterSum)
			return &v
		}
		return m.Sum
	case "rate_per_second":
		return m.Rate
	case "last":
		return m.Last
	case "min":
		return m.Min
	case "max":
		return m.Max
	case "mean":
		return m.Mean
	case "p50":
		return m.P50
	case "p95":
		return m.P95
	case "p99":
		return m.P99
	}
	return nil
}

// compare: GET /api/v1/compare?a=<window>&b=<window>&name=<metric> — the
// Time Machine comparison, computed in Go: each field's value in A and B,
// the difference B−A and the relative change. Null where either is missing.
func (s *server) compare(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ida, idb, name := q.Get("a"), q.Get("b"), q.Get("name")
	if ida == "" || idb == "" || name == "" {
		writeError(w, http.StatusBadRequest, "missing_parameter", "a, b and name are required")
		return
	}
	if !s.storeReady(w) {
		return
	}
	// PAIR — Both window IDs must resolve before computing differences.
	ba, err := s.d.Store.Get(ida)
	if err != nil {
		storeError(w, err)
		return
	}
	bb, err := s.d.Store.Get(idb)
	if err != nil {
		storeError(w, err)
		return
	}
	// MATCH — Look up the same metric independently on each side.
	ma, mb := ba.Find(name), bb.Find(name)
	rows := make([]map[string]any, 0, len(numericFields))
	for _, f := range numericFields {
		va, vb := fieldOf(ma, f), fieldOf(mb, f)
		if va == nil && vb == nil {
			continue
		}
		row := map[string]any{"field": f, "a": va, "b": vb, "difference": nil, "relative_change": nil}
		if va != nil && vb != nil {
			// CHANGE — Subtract the earlier choice A from B in the original units.
			d := *vb - *va
			row["difference"] = d
			// BASE — Skip division when the reference value is zero.
			if *va != 0 {
				row["relative_change"] = d / *va
			}
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name": name,
		"a":    map[string]any{"window_id": ba.ID, "start_utc": ba.StartUTC, "end_utc": ba.EndUTC, "partial": ba.Partial, "has_data": ma != nil},
		"b":    map[string]any{"window_id": bb.ID, "start_utc": bb.StartUTC, "end_utc": bb.EndUTC, "partial": bb.Partial, "has_data": mb != nil},
		"rows": rows,
	})
}

// alertsList: GET /api/v1/alerts?from&to&limit&cursor&rule — current rule
// states and stored transitions (oldest first within the page).
func (s *server) alertsList(w http.ResponseWriter, r *http.Request) {
	p, err := parseRange(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_parameter", err.Error())
		return
	}
	rule := r.URL.Query().Get("rule")
	// LIVE — Current alert states come from the in-memory evaluator.
	resp := map[string]any{"states": s.d.Alerts.States(), "transitions": []model.AlertTransition{}, "next_cursor": nil}
	if s.d.Store == nil {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	// HISTORY — Load transitions from persisted frames containing events.
	res, err := s.d.Store.Scan(store.Filter{AlertsOnly: true, From: p.from, To: p.to, Limit: p.limit, Cursor: p.cursor})
	if err != nil {
		storeError(w, err)
		return
	}
	var ts []model.AlertTransition
	for _, rec := range res.Records {
		for _, t := range rec.Batch.Alerts {
			if rule == "" || t.RuleID == rule {
				ts = append(ts, t)
			}
		}
	}
	if ts != nil {
		resp["transitions"] = ts
	}
	resp["next_cursor"] = nullableString(res.Next)
	writeJSON(w, http.StatusOK, resp)
}

// rulesGet: GET /api/v1/rules.
func (s *server) rulesGet(w http.ResponseWriter, r *http.Request) {
	fields, comps := alerts.Schema()
	// FORM — Send available fields and operators together with current rules.
	writeJSON(w, http.StatusOK, map[string]any{"rules": s.d.Alerts.Rules(), "fields_by_type": fields, "comparators": comps})
}

// rulesPut: PUT /api/v1/rules with body {"rules": [...]} — replaces the
// whole rule set after validation; Go persists and evaluates it.
func (s *server) rulesPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Rules []alerts.Rule `json:"rules"`
	}
	dec := json.NewDecoder(r.Body)
	// STRICT — Reject unknown JSON keys before validating the rule definitions.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	// REPLACEMENT — A nil rule list is treated as an empty set.
	if body.Rules == nil {
		body.Rules = []alerts.Rule{}
	}
	// VALIDATE — Return a client error for invalid definitions.
	if err := alerts.Validate(body.Rules); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_rules", err.Error())
		return
	}
	// PERSIST — A valid rule set can still fail to save on disk.
	if err := s.d.Alerts.SetRules(body.Rules); err != nil {
		writeError(w, http.StatusServiceUnavailable, "rules_not_saved", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": s.d.Alerts.Rules()})
}

// benchReport is the minimum structure a report must have to be served.
type benchReport struct {
	SchemaVersion int             `json:"schema_version"`
	Algorithm     string          `json:"algorithm"`
	RunID         string          `json:"run_id"`
	Baseline      string          `json:"baseline"`
	GoVersion     string          `json:"go_version"`
	Machine       json.RawMessage `json:"machine"`
	Commit        string          `json:"commit"`
	Parameters    json.RawMessage `json:"parameters"`
	Results       []struct {
		Workload string `json:"workload"`
	} `json:"results"`
}

// benchmarks: GET /api/v1/benchmarks?algorithm=&run_id=&workload= — serves
// Go-generated reports from the benchmark directory after validating their
// structure. Invalid files are listed under "rejected", never shown as data.
func (s *server) benchmarks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// REPORTS — Read existing benchmark output without running the benchmarks.
	entries, err := os.ReadDir(s.d.BenchDir)
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusOK, map[string]any{"reports": []any{}, "rejected": []any{}, "note": "no benchmark directory yet"})
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "bench_unavailable", err.Error())
		return
	}
	reports := []json.RawMessage{}
	rejected := []map[string]string{}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, n := range names {
		// INPUT — Parse each candidate report from the configured directory.
		raw, err := os.ReadFile(filepath.Join(s.d.BenchDir, n))
		if err != nil || len(raw) > 32<<20 {
			rejected = append(rejected, map[string]string{"file": n, "reason": "unreadable or too large"})
			continue
		}
		var rep benchReport
		// DECODE — Reject a payload that cannot be read into the expected Go type.
		if err := json.Unmarshal(raw, &rep); err != nil || rep.Algorithm == "" || rep.RunID == "" ||
			rep.Baseline == "" || rep.GoVersion == "" || len(rep.Results) == 0 {
			// REJECT — Keep unusable files out of the displayed data.
			rejected = append(rejected, map[string]string{"file": n, "reason": "missing algorithm, run_id, baseline, go_version or results"})
			continue
		}
		// FILTER — Match the requested algorithm, run or workload.
		if a := q.Get("algorithm"); a != "" && a != rep.Algorithm {
			continue
		}
		if id := q.Get("run_id"); id != "" && id != rep.RunID {
			continue
		}
		if wl := q.Get("workload"); wl != "" {
			found := false
			for _, res := range rep.Results {
				found = found || res.Workload == wl
			}
			if !found {
				continue
			}
		}
		reports = append(reports, raw)
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": reports, "rejected": rejected})
}

// cardinality: GET /api/v1/cardinality?from&to&limit&cursor — latest sealed
// estimate and a bounded historical series.
func (s *server) cardinality(w http.ResponseWriter, r *http.Request) {
	p, err := parseRange(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_parameter", err.Error())
		return
	}
	// LATEST — The live snapshot may be newer than successfully saved history.
	snap := s.d.Engine.Snapshot()
	resp := map[string]any{
		"label":    "Estimated distinct metric names (processed input)",
		"coverage": "every syntactically valid observation dequeued by the engine, before type and registry checks; excludes invalid syntax and queue/network drops",
		"latest":   nil,
		"history":  []any{},
	}
	if b := snap.LastSealed; b != nil {
		resp["latest"] = map[string]any{"window_id": b.ID, "end_utc": b.EndUTC, "partial": b.Partial, "cardinality": b.Cardinality}
	}
	if !s.storeReady(w) {
		return
	}
	// HISTORY — Read stored estimates independently of the live result.
	res, err := s.d.Store.Scan(store.Filter{From: p.from, To: p.to, Limit: p.limit, Cursor: p.cursor})
	if err != nil {
		storeError(w, err)
		return
	}
	hist := make([]map[string]any, 0, len(res.Records))
	for _, rec := range res.Records {
		b := rec.Batch
		hist = append(hist, map[string]any{
			"window_id": b.ID, "end_utc": b.EndUTC, "partial": b.Partial,
			"cardinality": b.Cardinality, "queue_drops_total": b.Ingest.QueueDropsTotal,
		})
	}
	resp["history"] = hist
	resp["next_cursor"] = nullableString(res.Next)
	writeJSON(w, http.StatusOK, resp)
}

// configGet: GET /api/v1/config — effective configuration and build info
// for the Settings page. Editing is not offered: change the JSON file and
// restart (every field is restart-required).
func (s *server) configGet(w http.ResponseWriter, r *http.Request) {
	// BUILD — Show the Go version and operating system of the running daemon.
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          Version,
		"go_version":       runtime.Version(),
		"os":               runtime.GOOS + "/" + runtime.GOARCH,
		"config":           s.d.Config,
		"restart_required": true,
	})
}
