// Package alerts evaluates threshold rules against sealed windows and keeps
// a per-rule state machine (plan section 7, "Real monitoring and alerts").
//
// Pipeline position: the engine's OnSeal hook calls Evaluate on each batch
// BEFORE it is persisted, so transitions are stored in the same PulseStore
// frame as the window that caused them.
//
// State machine per rule:
//
//	unknown --value breaches--> breach   (emits "breach")
//	unknown --value fine------> ok       (no event: nothing changed for the user)
//	ok      --value breaches--> breach   (emits "breach")
//	breach  --value fine------> ok       (emits "recovery")
//	any     --metric missing--> unchanged, marked "missing data"
//
// A missing window never counts as recovery: we do not know the value.
//
// Concurrency: mu protects rules and states. Evaluate runs in the engine
// goroutine; Rules/SetRules/States run in HTTP goroutines.
package alerts

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"pulsemetrics/internal/model"
)

// Comparators accepted in rules.
var comparators = map[string]func(v, threshold float64) bool{
	">":  func(v, t float64) bool { return v > t },
	">=": func(v, t float64) bool { return v >= t },
	"<":  func(v, t float64) bool { return v < t },
	"<=": func(v, t float64) bool { return v <= t },
}

// Fields a rule may read from a metric summary, by metric type.
var fieldsByType = map[string][]string{
	"counter": {"sum", "rate_per_second", "count"},
	"gauge":   {"last", "min", "max", "mean", "count"},
	"timer":   {"mean", "min", "max", "p50", "p95", "p99", "count"},
}

// MaxRules bounds the rule set.
const MaxRules = 100

// idPattern restricts rule IDs to safe, readable identifiers.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// Rule is one threshold rule.
type Rule struct {
	ID         string  `json:"id"`
	Metric     string  `json:"metric"`
	MetricType string  `json:"metric_type"` // counter, gauge or timer
	Field      string  `json:"field"`       // see fieldsByType
	Comparator string  `json:"comparator"`  // >, >=, <, <=
	Threshold  float64 `json:"threshold"`
	Unit       string  `json:"unit"` // shown in the UI; must match the metric's unit
}

// State is the current condition of one rule.
type State struct {
	RuleID        string     `json:"rule_id"`
	State         string     `json:"state"` // "unknown", "ok" or "breach"
	MissingData   bool       `json:"missing_data"`
	LastValue     *float64   `json:"last_value"`
	LastWindowID  string     `json:"last_window_id"`
	SinceUTC      *time.Time `json:"since_utc"`
	LastChangeWin string     `json:"last_change_window_id"`
}

// Evaluator holds rules and their states.
type Evaluator struct {
	path string // rules file, written atomically

	mu     sync.Mutex
	rules  []Rule
	states map[string]*State
}

// Load reads rules from path (a missing file means no rules) and returns an
// evaluator with every rule in state "unknown".
func Load(path string) (*Evaluator, error) {
	e := &Evaluator{path: path, states: map[string]*State{}}
	raw, err := os.ReadFile(path)
	// FIRST — RUN A missing rules file starts with an empty evaluator.
	if errors.Is(err, os.ErrNotExist) {
		return e, nil
	}
	if err != nil {
		return nil, fmt.Errorf("alerts: read rules: %w", err)
	}
	var rules []Rule
	// RESTORE — Decode definitions before validating their allowed fields.
	if err := json.Unmarshal(raw, &rules); err != nil {
		return nil, fmt.Errorf("alerts: parse %s: %w", path, err)
	}
	if err := Validate(rules); err != nil {
		return nil, fmt.Errorf("alerts: %s: %w", path, err)
	}
	e.setLocked(rules)
	return e, nil
}

