// Package cardinality estimates how many DISTINCT metric names the daemon
// has seen in a window, using HyperTwoBits: two bits per register.
//
// Source: S. Janson, J. Lumbroso, R. Sedgewick, "Bit-Array-Based Alternatives
// to HyperLogLog", AofA 2024 (LIPIcs 302, Article 5), journal version
// Theoretical Computer Science 1054, 115450 (2025). Section 4, Algorithm 3
// (readable form) and Algorithm 4 (bit-level form). Reference: the journal
// version. See docs/cardinality-design.md for a worked example.
//
// Pipeline position: the engine feeds every syntactically valid dequeued
// name (before registry admission) into one sketch per window, stores the
// estimate in the sealed window batch, and resets the sketch.
//
// How it works:
//  1. Hash the name to 64 bits. The top lg(M) bits choose register k; the
//     remaining low bits are x.
//  2. r = number of trailing 1 bits of x. A long run of 1s is rare
//     (probability 2^-r), so seeing one suggests many distinct items.
//  3. Raise register k to at least 1, 2 or 3 when r ≥ T, T+4 or T+8.
//     Registers never decrease on a normal update.
//  4. When more than 98.8 % of registers are nonzero, the sketch is nearly
//     full: T grows by 4 and every nonzero register drops by one level.
//  5. Estimate: with β = fraction of zero registers, N ≈ M · 2^T · ln(1/β).
//
// Repeated names hash to the same value, so they never change the state a
// second time: that is what makes this a distinct count.
//
// Choices where the paper is not explicit (all in the design doc):
//   - Promotion uses Algorithm 3's strict ">" (Algorithm 4 writes "≥").
//   - Comparisons for levels use "≥" as in Algorithms 3 and 4 (Sections 2–3,
//     for other variants, use ">"; the plan requires "≥").
//   - x has 64 − lg(M) usable bits; trailing-one runs are capped there. If
//     T + 8 exceeds that width the sketch reports status "saturated".
package cardinality

import (
	"errors"
	"math"
	"math/bits"
)

// AlgorithmID is stored with every estimate.
const AlgorithmID = "hypertwobits-2024"

// InitialThreshold is T at the start of every window (Algorithm 3: T = 1).
const InitialThreshold = 1

// LowConfidenceRegisters: estimates based on fewer occupied registers than
// this are flagged low confidence. With few occupied registers the estimate
// is dominated by chance (at T=1 only about half of all names touch a
// register at all). Measured in benchmarks/cardinality-report.md (M=1024,
// 30 seeds): ~31 occupied registers (64 names) gave 13 % RMSE, ~10 (20
// names) gave 21 %, ~94 (200 names) gave 8 %. It is an engineering
// threshold from those measurements, not a result from the paper.
const LowConfidenceRegisters = 32

// registers is the storage behind a sketch. Two implementations exist so the
// packed one can be checked step by step against the simple one:
// byteRegisters (one byte per register) and packedRegisters (four per byte).
type registers interface {
	get(k uint32) uint8
	set(k uint32, v uint8)
	decrementNonzero() // every register with value > 0 loses one level
	countNonzero() int
	payloadBytes() int
}

// Status describes whether an estimate exists and can be trusted.
type Status string

const (
	StatusNoObservations   Status = "no_observations"   // nothing was fed in
	StatusOK               Status = "ok"                // estimate available
	StatusZeroOccupancy    Status = "zero_occupancy"    // inputs seen, but no register set yet
	StatusSaturated        Status = "saturated"         // T+8 exceeds usable hash bits
	StatusNumericalFailure Status = "numerical_failure" // β = 0 or non-finite result
)

// Estimate is the result of one query.
type Estimate struct {
	// Value is the estimated distinct count; nil when not available.
	Value             *float64
	Status            Status
	LowConfidence     bool
	OccupiedRegisters int
	Threshold         int // current T
	Observed          uint64
	Promotions        uint64
}

// Sketch is one HyperTwoBits instance. Not safe for concurrent use: only
// the engine goroutine owns it.
type Sketch struct {
	regs       registers
	m          int    // number of registers M (a power of two)
	lgM        uint   // log2(M): number of hash bits used for the index
	xBits      uint   // 64 − lgM: hash bits available for x
	t          uint   // current threshold T
	nonzero    int    // number of registers with value > 0, kept up to date
	observed   uint64 // inputs fed in, repeats included
	promotions uint64 // how many times T has grown
	saturated  bool
}

// New returns a packed (two bits per register) sketch: the production form.
func New(m int) (*Sketch, error) { return newSketch(m, true) }

// NewReference returns the clear one-byte-per-register form, used to check
// the packed form in tests. It is not a two-bit memory implementation.
func NewReference(m int) (*Sketch, error) { return newSketch(m, false) }

