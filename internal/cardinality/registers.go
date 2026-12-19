// Register storage for HyperTwoBits: a clear byte-per-register reference
// and the real packed form with four 2-bit registers per byte.
//
// Packed layout: register k lives in byte k/4, at bit offset 2·(k mod 4).
//
//	byte:   [ r3 r3 | r2 r2 | r1 r1 | r0 r0 ]    bit 7 ... bit 0
//
// So M = 1024 registers need exactly 256 bytes of payload.
package cardinality

// byteRegisters stores one register per byte. Easy to read and debug; used
// only as the reference the packed form is compared against.
type byteRegisters []uint8

// newByteRegisters allocates m zeroed registers.
func newByteRegisters(m int) byteRegisters { return make(byteRegisters, m) }

func (r byteRegisters) get(k uint32) uint8    { return r[k] }
func (r byteRegisters) set(k uint32, v uint8) { r[k] = v }
func (r byteRegisters) payloadBytes() int     { return len(r) }

// decrementNonzero lowers every positive register by one.
func (r byteRegisters) decrementNonzero() {
	for k, v := range r {
		if v > 0 {
			r[k] = v - 1
		}
	}
}

// countNonzero scans all registers.
func (r byteRegisters) countNonzero() int {
	n := 0
	for _, v := range r {
		if v != 0 {
			n++
		}
	}
	return n
}

// packedRegisters stores four 2-bit registers per byte.
type packedRegisters []byte

// Masks over a whole byte. lowBits selects the low bit (s0) of each of the
// four registers: binary 01010101.
const (
	twoBitMask = 0b11       // one register's two bits, before shifting
	lowBits    = 0b01010101 // the s0 bit of every register in a byte
)

// newPackedRegisters allocates m registers in m/4 bytes (m is a multiple of 4).
// PACK — Four two-bit values occupy each byte of the backing slice.
func newPackedRegisters(m int) packedRegisters { return make(packedRegisters, m/4) }

// shift returns the bit offset of register k inside its byte.
// OFFSET — The last two index bits select bit position 0, 2, 4 or 6.
func shift(k uint32) uint { return uint(k&3) * 2 }

// get extracts register k: shift its byte right and keep two bits.
func (r packedRegisters) get(k uint32) uint8 {
	// READ — Select one byte, shift the desired pair down and mask off the rest.
	return (r[k>>2] >> shift(k)) & twoBitMask
}

// set writes v (0..3) into register k without touching its three neighbours:
// clear the two target bits with AND NOT, then OR in the new value.
func (r packedRegisters) set(k uint32, v uint8) {
	s := shift(k)
	// CLEAR — AND NOT erases only the target pair, preserving its neighbors.
	b := r[k>>2] &^ (twoBitMask << s)
	// WRITE — Shift the new level into place and combine it with the saved bits.
	r[k>>2] = b | (v&twoBitMask)<<s
}

// payloadBytes is M/4.
func (r packedRegisters) payloadBytes() int { return len(r) }

// decrementNonzero applies the paper's Section 5 bitwise decrement to four
// registers at a time. Write each register as two bits (s1 s0):
//
//	s0' = s1 AND NOT s0
//	s1' = s1 AND NOT s0'     (uses the NEW s0)
//
// Truth table: 00→00, 01→00, 10→01, 11→10, i.e. "minus one, but not below 0".
func (r packedRegisters) decrementNonzero() {
	for j, b := range r {
		s0 := b & lowBits        // low bit of each register, in place
		s1 := (b >> 1) & lowBits // high bit of each register, moved to the low position
		// DECREMENT — Work on the four low and high bits in parallel during promotion.
		ns0 := s1 &^ s0
		ns1 := s1 &^ ns0
		r[j] = ns0 | ns1<<1
	}
}

// countNonzero counts registers with value > 0: a register is nonzero when
// either of its bits is set. OR the high bits onto the low bits, keep the
// low bits, and count them.
func (r packedRegisters) countNonzero() int {
	n := 0
	for _, b := range r {
		// OCCUPANCY — Collapse each pair to a single bit indicating any activity.
		any := (b | b>>1) & lowBits
		// Count the set bits in any (at most four).
		// COUNT — Each iteration clears one set bit, hence one occupied register.
		for ; any != 0; any &= any - 1 {
			n++
		}
	}
	return n
}
