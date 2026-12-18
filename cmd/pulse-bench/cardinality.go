// Cardinality benchmark: HyperTwoBits (packed) versus an exact
// map[string]struct{} on identical seeded streams, over at least 30
// independent hash seeds per configuration.
package main

import (
	"fmt"
	"log"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"

	"pulsemetrics/internal/cardinality"
)

// cardStreamSeed fixes stream content (which names, in which order); the
// hash seed varies per trial.
const cardStreamSeed = 4242

// CardConfig describes one stream shape.
type CardConfig struct {
	Name     string `json:"workload"`
	N        int    `json:"observations"`
	Distinct int    `json:"true_distinct"`
	Order    string `json:"order"` // "shuffled", "ordered" or "zipf"
}

// CardResult aggregates trials for one configuration.
//
// Methodology (see docs/cardinality-design.md, "Benchmark methodology"):
// every trial that produced a numeric estimate is included in the error
// statistics, INCLUDING estimates of 0 (status zero_occupancy). A zero
// estimate for a stream with ≥1 distinct name is a relative error of −1
// (−100 %); leaving it out would make small cardinalities look far more
// accurate than they are. Only trials with no number at all (saturated or
// numerical failure) are excluded, and they are counted in NoEstimateRate.
// The true distinct count is always ≥ 1, so relative error is defined.
type CardResult struct {
	CardConfig
	Trials             int     `json:"trials"`
	TrialsWithEstimate int     `json:"trials_with_estimate"` // trials included in the error statistics
	ExactVerified      int     `json:"exact_count_verified"` // map[string]struct{} count
	MeanEstimate       float64 `json:"mean_estimate"`
	MeanAbsError       float64 `json:"mean_absolute_error"` // |estimate − truth|, in names
	ZeroEstimateRate   float64 `json:"zero_estimate_rate"`  // share of trials whose estimate was exactly 0
	NoEstimateRate     float64 `json:"no_estimate_rate"`    // share of trials with no numeric estimate
	ElapsedMs          float64 `json:"elapsed_ms"`          // wall time for this row (all trials + baseline)
	Bias               float64 `json:"bias_signed_relative"`
	MeanAbsRelErr      float64 `json:"mean_absolute_relative_error"`
	RMSE               float64 `json:"rmse_relative"`
	StdDev             float64 `json:"stddev_relative"`
	MinRelErr          float64 `json:"min_signed_relative_error"`
	MaxRelErr          float64 `json:"max_signed_relative_error"`
	MeanOccupied       float64 `json:"mean_occupied_registers"`
	MeanPromotions     float64 `json:"mean_promotions"`
	LowConfidenceRate  float64 `json:"low_confidence_rate"`
	NonOKRate          float64 `json:"non_ok_status_rate"`
	AddNsPerItem       float64 `json:"sketch_add_ns_per_item"` // hash + update, averaged over trials
	HashNsPerItem      float64 `json:"hash_ns_per_item"`
	ExactNsPerItem     float64 `json:"exact_map_ns_per_item"`
	QueryNs            float64 `json:"estimate_query_ns"`
	SketchPayload      int     `json:"sketch_register_bytes"`
	ExactMapHeapBytes  uint64  `json:"exact_map_live_heap_bytes"`
	PaperRSE           float64 `json:"paper_rse_1_46_over_sqrt_m"`
}

// CardReport is the full JSON output.
type CardReport struct {
	Header
	Parameters struct {
		M          int    `json:"m"`
		T0         int    `json:"initial_threshold"`
		Hash       string `json:"hash"`
		Seeds      int    `json:"seeds_per_config"`
		StreamSeed int64  `json:"stream_seed"`
		Promotion  string `json:"promotion_rule"`
	} `json:"parameters"`
	Results []CardResult `json:"results"`
}

