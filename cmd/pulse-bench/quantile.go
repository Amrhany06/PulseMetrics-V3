// Quantile benchmark: GK–KG sketch versus exact sorting on identical seeded
// streams, at several sizes and stream shapes.
package main

import (
	"fmt"
	"log"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"

	"pulsemetrics/internal/quantile"
)

// quantileSeed is the fixed stream seed, recorded in the report.
const quantileSeed = 20261128

// workloads generate the stream shapes required by plan section 5.
var workloads = []struct {
	name string
	gen  func(r *rand.Rand, n int) []float64
}{
	{"uniform", func(r *rand.Rand, n int) []float64 { return fill(n, func(int) float64 { return r.Float64() * 1000 }) }},
	{"sorted", func(r *rand.Rand, n int) []float64 { return fill(n, func(i int) float64 { return float64(i) }) }},
	{"reverse_sorted", func(r *rand.Rand, n int) []float64 { return fill(n, func(i int) float64 { return float64(n - i) }) }},
	{"duplicate_heavy", func(r *rand.Rand, n int) []float64 { return fill(n, func(int) float64 { return float64(r.Intn(20)) }) }},
	{"skewed_pareto", func(r *rand.Rand, n int) []float64 {
		return fill(n, func(int) float64 { return math.Pow(1-r.Float64(), -1/1.5) }) // Pareto, α = 1.5
	}},
	{"longtail_latency", func(r *rand.Rand, n int) []float64 {
		// Log-normal body (median ≈ 20 ms) with 1 % slow requests around 2 s.
		return fill(n, func(int) float64 {
			if r.Float64() < 0.01 {
				return 2000 * math.Exp(r.NormFloat64()*0.3)
			}
			return math.Exp(r.NormFloat64()*0.6 + 3)
		})
	}},
}

// fill builds a slice of n values from f(i).
func fill(n int, f func(int) float64) []float64 {
	// WORKLOAD — Generate the input once for a fair comparison.
	out := make([]float64, n)
	for i := range out {
		out[i] = f(i)
	}
	return out
}

// QuantilePoint is the error at one requested quantile.
type QuantilePoint struct {
	P              float64 `json:"p"`
	Exact          float64 `json:"exact_value"`
	Sketch         float64 `json:"sketch_value"`
	RankError      uint64  `json:"rank_error"` // distance from target rank to the value's rank interval
	NormRankError  float64 `json:"normalized_rank_error"`
	CertifiedBound uint64  `json:"certified_rank_bound"`
	RelValueError  float64 `json:"relative_value_error"`
}

// PrefixCheck records the worst error over all quantiles after the first
// Prefix samples, so errors that appear mid-stream are visible.
type PrefixCheck struct {
	Prefix           int     `json:"prefix"`
	MaxNormRankError float64 `json:"max_normalized_rank_error"`
	Retained         int     `json:"retained"`
}

// QuantileResult is one (workload, size) measurement.
type QuantileResult struct {
	Workload          string          `json:"workload"`
	N                 int             `json:"n"`
	Retained          int             `json:"retained_elements"`
	TheoryLeading     float64         `json:"theory_leading_term"` // (2/ε)·log2(εn), the paper's leading term
	SketchBytes       int             `json:"sketch_bytes_estimated"`
	ExactBytes        int             `json:"exact_bytes"` // 8 bytes per float64 sample
	SketchAllocBytes  uint64          `json:"sketch_go_alloc_bytes"`
	SketchAllocs      uint64          `json:"sketch_go_allocs"`
	ExactAllocBytes   uint64          `json:"exact_go_alloc_bytes"`
	SketchInsertNs    float64         `json:"sketch_insert_ns_per_item"`
	ExactInsertNs     float64         `json:"exact_append_ns_per_item"`
	ExactSortMs       float64         `json:"exact_sort_ms"`
	SketchQueryUs     float64         `json:"sketch_query_us"`
	SketchThroughput  float64         `json:"sketch_inserts_per_second"`
	MaxNormRankError  float64         `json:"max_normalized_rank_error"`
	MeanNormRankError float64         `json:"mean_normalized_rank_error"`
	Merges            uint64          `json:"merges"`
	Headline          []QuantilePoint `json:"headline"` // P50, P95, P99, P99.9
	Prefixes          []PrefixCheck   `json:"prefix_checks"`
}

// QuantileReport is the full JSON output.
type QuantileReport struct {
	Header
	Parameters struct {
		Epsilon  float64  `json:"epsilon"`
		Seed     int64    `json:"seed"`
		Sizes    []int    `json:"sizes"`
		Checked  string   `json:"quantiles_checked"`
		Rank     string   `json:"rank_convention"`
		Workload []string `json:"workloads"`
	} `json:"parameters"`
	Results []QuantileResult `json:"results"`
}

