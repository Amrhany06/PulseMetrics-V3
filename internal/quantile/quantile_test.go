// Tests for the exact baseline and the GK–KG sketch. The sketch tests check
// the paper's invariants against a brute-force record of every sample, on
// several stream shapes and at many prefixes, not only at the end.
package quantile

import (
	"math"
	"math/rand"
	"sort"
	"testing"
)

// TestNearestRank: ceil(p × n) with exact integer arithmetic, including the
// cases where naive floating point would round the wrong way.
func TestNearestRank(t *testing.T) {
	cases := []struct {
		n    uint64
		p    float64
		want uint64
	}{
		{0, 0.5, 0},
		{1, 0.99, 1},
		{5, 0.5, 3},
		{5, 0.95, 5},
		{100, 0.95, 95},
		{100, 0.99, 99},
		{1000, 0.5, 500},
		{7, 0.0, 1}, // clamped to at least 1
		{7, 1.0, 7},
	}
	for _, c := range cases {
		if got := NearestRank(c.n, c.p); got != c.want {
			t.Errorf("NearestRank(%d, %v) = %d, want %d", c.n, c.p, got, c.want)
		}
	}
}

// TestExactReleaseChecklist: plan section 11, timers 20,40,60,80,300 give
// P50 = 60 and max (P99) = 300 in exact mode.
func TestExactReleaseChecklist(t *testing.T) {
	e := NewExact(100)
	for _, v := range []float64{300, 20, 80, 40, 60} { // unsorted on purpose
		e.Add(v)
	}
	for p, want := range map[float64]float64{0.5: 60, 0.95: 300, 0.99: 300} {
		if got, ok := e.Quantile(p); !ok || got != want {
			t.Errorf("P%v = %v (ok=%v), want %v", p*100, got, ok, want)
		}
	}
	e.Reset()
	if _, ok := e.Quantile(0.5); ok {
		t.Error("empty estimator must report no value, not zero")
	}
}

// TestExactCapIsReported: samples above the cap are refused and counted.
func TestExactCapIsReported(t *testing.T) {
	e := NewExact(2)
	e.Add(1)
	e.Add(2)
	if e.Add(3) {
		t.Error("third Add should be refused")
	}
	if e.Count() != 2 || e.Rejected() != 1 {
		t.Errorf("count=%d rejected=%d, want 2 and 1", e.Count(), e.Rejected())
	}
}

// stream generators used by the invariant tests and, in a larger form, by
// cmd/pulse-bench.
var streams = map[string]func(r *rand.Rand, n int) []float64{
	"uniform": func(r *rand.Rand, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = r.Float64() * 1000
		}
		return out
	},
	"sorted": func(r *rand.Rand, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = float64(i)
		}
		return out
	},
	"reverse": func(r *rand.Rand, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = float64(n - i)
		}
		return out
	},
	"duplicates": func(r *rand.Rand, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = float64(r.Intn(5)) // only five distinct values
		}
		return out
	},
	"longtail": func(r *rand.Rand, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = math.Exp(r.NormFloat64()*1.2 + 3) // log-normal latency
		}
		return out
	},
}

// checkInvariants verifies, for the current state of s against the full
// list of inserted samples:
//   - mass: k + Σg + Σg° = C (every sample is a representative or counted once)
//   - B2: g + Δ ≤ εC and g° + Δ° ≤ εC for every representative
//   - Observation 17: A_min(x_i) ≤ rank(x_i) ≤ A_max(x_i)
//   - Lemma 18: |Rank(v) − true count of values ≤ v| ≤ εC for each
//     representative value and for values between them
func checkInvariants(t *testing.T, s *GKKG, inserted []float64) {
	// TEST — Attribute failures to the test that called this helper.
	t.Helper()
	c := float64(s.Count())
	epsC := s.eps * c

	var mass uint64
	for _, tp := range s.tuples {
		// MASS — Each retained tuple counts itself and the samples absorbed on both sides.
		mass += 1 + tp.g + tp.gm
		if float64(tp.g+tp.d) > epsC || float64(tp.gm+tp.dm) > epsC {
			t.Fatalf("B2 violated at C=%v: %+v (εC=%v)", c, tp, epsC)
		}
	}
	if mass != s.Count() {
		t.Fatalf("represented mass %d != C %d", mass, s.Count())
	}

	// Sorted copy of the samples for counting "≤ v".
	sortedVals := append([]float64(nil), inserted...)
	sort.Float64s(sortedVals)
	countLE := func(v float64) int {
		return sort.Search(len(sortedVals), func(i int) bool { return sortedVals[i] > v })
	}

	amin, amax := s.bounds()
	for i, tp := range s.tuples {
		// True rank in (value, seq) order: samples with a smaller value, plus
		// samples with an equal value inserted at or before tp.seq.
		// TRUTH — Compute a reference rank independently of the compressed sketch.
		var rank int64
		for j, v := range inserted {
			if v < tp.value || (v == tp.value && uint64(j+1) <= tp.seq) {
				rank++
			}
		}
		if rank < amin[i] || rank > amax[i] {
			t.Fatalf("Observation 17 violated at C=%v: rank %d not in [%d, %d]", c, rank, amin[i], amax[i])
		}

		// Rank query at the representative and just above it.
		for _, q := range []float64{tp.value, math.Nextafter(tp.value, math.Inf(1))} {
			if err := math.Abs(s.Rank(q) - float64(countLE(q))); err > epsC {
				t.Fatalf("Lemma 18 violated at C=%v, v=%v: error %v > εC %v", c, q, err, epsC)
			}
		}
	}
	// Below the minimum.
	if lo := sortedVals[0] - 1; math.Abs(s.Rank(lo)) > epsC {
		t.Fatalf("rank below minimum off by %v", s.Rank(lo))
	}
}

