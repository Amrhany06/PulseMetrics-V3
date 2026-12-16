// Package config defines the daemon's settings, their engineering defaults
// and the validation rules that run before any listener or file is opened.
//
// Pipeline position: cmd/pulsemetrics loads a Config first; every other
// package receives only the already-validated values it needs. The defaults
// come from plan section 2 ("Runtime decisions"). They are starting points,
// not measured capacities.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

// Config holds every tunable value of the daemon. Field names in JSON use
// snake_case so the file is easy to read and edit by hand.
type Config struct {
	// UDPAddr is the host:port the StatsD-style receiver listens on.
	// Loopback by default: the plan makes no public-network claims.
	UDPAddr string `json:"udp_addr"`

	// HTTPAddr is the host:port of the JSON API (used from Stage 4).
	HTTPAddr string `json:"http_addr"`

	// DataDir is the directory PulseStore will own exclusively (Stage 3).
	DataDir string `json:"data_dir"`

	// WindowSeconds is the length of one aggregation window in seconds.
	WindowSeconds int `json:"window_seconds"`

	// QueueCapacity is the number of parsed observations that may wait
	// between the receiver and the aggregation engine. When it is full,
	// new observations are dropped and counted, never blocked on.
	QueueCapacity int `json:"queue_capacity"`

	// MaxActiveMetrics is the size limit of the metric-name registry.
	MaxActiveMetrics int `json:"max_active_metrics"`

	// MaxTimerSamplesPerWindow bounds exact-mode timer memory per metric.
	MaxTimerSamplesPerWindow int `json:"max_timer_samples_per_window"`

	// CardinalityRegisters is M for the HyperTwoBits sketch (Stage 5B).
	CardinalityRegisters int `json:"cardinality_registers"`

	// RetentionHours is how long sealed segments are kept on disk.
	RetentionHours int `json:"retention_hours"`

	// StorageCapMiB is the disk budget for PulseStore segments in MiB.
	StorageCapMiB int `json:"storage_cap_mib"`

	// RegistryIdleWindows evicts a metric name after this many consecutive
	// windows without observations, freeing its slot and type binding
	// (contracts.md open item 1). 360 windows of 10 s = 1 hour.
	RegistryIdleWindows int `json:"registry_idle_windows"`

	// TimerMode is "sketch" (GK–KG, no per-window sample cap, bounded memory)
	// or "exact" (sorted samples, capped at max_timer_samples_per_window).
	TimerMode string `json:"timer_mode"`

	// QuantileEpsilon is the GK–KG additive rank-error parameter.
	QuantileEpsilon float64 `json:"quantile_epsilon"`

	// CardinalityHashSeed selects the HyperTwoBits hash function. Fixed by
	// default so estimates are reproducible across restarts.
	CardinalityHashSeed uint64 `json:"cardinality_hash_seed"`

	// MonitorEnabled turns on system CPU/RAM sampling.
	MonitorEnabled bool `json:"monitor_enabled"`

	// MonitorIntervalSeconds is the sampling period.
	MonitorIntervalSeconds int `json:"monitor_interval_seconds"`

	// BenchDir holds Go-generated benchmark reports served by the API.
	BenchDir string `json:"bench_dir"`

	// ShutdownTimeoutSeconds bounds graceful shutdown; anything not saved
	// by then is reported in the log.
	ShutdownTimeoutSeconds int `json:"shutdown_timeout_seconds"`
}

// Default returns the engineering defaults listed in plan section 2.
func Default() Config {
	// DEFAULTS — One place defines the normal ports, limits and timing.
	return Config{
		UDPAddr:                  "127.0.0.1:8125",
		HTTPAddr:                 "127.0.0.1:8080",
		DataDir:                  "data",
		WindowSeconds:            10,
		QueueCapacity:            4096,
		MaxActiveMetrics:         64,
		MaxTimerSamplesPerWindow: 100_000,
		CardinalityRegisters:     1024,
		RetentionHours:           24,
		StorageCapMiB:            256,
		RegistryIdleWindows:      360,
		TimerMode:                "sketch",
		QuantileEpsilon:          0.005,
		CardinalityHashSeed:      0x5075_6c73_654d_3301, // "PulseM3" + 1, arbitrary but fixed
		MonitorEnabled:           true,
		MonitorIntervalSeconds:   2,
		BenchDir:                 "benchmarks",
		ShutdownTimeoutSeconds:   10,
	}
}