// cardConfigs builds the workloads of plan section 6 for the given sizes,
// plus small-cardinality rows reported separately.
func cardConfigs(sizes []int) []CardConfig {
	var cs []CardConfig
	for _, n := range sizes {
		cs = append(cs,
			CardConfig{"all_identical", n, 1, "shuffled"},
			CardConfig{"distinct_1pct", n, n / 100, "shuffled"},
			CardConfig{"distinct_10pct", n, n / 10, "shuffled"},
			CardConfig{"distinct_10pct_ordered", n, n / 10, "ordered"},
			CardConfig{"skewed_zipf_10pct", n, n / 10, "zipf"},
			CardConfig{"all_unique", n, n, "shuffled"},
		)
	}
	// Small cardinalities: where the asymptotic error figure does not apply.
	for _, d := range []int{5, 20, 64, 200, 1000} {
		// SMALL — Include counts where a sparse sketch may genuinely return zero.
		cs = append(cs, CardConfig{fmt.Sprintf("small_%d", d), 10_000, d, "shuffled"})
	}
	// A name explosion: 5,000 distinct names in 10,000 observations, far more
	// than the default 64-slot registry admits. Only the stream is simulated
	// here; the registry itself is not involved in this benchmark.
	cs = append(cs, CardConfig{"registry_overflow", 10_000, 5000, "shuffled"})
	return cs
}

// buildStream returns the names and the stream (indices into names).
// "ordered": each name's repeats are adjacent; "shuffled": random order with
// every name present at least once; "zipf": skewed repeats.
func buildStream(c CardConfig) ([]string, []int) {
	// INPUT — A fixed generator seed makes workload order repeatable.
	r := rand.New(rand.NewSource(cardStreamSeed))
	names := make([]string, c.Distinct)
	for i := range names {
		names[i] = fmt.Sprintf("svc.%d.metric_%d", i%97, i)
	}
	stream := make([]int, c.N)
	for i := 0; i < c.N; i++ {
		if i < c.Distinct {
			stream[i] = i // guarantee every name appears
		} else if c.Order == "zipf" {
			stream[i] = int(zipf(r, c.Distinct))
		} else {
			stream[i] = r.Intn(c.Distinct)
		}
	}
	switch c.Order {
	case "ordered":
		sort.Ints(stream)
	default:
		r.Shuffle(len(stream), func(i, j int) { stream[i], stream[j] = stream[j], stream[i] })
	}
	return names, stream
}

// zipf draws from a Zipf(s=1.1) distribution over [0, n).
func zipf(r *rand.Rand, n int) uint64 {
	z := rand.NewZipf(r, 1.1, 1, uint64(n-1))
	return z.Uint64()
}

