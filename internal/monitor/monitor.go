// Package monitor samples real system CPU utilisation and memory use and
// feeds them into the pipeline as gauges named system.* (plan section 7).
//
// Pipeline position: Runner.Run calls a platform source every interval and
// submits observations to the same bounded queue the UDP receiver uses
// (non-blocking; drops are counted). Every observation is marked
// Internal=true. The engine reserves the "system." prefix for such internal
// observations: they never compete for user registry slots, and UDP senders
// cannot use the prefix.
//
// CPU utilisation is derived from two consecutive readings of cumulative OS
// CPU time: busy% = 100 × (Δtotal − Δidle) / Δtotal. The first reading has
// no predecessor, so no CPU value is produced for it — never a fake zero.
//
// Platform adapters (build tags): source_windows.go (kernel32 GetSystemTimes,
// GlobalMemoryStatusEx), source_linux.go (/proc/stat, /proc/meminfo),
// source_other.go (unsupported: monitoring reports unavailable).
package monitor

import (
	"context"
	"sync"
	"time"

	"pulsemetrics/internal/protocol"
)

// Metric names produced by the monitor.
const (
	MetricCPUPercent     = "system.cpu_percent"
	MetricMemUsedPercent = "system.mem_used_percent"
	MetricMemUsedMiB     = "system.mem_used_mib"
)

// cpuTimes is cumulative CPU time since boot, in the OS's own unit. Only
// differences between two readings are meaningful.
type cpuTimes struct{ idle, total uint64 }

// memInfo is physical memory in bytes.
type memInfo struct{ total, available uint64 }

// source reads raw values from the operating system.
type source interface {
	cpu() (cpuTimes, error)
	memory() (memInfo, error)
	name() string
}

// Status is the monitor's health for /health and the UI.
type Status struct {
	Enabled       bool       `json:"enabled"`
	Platform      string     `json:"platform"`
	Available     bool       `json:"available"`
	LastSampleUTC *time.Time `json:"last_sample_utc"`
	LastError     string     `json:"last_error"`
	Samples       uint64     `json:"samples"`
	QueueDrops    uint64     `json:"queue_drops"`
}

// Runner periodically samples and submits.
type Runner struct {
	src      source
	interval time.Duration

	mu     sync.Mutex // protects status
	status Status
}

// New creates a runner for this platform. If the platform is unsupported,
// the runner still exists but reports Available=false and submits nothing.
func New(interval time.Duration) *Runner {
	// PLATFORM — Build tags select a host adapter before this constructor runs.
	src, err := newSource()
	r := &Runner{src: src, interval: interval, status: Status{Enabled: true}}
	// UNAVAILABLE — Record the failure so the UI can explain missing gauges.
	if err != nil {
		r.status.LastError = err.Error()
		r.status.Platform = "unsupported"
	} else {
		r.status.Platform = src.name()
	}
	return r
}

// Status returns a copy of the current status.
func (r *Runner) Status() Status {
	// LOCK — Copy the status while the sampling worker cannot change it.
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// Run samples every interval until ctx is cancelled. submit offers one
// observation to the queue and reports whether it was accepted.
func (r *Runner) Run(ctx context.Context, submit func(protocol.Observation) bool) {
	// FALLBACK — Collection can continue without a supported OS monitor.
	if r.src == nil {
		return
	}
	// CLOCK — Sample immediately and use the ticker for later samples.
	ticker := time.NewTicker(r.interval)
	// TIMER — Stop ticker when this worker returns.
	defer ticker.Stop()

	// BASELINE — Retain cumulative CPU times across successive calls.
	var prev *cpuTimes
	for {
		r.sampleOnce(&prev, submit)
		select {
		// STOP — Return when the daemon cancels this producer.
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sampleOnce reads both values, computes CPU% against prev, submits the
// gauges, and updates status. prev is replaced by the new CPU reading.
func (r *Runner) sampleOnce(prev **cpuTimes, submit func(protocol.Observation) bool) {
	var obs []protocol.Observation
	var errs []string

	// CPU — A failed read invalidates the previous baseline.
	if cur, err := r.src.cpu(); err != nil {
		errs = append(errs, "cpu: "+err.Error())
		*prev = nil // a gap: the next reading must not be differenced across it
	} else {
		// DELTA — Skip the first CPU reading because it has no elapsed interval.
		if pct, ok := cpuPercent(*prev, cur); ok {
			obs = append(obs, protocol.Observation{Name: MetricCPUPercent, Type: protocol.TypeGauge, Value: pct})
		}
		// SAVE — The next successful reading will compare against this one.
		*prev = &cur
	}

	// RAM — One reading is enough to compute physical memory use.
	if m, err := r.src.memory(); err != nil {
		errs = append(errs, "memory: "+err.Error())
	} else if m.total > 0 && m.available <= m.total {
		// BYTES — Only subtract after checking that available does not exceed total.
		used := m.total - m.available
		obs = append(obs,
			// UNITS — Emit both a percentage and a binary MiB value.
			protocol.Observation{Name: MetricMemUsedPercent, Type: protocol.TypeGauge, Value: 100 * float64(used) / float64(m.total)},
			protocol.Observation{Name: MetricMemUsedMiB, Type: protocol.TypeGauge, Value: float64(used) / (1 << 20)},
		)
	}

	var drops uint64
	for _, o := range obs {
		// Mark the observation as daemon-generated. Only observations with
		// this flag may use the reserved "system." prefix (see the engine).
		// TRUST — The engine accepts system names only with this internal marker.
		o.Internal = true
		// DROP — Count a failed nonblocking send separately from UDP drops.
		if !submit(o) {
			drops++
		}
	}

	now := time.Now().UTC()
	// LOCK — Publish the counters, timestamp and availability as a group.
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.Samples++
	r.status.QueueDrops += drops
	r.status.LastSampleUTC = &now
	r.status.Available = len(errs) == 0
	r.status.LastError = ""
	// ERROR — Expose the first sampling error to the health handler.
	if len(errs) > 0 {
		r.status.LastError = errs[0]
	}
}

// cpuPercent computes utilisation between two readings. ok=false when there
// is no previous reading, or when the counters did not advance or went
// backwards (for example after a counter reset), so no value is invented.
func cpuPercent(prev *cpuTimes, cur cpuTimes) (float64, bool) {
	// GUARD — Missing or reversed counters cannot describe a valid interval.
	if prev == nil || cur.total <= prev.total || cur.idle < prev.idle {
		return 0, false
	}
	// DELTAS — Subtract cumulative readings to isolate one sampling interval.
	dTotal := cur.total - prev.total
	dIdle := cur.idle - prev.idle
	// CHECK — Idle time cannot exceed the total elapsed CPU time.
	if dIdle > dTotal {
		return 0, false
	}
	// BUSY — Convert the fraction spent outside idle time into a percentage.
	return 100 * float64(dTotal-dIdle) / float64(dTotal), true
}
