// Package model defines the immutable window batch: the record the engine
// produces when it seals a window, PulseStore persists as one frame, the
// alert evaluator inspects, and the HTTP API returns.
//
// These are plain data types with JSON tags and no behaviour, so every
// package can depend on them without depending on each other. A batch is
// never modified after it is published; readers may share it freely.
//
// Null policy (plan section 7): a value that does not exist for a window is
// a nil pointer and encodes as JSON null. Zero is only used for a real zero.
package model

import "time"

// SchemaVersion is written into every batch. PulseStore refuses to load a
// frame whose version it does not know (fail closed), so bump this only
// together with a reader for the old version.
const SchemaVersion = 1

// WindowBatch is everything known about one sealed window.
// CONTRACT — This batch is the shared unit of sealing, storage and retrieval.
type WindowBatch struct {
	SchemaVersion int    `json:"schema_version"`
	ID            string `json:"id"`         // "<session>-<sequence>", unique across restarts
	SessionID     string `json:"session_id"` // random per daemon start
	Sequence      uint64 `json:"sequence"`   // 1, 2, 3, ... within a session

	StartUTC time.Time `json:"start_utc"`
	EndUTC   time.Time `json:"end_utc"`
	// DurationSeconds is measured with Go's monotonic clock, so it is
	// correct even if the wall clock jumped during the window.
	DurationSeconds float64 `json:"duration_seconds"`
	// Partial is true for a window sealed early by graceful shutdown.
	Partial bool `json:"partial"`

	// Metrics has one entry per metric that had observations, sorted by
	// name. A metric with no observations has no entry: missing, not zero.
	Metrics     []MetricSummary    `json:"metrics"`
	Alerts      []AlertTransition  `json:"alert_transitions"`
	Cardinality CardinalitySummary `json:"cardinality"`
	Ingest      IngestSummary      `json:"ingest"`
}

// MetricSummary is one metric's result for one window. Which fields are
// non-nil depends on Type:
//
//	counter: CounterSum, Rate
//	gauge:   Last, Min, Max, Sum, Mean, LastObservedUTC
//	timer:   Min, Max, Sum, Mean, P50, P95, P99, Quantile*
type MetricSummary struct {
	// FIELDS — Optional values distinguish a missing statistic from a real zero.
	Name  string `json:"name"`
	Type  string `json:"type"` // "counter", "gauge" or "timer"
	Unit  string `json:"unit"` // "count", "value" or "ms"
	Count uint64 `json:"count"`

	CounterSum *uint64  `json:"counter_sum"`
	Rate       *float64 `json:"rate_per_second"` // CounterSum / DurationSeconds

	Last *float64 `json:"last"`
	Min  *float64 `json:"min"`
	Max  *float64 `json:"max"`
	Sum  *float64 `json:"sum"`
	Mean *float64 `json:"mean"`

	P50 *float64 `json:"p50"`
	P95 *float64 `json:"p95"`
	P99 *float64 `json:"p99"`
	// QuantileMode is "exact" or the sketch algorithm ID ("gk-kg-2024").
	QuantileMode *string `json:"quantile_mode"`
	// QuantileEpsilon is the sketch ε; nil in exact mode.
	QuantileEpsilon *float64 `json:"quantile_epsilon"`
	// QuantileRankBounds are the per-answer certified rank-error bounds for
	// P50, P95, P99 in sketch mode (0 = exact answer); nil in exact mode.
	QuantileRankBounds []uint64 `json:"quantile_rank_bounds"`
	// QuantileRetained is the number of samples the sketch kept.
	QuantileRetained *int `json:"quantile_retained"`
	// SamplesRejected counts timer samples refused by the exact-mode cap.
	SamplesRejected uint64 `json:"samples_rejected"`

	LastObservedUTC *time.Time `json:"last_observed_utc"`
}

// CardinalitySummary is the HyperTwoBits diagnostic for one window: the
// estimated number of distinct metric names in the processed input.
// SCOPE — Keep the window estimate and the actual registry size separate.
type CardinalitySummary struct {
	Algorithm string `json:"algorithm"`
	HashName  string `json:"hash"`
	M         int    `json:"m"`
	Threshold int    `json:"threshold_t"`
	// ObservedInputs counts valid dequeued observations fed in (repeats included).
	ObservedInputs uint64   `json:"observed_inputs"`
	Estimate       *float64 `json:"estimate"`
	Status         string   `json:"status"`
	LowConfidence  bool     `json:"low_confidence"`
	Occupied       int      `json:"occupied_registers"`
	Promotions     uint64   `json:"promotions"`
	// ExactRegistrySize is the true number of names in the active registry
	// at seal time: a different quantity from the estimate.
	ExactRegistrySize int `json:"exact_registry_size"`
	// RejectedNewName counts observations refused because the registry was full.
	RejectedNewName uint64 `json:"rejected_new_name_observations"`
}

// IngestSummary counts what the engine did with dequeued observations in
// this window. Network-side counts (datagrams, queue drops) come from the
// receiver and are added by the daemon at seal time.
// COUNTERS — Separate per-window counts from lifetime totals.
type IngestSummary struct {
	Dequeued        uint64 `json:"dequeued"`
	Aggregated      uint64 `json:"aggregated"`
	TypeConflicts   uint64 `json:"type_conflicts"`
	RegistryFull    uint64 `json:"registry_full"`
	CounterOverflow uint64 `json:"counter_overflow"`
	TimerCapReject  uint64 `json:"timer_cap_rejected"`
	NonFiniteSum    uint64 `json:"non_finite_sum"`
	// ReservedNameRejected counts external (UDP) observations refused
	// because their name used the reserved system prefix ("system.").
	ReservedNameRejected uint64 `json:"reserved_name_rejected"`
	// DequeuedPerSecond is Dequeued / DurationSeconds (the ingest rate).
	DequeuedPerSecond *float64 `json:"dequeued_per_second"`
	// QueueDropsWindow is the number of queue drops during this window
	// (receiver + monitor), the difference of consecutive totals.
	QueueDropsWindow uint64 `json:"queue_drops_window"`
	// QueueDropsTotal and DatagramsTotal are the receiver's cumulative
	// counters at seal time (since daemon start), for history charts.
	QueueDropsTotal uint64 `json:"queue_drops_total"`
	DatagramsTotal  uint64 `json:"datagrams_total"`
}

// AlertTransition records one rule changing state at the end of a window.
// EVIDENCE — Each transition identifies the window behind the alert.
type AlertTransition struct {
	RuleID     string    `json:"rule_id"`
	Metric     string    `json:"metric"`
	Field      string    `json:"field"`
	Comparator string    `json:"comparator"`
	Threshold  float64   `json:"threshold"`
	Kind       string    `json:"kind"` // "breach" or "recovery"
	Value      float64   `json:"value"`
	WindowID   string    `json:"window_id"`
	AtUTC      time.Time `json:"at_utc"`
}

// Find returns the summary for name, or nil if the metric had no data.
// LOOKUP — API comparisons and alert evaluation use the same named summary.
func (b *WindowBatch) Find(name string) *MetricSummary {
	for i := range b.Metrics {
		if b.Metrics[i].Name == name {
			return &b.Metrics[i]
		}
	}
	return nil
}