// Validate checks a complete rule set and returns every problem found.
func Validate(rules []Rule) error {
	// LIMIT — Bound the work performed for every sealed window.
	if len(rules) > MaxRules {
		return fmt.Errorf("at most %d rules", MaxRules)
	}
	var errs []error
	// UNIQUE — Track rule IDs so duplicates cannot share a state slot.
	seen := map[string]bool{}
	for i, r := range rules {
		at := fmt.Sprintf("rule %d (%q)", i, r.ID)
		if !idPattern.MatchString(r.ID) {
			errs = append(errs, fmt.Errorf("%s: id must be 1-64 of [A-Za-z0-9_.-]", at))
		}
		if seen[r.ID] {
			errs = append(errs, fmt.Errorf("%s: duplicate id", at))
		}
		seen[r.ID] = true
		if r.Metric == "" || len(r.Metric) > 80 {
			errs = append(errs, fmt.Errorf("%s: metric name required (≤ 80 chars)", at))
		}
		// TYPE — Each metric type supports a specific set of fields.
		fields, ok := fieldsByType[r.MetricType]
		if !ok {
			errs = append(errs, fmt.Errorf("%s: metric_type must be counter, gauge or timer", at))
		} else if !contains(fields, r.Field) {
			errs = append(errs, fmt.Errorf("%s: field %q not valid for %s (use one of %v)", at, r.Field, r.MetricType, fields))
		}
		// OPERATOR — Only registered comparison functions can be selected.
		if _, ok := comparators[r.Comparator]; !ok {
			errs = append(errs, fmt.Errorf("%s: comparator must be >, >=, < or <=", at))
		}
		if math.IsNaN(r.Threshold) || math.IsInf(r.Threshold, 0) || math.Abs(r.Threshold) > 1e15 {
			errs = append(errs, fmt.Errorf("%s: threshold must be a finite number", at))
		}
		if want := unitFor(r.MetricType, r.Field); ok && r.Unit != want {
			errs = append(errs, fmt.Errorf("%s: unit must be %q for %s.%s", at, want, r.MetricType, r.Field))
		}
	}
	// REPORT — Return all validation failures together.
	return errors.Join(errs...)
}

// unitFor is the unit of a rule's field, so rules state units explicitly.
func unitFor(metricType, field string) string {
	switch {
	case field == "count":
		return "observations"
	case metricType == "counter" && field == "rate_per_second":
		return "count/s"
	case metricType == "counter":
		return "count"
	case metricType == "timer":
		return "ms"
	default:
		return "value"
	}
}

// contains reports whether list has s.
func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// FieldOption describes one selectable rule field and its unit.
type FieldOption struct {
	Field string `json:"field"`
	Unit  string `json:"unit"`
}

// Schema returns the allowed fields (with units) per metric type and the
// comparators, so the GUI can offer only valid choices without keeping its
// own copy of these rules.
// SCHEMA — The dashboard uses these choices to build the rule form.
func Schema() (fields map[string][]FieldOption, comps []string) {
	fields = map[string][]FieldOption{}
	for typ, fs := range fieldsByType {
		for _, f := range fs {
			fields[typ] = append(fields[typ], FieldOption{f, unitFor(typ, f)})
		}
	}
	return fields, []string{">", ">=", "<", "<="}
}

// Rules returns a copy of the current rules.
func (e *Evaluator) Rules() []Rule {
	// LOCK — Copy definitions without exposing a mutable internal slice.
	e.mu.Lock()
	defer e.mu.Unlock()
	// Start from an empty (non-nil) slice so the API encodes "no rules" as
	// [] rather than null; JSON clients can then always iterate the list.
	return append([]Rule{}, e.rules...)
}

// SetRules validates, persists (write temp file, sync, rename) and then
// activates a new rule set. Rules whose definition is unchanged keep their
// state; new or changed rules start "unknown".
func (e *Evaluator) SetRules(rules []Rule) error {
	// CHECK — Validate the entire replacement before writing anything.
	if err := Validate(rules); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(rules, "", "  ")
	if err != nil {
		return err
	}
	// SAVE — Keep the old in-memory definitions if persistence fails.
	if err := writeFileAtomic(e.path, raw); err != nil {
		return fmt.Errorf("alerts: save rules: %w", err)
	}
	// LOCK — Protect the swap of active rules and their associated states.
	e.mu.Lock()
	defer e.mu.Unlock()
	e.setLocked(rules)
	return nil
}

// setLocked installs rules, preserving state of unchanged rules.
func (e *Evaluator) setLocked(rules []Rule) {
	old := map[string]Rule{}
	for _, r := range e.rules {
		old[r.ID] = r
	}
	states := map[string]*State{}
	for _, r := range rules {
		// PRESERVE — Keep state only if the entire existing rule still matches.
		if prev, ok := old[r.ID]; ok && prev == r && e.states[r.ID] != nil {
			states[r.ID] = e.states[r.ID]
		} else {
			states[r.ID] = &State{RuleID: r.ID, State: "unknown"}
		}
	}
	e.rules = append([]Rule(nil), rules...)
	e.states = states
}

