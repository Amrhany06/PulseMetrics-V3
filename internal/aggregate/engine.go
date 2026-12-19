// Package aggregate is the single-owner aggregation engine: it consumes the
// bounded observation queue, maintains the metric registry and per-window
// accumulators, seals non-overlapping processing-time windows, and publishes
// immutable snapshots for readers.
//
// Pipeline position (plan section 2):
//
//	queue -> Engine -> OnSeal(batch) [alerts, PulseStore] -> Snapshot -> HTTP API
//
// Concurrency rule: only the goroutine running Run (or, in tests, the caller
// of Observe/Tick/Shutdown) touches the registry, the accumulators and the
// cardinality sketch. Other goroutines read only Snapshot(), which returns an
// immutable value published through an atomic pointer. No mutex is needed
// because nothing mutable is shared.
//
// Window rules (plan section 3):
//   - Windows are processing-time and non-overlapping. Before processing an
//     observation, a due window is sealed first, so a late-arriving packet
//     belongs to the window in which the engine processes it.
//   - A ticker also seals due windows when no traffic arrives (review
//     decision 1), so empty windows are sealed and persisted on time.
//   - Durations use Go's monotonic clock; timestamps shown are UTC.
//   - IDs are "<random session>-<sequence>", so a wall-clock rollback cannot
//     create duplicate IDs.
//   - Graceful shutdown seals the current window and marks it partial.
package aggregate

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"pulsemetrics/internal/cardinality"
	"pulsemetrics/internal/model"
	"pulsemetrics/internal/protocol"
)

// tickInterval is how often Run checks whether a window is due when no
// observations arrive. 200 ms keeps seal times within 0.2 s of the window
// boundary at negligible cost.
const tickInterval = 200 * time.Millisecond

// Options configures an Engine. Every field is required except Now, which
// defaults to time.Now (tests inject a fake clock).
type Options struct {
	Window           time.Duration
	MaxActiveMetrics int    // registry cap for non-system names
	IdleEvictWindows int    // evict a name after this many empty windows
	MaxTimerSamples  int    // exact-mode cap per timer per window
	TimerMode        string // TimerModeExact or TimerModeSketch
	Epsilon          float64
	CardinalityM     int
	HashSeed         uint64
	// SystemPrefix is reserved for the daemon's own telemetry (for example
	// "system."). Internal observations (Observation.Internal) with this
	// prefix never take a registry slot and are never evicted, so a flood of
	// user names cannot push out CPU/RAM monitoring. External observations
	// with this prefix are refused and counted as ReservedNameRejected:
	// otherwise any UDP sender could bypass MaxActiveMetrics by picking a
	// "system." name, or overwrite the daemon's own CPU/RAM series.
	SystemPrefix string
	Now          func() time.Time
	// OnSeal is called in the engine goroutine with each sealed batch, before
	// it is published. It may add alert transitions and ingest totals, then
	// persist it. After it returns the batch is immutable. An error means the
	// window was not saved; the engine counts it and keeps collecting.
	OnSeal func(*model.WindowBatch) error
}

// Totals are cumulative engine counters since start.
type Totals struct {
	Dequeued        uint64 `json:"dequeued"`
	Aggregated      uint64 `json:"aggregated"`
	TypeConflicts   uint64 `json:"type_conflicts"`
	RegistryFull    uint64 `json:"registry_full"`
	CounterOverflow uint64 `json:"counter_overflow"`
	TimerCapReject  uint64 `json:"timer_cap_rejected"`
	NonFiniteSum    uint64 `json:"non_finite_sum"`
	ReservedName    uint64 `json:"reserved_name_rejected"`
	WindowsSealed   uint64 `json:"windows_sealed"`
	WindowsUnsaved  uint64 `json:"windows_unsaved"`
	Evicted         uint64 `json:"evicted"`
}

// LiveMetric is one registry entry as seen by readers.
type LiveMetric struct {
	Name            string               `json:"name"`
	Type            string               `json:"type"`
	Unit            string               `json:"unit"`
	System          bool                 `json:"system"`
	LastObservedUTC *time.Time           `json:"last_observed_utc"`
	Latest          *model.MetricSummary `json:"latest_sealed"`
	LatestWindowID  *string              `json:"latest_window_id"`
}