// runCardinality measures every configuration over the given seeds.
func runCardinality(h Header, sizes []int, seeds int) CardReport {
	const m = 1024
	var rep CardReport
	rep.Header = h
	rep.Algorithm = cardinality.AlgorithmID
	rep.Paper = "Janson, Lumbroso, Sedgewick. Bit-Array-Based Alternatives to HyperLogLog. AofA 2024; Theoretical Computer Science 1054 (2025) 115450."
	rep.DOI = "10.4230/LIPIcs.AofA.2024.5; 10.1016/j.tcs.2025.115450"
	rep.Baseline = "exact map[string]struct{}"
	rep.MemoryMethod = "sketch_register_bytes = packed payload (M/4); exact_map_live_heap_bytes = runtime HeapAlloc growth after GC while the map is alive (names are pre-built and excluded)"
	rep.Notes = "Relative errors are (estimate − truth) / truth over independent hash seeds. Every numeric estimate is included, zero estimates too (a zero counts as −100 %); trials with no estimate are excluded and reported as no_estimate_rate. A sketch only sees the set of names, so rows with the same names (for example distinct_10pct at n=10,000 and distinct_1pct at n=100,000) give identical accuracy; only timings differ. The paper's 1.46/√M is an asymptotic relative standard error, not a per-trial bound."
	rep.Parameters.M = m
	rep.Parameters.T0 = cardinality.InitialThreshold
	rep.Parameters.Hash = cardinality.HashAlgorithm
	rep.Parameters.Seeds = seeds
	rep.Parameters.StreamSeed = cardStreamSeed
	rep.Parameters.Promotion = "nonzero > 0.988·M (Algorithm 3 strict form)"

	for _, c := range cardConfigs(sizes) {
		start := time.Now()
		names, stream := buildStream(c)
		res := CardResult{CardConfig: c, Trials: seeds, PaperRSE: 1.46 / math.Sqrt(m), MinRelErr: math.Inf(1), MaxRelErr: math.Inf(-1)}

		// Exact baseline: verify the truth and measure its cost and memory.
		var exact cardinality.Exact
		heap, obj := liveHeap(func() any {
			exact = cardinality.Exact{}
			t0 := time.Now()
			for _, i := range stream {
				// TRUTH — Insert into an exact map to count unique names.
				exact.Add(names[i])
			}
			res.ExactNsPerItem = float64(time.Since(t0).Nanoseconds()) / float64(c.N)
			return exact
		})
		_ = obj
		res.ExactMapHeapBytes = heap
		res.ExactVerified = exact.Count()
		// CHECK — Stop if the generated stream does not match the intended count.
		if res.ExactVerified != c.Distinct {
			log.Fatalf("stream builder bug: %s has %d distinct, expected %d", c.Name, res.ExactVerified, c.Distinct)
		}

		// Accumulators over trials. rel = (estimate − truth) / truth.
		var sum, sumSq, sumAbs, sumAbsErr, sumEst, occ, promo float64
		var lowConf, nonOK, zeroEst, noEst, included int
		var addNs, hashNs, queryNs float64
		for seed := 0; seed < seeds; seed++ {
			// TRIAL — Change the hash seed while keeping the input stream fixed.
			hasher := cardinality.NewHasher(uint64(seed)*0x9E3779B97F4A7C15 + 1)
			s, _ := cardinality.New(m)

			t0 := time.Now()
			for _, i := range stream {
				// PIPELINE — Include hashing in the measured sketch update.
				s.Add(hasher.Hash(names[i]))
			}
			addNs += float64(time.Since(t0).Nanoseconds()) / float64(c.N)

			// Hash cost alone, to separate it from register work.
			t0 = time.Now()
			var sink uint64
			for _, i := range stream {
				// HASH — Measure hashing separately so its cost is visible.
				sink ^= hasher.Hash(names[i])
			}
			hashNs += float64(time.Since(t0).Nanoseconds()) / float64(c.N)
			_ = sink

			t0 = time.Now()
			est := s.Estimate()
			queryNs += float64(time.Since(t0).Nanoseconds())

			occ += float64(est.OccupiedRegisters)
			promo += float64(est.Promotions)
			if est.LowConfidence {
				lowConf++
			}
			if est.Status != cardinality.StatusOK {
				nonOK++ // includes zero_occupancy, which still has a value (0)
			}
			// MISSING — Skip trials without a numerical estimate.
			if est.Value == nil {
				noEst++ // saturated / numerical failure: no number to score
				continue
			}
			// Zero estimates are scored like any other estimate (rel = −1).
			// ZERO — Count zero estimates and retain them in the error statistics.
			if *est.Value == 0 {
				zeroEst++
			}
			included++
			rel := (*est.Value - float64(c.Distinct)) / float64(c.Distinct)
			sum += rel
			sumSq += rel * rel
			sumAbs += math.Abs(rel)
			sumAbsErr += math.Abs(*est.Value - float64(c.Distinct))
			sumEst += *est.Value
			res.MinRelErr = math.Min(res.MinRelErr, rel)
			res.MaxRelErr = math.Max(res.MaxRelErr, rel)
			res.SketchPayload = s.PayloadBytes()
		}
		res.TrialsWithEstimate = included
		if k := float64(included); k > 0 {
			// BIAS — Average signed errors over all included trials.
			res.Bias, res.MeanAbsRelErr, res.MeanEstimate = sum/k, sumAbs/k, sumEst/k
			res.MeanAbsError = sumAbsErr / k
			// RMSE — Squaring penalizes large relative errors in either direction.
			res.RMSE = math.Sqrt(sumSq / k)
			res.StdDev = math.Sqrt(math.Max(0, sumSq/k-res.Bias*res.Bias))
		} else {
			// No numeric estimate in any trial. JSON cannot encode ±Inf/NaN,
			// so report 0 here; trials_with_estimate = 0 marks the row as
			// having no error statistics.
			res.MinRelErr, res.MaxRelErr = 0, 0
		}
		res.MeanOccupied, res.MeanPromotions = occ/float64(seeds), promo/float64(seeds)
		res.LowConfidenceRate, res.NonOKRate = float64(lowConf)/float64(seeds), float64(nonOK)/float64(seeds)
		res.ZeroEstimateRate, res.NoEstimateRate = float64(zeroEst)/float64(seeds), float64(noEst)/float64(seeds)
		// TIMING — Average the per-observation costs across independent seeds.
		res.AddNsPerItem, res.HashNsPerItem, res.QueryNs = addNs/float64(seeds), hashNs/float64(seeds), queryNs/float64(seeds)
		if res.SketchPayload == 0 {
			res.SketchPayload = m / 4
		}
		res.ElapsedMs = float64(time.Since(start).Microseconds()) / 1000
		rep.Results = append(rep.Results, res)
		log.Printf("cardinality %-24s n=%-8d distinct=%-7d bias=%+.4f rmse=%.4f (%s)",
			c.Name, c.N, c.Distinct, res.Bias, res.RMSE, time.Since(start).Round(time.Millisecond))
	}
	return rep
}

