// Command pulse-send sends test traffic to a PulseMetrics daemon. It has
// three modes:
//
//	fixture   the release-checklist values from plan section 11, sent once
//	          (counter 1,5,2; gauge 30,75,45; timer 20,40,60,80,300)
//	workload  a real instrumented workload: it repeatedly hashes a buffer
//	          with SHA-256 and reports the measured time per batch, an
//	          operation counter and the Go heap size. Nothing is simulated.
//	invalid   raw malformed and oversized datagrams, bypassing the client's
//	          validation, to demonstrate rejection counters
//	names     a high-cardinality burst: -count distinct names (each sent
//	          -repeat times), for the HyperTwoBits end-to-end demo. Most names
//	          exceed the 64-name registry and are rejected there, but the
//	          cardinality sketch sees them all.
//
// Examples:
//
//	pulse-send -mode fixture
//	pulse-send -mode workload -duration 30s -interval 100ms
//	pulse-send -mode invalid
//	pulse-send -mode names -count 5000 -repeat 3
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"runtime"
	"strings"
	"time"

	"pulsemetrics/client"
	"pulsemetrics/internal/protocol"
)

// main parses flags and dispatches to the selected mode.
func main() {
	// CLI — The sender is a separate process with its own destination flag.
	addr := flag.String("addr", "127.0.0.1:8125", "daemon UDP address")
	mode := flag.String("mode", "fixture", "fixture | workload | invalid")
	duration := flag.Duration("duration", 20*time.Second, "workload: how long to run")
	interval := flag.Duration("interval", 100*time.Millisecond, "workload: pause between batches")
	count := flag.Int("count", 5000, "names: number of distinct names")
	repeat := flag.Int("repeat", 3, "names: times each name is sent")
	flag.Parse()

	var err error
	switch *mode {
	case "fixture":
		err = sendFixture(*addr)
	case "workload":
		err = runWorkload(*addr, *duration, *interval)
	case "invalid":
		err = sendInvalid(*addr)
	case "names":
		err = sendNames(*addr, *count, *repeat)
	default:
		err = fmt.Errorf("unknown -mode %q (want fixture, workload, invalid or names)", *mode)
	}
	if err != nil {
		log.Printf("pulse-send: %v", err)
		os.Exit(1)
	}
}

// sendFixture sends the known values whose correct aggregates are listed in
// the release checklist, so Stage 2 output can be checked by hand:
// counter sum 8; gauge last 45 / min 30 / max 75 / mean 50;
// timer count 5 / mean 100 / P50 60 / max 300 (exact mode).
// All values go in one Flush, so they land in a single window.
func sendFixture(addr string) error {
	// FIXTURE — Use the same client API as an instrumented application.
	c, err := client.Dial(addr)
	if err != nil {
		return err
	}
	// CLEANUP — Close c even when a later operation returns an error.
	defer c.Close()

	for _, d := range []uint64{1, 5, 2} {
		// EVENTS — Three observations add up to eight requests in one window.
		if err := c.Count("requests", d); err != nil {
			return err
		}
	}
	for _, v := range []float64{30, 75, 45} {
		// GAUGE — The last value can differ from both the mean and the maximum.
		if err := c.Gauge("fixture.gauge", v); err != nil {
			return err
		}
	}
	for _, ms := range []float64{20, 40, 60, 80, 300} {
		// LATENCY — The 300 ms outlier changes the mean and upper percentiles.
		if err := c.Timing("fixture.latency_ms", ms); err != nil {
			return err
		}
	}
	// FLUSH — Submit pending lines without waiting for the buffer to fill.
	if err := c.Flush(); err != nil {
		return err
	}
	log.Printf("pulse-send: fixture sent to %s (11 observations, 1 datagram)", addr)
	return nil
}

// workloadBatch is the number of SHA-256 hashes timed as one measurement.
// The per-hash time of a 64 KiB buffer is a few tens of microseconds, so a
// batch keeps each timer value in the millisecond range the wire uses.
const workloadBatch = 50