// rankDistance is the distance from target rank t to the 1-based rank
// interval [lo, hi] that value v occupies in the sorted truth (ties make it
// an interval, plan section 5).
// TIES — Any target inside the tied value's rank interval has zero error.
func rankDistance(sorted []float64, v float64, t uint64) uint64 {
	lo := uint64(sort.SearchFloat64s(sorted, v)) + 1
	hi := uint64(sort.Search(len(sorted), func(i int) bool { return sorted[i] > v }))
	switch {
	case hi < lo: // value not present at all (cannot happen: sketch returns samples)
		return math.MaxUint64
	case t < lo:
		return lo - t
	case t > hi:
		return t - hi
	}
	return 0
}

// checkedQuantiles are p = 0.01 … 0.99 and 0.999.
func checkedQuantiles() []float64 {
	var ps []float64
	for i := 1; i <= 99; i++ {
		ps = append(ps, float64(i)/100)
	}
	return append(ps, 0.999)
}

// maxError returns the worst normalised rank error of sketch s against the
// sorted truth over all checked quantiles, and the mean.
func maxError(s *quantile.GKKG, sorted []float64) (max, mean float64) {
	n := float64(len(sorted))
	ps := checkedQuantiles()
	for _, p := range ps {
		r, _ := s.Quantile(p)
		// NORMALIZE — Divide the distance in positions by the stream length.
		e := float64(rankDistance(sorted, r.Value, r.TargetRank)) / n
		mean += e
		if e > max {
			max = e
		}
	}
	return max, mean / float64(len(ps))
}

// runQuantile measures every workload at every size.
func runQuantile(h Header, sizes []int, eps float64) QuantileReport {
	var rep QuantileReport
	rep.Header = h
	rep.Algorithm = quantile.AlgorithmID
	rep.Paper = "Gribelyuk, Sawettamalya, Wu, Yu. Simple & Optimal Quantile Sketch: Combining Greenwald-Khanna with Khanna-Greenwald. PODS 2024."
	rep.DOI = "10.1145/3651610"
	rep.Baseline = "exact-sort (append all samples, sort.Float64s, nearest rank)"
	rep.MemoryMethod = "sketch_bytes_estimated = retained × 48 B + 64 B; exact_bytes = 8 B × n; *_go_alloc_* = runtime.MemStats TotalAlloc/Mallocs delta during insertion (includes slice growth garbage)"
	rep.Notes = "Sorted-slice implementation with a linear scan for the minimum-τ pair: O(k) per insert, not the paper's O(log(1/ε)+log log(εn)) tree/heap structure. Rank error is not value error."
	rep.Parameters.Epsilon = eps
	rep.Parameters.Seed = quantileSeed
	rep.Parameters.Sizes = sizes
	rep.Parameters.Checked = "p = 0.01..0.99 step 0.01, and 0.999; at 5 prefixes and at the end"
	rep.Parameters.Rank = "nearest rank ceil(p·n); tie error = distance from target rank to the value's rank interval"
	for _, w := range workloads {
		rep.Parameters.Workload = append(rep.Parameters.Workload, w.name)
	}

	for _, n := range sizes {
		for _, w := range workloads {
			start := time.Now()
			// SEED — Make each generated workload reproducible.
			data := w.gen(rand.New(rand.NewSource(quantileSeed)), n)
			res := QuantileResult{Workload: w.name, N: n, ExactBytes: 8 * n}
			// THEORY — Record the leading term separately from measured tuple counts.
			res.TheoryLeading = 2 / eps * math.Log2(eps*float64(n))

			// Exact baseline: append, then sort.
			var exact []float64
			var tAppend time.Duration
			res.ExactAllocBytes, _ = memDelta(func() {
				t0 := time.Now()
				for _, v := range data {
					// BASELINE — Retain every duration for an exact sorted comparison.
					exact = append(exact, v)
				}
				tAppend = time.Since(t0)
			})
			t0 := time.Now()
			sort.Float64s(exact)
			res.ExactSortMs = float64(time.Since(t0).Microseconds()) / 1000
			res.ExactInsertNs = float64(tAppend.Nanoseconds()) / float64(n)

			// Sketch, with prefix checkpoints at 10/25/50/75/90 %. Checks are
			// excluded from insertion timing.
			s, _ := quantile.NewGKKG(eps)
			checkpoints := map[int]bool{n / 10: true, n / 4: true, n / 2: true, 3 * n / 4: true, 9 * n / 10: true}
			var tInsert time.Duration
			res.SketchAllocBytes, res.SketchAllocs = memDelta(func() {
				seg := time.Now()
				for i, v := range data {
					// INSERT — Feed the same stream to the approximation one value at a time.
					s.Insert(v)
					if checkpoints[i+1] {
						tInsert += time.Since(seg)
						// PREFIX — Check accuracy on an intermediate sorted copy.
						prefix := append([]float64(nil), data[:i+1]...)
						sort.Float64s(prefix)
						mx, _ := maxError(s, prefix)
						res.Prefixes = append(res.Prefixes, PrefixCheck{i + 1, mx, s.Retained()})
						seg = time.Now()
					}
				}
				tInsert += time.Since(seg)
			})
			res.SketchInsertNs = float64(tInsert.Nanoseconds()) / float64(n)
			res.SketchThroughput = float64(n) / tInsert.Seconds()
			// MEMORY — Estimate sketch bytes from the retained representative count.
			res.Retained, res.SketchBytes, res.Merges = s.Retained(), s.EstimatedBytes(), s.Merges()

			// Query latency: average over the 100 checked quantiles.
			ps := checkedQuantiles()
			t0 = time.Now()
			for _, p := range ps {
				s.Quantile(p)
			}
			// TIME — Divide elapsed query time by the number of probabilities checked.
			res.SketchQueryUs = float64(time.Since(t0).Nanoseconds()) / float64(len(ps)) / 1000

			res.MaxNormRankError, res.MeanNormRankError = maxError(s, exact)
			for _, p := range []float64{0.5, 0.95, 0.99, 0.999} {
				r, _ := s.Quantile(p)
				// EXACT — Compare against the same nearest-rank convention.
				ev := exact[quantile.NearestRank(uint64(n), p)-1]
				d := rankDistance(exact, r.Value, r.TargetRank)
				rel := 0.0
				// RELATIVE — Skip division when the exact duration is zero.
				if ev != 0 {
					rel = math.Abs(r.Value-ev) / math.Abs(ev)
				}
				res.Headline = append(res.Headline, QuantilePoint{p, ev, r.Value, d, float64(d) / float64(n), r.RankBound, rel})
			}
			rep.Results = append(rep.Results, res)
			log.Printf("quantile %-17s n=%-8d retained=%-5d maxNormErr=%.5f insert=%.0fns (%s)",
				w.name, n, res.Retained, res.MaxNormRankError, res.SketchInsertNs, time.Since(start).Round(time.Millisecond))
		}
	}
	return rep
}

