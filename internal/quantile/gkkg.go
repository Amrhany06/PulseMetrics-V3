// GK–KG quantile sketch.
//
// Source: E. Gribelyuk, P. Sawettamalya, H. Wu, H. Yu, "Simple & Optimal
// Quantile Sketch: Combining Greenwald-Khanna with Khanna-Greenwald",
// Proc. ACM Manag. Data 2(2), Article 109, PODS 2024. DOI 10.1145/3651610.
// Section 4, Algorithms 3 (insert) and 4 (merge); query from Observation 17
// and Lemma 18; merge schedule from Section 4.4 ("we only perform this merge
// once per insertion"). See docs/quantile-design.md for a worked example.
//
// Idea in one paragraph: the sketch keeps a sorted list of "representative"
// samples. Each representative x_i remembers how many deleted samples it
// stands for on its left (g_i) and on its right (g°_i), plus uncertainty
// bounds Δ_i and Δ°_i. Merging two neighbours always keeps the OLDER one
// (invariant B3) and is allowed only while the merged counts stay within
// ε·C, where C is the number of samples seen so far (invariant B2). That
// keeps every rank estimate within ε·C of the truth, while the list stays
// short: (2 + o(1))·ε⁻¹·log(εC) elements (Theorem 10).
//
// Deviations from the paper, all documented in docs/quantile-design.md:
//  1. Data structure: a sorted Go slice, and a linear scan for the pair with
//     the smallest merge threshold τ. The paper's Section 4.4 uses a
//     balanced tree plus a priority queue to reach O(log(1/ε) + log log(εC))
//     per insert. Ours costs O(k) per insert for k retained elements. The
//     merge decision is the same: at most one merge, the minimum-τ pair, and
//     only if τ ≤ εC.
//  2. Neighbours at the ends: the paper does not define sentinels. When the
//     new element has no right (or left) neighbour, the missing g and Δ are
//     taken as 0. Tests check invariants B2 and Observation 17 under this
//     choice.
//  3. Equal values: the paper assumes distinct elements. We order samples by
//     (value, insertion sequence), which is a strict total order, so equal
//     values are handled deterministically.
//  4. Quantile query: the paper gives a rank query. Our quantile query picks
//     the representative whose certified rank interval [A_min, A_max] is
//     closest to the target rank, and returns that certified error bound with
//     the answer (see Quantile).
package quantile

import (
	"errors"
	"math"
	"sort"
)

// AlgorithmID is the label stored with every sketch-based result.
const AlgorithmID = "gk-kg-2024"

// tuple is one retained representative x_i.
//
// Field names follow the paper: g and d are (g_i, Δ_i) for the left side;
// gm and dm are the mirrored (g°_i, Δ°_i) for the right side. The paper
// keeps one insertion time t_i per representative; seq plays that role and
// also breaks ties between equal values.
type tuple struct {
	value float64
	seq   uint64 // insertion time t_i: 1 for the first sample, then 2, 3, ...
	g     uint64 // deleted samples merged into x_i from its left (set S_i)
	d     uint64 // Δ_i: bound on samples in later sets that are smaller than x_i
	gm    uint64 // g°_i: deleted samples merged into x_i from its right (set S°_i)
	dm    uint64 // Δ°_i: mirrored bound on earlier sets' samples larger than x_i
}

// tupleBytes is the in-memory size of one tuple on 64-bit platforms: six
// 8-byte fields. Used for the "estimated sketch bytes" benchmark figure.
const tupleBytes = 48

// GKKG is one sketch. The zero value is not usable; call NewGKKG.
type GKKG struct {
	eps    float64
	c      uint64  // C: samples inserted so far (also the current time step)
	tuples []tuple // representatives sorted by (value, seq)
	min    float64 // exact minimum, tracked separately (plan section 5)
	max    float64 // exact maximum
	merges uint64  // number of merges performed, for diagnostics
}

