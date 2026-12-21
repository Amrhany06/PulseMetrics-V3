// Package receiver reads StatsD-style UDP datagrams, validates them with
// the protocol package, and offers accepted observations to the engine's
// bounded queue without ever blocking.
//
// Pipeline position (plan section 2):
//
//	sender --UDP--> Receiver --chan Observation (bounded)--> engine (Stage 2)
//
// Ownership and lifetime:
//   - The Receiver and optional monitor both send on the output channel.
//     The Receiver closes it after the monitor stops. The engine therefore
//     knows "channel closed" means "no more input, drain and seal".
//   - All counters are atomic, so the HTTP health handler can read Stats()
//     from another goroutine while Run is updating them.
//
// Loss accounting (plan section 3, "Concurrency and overload"): we count
// datagrams that reached this socket, lines parsed, lines rejected by
// reason, and observations dropped because the queue was full. Datagrams
// lost in the kernel or network never reach us and are NOT counted; the
// API must present them as unknown, never as zero loss.
package receiver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"

	"pulsemetrics/internal/protocol"
)

// readBufferBytes is the size of the socket read buffer. It is much larger
// than protocol.MaxDatagramBytes on purpose: with a 1,400-byte buffer an
// oversized datagram would be silently truncated on Linux (and fail with
// WSAEMSGSIZE on Windows), so we could not tell it apart from a valid one.
// 65,535 bytes holds any IPv4 UDP payload, so we always see the real size
// and can reject it with ReasonDatagramTooLarge.
const readBufferBytes = 65535

// Stats is a point-in-time copy of the receiver's counters. It is a plain
// value, safe to pass around and encode as JSON.
type Stats struct {
	// DatagramsReceived counts every datagram read from the socket,
	// including the ones later rejected.
	DatagramsReceived uint64 `json:"datagrams_received"`

	// ObservationsParsed counts lines that passed validation.
	ObservationsParsed uint64 `json:"observations_parsed"`

	// ObservationsQueued counts parsed observations handed to the engine.
	ObservationsQueued uint64 `json:"observations_queued"`

	// QueueDrops counts parsed observations discarded because the queue was
	// full. Always equal to ObservationsParsed - ObservationsQueued.
	QueueDrops uint64 `json:"queue_drops"`

	// ReadErrors counts socket read errors that did not stop the receiver
	// (for example, Windows reports an ICMP "port unreachable" reply as a
	// read error on UDP sockets).
	ReadErrors uint64 `json:"read_errors"`

	// Rejections counts refused lines (or whole datagrams) per reason
	// label, for example "malformed_line": 3. Reasons with zero are kept,
	// so the API always returns the full, stable set of keys.
	Rejections map[string]uint64 `json:"rejections"`

	// RejectedTotal is the sum of all Rejections values.
	RejectedTotal uint64 `json:"rejected_total"`
}

// Receiver owns one UDP socket. Create it with Listen, then call Run once.
type Receiver struct {
	conn net.PacketConn
	out  chan<- protocol.Observation

	// Counters written only by the Run goroutine and read by Stats from any
	// goroutine. atomic.Uint64 makes each read and write indivisible, which
	// is enough here because no invariant spans two counters at once.
	datagrams  atomic.Uint64
	parsed     atomic.Uint64
	queued     atomic.Uint64
	drops      atomic.Uint64
	readErrors atomic.Uint64
	rejections [protocol.NumReasons]atomic.Uint64
}

// Listen binds the UDP socket immediately, so a "port already in use"
// error is reported at startup rather than later inside Run. Accepted
// observations will be offered to out, which must be a buffered channel:
// its capacity is the bounded input queue of plan section 2.
func Listen(addr string, out chan<- protocol.Observation) (*Receiver, error) {
	// BOUND — Reject nil and unbuffered output channels at startup.
	if cap(out) == 0 {
		return nil, errors.New("receiver: output channel must be buffered (it is the bounded queue)")
	}
	// BIND — Ask the OS for a UDP socket at this local address.
	conn, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("receiver: listen on %s: %w", addr, err)
	}
	// WIRING — Keep the socket and send-only channel together.
	return &Receiver{conn: conn, out: out}, nil
}