// runWorkload measures genuine work and reports it until duration elapses.
// Each iteration sends:
//   - work.batch_ms  (timer): wall time of hashing workloadBatch buffers
//   - work.hashes    (counter): number of hashes completed
//   - runtime.heap_alloc_mib (gauge): bytes of live Go heap, in MiB
func runWorkload(addr string, duration, interval time.Duration) error {
	c, err := client.Dial(addr)
	if err != nil {
		return err
	}
	// CLEANUP — Close c even when a later operation returns an error.
	defer c.Close()

	buf := make([]byte, 64*1024)
	for i := range buf {
		buf[i] = byte(i) // deterministic content; the hash work is what matters
	}

	// TIME — Stop producing workload observations at the deadline.
	deadline := time.Now().Add(duration)
	batches := 0
	var mem runtime.MemStats
	for time.Now().Before(deadline) {
		start := time.Now()
		for i := 0; i < workloadBatch; i++ {
			// WORK — Hash real bytes so TimingSince measures actual computation.
			sum := sha256.Sum256(buf)
			buf[0] = sum[0] // feed the result back so the compiler cannot skip the work
		}
		// TIMER — Report time for the entire batch in milliseconds.
		if err := c.TimingSince("work.batch_ms", start); err != nil {
			return err
		}
		// COUNT — Report operations performed, independent of the duration.
		if err := c.Count("work.hashes", workloadBatch); err != nil {
			return err
		}

		// HEAP — Read this sender process's Go heap, separate from host RAM.
		runtime.ReadMemStats(&mem)
		if err := c.Gauge("runtime.heap_alloc_mib", float64(mem.HeapAlloc)/(1<<20)); err != nil {
			return err
		}

		// Flush every batch so measurements are not held back. A send error
		// (for example no daemon listening) is reported but does not stop the
		// workload: UDP loss is a normal, visible condition.
		// UDP — Flush each iteration so data does not sit in a partial buffer.
		if err := c.Flush(); err != nil {
			log.Printf("pulse-send: %v", err)
		}
		batches++
		time.Sleep(interval)
	}
	log.Printf("pulse-send: workload done, %d batches (%d hashes) sent to %s", batches, batches*workloadBatch, addr)
	return nil
}

// sendInvalid writes raw datagrams that the daemon must reject, one per
// rejection reason that can be produced over the network. The client
// package cannot send these because it validates first, so a plain UDP
// socket is used.
func sendInvalid(addr string) error {
	// RAW — Bypass client validation to exercise receiver rejection paths.
	conn, err := net.Dial("udp", addr)
	if err != nil {
		return err
	}
	// CLEANUP — Close conn even when a later operation returns an error.
	defer conn.Close()

	payloads := []struct{ label, data string }{
		{"datagram_too_large", strings.Repeat("x", protocol.MaxDatagramBytes+1)},
		{"empty_line", "a:1|c\n\nb:1|c"}, // the two valid lines are accepted
		{"malformed_line", "no-separator"},
		{"invalid_name", "bad name:1|c"},
		{"name_too_long", strings.Repeat("n", protocol.MaxNameLength+1) + ":1|c"},
		{"unsupported_type", "x:1|h"},
		{"unsupported_feature", "x:1|c|@0.5"},
		{"invalid_value", "x:NaN|g"},
		{"negative_value", "x:-1|c"},
		{"non_integer_counter", "x:1.5|c"},
		{"value_out_of_range", "x:1000000000001|c"},
	}
	for _, p := range payloads {
		// PACKET — Keep each malformed test case in its own datagram.
		if _, err := conn.Write([]byte(p.data)); err != nil {
			return fmt.Errorf("send %s: %w", p.label, err)
		}
	}
	// Note: an empty (zero-byte) datagram is also rejected by the daemon,
	// but some operating systems do not deliver zero-length UDP writes
	// reliably, so it is covered by unit tests instead of this demo.
	log.Printf("pulse-send: %d invalid datagrams sent to %s; expect one count per reason, plus 2 accepted lines", len(payloads), addr)
	return nil
}

// sendNames sends count distinct counter names, each repeat times, in
// round-robin order (so repeats are spread out, not adjacent). It paces
// itself after every datagram-sized batch so the burst does not overflow
// the daemon's queue or the OS socket buffer; any loss that still happens
// is visible in /health. The number actually dequeued by the engine is in
// the window's cardinality.observed_inputs, which is what to compare with.
func sendNames(addr string, count, repeat int) error {
	// INPUT — Both the number of names and repeat count must be positive.
	if count < 1 || repeat < 1 {
		return fmt.Errorf("count and repeat must be positive")
	}
	c, err := client.Dial(addr)
	if err != nil {
		return err
	}
	// CLEANUP — Close c even when a later operation returns an error.
	defer c.Close()

	sent := 0
	for r := 0; r < repeat; r++ {
		for i := 0; i < count; i++ {
			// NAMES — Repeating an index generates the same metric name again.
			if err := c.Count(fmt.Sprintf("demo.name_%06d", i), 1); err != nil {
				return err
			}
			sent++
			// BATCH — Send groups of lines while generating many distinct names.
			if sent%40 == 0 { // ~40 lines fill one 1,400-byte datagram
				if err := c.Flush(); err != nil {
					log.Printf("pulse-send: %v", err)
				}
				time.Sleep(200 * time.Microsecond)
			}
		}
	}
	// FINAL — Send any remaining names after the last complete group.
	if err := c.Flush(); err != nil {
		return err
	}
	log.Printf("pulse-send: sent %d observations of %d distinct names to %s", sent, count, addr)
	return nil
}