// cardinalityMarkdown renders the report.
func cardinalityMarkdown(r CardReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Cardinality benchmark: HyperTwoBits (2024/2025) vs exact map\n\n")
	fmt.Fprintf(&b, "Generated by `cmd/pulse-bench`. Run `%s`, %s, %s/%s, %d CPU (%s), commit `%s`.\n\n",
		r.RunID, r.GoVersion, r.Machine.GOOS, r.Machine.GOARCH, r.Machine.NumCPU, r.Machine.CPUModel, r.Commit)
	fmt.Fprintf(&b, "M = %d (register payload %d bytes), T₀ = %d, hash %s, %d independent hash seeds per row, stream seed %d. Promotion: %s.\n\n",
		r.Parameters.M, r.Parameters.M/4, r.Parameters.T0, r.Parameters.Hash, r.Parameters.Seeds, r.Parameters.StreamSeed, r.Parameters.Promotion)
	fmt.Fprintf(&b, "%s Paper figure for comparison: 1.46/√%d = %.4f.\n\n", r.Notes, r.Parameters.M, 1.46/math.Sqrt(float64(r.Parameters.M)))
	b.WriteString("| Workload | Observations | True distinct | Mean estimate | Mean abs err (names) | Bias | Mean abs rel err | RMSE | Min / max rel err | Zero-estimate rate | No-estimate rate | Occupied | Promotions | Low-conf. rate | Add ns/item (hash) | Exact ns/item | Exact map heap | Sketch bytes | Row time ms |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, x := range r.Results {
		fmt.Fprintf(&b, "| %s | %d | %d | %.1f | %.1f | %+.4f | %.4f | %.4f | %+.3f / %+.3f | %.2f | %.2f | %.0f | %.1f | %.2f | %.0f (%.0f) | %.0f | %d | %d | %.0f |\n",
			x.Name, x.N, x.Distinct, x.MeanEstimate, x.MeanAbsError, x.Bias, x.MeanAbsRelErr, x.RMSE, x.MinRelErr, x.MaxRelErr,
			x.ZeroEstimateRate, x.NoEstimateRate, x.MeanOccupied, x.MeanPromotions, x.LowConfidenceRate,
			x.AddNsPerItem, x.HashNsPerItem, x.ExactNsPerItem, x.ExactMapHeapBytes, x.SketchPayload, x.ElapsedMs)
	}
	b.WriteString("\nRows named small_* are small-cardinality cases, reported separately because the paper's error figure is asymptotic.\n")
	b.WriteString("\nHow to read this table: *Bias* is the average signed relative error (negative = underestimates). *RMSE* is the typical size of the relative error. *Zero-estimate rate* is the share of trials whose estimate was 0; those trials ARE included in the error columns (each as −100 %). Exact map heap is measured with runtime.MemStats and can read 0 for tiny maps (allocation noise below GC granularity).\n")
	return b.String()
}
