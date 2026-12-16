// Command pulsemetrics is the collector daemon: a foreground, long-running
// process that runs without the GUI.
//
// Wiring (plan section 2):
//
//	UDP receiver ─┐
//	              ├─> bounded queue ─> engine ─OnSeal─> alerts ─> PulseStore
//	system monitor┘                      │
//	                                     └─ Snapshot ─> HTTP API ─> Streamlit
//
// Shutdown order on Ctrl+C / SIGTERM (plan section 11):
//  1. stop the monitor and wait for it (it sends on the queue, so it must
//     stop before the queue is closed — sending on a closed channel panics);
//  2. stop the receiver, which closes the queue;
//  3. the engine drains what was accepted, seals a final partial window and
//     persists it;
//  4. stop retention, close PulseStore (sync), stop the HTTP server.
//
// Steps 1–3 are bounded by shutdown_timeout_seconds; if the deadline passes
// the daemon logs that the final window may be unsaved and exits anyway.
//
// Usage: pulsemetrics [-config config.json]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"pulsemetrics/internal/aggregate"
	"pulsemetrics/internal/alerts"
	"pulsemetrics/internal/api"
	"pulsemetrics/internal/config"
	"pulsemetrics/internal/model"
	"pulsemetrics/internal/monitor"
	"pulsemetrics/internal/protocol"
	"pulsemetrics/internal/receiver"
	"pulsemetrics/internal/store"
)

// main parses flags, runs the daemon, and maps an error to exit code 1.
func main() {
	// STARTUP — Read -config once. An empty path selects built-in defaults.
	configPath := flag.String("config", "", "path to a JSON config file (defaults are used when empty)")
	flag.Parse()
	// EXIT — Only an error from run makes main report failure to the shell.
	if err := run(*configPath); err != nil {
		log.Printf("pulsemetrics: %v", err)
		os.Exit(1)
	}
}

// loadConfig returns the validated configuration.
func loadConfig(path string) (config.Config, error) {
	if path == "" {
		// DEFAULTS — Check the built-in values even when there is no JSON file.
		cfg := config.Default()
		return cfg, cfg.Validate()
	}
	return config.Load(path)
}