// writeFileAtomic writes data so that a crash leaves either the old or the
// new file, never a half-written one: write a temporary file in the same
// directory, sync it, then rename over the target.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// STAGE — Create the replacement beside the destination for the rename.
	tmp, err := os.CreateTemp(dir, ".rules-*.tmp")
	if err != nil {
		return err
	}
	// CLEANUP — Remove an abandoned temporary file on early return.
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	// SYNC — Flush the replacement before making it visible at the final path.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// REPLACE — Publish the completed temporary file under the rules filename.
	return os.Rename(tmp.Name(), path)
}

// fieldValue reads a rule's field from a summary; ok=false if unavailable.
// FIELD — Select the requested statistic only when it exists.
func fieldValue(m *model.MetricSummary, field string) (float64, bool) {
	var p *float64
	switch field {
	case "count":
		return float64(m.Count), true
	case "sum":
		if m.CounterSum != nil {
			return float64(*m.CounterSum), true
		}
		p = m.Sum
	case "rate_per_second":
		p = m.Rate
	case "last":
		p = m.Last
	case "min":
		p = m.Min
	case "max":
		p = m.Max
	case "mean":
		p = m.Mean
	case "p50":
		p = m.P50
	case "p95":
		p = m.P95
	case "p99":
		p = m.P99
	}
	if p == nil {
		return 0, false
	}
	return *p, true
}

// Evaluate checks every rule against b and appends the resulting
// transitions to b.Alerts. Must be called before b is persisted.
func (e *Evaluator) Evaluate(b *model.WindowBatch) {
	// LOCK — Update all rule states for the sealed batch under one mutex.
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.rules {
		st := e.states[r.ID]
		st.LastWindowID = b.ID

		// LOOKUP — Find the summary by metric name in this batch.
		m := b.Find(r.Metric)
		var v float64
		ok := m != nil && m.Type == r.MetricType
		if ok {
			v, ok = fieldValue(m, r.Field)
		}
		if !ok {
			// MISSING — Retain the previous state when no usable value was observed.
			st.MissingData = true // state unchanged: unknown stays unknown, breach stays breach
			continue
		}
		st.MissingData = false
		st.LastValue = &v

		// COMPARE — Look up the selected operator and apply it to value and threshold.
		breached := comparators[r.Comparator](v, r.Threshold)
		next := "ok"
		if breached {
			next = "breach"
		}
		var kind string
		switch {
		// EDGE — Emit a breach only when entering the breach state.
		case next == "breach" && st.State != "breach":
			kind = "breach"
		// RECOVERY — A normal reading counts as recovery only after a breach.
		case next == "ok" && st.State == "breach":
			kind = "recovery"
		}
		if next != st.State {
			at := b.EndUTC
			// TIME — Use the supporting window to identify when state last changed.
			st.State, st.SinceUTC, st.LastChangeWin = next, &at, b.ID
		}
		if kind != "" {
			b.Alerts = append(b.Alerts, model.AlertTransition{
				RuleID: r.ID, Metric: r.Metric, Field: r.Field, Comparator: r.Comparator,
				Threshold: r.Threshold, Kind: kind, Value: v, WindowID: b.ID, AtUTC: b.EndUTC,
			})
		}
	}
}

// Rehydrate restores states after a restart from historical transitions
// (oldest first). A rule whose last transition was a breach starts in
// breach; one that recovered starts ok; one with no history stays unknown.
// Transitions for rules whose definition changed are ignored.
func (e *Evaluator) Rehydrate(history []model.AlertTransition) {
	// REPLAY — Protect state while restoring retained transitions.
	e.mu.Lock()
	defer e.mu.Unlock()
	byID := map[string]Rule{}
	for _, r := range e.rules {
		byID[r.ID] = r
	}
	for _, t := range history {
		r, ok := byID[t.RuleID]
		if !ok || r.Metric != t.Metric || r.Field != t.Field || r.Comparator != t.Comparator || r.Threshold != t.Threshold {
			continue
		}
		// MATCH — Ignore old events whose rule definition has since changed.
		st := e.states[t.RuleID]
		at := t.AtUTC
		st.SinceUTC, st.LastChangeWin, st.LastValue = &at, t.WindowID, ptr(t.Value)
		if t.Kind == "breach" {
			st.State = "breach"
		} else {
			st.State = "ok"
		}
	}
}

// ptr returns a pointer to a copy of v.
func ptr(v float64) *float64 { return &v }

// States returns a copy of all rule states, sorted by rule ID.
func (e *Evaluator) States() []State {
	// COPY — Return a snapshot for the API while evaluation is excluded.
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]State, 0, len(e.states))
	for _, s := range e.states {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RuleID < out[j].RuleID })
	return out
}