// Addr returns the bound local address. Useful when Listen was given port 0
// (tests) and the OS picked a free port.
func (r *Receiver) Addr() net.Addr { return r.conn.LocalAddr() }

// Run reads datagrams until ctx is cancelled, then closes the socket and
// the output channel and returns nil. It must be called exactly once.
//
// Shutdown order matters: closing the socket is the only way to unblock a
// goroutine waiting in ReadFrom, so a small helper goroutine closes it when
// ctx is done. After the read loop sees net.ErrClosed it closes the output
// channel, which tells the engine that no further observations will arrive.
func (r *Receiver) Run(ctx context.Context) error {
	// stopped is closed when Run returns, so the helper goroutine below
	// always exits, even if ctx is never cancelled.
	stopped := make(chan struct{})
	defer close(stopped)
	// HELPER — Wait for cancellation without blocking the packet reader.
	go func() {
		select {
		// CANCEL — Closing the socket makes ReadFrom return.
		case <-ctx.Done():
			// Unblocks ReadFrom, which then returns net.ErrClosed.
			_ = r.conn.Close() // a second Close (below) returns an error we do not need
		// EXIT — If Run finished first, the helper has no more work to do.
		case <-stopped:
		}
	}()
	defer r.conn.Close()

	// The receiver owns closure. The daemon stops the monitor first.
	// Wait for other producers before closing to avoid a send on a closed channel.
	defer close(r.out)

	// REUSE — Allocate one read buffer outside the packet loop.
	buf := make([]byte, readBufferBytes)
	for {
		// BLOCK — Wait for one packet. The sender address is deliberately ignored.
		n, _, err := r.conn.ReadFrom(buf)
		if err != nil {
			// SHUTDOWN — A deliberately closed socket is a normal exit.
			if errors.Is(err, net.ErrClosed) {
				return nil // normal shutdown
			}
			// Transient errors must not stop collection. Count and continue.
			// RETRY — Count the read failure and listen for the next packet.
			r.readErrors.Add(1)
			continue
		}
		// RECEIVED — A packet counts even if all its lines are invalid.
		r.datagrams.Add(1)
		// LENGTH — Pass only the bytes just received, excluding stale buffer data.
		r.handleDatagram(buf[:n])
	}
}

// handleDatagram parses one payload and offers each accepted observation to
// the queue. ParseDatagram copies names out of buf, so buf can be reused
// for the next read as soon as this returns.
func (r *Receiver) handleDatagram(payload []byte) {
	// VALIDATE — Split good observations from rejected lines or packets.
	accepted, rejected := protocol.ParseDatagram(payload)

	for _, rej := range rejected {
		// ATOMIC — Increment the counter for this specific reason.
		r.rejections[rej.Reason].Add(1)
	}

	for _, obs := range accepted {
		// PARSED — Count each valid line before attempting the send.
		r.parsed.Add(1)

		// Non-blocking send: if the engine is behind and the queue is full,
		// drop this observation and count it. Blocking here would stop us
		// reading the socket, and the kernel would then drop datagrams
		// silently, where nobody can count them.
		// OVERLOAD — Never wait for space in a full observation queue.
		select {
		case r.out <- obs:
			// QUEUED — This send succeeded, even if processing has not started yet.
			r.queued.Add(1)
		default:
			// DROP — Discard just this observation and keep reading.
			r.drops.Add(1)
		}
	}
}

// Stats returns a copy of the current counters. Safe to call from any
// goroutine, including while Run is active. Individual counters are each
// exact, but they are read one after another, so a snapshot taken during
// heavy traffic may be a few observations apart between fields.
func (r *Receiver) Stats() Stats {
	// SNAPSHOT — Each Load is atomic. Separate counters can change between loads.
	s := Stats{
		DatagramsReceived:  r.datagrams.Load(),
		ObservationsParsed: r.parsed.Load(),
		ObservationsQueued: r.queued.Load(),
		QueueDrops:         r.drops.Load(),
		ReadErrors:         r.readErrors.Load(),
		Rejections:         make(map[string]uint64, protocol.NumReasons),
	}
	for i := range r.rejections {
		// REASONS — Copy individual values and sum them for the health response.
		v := r.rejections[i].Load()
		s.Rejections[protocol.Reason(i).String()] = v
		s.RejectedTotal += v
	}
	return s
}