// run builds every component, runs until a signal, and shuts down in order.
func run(configPath string) error {
	// CONFIG — Reject bad settings before acquiring files or binding ports.
	cfg, err := loadConfig(configPath)
	if err != nil {
		return err
	}
	// CLOCK — The health endpoint measures uptime from this timestamp.
	started := time.Now()

	// PulseStore first: if the data directory is locked by another instance
	// or corrupt, stop before opening any network listener.
	// STORAGE — Open and recover history before accepting observations.
	st, err := store.Open(store.Options{
		// UNITS — Shift MiB by 20 bits to get the byte limit.
		Dir:       filepath.Join(cfg.DataDir, "store"),
		Retention: time.Duration(cfg.RetentionHours) * time.Hour,
		CapBytes:  int64(cfg.StorageCapMiB) << 20,
		Logf:      log.Printf,
	})
	if err != nil {
		return err
	}
	storeClosed := false
	// CLEANUP — On a later startup failure, release the store lock on return.
	defer func() {
		if !storeClosed {
			st.Close()
		}
	}()

	// Alert rules, then restore their state from stored transitions.
	// RULES — Load definitions from a separate JSON file beside the store.
	evaluator, err := alerts.Load(filepath.Join(cfg.DataDir, "rules.json"))
	if err != nil {
		return err
	}
	// REPLAY — Restore matching rule states from persisted transitions.
	if err := rehydrateAlerts(st, evaluator); err != nil {
		return err
	}

	// The bounded input queue shared by the receiver and the monitor.
	// QUEUE — Both producers share this bounded channel. The engine drains it.
	queue := make(chan protocol.Observation, cfg.QueueCapacity)
	// UDP — Bind now so an occupied port is reported during startup.
	recv, err := receiver.Listen(cfg.UDPAddr, queue)
	if err != nil {
		return err
	}

	var mon *monitor.Runner
	// OPTIONAL — A nil runner means monitoring was disabled by configuration.
	if cfg.MonitorEnabled {
		mon = monitor.New(time.Duration(cfg.MonitorIntervalSeconds) * time.Second)
	}

	// prevDrops is only touched inside OnSeal, i.e. by the engine goroutine.
	// STATE — Keep the previous cumulative count across seal callbacks.
	var prevDrops uint64
	// ENGINE — Pass limits and a callback into the single aggregation worker.
	engine, err := aggregate.New(aggregate.Options{
		Window:           cfg.Window(),
		MaxActiveMetrics: cfg.MaxActiveMetrics,
		IdleEvictWindows: cfg.RegistryIdleWindows,
		MaxTimerSamples:  cfg.MaxTimerSamplesPerWindow,
		TimerMode:        cfg.TimerMode,
		Epsilon:          cfg.QuantileEpsilon,
		CardinalityM:     cfg.CardinalityRegisters,
		HashSeed:         cfg.CardinalityHashSeed,
		SystemPrefix:     "system.",
		// OnSeal runs in the engine goroutine: add network-side totals,
		// evaluate alerts into the batch, then persist batch + transitions
		// together as one frame.
		// CALLBACK — The engine calls this synchronously for each completed batch.
		OnSeal: func(b *model.WindowBatch) error {
			rs := recv.Stats()
			// DROPS — Start with UDP losses at our queue, then include host gauge drops.
			b.Ingest.QueueDropsTotal = rs.QueueDrops
			if mon != nil {
				b.Ingest.QueueDropsTotal += mon.Status().QueueDrops
			}
			b.Ingest.DatagramsTotal = rs.DatagramsReceived
			// DELTA — Subtract the prior total to isolate this window's drops.
			b.Ingest.QueueDropsWindow = b.Ingest.QueueDropsTotal - prevDrops
			prevDrops = b.Ingest.QueueDropsTotal
			// ORDER — Attach alert transitions before serializing the same batch.
			evaluator.Evaluate(b)
			// RESULT — Propagate append failures so the engine can count unsaved windows.
			return st.Append(b)
		},
	})
	if err != nil {
		return err
	}

	// HTTP API. Bind before starting work so a busy port fails fast.
	// HTTP — Handlers read through these dependencies without owning the workers.
	handler := api.Handler(api.Deps{
		Engine: engine, Receiver: recv, Store: st, Alerts: evaluator, Config: cfg,
		// DEPTH — len(queue) is a momentary reading, not the configured capacity.
		QueueLen: func() int { return len(queue) }, BenchDir: cfg.BenchDir, StartedAt: started,
		Monitor: monitorStatus{mon},
	})
	// TIMEOUTS — Limit time spent reading a request or writing a response.
	httpSrv := &http.Server{
		Addr: cfg.HTTPAddr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second,
	}
	// SIGNAL — A single buffered error can arrive before main starts waiting.
	httpErr := make(chan error, 1)
	// GOROUTINE — Serve requests while metric collection continues.
	go func() {
		// EXIT — Ignore the expected error returned by a normal HTTP shutdown.
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErr <- err
		}
	}()

	log.Printf("pulsemetrics %s: udp %s, http %s, store %s, window %s, timer mode %s, session %s",
		api.Version, recv.Addr(), cfg.HTTPAddr, filepath.Join(cfg.DataDir, "store"), cfg.Window(), cfg.TimerMode, engine.SessionID())

	// Contexts: root ends on a signal; the monitor and receiver get their own
	// so they can be stopped one after the other.
	// SIGNAL — Interrupt or SIGTERM makes root.Done ready.
	root, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	// CONTROL — Separate contexts let us stop the monitor before the receiver.
	monCtx, stopMon := context.WithCancel(context.Background())
	recvCtx, stopRecv := context.WithCancel(context.Background())
	defer stopMon()
	defer stopRecv()

	// JOIN — The WaitGroup tracks the optional producer until it returns.
	var monWG sync.WaitGroup
	if mon != nil {
		// ORDER — Register the worker before launching it so Wait cannot miss it.
		monWG.Add(1)
		go func() {
			// DONE — Decrement the group even when the monitor exits early.
			defer monWG.Done()
			mon.Run(monCtx, func(o protocol.Observation) bool {
				// SUBMIT — Choose a ready send or report a drop immediately.
				select { // non-blocking, like the receiver
				case queue <- o:
					return true
				default:
					// FULL — The runner counts false results in its own drop total.
					return false
				}
			})
		}()
	}

	// RESULT — The receiver reports its exit through a one-slot channel.
	recvDone := make(chan error, 1)
	// PRODUCER — Read UDP on a separate goroutine until cancellation.
	go func() { recvDone <- recv.Run(recvCtx) }()

	// COMPLETION — Closing this channel signals completion without a payload.
	engineDone := make(chan struct{})
	go func() {
		// CONSUMER — Only this worker mutates the aggregation registry.
		engine.Run(queue)
		close(engineDone)
	}()

	// Retention once a minute, in its own goroutine; the store's lock makes
	// it safe alongside Append.
	// RETENTION — Manage disk space independently of packet arrival.
	retCtx, stopRet := context.WithCancel(context.Background())
	var retWG sync.WaitGroup
	retWG.Add(1)
	go func() {
		defer retWG.Done()
		// TIMER — Check once immediately and then on each minute tick.
		t := time.NewTicker(time.Minute)
		// TIMER — Stop t when this worker returns.
		defer t.Stop()
		for {
			// LIMIT — A full active segment is reported in store status.
			if err := st.EnforceRetention(time.Now().UTC()); err != nil && !errors.Is(err, store.ErrStorageFull) {
				log.Printf("pulsemetrics: retention: %v", err)
			}
			select {
			// CANCEL — Leave the loop so retWG.Wait can finish.
			case <-retCtx.Done():
				return
			case <-t.C:
			}
		}
	}()

	// Wait for a signal or a fatal HTTP error.
	var runErr error
	// WAIT — Either an OS signal or an HTTP failure starts cleanup.
	select {
	case <-root.Done():
		log.Printf("pulsemetrics: shutting down")
	case err := <-httpErr:
		runErr = fmt.Errorf("http server: %w", err)
	}
	stopSignals() // a second Ctrl+C now kills the process immediately

	// DEADLINE — The engine wait below can time out before the final save.
	deadline := time.After(time.Duration(cfg.ShutdownTimeoutSeconds) * time.Second)

	// 1. Monitor, 2. receiver (closes queue), 3. engine drains and seals.
	// STOP — Cancel host sampling before the receiver can close the queue.
	stopMon()
	// JOIN — Wait for the last possible monitor send to finish.
	monWG.Wait()
	// UNBLOCK — The receiver closes its socket to wake a blocked ReadFrom.
	stopRecv()
	// WAIT — Run returns after its deferred queue close has executed.
	if err := <-recvDone; err != nil {
		log.Printf("pulsemetrics: receiver: %v", err)
	}
	select {
	// DRAIN — Completion means the final partial seal was attempted.
	case <-engineDone:
		snap := engine.Snapshot()
		// CHECK — A completed seal can still have a storage error.
		if snap.LastSealError != "" {
			log.Printf("pulsemetrics: WARNING final window not saved: %s", snap.LastSealError)
		} else if snap.LastSealed != nil {
			log.Printf("pulsemetrics: final partial window %s saved", snap.LastSealed.ID)
		}
	// TIMEOUT — Pending observations may be lost on this path.
	case <-deadline:
		log.Printf("pulsemetrics: WARNING shutdown deadline reached; queued observations and the final window may be unsaved (queue length %d)", len(queue))
	}

	// 4. Retention, store, HTTP.
	// CLEANUP — Stop retention before closing files it might use.
	stopRet()
	retWG.Wait()
	// CLOSE — Sync the active segment and release the process lock.
	if err := st.Close(); err != nil {
		log.Printf("pulsemetrics: closing store: %v", err)
	}
	storeClosed = true
	// HTTP — Give outstanding HTTP requests a separate three-second deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx) // best effort; process is exiting

	log.Printf("pulsemetrics: stopped; receiver %+v", recv.Stats())
	return runErr
}

