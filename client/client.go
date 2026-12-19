// Package client is the Go client library for sending measurements to a
// PulseMetrics daemon over UDP.
//
// Pipeline position: application code -> Client -> UDP :8125 -> receiver.
//
// The client validates every observation with the same rules as the daemon
// (protocol.AppendLine), so mistakes such as a space in a name are returned
// as errors to the caller instead of being silently rejected by the server.
//
// Batching: calls are buffered and packed into datagrams of at most
// protocol.MaxDatagramBytes, newline-separated. A datagram is sent when the
// next line would not fit, or when Flush or Close is called. Call Flush
// regularly (for example once per loop iteration) so data is not held back.
//
// Delivery: UDP gives no guarantee. A nil error from Flush means the
// operating system accepted the datagram, not that the daemon received it.
package client

import (
	"fmt"
	"net"
	"sync"
	"time"

	"pulsemetrics/internal/protocol"
)

// Client sends observations to one daemon address. It is safe for
// concurrent use: mu protects buf, so several goroutines can record
// measurements on one Client.
type Client struct {
	conn net.Conn

	mu  sync.Mutex // protects buf
	buf []byte     // pending lines, newline-separated, never > MaxDatagramBytes
}

// Dial creates a client for a daemon address such as "127.0.0.1:8125".
// For UDP, Dial only records the destination; it does not check that a
// daemon is listening.
func Dial(addr string) (*Client, error) {
	// SOCKET — Choose the remote UDP address. No delivery handshake occurs.
	conn, err := net.Dial("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("client: dial %s: %w", addr, err)
	}
	// BUFFER — Reserve packet space once and start with zero bytes used.
	return &Client{conn: conn, buf: make([]byte, 0, protocol.MaxDatagramBytes)}, nil
}

// Count records a counter increment (wire type "c").
func (c *Client) Count(name string, delta uint64) error {
	// COUNTER — Delta counts events represented by this observation.
	return c.Send(protocol.Observation{Name: name, Type: protocol.TypeCounter, Delta: delta})
}

// Gauge records an absolute reading (wire type "g").
func (c *Client) Gauge(name string, value float64) error {
	// GAUGE — A gauge sends the current reading as a floating-point value.
	return c.Send(protocol.Observation{Name: name, Type: protocol.TypeGauge, Value: value})
}

// Timing records a duration in milliseconds (wire type "ms").
func (c *Client) Timing(name string, ms float64) error {
	// TIMER — Durations on the wire use milliseconds.
	return c.Send(protocol.Observation{Name: name, Type: protocol.TypeTimer, Value: ms})
}

// TimingSince records the time elapsed since start, in milliseconds.
// time.Since uses Go's monotonic clock, so a wall-clock change during the
// measured work does not distort the result.
func (c *Client) TimingSince(name string, start time.Time) error {
	// UNITS — Divide elapsed time by one millisecond to keep fractional values.
	return c.Timing(name, float64(time.Since(start))/float64(time.Millisecond))
}

// Send validates o and adds it to the pending datagram, first sending the
// pending datagram if o would not fit. Invalid observations return an error
// wrapping protocol.ErrInvalidObservation and are not buffered.
func (c *Client) Send(o protocol.Observation) error {
	// Format outside the lock: it only touches the local slice.
	line, err := protocol.AppendLine(nil, o)
	if err != nil {
		return err
	}
	// LIMIT — A single line cannot span two datagrams.
	if len(line) > protocol.MaxDatagramBytes {
		// Cannot happen with today's limits (80-byte name + 32-byte value),
		// but guards against a future limit change producing unsendable data.
		return fmt.Errorf("client: line of %d bytes exceeds datagram limit", len(line))
	}

	// LOCK — Serialize changes to the shared packet buffer.
	c.mu.Lock()
	defer c.mu.Unlock()

	// Bytes needed: the line, plus one '\n' separator if the buffer already
	// holds a line.
	need := len(line)
	// SPACE — A separator is needed only after an existing line.
	if len(c.buf) > 0 {
		need++
	}
	// BATCH — Flush the current packet before the next line would overflow it.
	if len(c.buf)+need > protocol.MaxDatagramBytes {
		if err := c.flushLocked(); err != nil {
			return err
		}
	}

	if len(c.buf) > 0 {
		// SEPARATOR — A newline keeps two observations independently parseable.
		c.buf = append(c.buf, '\n')
	}
	c.buf = append(c.buf, line...)
	return nil
}

// Flush sends any pending lines as one datagram.
func (c *Client) Flush() error {
	// LOCK — Flush uses the same mutex as Send.
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flushLocked()
}

// flushLocked sends the buffer. The caller must hold c.mu. The buffer is
// cleared even if the write fails: resending later could deliver the same
// increments twice, and UDP data has no delivery promise anyway.
func (c *Client) flushLocked() error {
	// EMPTY — Avoid emitting a zero-byte UDP datagram.
	if len(c.buf) == 0 {
		return nil
	}
	// WRITE — Send all buffered lines in a single datagram.
	_, err := c.conn.Write(c.buf)
	c.buf = c.buf[:0]
	if err != nil {
		// On Linux a previous ICMP "port unreachable" (no daemon listening)
		// is reported here as "connection refused".
		return fmt.Errorf("client: send datagram: %w", err)
	}
	return nil
}

// Close flushes pending data and releases the socket. The flush error, if
// any, is returned in preference to the close error.
func (c *Client) Close() error {
	// CLOSE — Try to send pending bytes before releasing the socket.
	flushErr := c.Flush()
	closeErr := c.conn.Close()
	if flushErr != nil {
		return flushErr
	}
	return closeErr
}
