// Live UDP integration tests for the receiver and the Go client. These open
// real loopback sockets on OS-chosen ports, so they are kept apart from the
// pure parser unit tests. Skip them with: go test -short ./...
package receiver

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"pulsemetrics/client"
	"pulsemetrics/internal/protocol"
)

// waitTimeout bounds every wait in these tests, so a lost loopback datagram
// fails a test instead of hanging it.
const waitTimeout = 3 * time.Second

// startReceiver binds a receiver on a free loopback port with a queue of
// the given capacity, runs it in the background, and registers cleanup that
// cancels it and checks Run returned nil. It returns the receiver and the
// queue the test reads from.
func startReceiver(t *testing.T, queueCap int) (*Receiver, chan protocol.Observation) {
	// TEST — Attribute failures to the test that called this helper.
	t.Helper()
	// COVERAGE — Short mode omits this longer check.
	if testing.Short() {
		t.Skip("live UDP test skipped in -short mode")
	}

	queue := make(chan protocol.Observation, queueCap)
	// ISOLATION — Port zero lets the OS choose a free loopback port.
	r, err := Listen("127.0.0.1:0", queue)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	// CONTROL — Cancel the receiver without relying on a process-wide signal.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	// CLEANUP — Enforce a bounded wait for the goroutine to return.
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run returned %v, want nil", err)
			}
		case <-time.After(waitTimeout):
			t.Error("Run did not return after cancel")
		}
	})
	return r, queue
}