// rehydrateAlerts pages through stored alert transitions (oldest first) and
// restores rule states, so a restart does not forget an active breach.
func rehydrateAlerts(st *store.Store, ev *alerts.Evaluator) error {
	var all []model.AlertTransition
	cursor := ""
	for {
		// HISTORY — Read one page of frames that contain alert transitions.
		res, err := st.Scan(store.Filter{AlertsOnly: true, Cursor: cursor})
		if err != nil {
			return fmt.Errorf("rehydrate alerts: %w", err)
		}
		for _, r := range res.Records {
			// COLLECT — Preserve append order so newer transitions win during replay.
			all = append(all, r.Batch.Alerts...)
		}
		// END — An empty next cursor means there are no more pages.
		if res.Next == "" {
			break
		}
		cursor = res.Next
	}
	// RESTORE — Apply transitions only to matching rule definitions.
	ev.Rehydrate(all)
	return nil
}

// monitorStatus adapts a possibly-nil runner to the API's interface.
type monitorStatus struct{ r *monitor.Runner }

// Status reports "disabled" when monitoring is off.
func (m monitorStatus) Status() monitor.Status {
	// DISABLED — Return a status even when no monitor was constructed.
	if m.r == nil {
		return monitor.Status{Enabled: false, Platform: "disabled"}
	}
	return m.r.Status()
}