// TestGKKGInvariants runs every stream shape, checking invariants at many
// prefixes so a violation that appears and later disappears is still caught.
func TestGKKGInvariants(t *testing.T) {
	const n = 6000
	for name, gen := range streams {
		// SUBTEST — Report this scenario independently in the test results.
		t.Run(name, func(t *testing.T) {
			r := rand.New(rand.NewSource(42))
			data := gen(r, n)
			s, _ := NewGKKG(0.01)
			for i, v := range data {
				s.Insert(v)
				if (i+1)%750 == 0 || i < 50 {
					checkInvariants(t, s, data[:i+1])
				}
			}
			if s.Merges() == 0 {
				t.Error("expected merges at this stream length")
			}
		})
	}
}

// TestGKKGQuantileCertificate: every quantile answer's true rank error is
// within its own RankBound, and in practice within εC.
func TestGKKGQuantileCertificate(t *testing.T) {
	const n = 20000
	for name, gen := range streams {
		// SUBTEST — Report this scenario independently in the test results.
		t.Run(name, func(t *testing.T) {
			r := rand.New(rand.NewSource(7))
			data := gen(r, n)
			s, _ := NewGKKG(0.005)
			for _, v := range data {
				s.Insert(v)
			}
			sortedVals := append([]float64(nil), data...)
			sort.Float64s(sortedVals)
			epsC := 0.005 * float64(n)

			for p := 0.01; p < 1.0; p += 0.01 {
				res, ok := s.Quantile(p)
				if !ok {
					t.Fatal("no result from non-empty sketch")
				}
				// With ties, a value occupies a range of ranks; the error is the
				// distance from the target rank to that range (plan section 5).
				lo := uint64(sort.SearchFloat64s(sortedVals, res.Value)) + 1
				hi := uint64(sort.Search(len(sortedVals), func(i int) bool { return sortedVals[i] > res.Value }))
				var dist uint64
				switch {
				case res.TargetRank < lo:
					dist = lo - res.TargetRank
				case res.TargetRank > hi:
					dist = res.TargetRank - hi
				}
				if dist > res.RankBound {
					t.Fatalf("p=%.2f: rank distance %d exceeds certificate %d", p, dist, res.RankBound)
				}
				if float64(dist) > epsC {
					t.Errorf("p=%.2f: rank distance %d exceeds εC %.0f", p, dist, epsC)
				}
			}
			t.Logf("%s: retained %d of %d samples", name, s.Retained(), n)
		})
	}
}

// TestGKKGSmallAndEdgeCases: empty sketch, one sample, exact extremes,
// and the release-checklist values (too few samples for any merge).
func TestGKKGSmallAndEdgeCases(t *testing.T) {
	s, _ := NewGKKG(0.005)
	if _, ok := s.Quantile(0.5); ok {
		t.Error("empty sketch must report no value")
	}
	if s.Rank(10) != 0 {
		t.Error("empty sketch rank must be 0")
	}

	s.Insert(42)
	if res, _ := s.Quantile(0.99); res.Value != 42 {
		t.Errorf("single sample: got %v", res.Value)
	}

	s.Reset()
	for _, v := range []float64{20, 40, 60, 80, 300} {
		s.Insert(v)
	}
	if res, _ := s.Quantile(0.5); res.Value != 60 || res.RankBound != 0 {
		t.Errorf("P50 = %v (bound %d), want exact 60", res.Value, res.RankBound)
	}
	if s.Min() != 20 || s.Max() != 300 {
		t.Errorf("min/max = %v/%v", s.Min(), s.Max())
	}

	if _, err := NewGKKG(0); err == nil {
		t.Error("epsilon 0 must be rejected")
	}
	if _, err := NewGKKG(math.NaN()); err == nil {
		t.Error("epsilon NaN must be rejected")
	}
}

// TestGKKGSpaceIsSublinear: the retained count grows far slower than n and
// stays within a loose multiple of the paper's (2/ε)·log2(εn) leading term.
// This is a sanity check, not a reproduction of Theorem 10's constant.
func TestGKKGSpaceIsSublinear(t *testing.T) {
	const eps = 0.01
	for _, n := range []int{10_000, 100_000} {
		r := rand.New(rand.NewSource(1))
		s, _ := NewGKKG(eps)
		for _, v := range streams["uniform"](r, n) {
			s.Insert(v)
		}
		limit := 4 / eps * math.Log2(eps*float64(n))
		t.Logf("n=%d retained=%d  (2/ε)log2(εn)=%.0f", n, s.Retained(), limit/2)
		if float64(s.Retained()) > limit {
			t.Errorf("n=%d: retained %d > %.0f", n, s.Retained(), limit)
		}
	}
}

// TestWorkedExampleDoc reproduces docs/quantile-design.md section 6
// (ε = 0.5; insert 30, 10, 20, 40).
func TestWorkedExampleDoc(t *testing.T) {
	s, _ := NewGKKG(0.5)
	for _, v := range []float64{30, 10, 20, 40} {
		s.Insert(v)
	}
	want := []tuple{
		{value: 20, seq: 3, g: 0, d: 1, gm: 0, dm: 0},
		{value: 30, seq: 1, g: 1, d: 0, gm: 1, dm: 0},
	}
	if len(s.tuples) != len(want) {
		t.Fatalf("tuples = %+v", s.tuples)
	}
	for i := range want {
		if s.tuples[i] != want[i] {
			t.Errorf("tuple %d = %+v, want %+v", i, s.tuples[i], want[i])
		}
	}
	amin, amax := s.bounds()
	if amin[1] != 3 || amax[1] != 3 {
		t.Errorf("A_min/A_max of 30 = %d/%d, want 3/3", amin[1], amax[1])
	}
}
