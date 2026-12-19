// Package protocol parses and validates the PulseMetrics V3 subset of the
// StatsD line format, and formats observations for senders.
//
// Pipeline position: the UDP receiver hands each datagram's bytes to
// ParseDatagram; accepted Observations go to the bounded engine queue, and
// every rejected line is counted by its Reason. The Go client uses
// AppendLine so that senders and the daemon share one definition of valid.
//
// This file holds the shared types and limits; parse.go and format.go hold
// the logic.
package protocol

// Wire-format limits from plan section 3. They are part of the contract:
// changing them changes what senders may send.
const (
	// MaxDatagramBytes is the largest UDP payload the daemon accepts.
	// 1,400 bytes stays under a typical 1,500-byte Ethernet MTU after IP and
	// UDP headers, so a valid datagram is not fragmented on the network.
	MaxDatagramBytes = 1400

	// MaxNameLength is the longest metric name, in ASCII characters (bytes).
	MaxNameLength = 80

	// MaxValueLength bounds the value text, so a line such as
	// "x:000...0001|c" cannot make the parser scan thousands of digits.
	MaxValueLength = 32

	// MaxMagnitude is the largest absolute gauge or timer value accepted.
	// It keeps window sums far from float64 overflow: even 100,000 timer
	// samples of 1e12 ms sum to 1e17, well below the ~1.8e308 limit.
	MaxMagnitude = 1e12

	// MaxCounterDelta is the largest single counter increment. Values up to
	// 1e12 are exact in both uint64 and float64 (float64 is exact up to 2^53).
	MaxCounterDelta uint64 = 1_000_000_000_000
)

// MetricType says how the engine aggregates a metric. The zero value is
// deliberately invalid so an uninitialised Observation is never mistaken
// for a counter.
type MetricType uint8

const (
	TypeInvalid MetricType = iota // zero value; never produced by the parser
	TypeCounter                   // wire suffix "c": nonnegative integer delta
	TypeGauge                     // wire suffix "g": absolute signed reading
	TypeTimer                     // wire suffix "ms": nonnegative milliseconds
)

// String returns the lower-case name used in logs and JSON.
// LABEL — Convert the internal type number into a readable metric type.
func (t MetricType) String() string {
	switch t {
	case TypeCounter:
		return "counter"
	case TypeGauge:
		return "gauge"
	case TypeTimer:
		return "timer"
	default:
		return "invalid"
	}
}

// wireSuffix returns the text after "|" for this type, or "" if invalid.
// WIRE — Encode the type as the suffix after the vertical bar.
func (t MetricType) wireSuffix() string {
	switch t {
	case TypeCounter:
		return "c"
	case TypeGauge:
		return "g"
	case TypeTimer:
		return "ms"
	default:
		return ""
	}
}

// Observation is one accepted measurement. It is a plain value: the
// receiver copies it into the queue and nothing else holds a reference,
// so no synchronisation is needed when the engine reads it.
type Observation struct {
	// Name is the case-sensitive metric name. The parser copies it out of
	// the datagram buffer, so it stays valid after the buffer is reused.
	Name string

	// Type selects which of the fields below is meaningful.
	Type MetricType

	// Delta is the counter increment. Only set when Type == TypeCounter.
	// Kept as an integer so the engine can use checked uint64 addition.
	Delta uint64

	// Value is the gauge reading or timer duration in milliseconds.
	// Only set for TypeGauge and TypeTimer. Always finite.
	Value float64

	// Internal is true only for observations created inside the daemon by
	// the system monitor. The UDP parser never sets it, so an external
	// sender cannot claim to be internal telemetry just by choosing a name.
	// The engine uses it to decide whether a "system." name is genuine.
	Internal bool
}

// Reason classifies why a datagram or line was rejected. Each reason has
// its own counter in the receiver so overload and bad input stay visible.
type Reason uint8

const (
	ReasonDatagramTooLarge   Reason = iota // payload > MaxDatagramBytes; whole datagram rejected
	ReasonEmptyDatagram                    // zero-byte payload
	ReasonEmptyLine                        // blank line between two metrics
	ReasonMalformedLine                    // missing ':' or '|' separators
	ReasonInvalidName                      // empty name or a character outside [A-Za-z0-9_.-]
	ReasonNameTooLong                      // name longer than MaxNameLength
	ReasonUnsupportedType                  // suffix other than c, g, ms
	ReasonUnsupportedFeature               // sample rates, tags, relative gauges
	ReasonInvalidValue                     // not a plain finite decimal
	ReasonNegativeValue                    // negative counter or timer
	ReasonNonIntegerCounter                // counter with a fractional part
	ReasonValueOutOfRange                  // magnitude above the limits
	reasonCount                            // number of reasons; keep last
)

// NumReasons is the number of distinct rejection reasons. Callers size
// counter arrays with it: var counts [protocol.NumReasons]uint64.
const NumReasons = int(reasonCount)

// reasonNames maps each Reason to the stable snake_case label used in the
// HTTP API and logs. Labels must not change once published.
var reasonNames = [NumReasons]string{
	ReasonDatagramTooLarge:   "datagram_too_large",
	ReasonEmptyDatagram:      "empty_datagram",
	ReasonEmptyLine:          "empty_line",
	ReasonMalformedLine:      "malformed_line",
	ReasonInvalidName:        "invalid_name",
	ReasonNameTooLong:        "name_too_long",
	ReasonUnsupportedType:    "unsupported_type",
	ReasonUnsupportedFeature: "unsupported_feature",
	ReasonInvalidValue:       "invalid_value",
	ReasonNegativeValue:      "negative_value",
	ReasonNonIntegerCounter:  "non_integer_counter",
	ReasonValueOutOfRange:    "value_out_of_range",
}

// String returns the stable label for r.
// REASON — The health endpoint uses stable labels for rejection counters.
func (r Reason) String() string {
	if int(r) < NumReasons {
		return reasonNames[r]
	}
	return "unknown"
}

// Rejection records one rejected line of a datagram.
type Rejection struct {
	// Line is the 1-based line number inside the datagram; 0 means the
	// whole datagram was rejected (too large or empty).
	Line   int
	Reason Reason
}
