// Tests for HyperTwoBits: bit packing, the decrement truth table, parity of
// packed and reference forms, repeats, promotion, and statistical accuracy
// over independent hash seeds.
package cardinality

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
)

// TestPackedGetSetAcrossBytes: writing one register never disturbs its
// neighbours, including the ones in the next byte.
func TestPackedGetSetAcrossBytes(t *testing.T) {
	r := newPackedRegisters(16)
	want := make([]uint8, 16)
	rnd := rand.New(rand.NewSource(3))
	for step := 0; step < 2000; step++ {
		k := uint32(rnd.Intn(16))
		v := uint8(rnd.Intn(4))
		r.set(k, v)
		want[k] = v
		for i := range want {
			if got := r.get(uint32(i)); got != want[i] {
				t.Fatalf("step %d: register %d = %d, want %d", step, i, got, want[i])
			}
		}
	}
	if r.payloadBytes() != 4 {
		t.Errorf("16 registers should use 4 bytes, got %d", r.payloadBytes())
	}
}

// TestPackedDecrementTruthTable: every one of the 256 byte patterns (four
// registers) decrements exactly like the reference "v-1, not below 0".
func TestPackedDecrementTruthTable(t *testing.T) {
	for b := 0; b < 256; b++ {
		p := packedRegisters{byte(b)}
		ref := byteRegisters{p.get(0), p.get(1), p.get(2), p.get(3)}
		nz := p.countNonzero()
		if nz != ref.countNonzero() {
			t.Fatalf("byte %08b: countNonzero %d, want %d", b, nz, ref.countNonzero())
		}
		p.decrementNonzero()
		ref.decrementNonzero()
		for k := uint32(0); k < 4; k++ {
			if p.get(k) != ref[k] {
				t.Fatalf("byte %08b register %d: got %d want %d", b, k, p.get(k), ref[k])
			}
		}
	}
}

// TestPackedMatchesReference: on identical hashed inputs, the packed and
// byte forms have identical registers, T and nonzero count after every
// step, through several promotions.
func TestPackedMatchesReference(t *testing.T) {
	packed, _ := New(1024)
	ref, _ := NewReference(1024)
	h := NewHasher(99)
	for i := 0; i < 200_000; i++ {
		x := h.Hash(fmt.Sprintf("name-%d", i))
		packed.Add(x)
		ref.Add(x)
		if packed.t != ref.t || packed.nonzero != ref.nonzero {
			t.Fatalf("step %d: T %d/%d nonzero %d/%d", i, packed.t, ref.t, packed.nonzero, ref.nonzero)
		}
		if i%5000 == 0 {
			pr, rr := packed.snapshotRegisters(), ref.snapshotRegisters()
			for k := range pr {
				if pr[k] != rr[k] {
					t.Fatalf("step %d register %d: %d vs %d", i, k, pr[k], rr[k])
				}
			}
		}
	}
	if packed.promotions == 0 {
		t.Error("expected at least one promotion with 200k distinct names")
	}
	if packed.PayloadBytes() != 256 {
		t.Errorf("M=1024 packed payload = %d bytes, want 256", packed.PayloadBytes())
	}
}

// TestRepeatsDoNotCount: the same five names fed 100,000 times give the
// same state as feeding them once.
func TestRepeatsDoNotCount(t *testing.T) {
	once, _ := New(1024)
	many, _ := New(1024)
	h := NewHasher(1)
	names := []string{"cpu", "ram", "latency", "disk", "net"}
	for _, n := range names {
		once.Add(h.Hash(n))
	}
	for i := 0; i < 100_000; i++ {
		many.Add(h.Hash(names[i%len(names)]))
	}
	a, b := once.Estimate(), many.Estimate()
	if a.OccupiedRegisters != b.OccupiedRegisters || a.Threshold != b.Threshold {
		t.Errorf("repeats changed the state: %+v vs %+v", a, b)
	}
	if *a.Value != *b.Value {
		t.Errorf("estimates differ: %v vs %v", *a.Value, *b.Value)
	}
}

// TestRegistersOnlyRiseBetweenPromotions: a normal update never lowers a
// register, and values stay in 0..3.
func TestRegistersOnlyRiseBetweenPromotions(t *testing.T) {
	s, _ := New(64)
	h := NewHasher(5)
	prev := s.snapshotRegisters()
	prevT := s.t
	for i := 0; i < 50_000; i++ {
		s.Add(h.Hash(fmt.Sprint(i)))
		cur := s.snapshotRegisters()
		for k := range cur {
			if cur[k] > 3 {
				t.Fatalf("register %d out of range: %d", k, cur[k])
			}
			if s.t == prevT && cur[k] < prev[k] {
				t.Fatalf("step %d: register %d fell from %d to %d without promotion", i, k, prev[k], cur[k])
			}
		}
		prev, prevT = cur, s.t
	}
}

