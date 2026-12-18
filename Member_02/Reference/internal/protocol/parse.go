// Parsing and validation of incoming datagrams (plan section 3, "Wire format").
//
// Accepted grammar, one metric per line, lines separated by '\n':
//
//	line  = name ":" value "|" type
//	name  = 1*80 ( ALPHA / DIGIT / "_" / "." / "-" )
//	value = [ "-" ] 1*DIGIT [ "." 1*DIGIT ]      (sign only for gauges)
//	type  = "c" / "g" / "ms"
//
// Deliberately NOT accepted, each with its own Reason: sample rates
// ("|@0.1"), tags ("|#env:prod"), relative gauges ("+5|g"), exponents
// ("1e3"), "NaN"/"Inf", hex, and '\r'. A single trailing '\n' at the end of
// the datagram is allowed because many senders add one.
//
// Deviation from StatsD worth knowing for the defense: in StatsD a gauge
// written "-5|g" means "subtract 5". V3 has no relative gauges, so "-5|g"
// means the absolute reading -5. Only "+" is rejected as a relative gauge.
package protocol

import (
	"bytes"
	"math"
	"strconv"
)

// ParseDatagram splits one UDP payload into lines and validates each line
// independently: one bad line never discards the good lines next to it.
//
// It returns the accepted observations in datagram order and one Rejection
// per refused line. A datagram that is empty or larger than
// MaxDatagramBytes is refused as a whole, with Line 0, and is not split.
//
// The function does not keep a reference to data, so the caller may reuse
// its read buffer immediately afterwards.
func ParseDatagram(data []byte) ([]Observation, []Rejection) {
	// Whole-datagram checks come first so oversized input is never scanned.
	// PACKET — An empty UDP payload cannot contain a measurement.
	if len(data) == 0 {
		return nil, []Rejection{{Line: 0, Reason: ReasonEmptyDatagram}}
	}
	// LIMIT — Reject the whole packet before splitting it into lines.
	if len(data) > MaxDatagramBytes {
		return nil, []Rejection{{Line: 0, Reason: ReasonDatagramTooLarge}}
	}

	// Allow exactly one trailing newline; any further blank line is an error.
	data = bytes.TrimSuffix(data, []byte{'\n'})

	var accepted []Observation
	var rejected []Rejection

	// Walk the datagram line by line without allocating a slice of lines.
	// lineNo is 1-based to match how a person counts lines in a fixture.
	for lineNo := 1; ; lineNo++ {
		// SPLIT — Cut returns one line, the unused bytes and a separator flag.
		line, rest, more := bytes.Cut(data, []byte{'\n'})

		// PARSE — A bad line can coexist with good lines in the same packet.
		obs, reason, ok := parseLine(line)
		if ok {
			accepted = append(accepted, obs)
		} else {
			// REPORT — Keep the one-based line number with its rejection reason.
			rejected = append(rejected, Rejection{Line: lineNo, Reason: reason})
		}

		// END — Process the final line even when no newline follows it.
		if !more {
			break
		}
		data = rest
	}
	return accepted, rejected
}

// parseLine validates a single "name:value|type" line. On success it
// returns the observation and ok=true; otherwise it returns the first
// problem found as a Reason and ok=false.
//
// Checks run in a fixed order (structure, name, type, value) so that a given
// bad line always reports the same Reason, which keeps tests deterministic.
func parseLine(line []byte) (Observation, Reason, bool) {
	// EMPTY — A blank interior line is an individual rejection.
	if len(line) == 0 {
		return Observation{}, ReasonEmptyLine, false
	}

	// Structure: the name ends at the first ':'. Names cannot contain ':',
	// so the first one is always the separator.
	nameBytes, afterName, found := bytes.Cut(line, []byte{':'})
	if !found {
		return Observation{}, ReasonMalformedLine, false
	}

	// The value ends at the first '|'. Anything after a second '|' would be
	// a StatsD sample rate or tag block, which V3 does not support.
	valueBytes, typeBytes, found := bytes.Cut(afterName, []byte{'|'})
	if !found {
		return Observation{}, ReasonMalformedLine, false
	}
	// FORMAT — Extra suffix fields would require features outside this grammar.
	if bytes.IndexByte(typeBytes, '|') >= 0 {
		return Observation{}, ReasonUnsupportedFeature, false
	}

	// NAME — Validate bytes before allocating the accepted name string.
	if reason, ok := validateName(nameBytes); !ok {
		return Observation{}, reason, false
	}

	// TYPE — Translate c, g or ms into an internal metric type.
	typ, ok := parseType(typeBytes)
	if !ok {
		return Observation{}, ReasonUnsupportedType, false
	}

	obs := Observation{Type: typ}
	// POINTER — Fill the numeric fields of this same observation through &obs.
	if reason, ok := parseValue(valueBytes, &obs); !ok {
		return Observation{}, reason, false
	}

	// Copy the name out of the datagram buffer only after the line has
	// passed every check, so rejected lines cost no allocation.
	obs.Name = string(nameBytes)
	return obs, 0, true
}