// waitFor polls cond until it is true or the timeout expires. UDP delivery
// on loopback is fast but asynchronous, so counters need a moment.
func waitFor(t *testing.T, what string, cond func() bool) {
	// TEST — Attribute failures to the test that called this helper.
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestClientToReceiver: the release-checklist fixture sent through the real
// Go client arrives as the same observations, in order, in one datagram.
func TestClientToReceiver(t *testing.T) {
	r, queue := startReceiver(t, 64)

	c, err := client.Dial(r.Addr().String())
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	// CLEANUP — Close c even when a later operation returns an error.
	defer c.Close()

	want := []protocol.Observation{
		{Name: "requests", Type: protocol.TypeCounter, Delta: 1},
		{Name: "requests", Type: protocol.TypeCounter, Delta: 5},
		{Name: "requests", Type: protocol.TypeCounter, Delta: 2},
		{Name: "temp", Type: protocol.TypeGauge, Value: 30},
		{Name: "temp", Type: protocol.TypeGauge, Value: 75},
		{Name: "temp", Type: protocol.TypeGauge, Value: 45},
		{Name: "lat", Type: protocol.TypeTimer, Value: 20},
		{Name: "lat", Type: protocol.TypeTimer, Value: 300},
	}
	for _, o := range want {
		if err := c.Send(o); err != nil {
			t.Fatalf("send %+v: %v", o, err)
		}
	}
	if err := c.Flush(); err != nil {
		t.Fatal(err)
	}

	for i, w := range want {
		select {
		case got := <-queue:
			if got != w {
				t.Errorf("observation %d: got %+v, want %+v", i, got, w)
			}
		case <-time.After(waitTimeout):
			t.Fatalf("observation %d never arrived", i)
		}
	}

	s := r.Stats()
	if s.DatagramsReceived != 1 || s.ObservationsQueued != uint64(len(want)) || s.QueueDrops != 0 {
		t.Errorf("stats = %+v, want 1 datagram, %d queued, 0 drops", s, len(want))
	}
}

// TestClientSplitsDatagrams: more lines than fit in 1,400 bytes are split
// across several datagrams and none is lost or rejected as too large.
func TestClientSplitsDatagrams(t *testing.T) {
	r, queue := startReceiver(t, 1024)

	c, err := client.Dial(r.Addr().String())
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	// CLEANUP — Close c even when a later operation returns an error.
	defer c.Close()

	// Each line is ~"metric.with.a.longish.name:1|c" (31 bytes + newline), so
	// 300 of them need about 7 datagrams.
	const n = 300
	for i := 0; i < n; i++ {
		if err := c.Count("metric.with.a.longish.name", 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Flush(); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "all observations queued", func() bool { return r.Stats().ObservationsQueued == n })
	s := r.Stats()
	if s.DatagramsReceived < 2 {
		t.Errorf("expected several datagrams, got %d", s.DatagramsReceived)
	}
	if s.Rejections["datagram_too_large"] != 0 {
		t.Errorf("client produced oversized datagrams: %+v", s.Rejections)
	}
	if len(queue) != n {
		t.Errorf("queue holds %d, want %d", len(queue), n)
	}
}

// TestRejectionsAreCounted: malformed and oversized raw datagrams are
// counted by reason and never reach the queue, while a valid line in the
// same datagram as a bad one still does.
func TestRejectionsAreCounted(t *testing.T) {
	r, queue := startReceiver(t, 16)

	conn, err := net.Dial("udp", r.Addr().String())
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	// CLEANUP — Close conn even when a later operation returns an error.
	defer conn.Close()

	payloads := []string{
		"ok:1|c\nbroken\nx:1|c|@0.5",                     // 1 accepted, malformed, unsupported feature
		strings.Repeat("a", protocol.MaxDatagramBytes+1), // oversized
		"x:-1|ms", // negative timer
	}
	for _, p := range payloads {
		if _, err := conn.Write([]byte(p)); err != nil {
			t.Fatal(err)
		}
	}

	waitFor(t, "three datagrams", func() bool { return r.Stats().DatagramsReceived == 3 })
	s := r.Stats()
	for reason, want := range map[string]uint64{
		"malformed_line":      1,
		"unsupported_feature": 1,
		"datagram_too_large":  1,
		"negative_value":      1,
	} {
		if s.Rejections[reason] != want {
			t.Errorf("rejections[%s] = %d, want %d", reason, s.Rejections[reason], want)
		}
	}
	if s.ObservationsQueued != 1 || len(queue) != 1 {
		t.Errorf("queued=%d len(queue)=%d, want exactly the one valid line", s.ObservationsQueued, len(queue))
	}
}

// TestQueueFullDropsAndCounts: when the engine is not reading and the queue
// is full, extra observations are dropped and counted, and the receiver
// keeps reading instead of blocking.
func TestQueueFullDropsAndCounts(t *testing.T) {
	r, queue := startReceiver(t, 2) // nobody reads this queue during the test

	conn, err := net.Dial("udp", r.Addr().String())
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	// CLEANUP — Close conn even when a later operation returns an error.
	defer conn.Close()

	// OVERLOAD — Five valid lines compete for two slots with no consumer.
	if _, err := conn.Write([]byte("a:1|c\nb:1|c\nc:1|c\nd:1|c\ne:1|c")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "five parsed", func() bool { return r.Stats().ObservationsParsed == 5 })

	// A second datagram proves the receiver was not blocked by the full queue.
	if _, err := conn.Write([]byte("f:1|c")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "sixth parsed", func() bool { return r.Stats().ObservationsParsed == 6 })

	// TOTAL — Six valid arrivals leave two queued and four dropped.
	s := r.Stats()
	if s.ObservationsQueued != 2 || s.QueueDrops != 4 {
		t.Errorf("queued=%d drops=%d, want 2 and 4", s.ObservationsQueued, s.QueueDrops)
	}
	if s.ObservationsQueued+s.QueueDrops != s.ObservationsParsed {
		t.Errorf("parsed (%d) != queued + drops", s.ObservationsParsed)
	}
	if len(queue) != 2 {
		t.Errorf("queue length %d, want 2", len(queue))
	}
}

// TestShutdownClosesQueue: cancelling the context makes Run return and
// close the queue, after which the engine can drain what is left.
func TestShutdownClosesQueue(t *testing.T) {
	// COVERAGE — Short mode omits this longer check.
	if testing.Short() {
		t.Skip("live UDP test skipped in -short mode")
	}
	queue := make(chan protocol.Observation, 4)
	r, err := Listen("127.0.0.1:0", queue)
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(waitTimeout):
		t.Fatal("Run did not stop")
	}

	// Receiving from a closed, empty channel returns immediately with ok=false.
	if _, ok := <-queue; ok {
		t.Error("queue still open after shutdown")
	}
}

// TestListenRequiresBufferedQueue: an unbuffered channel is not a bounded
// queue and would make every send a drop, so Listen refuses it.
func TestListenRequiresBufferedQueue(t *testing.T) {
	if _, err := Listen("127.0.0.1:0", make(chan protocol.Observation)); err == nil {
		t.Error("expected an error for an unbuffered channel")
	}
}
