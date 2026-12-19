// Hashing of metric names for HyperTwoBits, plus the exact baseline used by
// tests and benchmarks.
package cardinality

import "hash/fnv"

// HashAlgorithm names the hash for reports and stored metadata.
const HashAlgorithm = "fnv1a64+splitmix64"

// Hasher turns a name into a reproducible, well-distributed 64-bit value.
//
// Method: FNV-1a 64 (standard library) over the 8 seed bytes followed by the
// name, then the splitmix64 finaliser. FNV-1a alone mixes poorly into the
// low bits for short, similar names (like "cpu1", "cpu2"); HyperTwoBits
// reads exactly those low bits for its trailing-ones count, so the
// finaliser is needed to spread every input bit across the whole word.
//
// The same name and seed always give the same hash, so repeats of a name
// cannot inflate the count. Changing the seed gives an independent hash
// function, which is how the benchmark runs 30 independent trials.
type Hasher struct{ seed uint64 }

// NewHasher returns a hasher for the given seed.
func NewHasher(seed uint64) Hasher { return Hasher{seed: seed} }

// Hash returns the 64-bit hash of name.
func (h Hasher) Hash(name string) uint64 {
	// HASH — Initialize the standard 64-bit FNV-1a accumulator.
	f := fnv.New64a()
	var seedBytes [8]byte
	for i := range seedBytes {
		// SEED — Extract one byte at a time, least significant first.
		seedBytes[i] = byte(h.seed >> (8 * i))
	}
	f.Write(seedBytes[:]) // hash.Hash writes never return an error
	// NAME — Feed the same bytes for every repeat of this metric.
	f.Write([]byte(name))
	// MIX — Spread differences into the low bits used by the sketch.
	return splitmix64(f.Sum64())
}

// splitmix64 is the finaliser of Steele, Lea and Flood's SplitMix64
// generator: three xor-shift / multiply rounds that make every output bit
// depend on every input bit.
func splitmix64(z uint64) uint64 {
	z ^= z >> 30
	z *= 0xbf58476d1ce4e5b9
	z ^= z >> 27
	z *= 0x94d049bb133111eb
	z ^= z >> 31
	return z
}

// Exact is the exact distinct counter used as ground truth in tests and in
// cmd/pulse-bench. The daemon never uses it: its memory grows with the
// number of distinct names, which is exactly what the sketch avoids.
type Exact map[string]struct{}

// Add records name.
// SET — A repeated key overwrites the same empty map value.
func (e Exact) Add(name string) { e[name] = struct{}{} }

// Count returns the exact number of distinct names.
func (e Exact) Count() int { return len(e) }
