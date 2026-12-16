// Package quantile holds the two timer-percentile methods of PulseMetrics:
//
//   - Exact (this file): keeps every sample, sorts, and applies the
//     nearest-rank rule. It is the correctness baseline and the safe
//     fallback mode, with an explicit sample cap.
//   - GKKG (gkkg.go): the 2024 GK–KG deterministic sketch of Gribelyuk,
//     Sawettamalya, Wu and Yu, which keeps a small summary instead of all
//     samples and answers with a bounded rank error.
//
// Pipeline position: the aggregation engine owns one estimator per timer per
// window, feeds it every accepted timer value, queries P50/P95/P99 when the
// window is sealed, and then resets it. Neither type is safe for concurrent
// use; only the engine goroutine touches them.
package quantile

import (
	"math"
	"sort"
)

// NearestRank returns the 1-based rank ceil(p × n) of the nearest-rank
// percentile definition, clamped to [1, n]. It returns 0 when n is 0.
//
// p is converted to parts per million first. Computing ceil(0.95 × 100)
// directly in floating point can give 96 instead of 95, because 0.95 is not
// exactly representable; integer arithmetic on parts-per-million avoids that.
// Example: n = 5, p = 0.5 gives ceil(2.5) = 3, the third smallest value.
func NearestRank(n uint64, p float64) uint64 {
	if n == 0 {
		return 0
	}
	// RANK — Represent p in millionths before rounding the target upward.
	ppm := uint64(math.Round(p * 1_000_000))
	if ppm > 1_000_000 {
		ppm = 1_000_000
	}
	// Integer ceiling division: ceil(a / b) = (a + b - 1) / b.
	rank := (ppm*n + 999_999) / 1_000_000
	// INDEX — The smallest valid one-based sample position is one.
	if rank < 1 {
		rank = 1
	}
	return rank
}

// Exact keeps every sample of one timer in one window.
type Exact struct {
	values   []float64
	limit    int    // maximum samples kept; further Adds are refused
	rejected uint64 // number of refused Adds, reported to the user
	sorted   bool   // true when values is known to be in ascending order
}

// NewExact creates an exact estimator that keeps at most limit samples.
func NewExact(limit int) *Exact {
	return &Exact{limit: limit, sorted: true}
}

// Add stores v. It returns false, and counts the rejection, when the
// sample cap has been reached: the plan forbids silent truncation, so the
// caller must report this.
func (e *Exact) Add(v float64) bool {
	// CAP — Refuse a new value before growing the slice beyond its limit.
	if len(e.values) >= e.limit {
		e.rejected++
		return false
	}
	// EXACT — Retain each accepted duration until the window resets.
	e.values = append(e.values, v)
	e.sorted = false
	return true
}

// Limit returns the sample cap given to NewExact.
func (e *Exact) Limit() int { return e.limit }

// Count returns the number of stored samples.
func (e *Exact) Count() uint64 { return uint64(len(e.values)) }

// Rejected returns how many samples were refused because of the cap.
func (e *Exact) Rejected() uint64 { return e.rejected }

// Quantile returns the nearest-rank p-quantile of the stored samples, or
// ok=false when there are none (the plan requires null, not zero).
func (e *Exact) Quantile(p float64) (value float64, ok bool) {
	n := uint64(len(e.values))
	if n == 0 {
		return 0, false
	}
	// Sort lazily, once per batch of queries, not on every Add.
	// SORT — Sort on the first query after an insertion and reuse the order.
	if !e.sorted {
		sort.Float64s(e.values)
		e.sorted = true
	}
	// INDEX — Subtract one because Go slices start at position zero.
	return e.values[NearestRank(n, p)-1], true
}

// Reset empties the estimator for the next window, keeping the allocated
// slice to avoid reallocating every window.
func (e *Exact) Reset() {
	e.values = e.values[:0]
	e.rejected = 0
	e.sorted = true
}
