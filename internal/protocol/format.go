// Formatting of observations into wire lines, used by the Go client and the
// pulse-send tool.
//
// The formatter applies the same rules as the parser, so a sender finds out
// about a bad name or value immediately with an error, instead of the
// daemon silently counting a rejection that the sender never sees.
package protocol

import (
	"errors"
	"fmt"
	"math"
	"strconv"
)

// ErrInvalidObservation is wrapped by every AppendLine validation error, so
// callers can test for it with errors.Is.
var ErrInvalidObservation = errors.New("invalid observation")

// AppendLine appends the wire form of o (without a trailing newline) to dst
// and returns the extended slice. It returns dst unchanged and an error
// wrapping ErrInvalidObservation if o would be rejected by the daemon.
func AppendLine(dst []byte, o Observation) ([]byte, error) {
	// NAME — Apply the same name checks as the receiving parser.
	if reason, ok := validateName([]byte(o.Name)); !ok {
		return dst, fmt.Errorf("%w: name %q: %s", ErrInvalidObservation, o.Name, reason)
	}
	// NUMBER — Validate before appending bytes to the caller's slice.
	if reason, ok := validateNumber(o); !ok {
		return dst, fmt.Errorf("%w: %s %q: %s", ErrInvalidObservation, o.Type, o.Name, reason)
	}

	// Build the line in a local slice first, so that dst is untouched if
	// a future check ever needs to fail after writing has started.
	// FORMAT — Build the name and colon before writing the numeric value.
	line := append(dst, o.Name...)
	line = append(line, ':')
	// INTEGER — Preserve counter precision by avoiding floating-point conversion.
	if o.Type == TypeCounter {
		line = strconv.AppendUint(line, o.Delta, 10)
	} else {
		// 'f' with precision -1 gives the shortest decimal that parses back
		// to the same float64, and never uses exponent notation (which the
		// parser rejects). Example: 0.1 -> "0.1", 1e-7 -> "0.0000001".
		line = strconv.AppendFloat(line, o.Value, 'f', -1, 64)
	}
	// SUFFIX — The separator tells the parser where the type begins.
	line = append(line, '|')
	line = append(line, o.Type.wireSuffix()...)

	// The shortest decimal can still exceed the parser's value length limit
	// (for example a tiny gauge like 1e-30). Check the text actually written.
	valueStart := len(dst) + len(o.Name) + 1
	valueEnd := len(line) - len(o.Type.wireSuffix()) - 1
	// SIZE — A valid number must also fit the wire text limit.
	if valueEnd-valueStart > MaxValueLength {
		return dst, fmt.Errorf("%w: %s %q: value needs more than %d characters",
			ErrInvalidObservation, o.Type, o.Name, MaxValueLength)
	}
	return line, nil
}

// validateNumber applies the per-type value rules of parseValue to an
// in-memory Observation.
func validateNumber(o Observation) (Reason, bool) {
	switch o.Type {
	case TypeCounter:
		if o.Delta > MaxCounterDelta {
			return ReasonValueOutOfRange, false
		}
		return 0, true
	case TypeGauge, TypeTimer:
		// FLOAT — Reject NaN and infinity before formatting a gauge or timer.
		if math.IsNaN(o.Value) || math.IsInf(o.Value, 0) {
			return ReasonInvalidValue, false
		}
		// Signbit, not "< 0": negative zero would format as "-0", which the
		// parser rejects for timers, so it must be refused here as well.
		// TIME — Signbit also detects negative zero.
		if o.Type == TypeTimer && math.Signbit(o.Value) {
			return ReasonNegativeValue, false
		}
		if math.Abs(o.Value) > MaxMagnitude {
			return ReasonValueOutOfRange, false
		}
		return 0, true
	default:
		return ReasonUnsupportedType, false
	}
}
