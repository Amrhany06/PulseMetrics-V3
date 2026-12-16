// Tests for rule validation, the breach/recovery state machine, missing
// data, persistence and rehydration.
package alerts

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"pulsemetrics/internal/model"
)

// cpuRule breaches when the gauge system.cpu_percent's last value > 80.
var cpuRule = Rule{ID: "cpu-high", Metric: "system.cpu_percent", MetricType: "gauge", Field: "last", Comparator: ">", Threshold: 80, Unit: "value"}

// window builds a batch with an optional cpu gauge value.
func window(seq int, cpu *float64) *model.WindowBatch {
	b := &model.WindowBatch{ID: "s-" + string(rune('0'+seq)), EndUTC: time.Unix(int64(seq*10), 0).UTC()}
	if cpu != nil {
		b.Metrics = []model.MetricSummary{{Name: "system.cpu_percent", Type: "gauge", Count: 1, Last: cpu}}
	}
	return b
}

func f(v float64) *float64 { return &v }

// TestBreachRecoveryAndMissing: exactly one event per state change, and a
// missing window does not count as recovery.
func TestBreachRecoveryAndMissing(t *testing.T) {
	e, _ := Load(filepath.Join(t.TempDir(), "rules.json"))
	if err := e.SetRules([]Rule{cpuRule}); err != nil {
		t.Fatal(err)
	}

	// SCENARIO — Compare each new state with the event that should accompany it.
	steps := []struct {
		cpu       *float64
		wantState string
		wantEvent string
	}{
		{f(50), "ok", ""},           // unknown -> ok: silent
		{f(90), "breach", "breach"}, // ok -> breach
		{f(95), "breach", ""},       // still breached: no duplicate event
		{nil, "breach", ""},         // missing data: unchanged, not recovered
		{f(10), "ok", "recovery"},   // breach -> ok
	}
	for i, s := range steps {
		b := window(i+1, s.cpu)
		// EVALUATE — Feed one window per step and inspect the resulting state.
		e.Evaluate(b)
		st := e.States()[0]
		if st.State != s.wantState {
			t.Errorf("step %d: state %s, want %s", i, st.State, s.wantState)
		}
		// EVENT — A persistent breach should not create another transition.
		gotEvent := ""
		if len(b.Alerts) == 1 {
			gotEvent = b.Alerts[0].Kind
		}
		if gotEvent != s.wantEvent || len(b.Alerts) > 1 {
			t.Errorf("step %d: events %+v, want %q", i, b.Alerts, s.wantEvent)
		}
		// MISSING — An absent value must remain distinguishable from a recovery.
		if st.MissingData != (s.cpu == nil) {
			t.Errorf("step %d: missing flag %v", i, st.MissingData)
		}
	}
}

// TestValidation: bad rules are refused with every problem listed.
func TestValidation(t *testing.T) {
	bad := []Rule{
		{ID: "bad id!", Metric: "x", MetricType: "gauge", Field: "last", Comparator: ">", Unit: "value"},
		{ID: "a", Metric: "x", MetricType: "gauge", Field: "p99", Comparator: ">", Unit: "value"},
		{ID: "b", Metric: "x", MetricType: "timer", Field: "p99", Comparator: "!=", Unit: "ms"},
		{ID: "c", Metric: "x", MetricType: "timer", Field: "p99", Comparator: ">", Unit: "s"},
		{ID: "c", Metric: "x", MetricType: "timer", Field: "p99", Comparator: ">", Unit: "ms"},
	}
	err := Validate(bad)
	// NEGATIVE — This case expects the operation to fail.
	if err == nil {
		t.Fatal("expected errors")
	}
	t.Log(err)
	if err := Validate([]Rule{cpuRule}); err != nil {
		t.Errorf("valid rule refused: %v", err)
	}
}

// TestPersistAndRehydrate: rules survive a reload, and state is restored
// from stored transitions.
func TestPersistAndRehydrate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	e, _ := Load(path)
	if err := e.SetRules([]Rule{cpuRule}); err != nil {
		t.Fatal(err)
	}

	e2, err := Load(path)
	if err != nil || len(e2.Rules()) != 1 {
		t.Fatalf("reload: %v %+v", err, e2.Rules())
	}
	if e2.States()[0].State != "unknown" {
		t.Error("fresh load must start unknown")
	}
	e2.Rehydrate([]model.AlertTransition{
		{RuleID: "cpu-high", Metric: cpuRule.Metric, Field: "last", Comparator: ">", Threshold: 80, Kind: "breach", Value: 91},
	})
	if e2.States()[0].State != "breach" {
		t.Errorf("rehydrated state %s, want breach", e2.States()[0].State)
	}
}

// TestNoRulesEncodesAsEmptyList: with no rules file, Rules() must be an
// empty list, not nil, so GET /api/v1/rules returns "rules": [] (a null
// crashed the GUI's Alerts page on a fresh install).
func TestNoRulesEncodesAsEmptyList(t *testing.T) {
	e, err := Load(filepath.Join(t.TempDir(), "rules.json"))
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(e.Rules())
	if string(raw) != "[]" {
		t.Errorf("Rules() encodes as %s, want []", raw)
	}
}