// validateName enforces the length limit and the [A-Za-z0-9_.-] character
// set. Checking bytes, not runes, is correct because every allowed
// character is single-byte ASCII: any byte >= 0x80 (part of a multi-byte
// UTF-8 character) is simply an invalid character.
func validateName(name []byte) (Reason, bool) {
	// LENGTH — Bound name storage before scanning individual characters.
	if len(name) == 0 {
		return ReasonInvalidName, false
	}
	if len(name) > MaxNameLength {
		return ReasonNameTooLong, false
	}
	for _, b := range name {
		// ASCII — Reject on the first character outside the permitted set.
		if !isNameByte(b) {
			return ReasonInvalidName, false
		}
	}
	return 0, true
}

// isNameByte reports whether b may appear in a metric name.
func isNameByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '.' || b == '-'
}

// parseType maps the wire suffix to a MetricType. Matching is exact and
// case-sensitive: "C" or "MS" are unsupported, as are StatsD's "h", "s", "d".
func parseType(suffix []byte) (MetricType, bool) {
	switch string(suffix) { // the compiler does not allocate for this conversion
	case "c":
		return TypeCounter, true
	case "g":
		return TypeGauge, true
	case "ms":
		return TypeTimer, true
	default:
		return TypeInvalid, false
	}
}

// parseValue checks the value text against the decimal grammar and the
// per-type rules, then stores the parsed number in obs (Delta for counters,
// Value for gauges and timers). obs.Type must already be set.
func parseValue(text []byte, obs *Observation) (Reason, bool) {
	// VALUE — Bound the numeric text before doing any conversion.
	if len(text) == 0 || len(text) > MaxValueLength {
		return ReasonInvalidValue, false
	}

	// A leading '+' is StatsD's relative-gauge syntax (and meaningless for
	// the other types), so it is reported as an unsupported feature.
	// SIGN — Explicit plus signs are outside the accepted wire grammar.
	if text[0] == '+' {
		return ReasonUnsupportedFeature, false
	}

	negative, hasFraction, ok := scanDecimal(text)
	if !ok {
		return ReasonInvalidValue, false
	}

	switch obs.Type {
	case TypeCounter:
		return parseCounterDelta(text, negative, hasFraction, obs)
	case TypeGauge, TypeTimer:
		// Timers measure elapsed time, which cannot be negative.
		// TIME — A negative duration is invalid even though gauges can be negative.
		if negative && obs.Type == TypeTimer {
			return ReasonNegativeValue, false
		}
		return parseMeasurement(text, obs)
	default:
		// Unreachable: parseLine sets a valid type before calling us.
		return ReasonUnsupportedType, false
	}
}

// scanDecimal checks text against  [ "-" ] 1*DIGIT [ "." 1*DIGIT ]  and
// reports whether it was negative and whether it had a fractional part.
// Doing this by hand, instead of trusting strconv.ParseFloat, is what keeps
// out "NaN", "Inf", "1e9", "0x1p3", ".5" and "5." which ParseFloat would
// partly accept.
func scanDecimal(text []byte) (negative, hasFraction, ok bool) {
	i := 0
	if text[0] == '-' {
		negative = true
		i = 1
	}

	// Integer part: at least one digit.
	start := i
	for i < len(text) && isDigit(text[i]) {
		i++
	}
	// DIGITS — A sign alone cannot represent a number.
	if i == start {
		return false, false, false
	}

	// Optional fraction: a '.' followed by at least one digit.
	if i < len(text) && text[i] == '.' {
		i++
		fracStart := i
		for i < len(text) && isDigit(text[i]) {
			i++
		}
		// FRACTION — A decimal point must be followed by digits.
		if i == fracStart {
			return false, false, false
		}
		hasFraction = true
	}

	// Anything left over (letters, a second '.', spaces) is invalid.
	return negative, hasFraction, i == len(text)
}

// isDigit reports whether b is an ASCII decimal digit.
func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// parseCounterDelta converts an already-scanned counter value. Counters are
// nonnegative integers; "1.0" is rejected too, so the meaning of a counter
// line never depends on rounding.
func parseCounterDelta(text []byte, negative, hasFraction bool, obs *Observation) (Reason, bool) {
	// DELTA — Counter increments must be nonnegative integers.
	if negative {
		return ReasonNegativeValue, false
	}
	if hasFraction {
		return ReasonNonIntegerCounter, false
	}

	// ParseUint reports values above 2^64-1 as an error; we treat that and
	// anything above our own limit as out of range.
	// BASE — Parse decimal text with an unsigned 64-bit destination.
	delta, err := strconv.ParseUint(string(text), 10, 64)
	if err != nil || delta > MaxCounterDelta {
		return ReasonValueOutOfRange, false
	}
	obs.Delta = delta
	return 0, true
}

// parseMeasurement converts an already-scanned gauge or timer value. The
// grammar check guarantees ParseFloat sees a plain decimal, so the only
// failure left is a magnitude that is too large.
func parseMeasurement(text []byte, obs *Observation) (Reason, bool) {
	v, err := strconv.ParseFloat(string(text), 64)
	// FINITE — Keep extreme or non-finite inputs out of the running sums.
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) || math.Abs(v) > MaxMagnitude {
		return ReasonValueOutOfRange, false
	}
	obs.Value = v
	return 0, true
}