// NewGKKG creates an empty sketch with additive rank error parameter eps,
// for example 0.005 for ±0.5 % of the stream length.
func NewGKKG(eps float64) (*GKKG, error) {
	// EPSILON — Refuse values outside the allowed open interval.
	if !(eps > 0 && eps < 1) { // also rejects NaN
		return nil, errors.New("quantile: epsilon must be in (0, 1)")
	}
	return &GKKG{eps: eps}, nil
}

// Epsilon returns the configured error parameter.
func (s *GKKG) Epsilon() float64 { return s.eps }

// Count returns C, the number of samples inserted.
func (s *GKKG) Count() uint64 { return s.c }

// Retained returns the number of representatives currently stored.
func (s *GKKG) Retained() int { return len(s.tuples) }

// Merges returns how many merges have been performed.
func (s *GKKG) Merges() uint64 { return s.merges }

// EstimatedBytes is the memory held by retained tuples (len × 48 bytes)
// plus the struct itself. It excludes unused slice capacity; benchmarks
// report Go allocation statistics separately.
func (s *GKKG) EstimatedBytes() int { return len(s.tuples)*tupleBytes + 64 }

// Reset empties the sketch for the next window, keeping slice capacity.
func (s *GKKG) Reset() {
	s.c = 0
	s.tuples = s.tuples[:0]
	s.merges = 0
}

// Insert adds one sample: Algorithm 3, then at most one merge (Section 4.4).
// The caller must pass a finite value; the protocol layer guarantees this.
func (s *GKKG) Insert(v float64) {
	// ORDER — The insertion counter also breaks ties between equal durations.
	s.c++
	seq := s.c

	// Track the exact extremes, because a merge may delete the samples that
	// held them.
	if s.c == 1 || v < s.min {
		s.min = v
	}
	if s.c == 1 || v > s.max {
		s.max = v
	}

	// Position in (value, seq) order. seq is larger than every stored seq,
	// so the new sample goes after all equal values: the first index whose
	// value is strictly greater than v.
	pos := sort.Search(len(s.tuples), func(i int) bool { return s.tuples[i].value > v })

	// Algorithm 3: (g, Δ) = (0, g_{i+1} + Δ_{i+1}) using the right neighbour,
	// and (g°, Δ°) = (0, g°_{i-1} + Δ°_{i-1}) using the left neighbour.
	// A missing neighbour contributes 0 (deviation 2 above).
	// TUPLE — The new sample starts with no deleted samples of its own.
	nt := tuple{value: v, seq: seq}
	if pos < len(s.tuples) {
		right := s.tuples[pos]
		// RIGHT — Inherit uncertainty about smaller samples from the next tuple.
		nt.d = right.g + right.d
	}
	if pos > 0 {
		left := s.tuples[pos-1]
		// LEFT — Mirror that calculation for larger samples from the previous tuple.
		nt.dm = left.gm + left.dm
	}

	// Insert into the slice at pos: grow by one, shift the tail right, write.
	s.tuples = append(s.tuples, tuple{})
	// SHIFT — Move the existing tail one position to preserve sorted order.
	copy(s.tuples[pos+1:], s.tuples[pos:])
	s.tuples[pos] = nt

	// COMPRESS — Try at most one adjacent merge for this insert.
	s.mergeOnce()
}

// mergeThreshold returns τ for the adjacent pair (i, i+1): the left side of
// Algorithm 4's condition, which must be ≤ εC for the merge to be allowed.
// It also reports which element would survive.
//
// Case t_i > t_{i+1} (x_i is newer): x_i merges into x_{i+1}, and
//
//	τ = g_i + g°_i + g_{i+1} + Δ_{i+1} + 1
//
// Case t_i < t_{i+1} (x_{i+1} is newer): x_{i+1} merges into x_i, and
//
//	τ = g°_{i+1} + g_{i+1} + g°_i + Δ°_i + 1
//
// The "+1" counts the deleted representative itself. In both cases τ is
// exactly the new g + Δ (or g° + Δ°) of the survivor, so τ ≤ εC preserves
// invariant B2.
func (s *GKKG) mergeThreshold(i int) (tau uint64, leftIsNewer bool) {
	a, b := s.tuples[i], s.tuples[i+1]
	// AGE — A larger sequence number means the left representative is newer.
	if a.seq > b.seq {
		return a.g + a.gm + b.g + b.d + 1, true
	}
	return b.gm + b.g + a.gm + a.dm + 1, false
}

