// Per-metric accumulator state for the current window, and its conversion
// into an immutable model.MetricSummary when the window is sealed.
//
// Ownership: series values live in the engine's registry map and are read
// and written only by the engine goroutine.
package aggregate

import (
	"errors"
	"math"
	"time"

	"pulsemetrics/internal/model"
	"pulsemetrics/internal/protocol"
	"pulsemetrics/internal/quantile"
)

// Errors returned by series.add. The engine turns each into a counter; the
// observation is then not aggregated at all (no partial effects).
var (
	errCounterOverflow = errors.New("counter sum would overflow uint64")
	errNonFiniteSum    = errors.New("sum would become infinite")
	errTimerCap        = errors.New("exact-mode timer sample cap reached")
)

// Timer modes (config "timer_mode").
const (
	TimerModeExact  = "exact"
	TimerModeSketch = "sketch"
)

// series is one registered metric name. Its type never changes while it is
// in the registry; a name with a different type is a type conflict.
type series struct {
	typ    protocol.MetricType
	system bool // daemon's own telemetry: does not use a registry slot

	// idleWindows counts consecutive sealed windows without observations,
	// for eviction. Reset to 0 by any observation.
	idleWindows int

	// lastObserved is the processing time of the newest observation ever
	// (survives window resets), for freshness display. Zero means never.
	lastObserved time.Time

	// Current-window accumulators, reset on seal.
	count uint64  // accepted observations this window
	csum  uint64  // counter: sum of deltas
	last  float64 // gauge: most recent value
	min   float64 // gauge/timer
	max   float64
	sum   float64

	// Timer percentile estimator: exactly one of these is non-nil.
	exact  *quantile.Exact
	sketch *quantile.GKKG

	// latest is the summary produced at the last seal in which this metric
	// had data; shown by the live API. Immutable once set.
	latest         *model.MetricSummary
	latestWindowID string
}

// newSeries creates state for a new registry entry.
func newSeries(typ protocol.MetricType, system bool, opts *Options) *series {
	s := &series{typ: typ, system: system}
	// TIMER — Allocate percentile storage only for duration measurements.
	if typ == protocol.TypeTimer {
		if opts.TimerMode == TimerModeExact {
			// EXACT — Keep individual samples up to the configured limit.
			s.exact = quantile.NewExact(opts.MaxTimerSamples)
		} else {
			// Epsilon was validated by config, so the error cannot occur.
			// SKETCH — Use a short ordered summary instead of storing every duration.
			s.sketch, _ = quantile.NewGKKG(opts.Epsilon)
		}
	}
	return s
}

// add applies one observation. On error nothing has changed.
func (s *series) add(o protocol.Observation, now time.Time) error {
	// DISPATCH — Each metric type updates different fields.
	switch s.typ {
	case protocol.TypeCounter:
		// Checked addition: test before adding so the sum can never wrap.
		// OVERFLOW — Check remaining uint64 space before adding a delta.
		if o.Delta > math.MaxUint64-s.csum {
			return errCounterOverflow
		}
		// COUNT — One observation may contribute several events.
		s.csum += o.Delta

	case protocol.TypeGauge:
		if err := s.addFloat(o.Value); err != nil {
			return err
		}
		// LAST — Preserve arrival order for the most recent reading.
		s.last = o.Value

	case protocol.TypeTimer:
		// In exact mode, check the cap before touching any statistic, so a
		// refused sample does not count anywhere except "rejected".
		// CAP — A refused timer sample must not affect the mean or extrema.
		if s.exact != nil && s.exact.Count() >= uint64(s.exact.Limit()) {
			s.exact.Add(o.Value) // records the rejection
			return errTimerCap
		}
		if err := s.addFloat(o.Value); err != nil {
			return err
		}
		// MODE — Both strategies receive the same accepted duration.
		if s.exact != nil {
			s.exact.Add(o.Value)
		} else {
			s.sketch.Insert(o.Value)
		}
	}
	// ACCEPT — Update count and freshness only after all checks succeed.
	s.count++
	s.lastObserved = now
	s.idleWindows = 0
	return nil
}

