// Deterministic engine tests: a fake clock drives window boundaries, so no
// test depends on real time or sleeps.
package aggregate

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"pulsemetrics/internal/model"
	"pulsemetrics/internal/protocol"
)

// fakeClock is advanced explicitly by tests. Its times carry no monotonic
// reading, which is fine: Sub falls back to wall-clock difference.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// newTestEngine returns an engine with a 10 s window and the batches it seals.
func newTestEngine(t *testing.T, mode string, tweak func(*Options)) (*Engine, *fakeClock, *[]*model.WindowBatch) {
	// TEST — Attribute failures to the test that called this helper.
	t.Helper()
	// CLOCK — Advance fake time explicitly so these tests never need to sleep.
	clock := &fakeClock{t: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	var sealed []*model.WindowBatch
	opts := Options{
		Window:           10 * time.Second,
		MaxActiveMetrics: 64,
		IdleEvictWindows: 3,
		MaxTimerSamples:  100_000,
		TimerMode:        mode,
		Epsilon:          0.005,
		CardinalityM:     1024,
		HashSeed:         1,
		SystemPrefix:     "system.",
		Now:              clock.now,
		OnSeal:           func(b *model.WindowBatch) error { sealed = append(sealed, b); return nil },
	}
	if tweak != nil {
		tweak(&opts)
	}
	e, err := New(opts)
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	return e, clock, &sealed
}

func counter(name string, d uint64) protocol.Observation {
	return protocol.Observation{Name: name, Type: protocol.TypeCounter, Delta: d}
}
func gauge(name string, v float64) protocol.Observation {
	return protocol.Observation{Name: name, Type: protocol.TypeGauge, Value: v}
}
func timer(name string, v float64) protocol.Observation {
	return protocol.Observation{Name: name, Type: protocol.TypeTimer, Value: v}
}

// TestReleaseChecklistValues: plan section 11 — counter 1,5,2 → sum 8 and
// rate 0.8/s over 10 s; gauge 30,75,45 → last 45, min 30, max 75, mean 50;
// timer 20,40,60,80,300 → count 5, mean 100, P50 60, max 300, in exact and
// in sketch mode.
func TestReleaseChecklistValues(t *testing.T) {
	for _, mode := range []string{TimerModeExact, TimerModeSketch} {
		// SUBTEST — Report this scenario independently in the test results.
		t.Run(mode, func(t *testing.T) {
			e, clock, sealed := newTestEngine(t, mode, nil)
			// FIXTURE — Exercise the same counter, gauge and timer inputs in both modes.
			for _, d := range []uint64{1, 5, 2} {
				e.Observe(counter("requests", d))
			}
			for _, v := range []float64{30, 75, 45} {
				e.Observe(gauge("g", v))
			}
			for _, v := range []float64{20, 40, 60, 80, 300} {
				e.Observe(timer("lat", v))
			}
			// BOUNDARY — Move exactly one configured interval before ticking the engine.
			clock.advance(10 * time.Second)
			e.Tick()

			if len(*sealed) != 1 {
				t.Fatalf("sealed %d windows, want 1", len(*sealed))
			}
			b := (*sealed)[0]
			if b.DurationSeconds != 10 || b.Partial {
				t.Errorf("duration %v partial %v", b.DurationSeconds, b.Partial)
			}

			// CHECK — Distinguish three observations from eight events.
			c := b.Find("requests")
			if *c.CounterSum != 8 || *c.Rate != 0.8 || c.Count != 3 {
				t.Errorf("counter: sum %v rate %v count %d", *c.CounterSum, *c.Rate, c.Count)
			}
			g := b.Find("g")
			if *g.Last != 45 || *g.Min != 30 || *g.Max != 75 || *g.Mean != 50 {
				t.Errorf("gauge: %+v", g)
			}
			tm := b.Find("lat")
			if tm.Count != 5 || *tm.Mean != 100 || *tm.P50 != 60 || *tm.Max != 300 || *tm.P99 != 300 {
				t.Errorf("timer: count %d mean %v p50 %v max %v p99 %v", tm.Count, *tm.Mean, *tm.P50, *tm.Max, *tm.P99)
			}
			if mode == TimerModeSketch && (*tm.QuantileMode != "gk-kg-2024" || *tm.QuantileEpsilon != 0.005) {
				t.Errorf("sketch labels missing: %+v", tm)
			}
			if mode == TimerModeExact && (*tm.QuantileMode != "exact" || tm.QuantileEpsilon != nil) {
				t.Errorf("exact labels wrong: %+v", tm)
			}
		})
	}
}

// TestEmptyWindowsAreSealedNotZero: with no traffic the ticker still seals
// windows on time, and a metric without data has no entry (not zero).
func TestEmptyWindowsAreSealedNotZero(t *testing.T) {
	e, clock, sealed := newTestEngine(t, TimerModeExact, nil)
	e.Observe(counter("requests", 1))
	for i := 0; i < 3; i++ {
		clock.advance(10 * time.Second)
		e.Tick()
	}
	if len(*sealed) != 3 {
		t.Fatalf("sealed %d, want 3", len(*sealed))
	}
	if (*sealed)[1].Find("requests") != nil {
		t.Error("empty window must not report requests = 0")
	}
	if got := (*sealed)[2].Cardinality.Status; got != "no_observations" {
		t.Errorf("empty-window cardinality status %q", got)
	}
	// Sequence numbers and IDs increase without gaps.
	for i, b := range *sealed {
		if b.Sequence != uint64(i+1) {
			t.Errorf("window %d has sequence %d", i, b.Sequence)
		}
	}
}

// TestLateObservationGoesToCurrentWindow: an observation processed after the
// boundary seals the old window first and lands in the new one.
func TestLateObservationGoesToCurrentWindow(t *testing.T) {
	e, clock, sealed := newTestEngine(t, TimerModeExact, nil)
	e.Observe(counter("a", 1))
	clock.advance(12 * time.Second) // no tick happened in between
	e.Observe(counter("a", 5))
	if len(*sealed) != 1 || *(*sealed)[0].Find("a").CounterSum != 1 {
		t.Fatalf("first window should hold only the first observation")
	}
	e.Shutdown()
	last := (*sealed)[1]
	if !last.Partial || *last.Find("a").CounterSum != 5 {
		t.Errorf("final partial window: %+v", last)
	}
}

// TestTypeConflictAndRegistryCap: a name keeps its first type; new names
// beyond the cap are rejected and counted, but system names still get in;
// the cardinality sketch saw all of them.
func TestTypeConflictAndRegistryCap(t *testing.T) {
	e, clock, sealed := newTestEngine(t, TimerModeExact, func(o *Options) { o.MaxActiveMetrics = 2 })
	e.Observe(counter("x", 1))
	e.Observe(gauge("x", 3)) // conflict
	e.Observe(counter("y", 1))
	e.Observe(counter("z", 1)) // registry full
	sys := gauge("system.cpu_percent", 5)
	sys.Internal = true // produced by the monitor, so it needs no slot
	e.Observe(sys)
	clock.advance(10 * time.Second)
	e.Tick()

	b := (*sealed)[0]
	if b.Ingest.TypeConflicts != 1 || b.Ingest.RegistryFull != 1 || b.Ingest.Dequeued != 5 || b.Ingest.Aggregated != 3 {
		t.Errorf("ingest = %+v", b.Ingest)
	}
	if b.Find("z") != nil || b.Find("system.cpu_percent") == nil {
		t.Error("z must be refused and system.cpu_percent accepted")
	}
	if b.Cardinality.ObservedInputs != 5 || b.Cardinality.RejectedNewName != 1 || b.Cardinality.ExactRegistrySize != 3 {
		t.Errorf("cardinality = %+v", b.Cardinality)
	}
}

// TestIdleEviction: a name with no data for IdleEvictWindows windows leaves
// the registry and frees its slot; its type binding goes with it.
func TestIdleEviction(t *testing.T) {
	e, clock, _ := newTestEngine(t, TimerModeExact, func(o *Options) { o.MaxActiveMetrics = 1 })
	e.Observe(counter("old", 1))
	for i := 0; i < 4; i++ { // window with data, then 3 empty windows
		clock.advance(10 * time.Second)
		e.Tick()
	}
	if e.Snapshot().Totals.Evicted != 1 || e.Snapshot().RegistrySize != 0 {
		t.Fatalf("expected eviction, snapshot totals %+v", e.Snapshot().Totals)
	}
	e.Observe(gauge("old", 2)) // same name, new type: allowed after eviction
	if e.Snapshot().Totals.TypeConflicts != 0 {
		t.Error("evicted name kept its old type")
	}
}

// TestCounterOverflowRejected: a sum that would wrap is refused and counted;
// the earlier sum is untouched.
func TestCounterOverflowRejected(t *testing.T) {
	e, clock, sealed := newTestEngine(t, TimerModeExact, nil)
	s := newSeries(protocol.TypeCounter, false, &e.opts)
	s.csum = math.MaxUint64 - 1
	e.registry["big"], e.userCount = s, 1
	s.count = 1
	e.Observe(counter("big", 5))
	clock.advance(10 * time.Second)
	e.Tick()
	if (*sealed)[0].Ingest.CounterOverflow != 1 || *(*sealed)[0].Find("big").CounterSum != math.MaxUint64-1 {
		t.Errorf("overflow not handled: %+v", (*sealed)[0].Ingest)
	}
}

// TestTimerCapIsVisible: exact mode refuses samples beyond the cap and
// reports them; no silent truncation.
func TestTimerCapIsVisible(t *testing.T) {
	e, clock, sealed := newTestEngine(t, TimerModeExact, func(o *Options) { o.MaxTimerSamples = 3 })
	for i := 0; i < 5; i++ {
		e.Observe(timer("t", float64(i)))
	}
	clock.advance(10 * time.Second)
	e.Tick()
	m := (*sealed)[0].Find("t")
	if m.Count != 3 || m.SamplesRejected != 2 || (*sealed)[0].Ingest.TimerCapReject != 2 {
		t.Errorf("count %d rejected %d", m.Count, m.SamplesRejected)
	}
}

// TestSealErrorIsCounted: a failed save does not stop the engine and is
// visible in the snapshot.
func TestSealErrorIsCounted(t *testing.T) {
	e, clock, _ := newTestEngine(t, TimerModeExact, func(o *Options) {
		o.OnSeal = func(*model.WindowBatch) error { return errors.New("disk full") }
	})
	e.Observe(counter("a", 1))
	clock.advance(10 * time.Second)
	e.Tick()
	snap := e.Snapshot()
	if snap.Totals.WindowsUnsaved != 1 || snap.LastSealError != "disk full" {
		t.Errorf("snapshot = %+v", snap)
	}
}

// TestRunDrainsAndSealsPartial: closing the queue makes Run process what is
// buffered, seal a partial window and return.
func TestRunDrainsAndSealsPartial(t *testing.T) {
	e, _, sealed := newTestEngine(t, TimerModeExact, nil)
	q := make(chan protocol.Observation, 4)
	q <- counter("a", 2)
	q <- counter("a", 3)
	close(q)
	e.Run(q)
	if len(*sealed) != 1 || !(*sealed)[0].Partial || *(*sealed)[0].Find("a").CounterSum != 5 {
		t.Errorf("sealed = %+v", *sealed)
	}
}

// TestExternalSystemPrefixCannotBypassRegistryCap: a UDP sender that names
// its metrics "system.*" must not escape MaxActiveMetrics, and must not be
// able to write into the daemon's own system series. Internal observations
// (from the monitor) keep their reserved, slot-free behaviour.
func TestExternalSystemPrefixCannotBypassRegistryCap(t *testing.T) {
	e, clock, sealed := newTestEngine(t, TimerModeSketch, func(o *Options) { o.MaxActiveMetrics = 2 })

	// Fill the two user slots.
	e.Observe(counter("a", 1))
	e.Observe(counter("b", 1))

	// 50 external names with the reserved prefix: all refused, none admitted.
	for i := 0; i < 50; i++ {
		e.Observe(gauge(fmt.Sprintf("system.fake_%d", i), 1))
	}
	// An external write to the real system series is refused too.
	e.Observe(gauge("system.cpu_percent", 99))

	// Genuine internal telemetry is still accepted although the cap is full.
	internal := gauge("system.cpu_percent", 12.5)
	internal.Internal = true
	e.Observe(internal)

	e.Tick() // publishes a fresh snapshot (the window is not due yet)
	snap := e.Snapshot()
	if snap.RegistrySize != 2 {
		t.Errorf("user registry size = %d, want 2", snap.RegistrySize)
	}
	if got := snap.Totals.ReservedName; got != 51 {
		t.Errorf("reserved_name_rejected = %d, want 51", got)
	}
	if len(snap.Metrics) != 3 {
		t.Errorf("registry has %d names, want a, b, system.cpu_percent", len(snap.Metrics))
	}

	clock.advance(10 * time.Second)
	e.Tick()
	b := (*sealed)[0]
	if b.Ingest.ReservedNameRejected != 51 {
		t.Errorf("window reserved_name_rejected = %d, want 51", b.Ingest.ReservedNameRejected)
	}
	for _, m := range b.Metrics {
		if m.Name == "system.cpu_percent" && (*m.Last != 12.5 || m.Count != 1) {
			t.Errorf("system.cpu_percent polluted by external sender: last=%v count=%d", *m.Last, m.Count)
		}
	}
}