// mergeOnce finds the adjacent pair with the smallest τ and merges it if
// τ ≤ εC. Section 4.4: one merge per insertion. Lemma 20's argument is that
// if the smallest-τ pair cannot merge, no pair can, which bounds the size.
//
// Cost: O(k) for the scan and O(k) for removing a slice element.
func (s *GKKG) mergeOnce() {
	if len(s.tuples) < 2 {
		return
	}
	best, bestTau := -1, uint64(math.MaxUint64)
	for i := 0; i+1 < len(s.tuples); i++ {
		// SEARCH — Keep the smallest merge cost among adjacent pairs.
		if tau, _ := s.mergeThreshold(i); tau < bestTau {
			best, bestTau = i, tau
		}
	}

	// τ is an integer and εC a real number; comparing as float64 is exact
	// for all counts below 2^53, far above any window size we allow.
	// BUDGET — If even the cheapest pair exceeds epsilon times count, keep both.
	if float64(bestTau) > s.eps*float64(s.c) {
		return
	}

	i := best
	_, leftIsNewer := s.mergeThreshold(i)
	// SURVIVOR — Transfer the newer tuple's represented mass to the older one.
	if leftIsNewer {
		// x_i (newer) merges into x_{i+1}: g_{i+1} ← g_i + g°_i + g_{i+1} + 1.
		// Δ_{i+1} is unchanged. Remove x_i.
		a := s.tuples[i]
		s.tuples[i+1].g = a.g + a.gm + s.tuples[i+1].g + 1
		// REMOVE — Close the slice gap left by the discarded left tuple.
		s.tuples = append(s.tuples[:i], s.tuples[i+1:]...)
	} else {
		// x_{i+1} (newer) merges into x_i: g°_i ← g°_{i+1} + g_{i+1} + g°_i + 1.
		// Δ°_i is unchanged. Remove x_{i+1}.
		b := s.tuples[i+1]
		s.tuples[i].gm = b.gm + b.g + s.tuples[i].gm + 1
		// REMOVE — Here the discarded tuple is the right neighbor instead.
		s.tuples = append(s.tuples[:i+1], s.tuples[i+2:]...)
	}
	s.merges++
}

// bounds returns, for every representative (1-based index i in the paper,
// 0-based here), the certified rank interval of Observation 17:
//
//	A_min(x_i) = i + Σ_{j≤i} g_j + Σ_{j<i} g°_j − Δ°_i
//	A_max(x_i) = i + Σ_{j≤i} g_j + Δ_i + Σ_{j<i} g°_j
//
// with rank(x) = number of inserted samples ⪯ x in (value, seq) order. The
// true rank of x_i lies in [A_min, A_max]. Computed with running prefix sums
// in one O(k) pass.
func (s *GKKG) bounds() (amin, amax []int64) {
	k := len(s.tuples)
	// BOUNDS — Allocate a lower and upper rank for each remaining tuple.
	amin = make([]int64, k)
	amax = make([]int64, k)
	var sumG, sumGmBefore int64
	for idx, t := range s.tuples {
		i := int64(idx + 1)
		sumG += int64(t.g) // Σ_{j≤i} g_j includes x_i's own g
		// CENTER — Include earlier deleted values when locating this representative.
		base := i + sumG + sumGmBefore
		// INTERVAL — Subtract mirrored uncertainty and add forward uncertainty.
		amin[idx] = base - int64(t.dm)
		amax[idx] = base + int64(t.d)
		sumGmBefore += int64(t.gm) // Σ_{j<i} g°_j for the next element
	}
	return amin, amax
}

