// Tests for CPU% arithmetic, the first-sample rule and submission.
package monitor

import (
	"errors"
	"testing"

	"pulsemetrics/internal/protocol"
)

// TestCPUPercent: utilisation from deltas, with no value for the first
// reading or for counters that did not advance.
func TestCPUPercent(t *testing.T) {
	if _, ok := cpuPercent(nil, cpuTimes{idle: 10, total: 100}); ok {
		t.Error("first sample must give no value")
	}
	got, ok := cpuPercent(&cpuTimes{idle: 100, total: 1000}, cpuTimes{idle: 175, total: 1100})
	if !ok || got != 25 { // 100 ticks passed, 75 idle: 25 % busy
		t.Errorf("got %v ok=%v, want 25", got, ok)
	}
	if _, ok := cpuPercent(&cpuTimes{idle: 5, total: 50}, cpuTimes{idle: 5, total: 50}); ok {
		t.Error("no elapsed time must give no value")
	}
	if _, ok := cpuPercent(&cpuTimes{idle: 5, total: 50}, cpuTimes{idle: 1, total: 60}); ok {
		t.Error("idle going backwards must give no value")
	}
}

// fakeSource returns scripted readings.
type fakeSource struct {
	cpus   []cpuTimes
	memErr error
}

func (f *fakeSource) name() string { return "fake" }
func (f *fakeSource) cpu() (cpuTimes, error) {
	c := f.cpus[0]
	f.cpus = f.cpus[1:]
	return c, nil
}
func (f *fakeSource) memory() (memInfo, error) {
	return memInfo{total: 8 << 30, available: 6 << 30}, f.memErr
}

// TestSampleOnce: first sample sends only memory; second also sends CPU;
// a memory error is reported in status, and queue drops are counted.
func TestSampleOnce(t *testing.T) {
	// CONTROL — Supply known cumulative CPU readings without relying on host load.
	src := &fakeSource{cpus: []cpuTimes{{idle: 0, total: 0}, {idle: 50, total: 100}, {idle: 60, total: 200}}}
	r := &Runner{src: src}
	var got []protocol.Observation
	accept := func(o protocol.Observation) bool { got = append(got, o); return true }

	var prev *cpuTimes
	// FIRST — Only the two memory gauges can be reported immediately.
	r.sampleOnce(&prev, accept)
	if len(got) != 2 || got[0].Name != MetricMemUsedPercent || got[0].Value != 25 {
		t.Fatalf("first sample: %+v", got)
	}
	got = nil
	// SECOND — Half of the interval was idle, leaving 50 percent busy.
	r.sampleOnce(&prev, accept)
	if len(got) != 3 || got[0].Name != MetricCPUPercent || got[0].Value != 50 {
		t.Fatalf("second sample: %+v", got)
	}

	// FAILURE — Simulate both a memory error and a rejected submission.
	src.memErr = errors.New("boom")
	r.sampleOnce(&prev, func(protocol.Observation) bool { return false })
	st := r.Status()
	if st.Available || st.LastError == "" || st.QueueDrops != 1 {
		t.Errorf("status %+v", st)
	}
}

// TestRealSource: on supported platforms the real adapter returns sane
// values (skipped where none exists).
func TestRealSource(t *testing.T) {
	src, err := newSource()
	if err != nil {
		t.Skip(err)
	}
	c, err := src.cpu()
	if err != nil || c.total == 0 {
		t.Fatalf("cpu: %+v %v", c, err)
	}
	m, err := src.memory()
	if err != nil || m.total == 0 || m.available > m.total {
		t.Fatalf("memory: %+v %v", m, err)
	}
}
