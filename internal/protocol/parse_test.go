// Table tests for the wire-format parser and formatter (Stage 1 exit
// condition: all types, malformed input, oversized datagrams, numeric bounds).
package protocol

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

// TestParseLineAccepts: every valid form of each metric type produces the
// expected observation, with counters in Delta and the rest in Value.
func TestParseLineAccepts(t *testing.T) {
	// TABLE — Each example pairs actual wire text with the expected typed result.
	cases := []struct {
		line string
		want Observation
	}{
		{"requests:1|c", Observation{Name: "requests", Type: TypeCounter, Delta: 1}},
		{"requests:0|c", Observation{Name: "requests", Type: TypeCounter, Delta: 0}},
		{"big:1000000000000|c", Observation{Name: "big", Type: TypeCounter, Delta: MaxCounterDelta}},
		{"process.cpu_percent:42.5|g", Observation{Name: "process.cpu_percent", Type: TypeGauge, Value: 42.5}},
		{"temp-c:-3.25|g", Observation{Name: "temp-c", Type: TypeGauge, Value: -3.25}},
		{"http.latency_ms:120|ms", Observation{Name: "http.latency_ms", Type: TypeTimer, Value: 120}},
		{"t:0.001|ms", Observation{Name: "t", Type: TypeTimer, Value: 0.001}},
		{"CaseSensitive:1|c", Observation{Name: "CaseSensitive", Type: TypeCounter, Delta: 1}},
		{strings.Repeat("a", MaxNameLength) + ":1|c", Observation{Name: strings.Repeat("a", MaxNameLength), Type: TypeCounter, Delta: 1}},
	}
	// TABLE — Run the same check for every input and expected result.
	for _, tc := range cases {
		// SUBTEST — Report a failing input separately by its original text.
		t.Run(tc.line, func(t *testing.T) {
			got, reason, ok := parseLine([]byte(tc.line))
			if !ok {
				t.Fatalf("rejected with %s, want accepted", reason)
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestParseLineRejects: each kind of bad line is refused with a specific,
// stable reason, so the health endpoint can show why input was dropped.
func TestParseLineRejects(t *testing.T) {
	// REJECT — Check both rejection and the precise reason returned.
	cases := []struct {
		line string
		want Reason
	}{
		// Structure.
		{"", ReasonEmptyLine},
		{"requests", ReasonMalformedLine},
		{"requests:1", ReasonMalformedLine},
		{"requests|c", ReasonMalformedLine},
		// Names.
		{":1|c", ReasonInvalidName},
		{"has space:1|c", ReasonInvalidName},
		{"slash/name:1|c", ReasonInvalidName},
		{"caf\xc3\xa9:1|c", ReasonInvalidName}, // UTF-8 "café"
		{strings.Repeat("a", MaxNameLength+1) + ":1|c", ReasonNameTooLong},
		// Types.
		{"x:1|C", ReasonUnsupportedType},
		{"x:1|h", ReasonUnsupportedType},
		{"x:1|s", ReasonUnsupportedType},
		{"x:1|", ReasonUnsupportedType},
		{"x:1|c\r", ReasonUnsupportedType},
		// Unsupported StatsD features.
		{"x:1|c|@0.5", ReasonUnsupportedFeature},
		{"x:1|c|#env:prod", ReasonUnsupportedFeature},
		{"x:+5|g", ReasonUnsupportedFeature},
		// Value grammar.
		{"x:|c", ReasonInvalidValue},
		{"x:abc|g", ReasonInvalidValue},
		{"x:NaN|g", ReasonInvalidValue},
		{"x:Inf|g", ReasonInvalidValue},
		{"x:1e3|g", ReasonInvalidValue},
		{"x:0x10|g", ReasonInvalidValue},
		{"x:.5|g", ReasonInvalidValue},
		{"x:5.|g", ReasonInvalidValue},
		{"x:1.2.3|g", ReasonInvalidValue},
		{"x:-|g", ReasonInvalidValue},
		{"x: 1|g", ReasonInvalidValue},
		{"x:1_000|c", ReasonInvalidValue},
		{"x:" + strings.Repeat("1", MaxValueLength+1) + "|g", ReasonInvalidValue},
		// Per-type rules.
		{"x:-1|c", ReasonNegativeValue},
		{"x:1.5|c", ReasonNonIntegerCounter},
		{"x:1.0|c", ReasonNonIntegerCounter},
		{"x:-0.5|ms", ReasonNegativeValue},
		{"x:-0|ms", ReasonNegativeValue},
		// Numeric bounds.
		{"x:1000000000001|c", ReasonValueOutOfRange},
		{"x:18446744073709551616|c", ReasonValueOutOfRange}, // 2^64, overflows uint64
		{"x:1000000000000.5|g", ReasonValueOutOfRange},
		{"x:-1000000000001|g", ReasonValueOutOfRange},
		{"x:1000000000001|ms", ReasonValueOutOfRange},
	}
	// TABLE — Run the same check for every input and expected result.
	for _, tc := range cases {
		// SUBTEST — Report this scenario independently in the test results.
		t.Run(tc.line, func(t *testing.T) {
			got, reason, ok := parseLine([]byte(tc.line))
			if ok {
				t.Fatalf("accepted as %+v, want rejection %s", got, tc.want)
			}
			if reason != tc.want {
				t.Errorf("reason %s, want %s", reason, tc.want)
			}
		})
	}
}

// TestParseDatagramMixedLines: good lines survive next to bad ones, line
// numbers are 1-based, and one trailing newline is tolerated.
func TestParseDatagramMixedLines(t *testing.T) {
	data := []byte("requests:1|c\nbad line\nhttp.latency_ms:120|ms\n\nx:-1|c\n")

	obs, rej := ParseDatagram(data)

	wantObs := []Observation{
		{Name: "requests", Type: TypeCounter, Delta: 1},
		{Name: "http.latency_ms", Type: TypeTimer, Value: 120},
	}
	wantRej := []Rejection{
		{Line: 2, Reason: ReasonMalformedLine},
		{Line: 4, Reason: ReasonEmptyLine},
		{Line: 5, Reason: ReasonNegativeValue},
	}
	if !reflect.DeepEqual(obs, wantObs) {
		t.Errorf("observations:\n got %+v\nwant %+v", obs, wantObs)
	}
	if !reflect.DeepEqual(rej, wantRej) {
		t.Errorf("rejections:\n got %+v\nwant %+v", rej, wantRej)
	}
}

// TestParseDatagramWholeRejections: empty and oversized datagrams are
// refused as a unit (Line 0), and a datagram of exactly the limit is fine.
func TestParseDatagramWholeRejections(t *testing.T) {
	if obs, rej := ParseDatagram(nil); obs != nil || !reflect.DeepEqual(rej, []Rejection{{0, ReasonEmptyDatagram}}) {
		t.Errorf("empty datagram: got %v %v", obs, rej)
	}

	// Build a datagram of exactly MaxDatagramBytes from short valid lines,
	// padding the last name so the total length is exact.
	var b strings.Builder
	for b.Len()+len("m:1|c\n")+20 < MaxDatagramBytes {
		b.WriteString("m:1|c\n")
	}
	pad := MaxDatagramBytes - b.Len() - len(":1|c")
	b.WriteString(strings.Repeat("p", pad) + ":1|c")
	exact := []byte(b.String())
	if len(exact) != MaxDatagramBytes {
		t.Fatalf("test setup: built %d bytes, want %d", len(exact), MaxDatagramBytes)
	}
	if _, rej := ParseDatagram(exact); len(rej) != 0 {
		t.Errorf("datagram of exactly %d bytes should be accepted, got %v", MaxDatagramBytes, rej)
	}

	tooBig := append(exact, '\n')
	if obs, rej := ParseDatagram(tooBig); obs != nil || !reflect.DeepEqual(rej, []Rejection{{0, ReasonDatagramTooLarge}}) {
		t.Errorf("oversized datagram: got %v %v", obs, rej)
	}
}

// TestParseDatagramDoesNotAliasBuffer: the receiver reuses its read buffer,
// so names must be copies. Overwriting the input must not change results.
func TestParseDatagramDoesNotAliasBuffer(t *testing.T) {
	buf := []byte("alpha:1|c")
	obs, _ := ParseDatagram(buf)
	copy(buf, "zzzzz")
	if obs[0].Name != "alpha" {
		t.Errorf("name changed to %q after buffer reuse", obs[0].Name)
	}
}

// TestAppendLineRoundTrip: whatever the formatter writes, the parser reads
// back to the identical observation.
func TestAppendLineRoundTrip(t *testing.T) {
	inputs := []Observation{
		{Name: "requests", Type: TypeCounter, Delta: 8},
		{Name: "g", Type: TypeGauge, Value: -45.125},
		{Name: "g0", Type: TypeGauge, Value: 0.1},
		{Name: "tiny", Type: TypeGauge, Value: 1e-7},
		{Name: "lat", Type: TypeTimer, Value: 300},
		{Name: "max", Type: TypeTimer, Value: MaxMagnitude},
	}
	for _, in := range inputs {
		line, err := AppendLine(nil, in)
		// FAIL — Stop this test before using a failed setup result.
		if err != nil {
			t.Fatalf("format %+v: %v", in, err)
		}
		got, reason, ok := parseLine(line)
		if !ok {
			t.Fatalf("formatted line %q rejected: %s", line, reason)
		}
		if got != in {
			t.Errorf("round trip of %q: got %+v, want %+v", line, got, in)
		}
	}
}

// TestAppendLineRejects: the client refuses what the daemon would refuse,
// and leaves the destination buffer unchanged.
func TestAppendLineRejects(t *testing.T) {
	bad := []Observation{
		{Name: "bad name", Type: TypeCounter, Delta: 1},
		{Name: "x", Type: TypeInvalid},
		{Name: "x", Type: TypeCounter, Delta: MaxCounterDelta + 1},
		{Name: "x", Type: TypeGauge, Value: math.NaN()},
		{Name: "x", Type: TypeGauge, Value: math.Inf(1)},
		{Name: "x", Type: TypeTimer, Value: -1},
		{Name: "x", Type: TypeTimer, Value: math.Copysign(0, -1)},
		{Name: "x", Type: TypeGauge, Value: 1e-31}, // "0.000...0001" is 33 characters
	}
	for _, o := range bad {
		dst := []byte("prefix")
		got, err := AppendLine(dst, o)
		if !errors.Is(err, ErrInvalidObservation) {
			t.Errorf("%+v: err = %v, want ErrInvalidObservation", o, err)
		}
		if string(got) != "prefix" {
			t.Errorf("%+v: dst changed to %q", o, got)
		}
	}
}

// TestReasonLabelsComplete: every reason has a non-empty, unique label, so
// adding a Reason without a label fails here rather than in the API.
func TestReasonLabelsComplete(t *testing.T) {
	seen := map[string]bool{}
	for r := Reason(0); int(r) < NumReasons; r++ {
		label := r.String()
		if label == "" || seen[label] {
			t.Errorf("reason %d has empty or duplicate label %q", r, label)
		}
		seen[label] = true
	}
}

// FuzzParseDatagram: arbitrary bytes never panic, results stay within the
// limits, and every accepted observation survives a format/parse round trip.
// Run longer with: go test -fuzz=FuzzParseDatagram ./internal/protocol
func FuzzParseDatagram(f *testing.F) {
	for _, seed := range []string{
		"requests:1|c", "g:-1.5|g\nt:3|ms\n", "x:1|c|@0.1", ":|", "\n\n", "a:1e9|g",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		obs, _ := ParseDatagram(data)
		for _, o := range obs {
			if len(o.Name) == 0 || len(o.Name) > MaxNameLength {
				t.Fatalf("accepted name of length %d", len(o.Name))
			}
			if math.IsNaN(o.Value) || math.Abs(o.Value) > MaxMagnitude || o.Delta > MaxCounterDelta {
				t.Fatalf("accepted out-of-range observation %+v", o)
			}
			line, err := AppendLine(nil, o)
			// FAIL — Stop this test before using a failed setup result.
			if err != nil {
				t.Fatalf("accepted %+v but formatter refuses it: %v", o, err)
			}
			back, reason, ok := parseLine(line)
			if !ok || back != o {
				t.Fatalf("round trip %q: got %+v ok=%v (%s), want %+v", line, back, ok, reason, o)
			}
		}
	})
}