// Snapshot is an immutable view of the engine for HTTP handlers.
type Snapshot struct {
	GeneratedUTC          time.Time          `json:"generated_utc"`
	SessionID             string             `json:"session_id"`
	CurrentWindowStartUTC time.Time          `json:"current_window_start_utc"`
	WindowSeconds         float64            `json:"window_seconds"`
	Metrics               []LiveMetric       `json:"metrics"`
	RegistrySize          int                `json:"registry_size"`
	RegistryCap           int                `json:"registry_cap"`
	LastSealed            *model.WindowBatch `json:"-"` // shared, immutable
	LastSealError         string             `json:"last_seal_error"`
	Totals                Totals             `json:"totals"`
}

// Engine aggregates observations. Create with New; drive with Run.
type Engine struct {
	opts    Options
	session string
	seq     uint64 // sequence of the current (open) window

	windowStart time.Time // with monotonic reading: never call .UTC() on this for Sub
	registry    map[string]*series
	userCount   int // registry entries that use a slot (non-system)

	card *cardinality.Sketch
	hash cardinality.Hasher

	win    model.IngestSummary // this window's counters
	totals Totals

	lastSealed    *model.WindowBatch
	lastSealError string

	snap atomic.Pointer[Snapshot]
}

// New validates opts and creates an engine whose first window starts now.
func New(opts Options) (*Engine, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	// VALIDATE — Guard direct callers as well as the configuration loader.
	if opts.Window <= 0 || opts.MaxActiveMetrics < 1 || opts.IdleEvictWindows < 1 || opts.MaxTimerSamples < 1 {
		return nil, errors.New("aggregate: invalid options")
	}
	if opts.TimerMode != TimerModeExact && opts.TimerMode != TimerModeSketch {
		return nil, fmt.Errorf("aggregate: unknown timer mode %q", opts.TimerMode)
	}
	if opts.OnSeal == nil {
		opts.OnSeal = func(*model.WindowBatch) error { return nil }
	}
	// SKETCH — One distinct-name estimator serves the current window.
	card, err := cardinality.New(opts.CardinalityM)
	if err != nil {
		return nil, err
	}
	// SESSION — A restart should not reuse the preceding run's window IDs.
	session, err := newSessionID()
	if err != nil {
		return nil, err
	}
	// MAP — Look up per-metric state by its case-sensitive name.
	e := &Engine{
		opts:        opts,
		session:     session,
		seq:         1,
		windowStart: opts.Now(),
		registry:    make(map[string]*series),
		card:        card,
		hash:        cardinality.NewHasher(opts.HashSeed),
	}
	// INITIAL — Make a snapshot available before any traffic arrives.
	e.publish()
	return e, nil
}