// quantileMarkdown renders the report as a readable table.
func quantileMarkdown(r QuantileReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Quantile benchmark: GK–KG (2024) vs exact sort\n\n")
	fmt.Fprintf(&b, "Generated by `cmd/pulse-bench`. Run `%s`, %s, %s/%s, %d CPU (%s), commit `%s`.\n\n",
		r.RunID, r.GoVersion, r.Machine.GOOS, r.Machine.GOARCH, r.Machine.NumCPU, r.Machine.CPUModel, r.Commit)
	fmt.Fprintf(&b, "ε = %v, seed %d. Paper: %s DOI %s.\n\n", r.Parameters.Epsilon, r.Parameters.Seed, r.Paper, r.DOI)
	fmt.Fprintf(&b, "**Measured, not theoretical.** The paper's guarantee is a rank error of at most ε·n = %.3f·n for rank queries. ", r.Parameters.Epsilon)
	fmt.Fprintf(&b, "\"Theory term\" is (2/ε)·log2(εn), the leading term of the paper's space bound, shown for scale only.\n\n")
	fmt.Fprintf(&b, "%s\n\n", r.Notes)
	b.WriteString("| Workload | n | Retained | Theory term | Sketch bytes | Exact bytes | Insert ns/item | Exact append+sort ms | Query µs | Max norm. rank err | Mean norm. rank err |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, x := range r.Results {
		fmt.Fprintf(&b, "| %s | %d | %d | %.0f | %d | %d | %.0f | %.1f | %.1f | %.5f | %.5f |\n",
			x.Workload, x.N, x.Retained, x.TheoryLeading, x.SketchBytes, x.ExactBytes, x.SketchInsertNs,
			x.ExactInsertNs*float64(x.N)/1e6+x.ExactSortMs, x.SketchQueryUs, x.MaxNormRankError, x.MeanNormRankError)
	}
	b.WriteString("\n## Tail quantiles: rank error vs value error\n\n")
	b.WriteString("| Workload | n | p | Exact | Sketch | Rank err | Certified bound | Relative value err |\n|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, x := range r.Results {
		for _, h := range x.Headline {
			if h.P < 0.95 {
				continue
			}
			fmt.Fprintf(&b, "| %s | %d | %v | %.4g | %.4g | %d | %d | %.4f |\n", x.Workload, x.N, h.P, h.Exact, h.Sketch, h.RankError, h.CertifiedBound, h.RelValueError)
		}
	}
	b.WriteString("\n## Worst error at prefixes (all checked quantiles)\n\n| Workload | n | 10% | 25% | 50% | 75% | 90% |\n|---|---:|---:|---:|---:|---:|---:|\n")
	for _, x := range r.Results {
		fmt.Fprintf(&b, "| %s | %d |", x.Workload, x.N)
		for _, p := range x.Prefixes {
			fmt.Fprintf(&b, " %.5f |", p.MaxNormRankError)
		}
		b.WriteString("\n")
	}
	return b.String()
}