// newSketch validates M and allocates the chosen register storage.
func newSketch(m int, packed bool) (*Sketch, error) {
	// SIZE — A power of two lets high hash bits select a valid register.
	if m < 16 || m > 1<<20 || m&(m-1) != 0 {
		return nil, errors.New("cardinality: M must be a power of two in [16, 2^20]")
	}
	lgM := uint(bits.TrailingZeros(uint(m)))
	var regs registers
	// LAYOUT — Production packs four registers per byte. Tests can use one each.
	if packed {
		regs = newPackedRegisters(m)
	} else {
		regs = newByteRegisters(m)
	}
	return &Sketch{regs: regs, m: m, lgM: lgM, xBits: 64 - lgM, t: InitialThreshold}, nil
}

// M returns the number of registers.
func (s *Sketch) M() int { return s.m }

// Threshold returns the current T.
func (s *Sketch) Threshold() int { return int(s.t) }

// PayloadBytes returns the register storage size: M/4 bytes when packed,
// M bytes for the reference form. Other state is reported separately.
func (s *Sketch) PayloadBytes() int { return s.regs.payloadBytes() }

// Add feeds one item given its 64-bit hash (see Hasher).
func (s *Sketch) Add(hash uint64) {
	s.observed++

	// Split the hash: top lgM bits are the register index, the rest is x.
	// INDEX — Shift away the lower bits to select exactly one register.
	k := uint32(hash >> s.xBits)
	// MASK — Retain only the remaining bits for the rarity test.
	x := hash & (1<<s.xBits - 1)

	// r = trailing 1s of x = trailing 0s of its complement. Inside the xBits
	// window the complement of an all-ones x is zero, for which
	// TrailingZeros64 returns 64, so cap r at the usable width.
	// RARITY — Trailing zeros of the complement count trailing ones in x.
	r := uint(bits.TrailingZeros64(^x))
	if r > s.xBits {
		r = s.xBits
	}

	// Once T + 8 no longer fits in x, level 3 can never be detected
	// correctly. Report it rather than produce a biased estimate silently.
	// SATURATION — Flag a threshold that can no longer detect all three levels.
	if s.t+8 > s.xBits {
		s.saturated = true
	}

	// Algorithm 3: raise register k to at least 1, 2 or 3 when r ≥ T, T+4, T+8.
	var level uint8
	switch {
	case r >= s.t+8:
		level = 3
	case r >= s.t+4:
		level = 2
	case r >= s.t:
		level = 1
	}
	// MAX — A repeated hash cannot raise an already equal or higher level.
	if cur := s.regs.get(k); level > cur {
		// OCCUPANCY — Count a register once when it first becomes nonzero.
		if cur == 0 {
			s.nonzero++ // a register just became nonzero
		}
		s.regs.set(k, level)
	}

	// Promotion, checked after every item: when more than 98.8 % of the
	// registers are nonzero, grow T by 4 and lower every nonzero register by
	// one. Integer form of nonzero > 0.988·M is nonzero·1000 > 988·M.
	// PROMOTE — More than 98.8 percent occupied triggers a stricter threshold.
	if s.nonzero*1000 > 988*s.m {
		s.regs.decrementNonzero()
		// RECOUNT — Some level-one registers have become empty.
		s.nonzero = s.regs.countNonzero() // full recount, as in Algorithm 4
		s.t += 4
		s.promotions++
	}
}

// Estimate returns M · 2^T · ln(1/β), with β the fraction of zero registers.
func (s *Sketch) Estimate() Estimate {
	e := Estimate{
		OccupiedRegisters: s.nonzero,
		Threshold:         int(s.t),
		Observed:          s.observed,
		Promotions:        s.promotions,
	}
	switch {
	// EMPTY — No inputs means there is no estimate to report.
	case s.observed == 0:
		e.Status = StatusNoObservations
		return e
	case s.saturated:
		e.Status = StatusSaturated
		return e
	case s.nonzero == 0:
		// Inputs were seen but none had r ≥ T. The formula gives 0, which is
		// a legitimate but very uncertain answer.
		// ZERO — Names arrived but no register passed the initial threshold.
		zero := 0.0
		e.Value, e.Status, e.LowConfidence = &zero, StatusZeroOccupancy, true
		return e
	}

	beta := 1 - float64(s.nonzero)/float64(s.m)
	// ESTIMATE — Fewer empty registers imply more distinct input names.
	v := float64(s.m) * math.Ldexp(1, int(s.t)) * math.Log(1/beta)
	if beta <= 0 || math.IsInf(v, 0) || math.IsNaN(v) {
		e.Status = StatusNumericalFailure
		return e
	}
	e.Value, e.Status = &v, StatusOK
	// CONFIDENCE — Flag estimates based on fewer than 32 occupied registers.
	e.LowConfidence = s.nonzero < LowConfidenceRegisters
	return e
}

// Reset returns the sketch to its initial state for the next window.
func (s *Sketch) Reset() {
	for k := 0; k < s.m; k++ {
		s.regs.set(uint32(k), 0)
	}
	// RESET — Start each window with the original threshold and zero counts.
	s.t, s.nonzero, s.observed, s.promotions, s.saturated = InitialThreshold, 0, 0, 0, false
}

// snapshotRegisters copies the register values, for parity tests.
func (s *Sketch) snapshotRegisters() []uint8 {
	out := make([]uint8, s.m)
	for k := range out {
		out[k] = s.regs.get(uint32(k))
	}
	return out
}