// Window returns WindowSeconds as a time.Duration for callers that need it.
func (c Config) Window() time.Duration {
	// UNITS — Convert a whole number of seconds to Go's duration type.
	return time.Duration(c.WindowSeconds) * time.Second
}

// Load reads a JSON configuration file. Fields missing from the file keep
// their default value, and unknown fields are an error so that a typo such
// as "queue_capacty" cannot silently fall back to a default. The result is
// validated before it is returned.
func Load(path string) (Config, error) {
	cfg := Default()

	// READ — Report a missing configuration file separately from invalid JSON.
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}

	// DisallowUnknownFields turns misspelled keys into startup errors.
	dec := json.NewDecoder(bytes.NewReader(raw))
	// STRICT — Treat misspelled keys as errors instead of ignoring them.
	dec.DisallowUnknownFields()
	// OVERLAY — Only supplied fields replace their default values.
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}

	// CHECK — Valid JSON can still contain unsafe sizes or impossible options.
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("invalid config %q: %w", path, err)
	}
	return cfg, nil
}

// intRange describes one integer setting and its allowed inclusive bounds.
// The bounds are sanity limits that stop absurd values (for example a
// zero-length window or a queue that would exhaust memory); they are not
// performance claims.
type intRange struct {
	name     string
	value    int
	min, max int
}

// Validate checks every field and returns all problems at once, joined, so
// the user can fix the file in one pass instead of one error per restart.
func (c Config) Validate() error {
	var problems []error

	// Listener addresses must parse as host:port. We do not resolve names
	// here; binding happens later and reports its own error.
	for _, a := range []struct{ name, value string }{
		{"udp_addr", c.UDPAddr},
		{"http_addr", c.HTTPAddr},
	} {
		// ADDRESS — Check the host and port syntax before starting the listeners.
		if _, _, err := net.SplitHostPort(a.value); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", a.name, err))
		}
	}

	if c.DataDir == "" {
		problems = append(problems, errors.New("data_dir: must not be empty"))
	}

	ranges := []intRange{
		{"window_seconds", c.WindowSeconds, 1, 3600},
		{"queue_capacity", c.QueueCapacity, 1, 1_000_000},
		{"max_active_metrics", c.MaxActiveMetrics, 1, 10_000},
		{"max_timer_samples_per_window", c.MaxTimerSamplesPerWindow, 1, 10_000_000},
		{"cardinality_registers", c.CardinalityRegisters, 16, 65_536},
		{"retention_hours", c.RetentionHours, 1, 24 * 365},
		{"storage_cap_mib", c.StorageCapMiB, 1, 1_000_000},
		{"registry_idle_windows", c.RegistryIdleWindows, 1, 1_000_000},
		{"monitor_interval_seconds", c.MonitorIntervalSeconds, 1, 3600},
		{"shutdown_timeout_seconds", c.ShutdownTimeoutSeconds, 1, 600},
	}
	for _, r := range ranges {
		// BOUNDS — Report each out-of-range setting so it can be corrected.
		if r.value < r.min || r.value > r.max {
			problems = append(problems, fmt.Errorf("%s: %d is outside [%d, %d]", r.name, r.value, r.min, r.max))
		}
	}

	// TIMERS — Accept only the two implemented collection strategies.
	if c.TimerMode != "sketch" && c.TimerMode != "exact" {
		problems = append(problems, fmt.Errorf("timer_mode: %q must be \"sketch\" or \"exact\"", c.TimerMode))
	}
	// ε below 0.0005 makes the sketch nearly as large as exact mode; above
	// 0.1 the percentiles are too coarse to be useful.
	// PRECISION — Smaller epsilon usually retains more representatives.
	if !(c.QuantileEpsilon >= 0.0005 && c.QuantileEpsilon <= 0.1) {
		problems = append(problems, fmt.Errorf("quantile_epsilon: %v is outside [0.0005, 0.1]", c.QuantileEpsilon))
	}

	// HyperTwoBits splits the hash into a register index, so M must be a
	// power of two: then the index is exactly lg(M) bits of the hash.
	// x & (x-1) == 0 is true only for powers of two (and zero, excluded above).
	// BITS — A positive power of two has only one bit set.
	if m := c.CardinalityRegisters; m > 0 && m&(m-1) != 0 {
		problems = append(problems, fmt.Errorf("cardinality_registers: %d is not a power of two", m))
	}

	return errors.Join(problems...)
}