// Rank estimates the number of inserted samples with value ≤ v, using
// Lemma 18: find i with x_i ⪯ G ≺ x_{i+1} and return
//
//	(A_min(x_i) + A_max(x_{i+1}) − 1) / 2,
//
// whose error is at most εC. At the ends we use A_min(x_0) = 0 and
// A_max(x_{k+1}) = C + 1, which are the trivial rank bounds 0 and C.
func (s *GKKG) Rank(v float64) float64 {
	if s.c == 0 {
		return 0
	}
	// RANK — Bound the number of observations at or below the queried value.
	amin, amax := s.bounds()
	// i = number of representatives with value ≤ v (G is "v, after every
	// sample with that value", so equal values count as ⪯ G).
	i := sort.Search(len(s.tuples), func(j int) bool { return s.tuples[j].value > v })

	lo := int64(0) // A_min(x_0)
	if i > 0 {
		lo = amin[i-1]
	}
	hi := int64(s.c) + 1 // A_max(x_{k+1})
	if i < len(s.tuples) {
		hi = amax[i]
	}
	return float64(lo+hi-1) / 2
}

// QuantileResult is a sketch answer with its certificate.
type QuantileResult struct {
	Value float64 // a sample that was actually inserted
	// TargetRank is the nearest-rank target ceil(p × C).
	TargetRank uint64
	// RankBound is a guaranteed bound on |rank(Value) − TargetRank|, computed
	// from the certified interval [A_min, A_max] of the chosen representative.
	RankBound uint64
}

// Quantile returns the nearest-rank p-quantile estimate, or ok=false when
// the sketch is empty.
//
// Method: compute the target rank R = ceil(p × C). Rank 1 and rank C are
// answered with the exact min and max. Otherwise choose the representative
// x_i minimising max(R − A_min(x_i), A_max(x_i) − R). Because the true rank
// of x_i lies in [A_min, A_max], that maximum is a proven bound on the rank
// error of this particular answer, and it is returned as RankBound. The
// paper does not give an a-priori quantile-query bound for this rule, so we
// report the per-answer certificate and measure the error in benchmarks
// rather than claiming εC.
func (s *GKKG) Quantile(p float64) (QuantileResult, bool) {
	if s.c == 0 {
		return QuantileResult{}, false
	}
	// TARGET — Translate the requested percentile into a one-based rank.
	r := NearestRank(s.c, p)
	// EXTREMES — Return the saved exact minimum or maximum at the endpoints.
	if r == 1 {
		return QuantileResult{Value: s.min, TargetRank: r}, true
	}
	if r == s.c {
		return QuantileResult{Value: s.max, TargetRank: r}, true
	}

	// INTERVAL — Compare the target with every representative's possible ranks.
	amin, amax := s.bounds()
	target := int64(r)
	best, bestCost := 0, int64(math.MaxInt64)
	for i := range s.tuples {
		// Distance from the target to the far end of x_i's interval.
		cost := target - amin[i]
		// WORST — Use whichever end of the interval lies farther from the target.
		if up := amax[i] - target; up > cost {
			cost = up
		}
		// CHOICE — Keep the representative with the smallest worst-case rank error.
		if cost < bestCost {
			best, bestCost = i, cost
		}
	}
	// CERTIFICATE — RankBound is measured in positions, not milliseconds.
	return QuantileResult{Value: s.tuples[best].value, TargetRank: r, RankBound: uint64(bestCost)}, true
}

// Min returns the exact minimum (only meaningful when Count() > 0).
func (s *GKKG) Min() float64 { return s.min }

// Max returns the exact maximum (only meaningful when Count() > 0).
func (s *GKKG) Max() float64 { return s.max }