// newSessionID returns 8 random bytes as 16 hex characters. Random IDs keep
// window IDs unique across restarts even if the clock goes backwards.
func newSessionID() (string, error) {
	var b [8]byte
	// ID — Fill eight bytes of randomness, then encode them for display.
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("aggregate: session id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// SessionID returns this run's session identifier.
func (e *Engine) SessionID() string { return e.session }

// Snapshot returns the latest published view. Safe from any goroutine.
// READ — Load the latest immutable view without locking the live registry.
func (e *Engine) Snapshot() *Snapshot { return e.snap.Load() }

// Run consumes queue until it is closed, sealing windows on time, then seals
// the final partial window and returns. It must be the only goroutine that
// calls Observe, Tick or Shutdown.
func (e *Engine) Run(queue <-chan protocol.Observation) {
	// TIMER — Check elapsed time even when the queue is quiet.
	ticker := time.NewTicker(tickInterval)
	// TIMER — Stop ticker when this worker returns.
	defer ticker.Stop()
	for {
		// SELECT — This one goroutine handles both arrivals and clock ticks.
		select {
		// RECEIVE — A closed channel still yields buffered values first.
		case o, ok := <-queue:
			// DRAIN — Only a closed and exhausted channel returns ok equal to false.
			if !ok {
				// The receiver closed the queue: everything accepted has been
				// processed (a closed channel delivers its buffer first).
				e.Shutdown()
				return
			}
			// PROCESS — Attribute the observation to the current processing window.
			e.Observe(o)
		case <-ticker.C:
			// IDLE — A tick can publish state or seal a window with no traffic.
			e.Tick()
		}
	}
}

// due reports whether the open window has reached its length at time now.
func (e *Engine) due(now time.Time) bool {
	// DUE — Compare elapsed duration with the configured interval.
	return now.Sub(e.windowStart) >= e.opts.Window
}

// Tick seals the window if due and refreshes the live snapshot.
func (e *Engine) Tick() {
	now := e.opts.Now()
	// BOUNDARY — A periodic tick is a check, not necessarily a new window.
	if e.due(now) {
		e.seal(now, false)
		return // seal already published
	}
	// LIVE — Refresh readers even if the current window is still open.
	e.publish()
}

// Shutdown seals the open window as partial. Called once at the end.
func (e *Engine) Shutdown() {
	// PARTIAL — Mark the final batch as shorter or unfinished on shutdown.
	e.seal(e.opts.Now(), true)
}

// Observe processes one dequeued observation.
func (e *Engine) Observe(o protocol.Observation) {
	now := e.opts.Now()
	// Seal first: a due window must not receive an observation processed
	// after its end.
	// ORDER — Finish an overdue window before counting this new arrival.
	if e.due(now) {
		e.seal(now, false)
	}

	// INPUT — Count everything dequeued, including later admission failures.
	e.win.Dequeued++
	e.totals.Dequeued++

	// Cardinality sees every valid dequeued name BEFORE type and registry
	// checks (plan section 6), so a flood of new names is visible even
	// when the registry refuses them.
	// COVERAGE — Hash names before checking type, prefix or free registry slots.
	e.card.Add(e.hash.Hash(o.Name))

	// The reserved prefix belongs to the daemon. An external sender using it
	// is refused here, before the registry is touched.
	reserved := e.opts.SystemPrefix != "" && strings.HasPrefix(o.Name, e.opts.SystemPrefix)
	// TRUST — Only the internal monitor may use the reserved prefix.
	if reserved && !o.Internal {
		e.win.ReservedNameRejected++
		e.totals.ReservedName++
		return
	}
	system := reserved // from here on, reserved implies internal

	// LOOKUP — The second map result distinguishes a missing name.
	s, exists := e.registry[o.Name]
	// TYPE — A registered name keeps its type for its lifetime.
	if exists && s.typ != o.Type {
		e.win.TypeConflicts++
		e.totals.TypeConflicts++
		return
	}
	if !exists {
		// A new user name needs a free registry slot; system names do not.
		// LIMIT — Reject only new user names when all user slots are occupied.
		if !system && e.userCount >= e.opts.MaxActiveMetrics {
			e.win.RegistryFull++
			e.totals.RegistryFull++
			return
		}
		// REGISTER — Create per-name state on first admission.
		s = newSeries(o.Type, system, &e.opts)
		e.registry[o.Name] = s
		if !system {
			e.userCount++
		}
	}

	// ACCOUNT — Distinguish accepted observations from arithmetic and cap errors.
	switch err := s.add(o, now); {
	case err == nil:
		e.win.Aggregated++
		e.totals.Aggregated++
	case errors.Is(err, errCounterOverflow):
		e.win.CounterOverflow++
		e.totals.CounterOverflow++
	case errors.Is(err, errTimerCap):
		e.win.TimerCapReject++
		e.totals.TimerCapReject++
	case errors.Is(err, errNonFiniteSum):
		e.win.NonFiniteSum++
		e.totals.NonFiniteSum++
	}
}

// seal closes the open window at time end, hands the batch to OnSeal,
// resets per-window state, evicts idle names, and starts the next window.
func (e *Engine) seal(end time.Time, partial bool) {
	// DURATION — Rates use elapsed seconds even if a seal occurred late.
	dur := end.Sub(e.windowStart).Seconds() // monotonic difference

	// BATCH — Collect all fields that belong to this one persistent record.
	b := &model.WindowBatch{
		SchemaVersion:   model.SchemaVersion,
		ID:              fmt.Sprintf("%s-%d", e.session, e.seq),
		SessionID:       e.session,
		Sequence:        e.seq,
		StartUTC:        e.windowStart.UTC(),
		EndUTC:          end.UTC(),
		DurationSeconds: dur,
		Partial:         partial,
		Metrics:         []model.MetricSummary{},
		Alerts:          []model.AlertTransition{},
		Ingest:          e.win,
	}
	// RATE — A zero-duration window has no defined observations-per-second value.
	if dur > 0 {
		b.Ingest.DequeuedPerSecond = ptr(float64(e.win.Dequeued) / dur)
	}

	// Summaries in name order, so batches are deterministic and diffable.
	names := make([]string, 0, len(e.registry))
	for name := range e.registry {
		names = append(names, name)
	}
	// ORDER — Sorting keys gives repeatable output despite unordered maps.
	sort.Strings(names)
	for _, name := range names {
		s := e.registry[name]
		// SUMMARY — Skip a name when there is no reportable value for this window.
		if m := s.summarize(name, dur, &e.opts); m != nil {
			b.Metrics = append(b.Metrics, *m)
			// Keep our own copy for the live view; the batch's slice element
			// must not be aliased by mutable state.
			// COPY — Preserve the last sealed value after live accumulators reset.
			cp := *m
			s.latest, s.latestWindowID = &cp, b.ID
		}
	}

	// ESTIMATE — Read the sketch before clearing it for the next window.
	est := e.card.Estimate()
	// SCOPE — The batch registry length also counts system gauges.
	b.Cardinality = model.CardinalitySummary{
		Algorithm:         cardinality.AlgorithmID,
		HashName:          cardinality.HashAlgorithm,
		M:                 e.card.M(),
		Threshold:         est.Threshold,
		ObservedInputs:    est.Observed,
		Estimate:          est.Value,
		Status:            string(est.Status),
		LowConfidence:     est.LowConfidence,
		Occupied:          est.OccupiedRegisters,
		Promotions:        est.Promotions,
		ExactRegistrySize: len(e.registry),
		RejectedNewName:   e.win.RegistryFull,
	}

	// Persist (and evaluate alerts) before publishing.
	// CALLBACK — Attach alerts and attempt storage before publishing the seal.
	if err := e.opts.OnSeal(b); err != nil {
		e.totals.WindowsUnsaved++
		e.lastSealError = err.Error()
	} else {
		e.lastSealError = ""
	}
	// SEALED — This count advances even when the save failed.
	e.totals.WindowsSealed++
	e.lastSealed = b

	// Reset window state; evict names idle for too long. Deleting from a
	// map while ranging over it is allowed in Go.
	for name, s := range e.registry {
		// IDLE — Track consecutive empty windows for each registered name.
		if s.count == 0 {
			s.idleWindows++
		}
		s.resetWindow()
		// EVICT — Free a user slot when that series has stayed idle long enough.
		if !s.system && s.idleWindows >= e.opts.IdleEvictWindows {
			delete(e.registry, name)
			e.userCount--
			e.totals.Evicted++
		}
	}
	// RESET — The next estimate covers a new set of dequeued names.
	e.card.Reset()
	e.win = model.IngestSummary{}
	// NEXT — Start a fresh sequence at this seal's end time.
	e.seq++
	e.windowStart = end
	e.publish()
}

// publish builds and atomically stores a new immutable Snapshot.
func (e *Engine) publish() {
	// SNAPSHOT — Build a new object so readers can keep using the old one.
	snap := &Snapshot{
		// SLOTS — The live capacity display counts only user names.
		GeneratedUTC:          e.opts.Now().UTC(),
		SessionID:             e.session,
		CurrentWindowStartUTC: e.windowStart.UTC(),
		WindowSeconds:         e.opts.Window.Seconds(),
		Metrics:               make([]LiveMetric, 0, len(e.registry)),
		RegistrySize:          e.userCount,
		RegistryCap:           e.opts.MaxActiveMetrics,
		LastSealed:            e.lastSealed,
		LastSealError:         e.lastSealError,
		Totals:                e.totals,
	}
	for name, s := range e.registry {
		lm := LiveMetric{Name: name, Type: s.typ.String(), Unit: unitFor(s.typ), System: s.system, Latest: s.latest}
		// MISSING — Leave observation time absent until a value was accepted.
		if !s.lastObserved.IsZero() {
			lm.LastObservedUTC = ptr(s.lastObserved.UTC())
		}
		if s.latestWindowID != "" {
			lm.LatestWindowID = ptr(s.latestWindowID)
		}
		snap.Metrics = append(snap.Metrics, lm)
	}
	sort.Slice(snap.Metrics, func(i, j int) bool { return snap.Metrics[i].Name < snap.Metrics[j].Name })
	// PUBLISH — Swap the pointer only after the snapshot is complete.
	e.snap.Store(snap)
}