// addFloat updates min, max and sum for gauges and timers. Values are
// bounded by the protocol (|v| ≤ 1e12), so overflow needs ~1e296 samples,
// but the plan requires guarding non-finite sums anyway.
func (s *series) addFloat(v float64) error {
	// PREVIEW — Compute the candidate sum before mutating the stored total.
	newSum := s.sum + v
	if math.IsInf(newSum, 0) || math.IsNaN(newSum) {
		return errNonFiniteSum
	}
	s.sum = newSum
	// RANGE — The first sample initializes both extremes, even if negative.
	if s.count == 0 || v < s.min {
		s.min = v
	}
	if s.count == 0 || v > s.max {
		s.max = v
	}
	return nil
}

// unitFor gives the fixed unit of each type (plan: one stable type and unit
// per name).
func unitFor(t protocol.MetricType) string {
	switch t {
	case protocol.TypeCounter:
		return "count"
	case protocol.TypeTimer:
		return "ms"
	default:
		return "value"
	}
}

// ptr returns a pointer to a copy of v; used to fill nullable JSON fields.
func ptr[T any](v T) *T { return &v }

// summarize builds the immutable summary for the window just ended. It
// returns nil when the metric had no observations: missing, not zero.
// durationSeconds is the measured window length used for counter rates.
func (s *series) summarize(name string, durationSeconds float64, opts *Options) *model.MetricSummary {
	rejected := uint64(0)
	// REJECTIONS — Only the capped exact collector counts refused samples here.
	if s.exact != nil {
		rejected = s.exact.Rejected()
	}
	// EMPTY — Missing data should not appear as a measured zero.
	if s.count == 0 {
		if rejected == 0 {
			return nil
		}
		// Every sample was refused by the cap: report that, with null stats.
		return &model.MetricSummary{Name: name, Type: s.typ.String(), Unit: unitFor(s.typ), SamplesRejected: rejected}
	}

	// OUTPUT — Count means accepted observations for every metric type.
	m := &model.MetricSummary{
		Name:  name,
		Type:  s.typ.String(),
		Unit:  unitFor(s.typ),
		Count: s.count,
	}
	switch s.typ {
	case protocol.TypeCounter:
		// EVENTS — Keep the sum separate from the number of counter observations.
		m.CounterSum = ptr(s.csum)
		if durationSeconds > 0 {
			// RATE — Divide events by real elapsed seconds.
			m.Rate = ptr(float64(s.csum) / durationSeconds)
		}

	case protocol.TypeGauge:
		// GAUGE — Preserve the last reading along with its range and sum.
		m.Last, m.Min, m.Max, m.Sum = ptr(s.last), ptr(s.min), ptr(s.max), ptr(s.sum)
		m.Mean = ptr(s.sum / float64(s.count))
		m.LastObservedUTC = ptr(s.lastObserved.UTC())

	case protocol.TypeTimer:
		m.Min, m.Max, m.Sum = ptr(s.min), ptr(s.max), ptr(s.sum)
		// MEAN — Divide total accepted time by the accepted timer count.
		m.Mean = ptr(s.sum / float64(s.count))
		m.SamplesRejected = rejected
		// EXACT — Query the sorted sample set for three nearest ranks.
		if s.exact != nil {
			m.QuantileMode = ptr(TimerModeExact)
			for _, q := range []struct {
				p   float64
				dst **float64
			}{{0.50, &m.P50}, {0.95, &m.P95}, {0.99, &m.P99}} {
				if v, ok := s.exact.Quantile(q.p); ok {
					*q.dst = ptr(v)
				}
			}
		} else {
			// SKETCH — Include accuracy settings alongside the estimated values.
			m.QuantileMode = ptr(quantile.AlgorithmID)
			m.QuantileEpsilon = ptr(opts.Epsilon)
			m.QuantileRetained = ptr(s.sketch.Retained())
			for _, q := range []struct {
				p   float64
				dst **float64
			}{{0.50, &m.P50}, {0.95, &m.P95}, {0.99, &m.P99}} {
				// QUERY — Store both the representative duration and its rank certificate.
				if r, ok := s.sketch.Quantile(q.p); ok {
					*q.dst = ptr(r.Value)
					m.QuantileRankBounds = append(m.QuantileRankBounds, r.RankBound)
				}
			}
		}
	}
	return m
}

// resetWindow clears the per-window accumulators after a seal.
func (s *series) resetWindow() {
	// RESET — Clear this window's totals while retaining the series identity.
	s.count, s.csum, s.last, s.min, s.max, s.sum = 0, 0, 0, 0, 0, 0
	if s.exact != nil {
		s.exact.Reset()
	}
	if s.sketch != nil {
		s.sketch.Reset()
	}
}