// TestEstimateStatuses: empty, zero-occupancy, normal and reset states.
func TestEstimateStatuses(t *testing.T) {
	s, _ := New(1024)
	if e := s.Estimate(); e.Status != StatusNoObservations || e.Value != nil {
		t.Errorf("empty: %+v", e)
	}

	// A hash whose x ends in a 0 bit has r = 0 < T = 1: it touches nothing.
	s.Add(0)
	if e := s.Estimate(); e.Status != StatusZeroOccupancy || e.Value == nil || *e.Value != 0 || !e.LowConfidence {
		t.Errorf("zero occupancy: %+v", e)
	}

	h := NewHasher(2)
	for i := 0; i < 5000; i++ {
		s.Add(h.Hash(fmt.Sprint(i)))
	}
	if e := s.Estimate(); e.Status != StatusOK || e.Value == nil || math.IsNaN(*e.Value) {
		t.Errorf("normal: %+v", e)
	}

	s.Reset()
	if e := s.Estimate(); e.Status != StatusNoObservations || s.Threshold() != InitialThreshold {
		t.Errorf("after reset: %+v T=%d", e, s.Threshold())
	}
}

// TestWorkedExample reproduces docs/cardinality-design.md by hand with M=16
// (lg M = 4, x has 60 bits).
func TestWorkedExample(t *testing.T) {
	// EXAMPLE — Use a small register array so each update can be checked by hand.
	s, _ := NewReference(16)
	// Register 5, x ends in binary ...0111 (r = 3 ≥ T=1): level 1.
	s.Add(uint64(5)<<60 | 0b0111)
	// Register 5 again, x ends in 0 followed by 31 ones (r = 31 ≥ T+8 = 9): level 3.
	s.Add(uint64(5)<<60 | (1<<31 - 1))
	// Register 9, x = ...0110 (r = 0): no change.
	s.Add(uint64(9)<<60 | 0b0110)
	if s.regs.get(5) != 3 || s.regs.get(9) != 0 || s.nonzero != 1 {
		t.Fatalf("registers: r5=%d r9=%d nonzero=%d", s.regs.get(5), s.regs.get(9), s.nonzero)
	}
	// Estimate = 16 · 2^1 · ln(1 / (15/16)) ≈ 2.065.
	want := 16 * 2 * math.Log(16.0/15)
	if e := s.Estimate(); math.Abs(*e.Value-want) > 1e-12 {
		t.Errorf("estimate %v, want %v", *e.Value, want)
	}
}

// TestAccuracyOverSeeds: across 30 independent hash seeds the mean signed
// relative error is small and the spread is of the order the paper reports
// (1.46/√M ≈ 4.6 % at M=1024). We never require every trial to fall inside
// one standard error; we check the aggregate with generous margins.
func TestAccuracyOverSeeds(t *testing.T) {
	// COVERAGE — Short mode omits this longer check.
	if testing.Short() {
		t.Skip("statistical test skipped in -short mode")
	}
	const m, trials = 1024, 30
	for _, distinct := range []int{10_000, 100_000} {
		var sum, sumSq float64
		for seed := 0; seed < trials; seed++ {
			s, _ := New(m)
			// TRIAL — Recreate the sketch for each independent hash seed.
			h := NewHasher(uint64(seed) + 1000)
			for i := 0; i < distinct; i++ {
				s.Add(h.Hash(fmt.Sprintf("m.%d", i)))
			}
			rel := (*s.Estimate().Value - float64(distinct)) / float64(distinct)
			sum += rel
			sumSq += rel * rel
		}
		// ERROR — Compare the mean signed error with the root mean square.
		mean := sum / trials
		rmse := math.Sqrt(sumSq / trials)
		t.Logf("distinct=%d bias=%+.4f rmse=%.4f (paper ≈ %.4f)", distinct, mean, rmse, 1.46/math.Sqrt(m))
		if math.Abs(mean) > 0.05 || rmse > 0.12 {
			t.Errorf("distinct=%d: bias %.4f or rmse %.4f outside the sanity margin", distinct, mean, rmse)
		}
	}
}
