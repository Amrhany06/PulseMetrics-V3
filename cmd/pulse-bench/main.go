// Command pulse-bench runs the reproducible research benchmarks (plan
// sections 5 and 6) and writes machine-readable JSON plus a Markdown report
// for each algorithm. Every number in the reports is measured by this
// program on the machine named in the report; nothing is copied or assumed.
//
// Usage:
//
//	pulse-bench -out benchmarks            # both algorithms, default sizes
//	pulse-bench -only quantile -max 100000 # quicker run
//	pulse-bench -commit $(git rev-parse --short HEAD)
//
// Outputs (in -out):
//
//	quantile-<run>.json, quantile-report.md
//	cardinality-<run>.json, cardinality-report.md
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ReportSchemaVersion is the version of the JSON report layout. The API
// validates the presence of the common header fields below.
const ReportSchemaVersion = 1

// Machine describes where a benchmark ran.
type Machine struct {
	GOOS     string `json:"goos"`
	GOARCH   string `json:"goarch"`
	NumCPU   int    `json:"num_cpu"`
	CPUModel string `json:"cpu_model"`
}

// Header is shared by both report types.
type Header struct {
	SchemaVersion int       `json:"schema_version"`
	Algorithm     string    `json:"algorithm"`
	Paper         string    `json:"paper"`
	DOI           string    `json:"doi"`
	Baseline      string    `json:"baseline"`
	RunID         string    `json:"run_id"`
	StartedUTC    time.Time `json:"started_utc"`
	GoVersion     string    `json:"go_version"`
	Machine       Machine   `json:"machine"`
	Commit        string    `json:"commit"`
	// MemoryMethod explains how byte figures were obtained.
	MemoryMethod string `json:"memory_method"`
	Notes        string `json:"notes"`
}

// main parses flags and runs the selected benchmarks.
func main() {
	// CLI — Select the output location, workload sizes and independent trials.
	out := flag.String("out", "benchmarks", "output directory")
	only := flag.String("only", "", "run only 'quantile' or 'cardinality'")
	maxN := flag.Int("max", 1_000_000, "largest stream size")
	seeds := flag.Int("seeds", 30, "cardinality: independent hash seeds per configuration")
	eps := flag.Float64("epsilon", 0.005, "quantile: GK–KG epsilon")
	commit := flag.String("commit", "uncommitted (no git revision supplied)", "source revision recorded in the report")
	flag.Parse()

	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	// ID — The UTC timestamp groups files produced by this invocation.
	runID := time.Now().UTC().Format("20060102T150405Z")
	h := Header{
		// MACHINE — Record the runtime environment so timing results have context.
		SchemaVersion: ReportSchemaVersion,
		RunID:         runID,
		StartedUTC:    time.Now().UTC(),
		GoVersion:     runtime.Version(),
		Machine:       Machine{runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), cpuModel()},
		Commit:        *commit,
	}

	sizes := []int{}
	for _, n := range []int{10_000, 100_000, 1_000_000} {
		if n <= *maxN {
			sizes = append(sizes, n)
		}
	}

	// QUANTILES — Compare the ordered sketch with an exact sorted baseline.
	if *only == "" || *only == "quantile" {
		rep := runQuantile(h, sizes, *eps)
		writeJSON(filepath.Join(*out, "quantile-"+runID+".json"), rep)
		writeFile(filepath.Join(*out, "quantile-report.md"), quantileMarkdown(rep))
	}
	// NAMES — Compare the packed sketch with an exact set of names.
	if *only == "" || *only == "cardinality" {
		rep := runCardinality(h, sizes, *seeds)
		writeJSON(filepath.Join(*out, "cardinality-"+runID+".json"), rep)
		writeFile(filepath.Join(*out, "cardinality-report.md"), cardinalityMarkdown(rep))
	}
}

// cpuModel reads the CPU name on Linux; elsewhere it reports "unknown"
// rather than guessing.
func cpuModel() string {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return "unknown"
	}
	// CLEANUP — Close f even when a later operation returns an error.
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v)
		}
	}
	return "unknown"
}

// writeJSON writes v indented, failing loudly: a missing report must not
// look like a successful run.
func writeJSON(path string, v any) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	writeFile(path, string(raw)+"\n")
}

// writeFile writes s to path and logs it.
func writeFile(path, s string) {
	// REPORT — Write the results that the HTTP benchmark route later reads.
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("pulse-bench: wrote %s", path)
}

// memDelta measures heap allocation caused by f: total bytes allocated and
// number of allocations, from runtime.MemStats before and after. A GC runs
// first so earlier garbage does not blur the figures.
func memDelta(f func()) (bytes, allocs uint64) {
	var before, after runtime.MemStats
	runtime.GC()
	// ALLOCATION — Measure cumulative allocation changes across the operation.
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc, after.Mallocs - before.Mallocs
}

// liveHeap returns bytes still reachable after f returns the object it
// built (kept alive via keep), measured as HeapAlloc difference after GC.
func liveHeap(build func() any) (uint64, any) {
	var before, after runtime.MemStats
	runtime.GC()
	// HEAP — Measure memory before constructing the retained object.
	runtime.ReadMemStats(&before)
	obj := build()
	// LIVE — Collect unreachable objects before measuring the second reading.
	runtime.GC()
	runtime.ReadMemStats(&after)
	if after.HeapAlloc < before.HeapAlloc {
		return 0, obj
	}
	return after.HeapAlloc - before.HeapAlloc, obj
}
