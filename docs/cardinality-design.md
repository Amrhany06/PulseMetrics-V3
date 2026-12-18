# Cardinality design: HyperTwoBits (2024 / 2025)

Source: Svante Janson, Jérémie Lumbroso, Robert Sedgewick,
*Bit-Array-Based Alternatives to HyperLogLog*, AofA 2024 (LIPIcs 302,
Article 5), DOI [10.4230/LIPIcs.AofA.2024.5](https://doi.org/10.4230/LIPIcs.AofA.2024.5).
Journal version: *Theoretical Computer Science* 1054, 115450 (2025), DOI
[10.1016/j.tcs.2025.115450](https://doi.org/10.1016/j.tcs.2025.115450),
online 9 July 2025. Reference used: the journal version, Section 4
(Algorithm 3), Section 5 (Algorithm 4, bit-level form). Full text:
<https://www2.math.uu.se/~svantejs/papers/sj383-published-TCS.pdf>.

Implementation: `internal/cardinality/`. Baseline: `cardinality.Exact`
(a `map[string]struct{}`, used only by tests and `pulse-bench`).

> Honesty note: like the quantile document, this was written alongside the
> code in one session after reading the paper, not strictly before coding.

## 1. Problem and use

Cardinality is the number of **distinct** items. The stream
`cpu, cpu, ram, latency, cpu` has 5 observations and 3 distinct names. An
exact set grows with the number of distinct names. HyperTwoBits uses a
fixed 2·M bits.

PulseMetrics uses it to diagnose **metric-name explosions**: every
syntactically valid observation the engine dequeues is fed in **before** the
type check and the 64-name registry check. So when a buggy client sends
50,000 different names, the registry refuses almost all of them, but the
estimate still shows about 50,000. It is labelled "Estimated distinct metric
names (processed input)" and never used for quotas or to identify names.

## 2. Algorithm 3, in plain steps

M registers, each 0–3. Threshold T starts at 1.

```text
for each name s:
    h ← hash64(s)
    k ← top lg(M) bits of h          # which register
    x ← remaining low bits of h
    r ← number of trailing 1 bits of x
    if r ≥ T:     register[k] ← max(register[k], 1)
    if r ≥ T+4:   register[k] ← max(register[k], 2)
    if r ≥ T+8:   register[k] ← max(register[k], 3)
    if (nonzero registers) > 0.988·M:      # nearly full
        every nonzero register ← register − 1
        T ← T + 4
β ← (zero registers) / M
estimate ← M · 2^T · ln(1/β)
```

Why it works: a run of r trailing 1s happens with probability 2⁻ʳ, so a
register reaching level ℓ suggests about 2^(T+4(ℓ−1)) distinct names landed
in it. The share of empty registers β behaves like the classic
"linear counting" estimator, scaled by 2^T. Repeated names hash to the same
value, so they can never change the state twice.

## 3. Choices and where the paper is silent or inconsistent

| Point | Paper | Ours |
|---|---|---|
| level test | Algorithms 3/4 use **≥**; Sections 2–3 (other variants) use > | ≥ (required by the plan) |
| promotion | Algorithm 3: `> .988M`; Algorithm 4: `≥ .988M` | strict `>` (Algorithm 3); integer form `nonzero·1000 > 988·M` |
| hash split | Section 2: one 64-bit hash, top lg M bits = index; Algorithm 4: two hashes | one 64-bit hash, top lg M bits = k, low 64−lg M bits = x |
| r beyond x's width | not discussed | r capped at 64 − lg M (54 bits at M = 1024) |
| large T | masks overflow for T ≥ 56 (not discussed) | if T + 8 > 54 the status becomes `saturated` and no estimate is given |
| small N | "accuracy estimates hold even for small cardinalities", no numbers | measured and flagged (section 6) |

Hash: FNV-1a 64 (standard library) over 8 seed bytes plus the name, followed
by the splitmix64 finaliser. FNV-1a alone mixes poorly into the **low** bits
for short similar names ("cpu1", "cpu2"), and the trailing-ones count reads
exactly those bits. The finaliser spreads every input bit. The seed is fixed
in the config, so estimates are reproducible. Benchmarks use 30 seeds as 30
independent hash functions. Measured hashing cost on the build machine: 25–33 ns per name for streams
whose names fit in cache, up to 99 ns for 1,000,000 distinct names
(`hash_ns_per_item` in the report).

## 4. Packed registers (Section 5)

Production uses four 2-bit registers per byte, so M = 1024 takes exactly
**256 bytes**. Register k is in byte k/4 at bit offset 2·(k mod 4):

```text
byte:  [ r3 r3 | r2 r2 | r1 r1 | r0 r0 ]   bit 7 … bit 0
get(k) = (b[k>>2] >> 2·(k&3)) & 0b11
set(k,v): b[k>>2] = (b[k>>2] &^ (0b11 << s)) | v << s
```

Promotion decrements four registers at once with the paper's formula, on
each byte: s0 = low bits (`b & 0x55`), s1 = high bits (`(b>>1) & 0x55`), then

```text
s0' = s1 AND NOT s0
s1' = s1 AND NOT s0'      (uses the new s0)
```

Truth table: 00→00, 01→00, 10→01, 11→10. `TestPackedDecrementTruthTable`
checks all 256 byte patterns; `TestPackedMatchesReference` feeds 200,000
names to the packed form and to a one-byte-per-register reference and
checks identical T, nonzero count and registers through several promotions.

Other state (T, counters, the hash) is reported separately; the 256 bytes
are register payload only.

## 5. Worked example (M = 16, so k = top 4 bits, x = low 60 bits, T = 1)

| Input hash (k, low bits of x) | r | Rule | Register change |
|---|---|---|---|
| k=5, x ends `…0111` | 3 | 3 ≥ T=1 | r5: 0 → 1 (nonzero = 1) |
| k=5, x ends `0` then 31 ones | 31 | 31 ≥ T+8 = 9 | r5: 1 → 3 |
| k=9, x ends `…0110` | 0 | 0 < 1 | none |

Estimate: β = 15/16, so 16 · 2¹ · ln(16/15) ≈ **2.065**. `TestWorkedExample`
reproduces this exactly.

Promotion example: if 1,012 of 1,024 registers become nonzero
(1,012 · 1000 = 1,012,000 > 988 · 1,024 = 1,011,712), every register drops
one level and T becomes 5. Level-1 registers become 0, level 3 becomes 2.

## 6. Measured accuracy (benchmarks/cardinality-report.md)

M = 1024, 30 hash seeds per row. Run `20261211T142703Z`, go1.27.4,
windows/amd64, 16 CPUs. Paper figure: 1.46/√1024 ≈ 4.56 % (asymptotic
relative standard error, **not** a per-trial maximum).

### Benchmark methodology

* **Truth.** Every stream is also fed into an exact `map[string]struct{}`;
  the benchmark aborts if the map's count differs from the intended number.
* **Trials.** The stream content is fixed (stream seed 4242); each of the 30
  trials uses a different hash seed, so the variation measured is the
  sketch's own randomness.
* **Every numeric estimate is scored, including 0.** A trial whose estimate is
  0 (`zero_occupancy`: no name set a register) counts as a relative error of
  −100 %. Earlier versions of the benchmark skipped those trials, which made
  tiny cardinalities look more accurate than they are. Trials with *no*
  number (saturated / numerical failure) cannot be scored; they are counted
  in `no_estimate_rate` (0 in every row of the current run).
* **Reported per row:** exact count, mean estimate, mean absolute error (in
  names), signed bias, mean absolute relative error, RMSE, min/max relative
  error, zero-estimate rate, no-estimate rate, occupied registers,
  promotions, ns per update (and how much of it is hashing), exact-map
  ns per update, register bytes, exact-map live heap bytes, and row runtime.
* **Memory.** Sketch = packed register payload (M/4 = 256 bytes). Exact map =
  growth of live heap after GC while the map is alive; tiny maps can read
  0 B because of allocator granularity.
* **Identical rows are expected.** A distinct-count sketch only sees the *set*
  of names, so all rows with the same names (e.g. 1,000 names in 10,000 or
  100,000 observations, shuffled/ordered/Zipf) give the same accuracy; only
  the timings differ.

| True distinct | Observations | Mean estimate | Bias | RMSE | Min / max signed error |
|---:|---:|---:|---:|---:|---|
| 1,000 | 100,000 | 999.3 | −0.07 % | 3.4 % | −6.6 % / +6.1 % |
| 10,000 | 1,000,000 | 9,917.8 | −0.8 % | 6.6 % | −13.5 % / +10.0 % |
| 100,000 | 1,000,000 | 102,048.5 | +2.1 % | 5.9 % | −5.9 % / +17.9 % |
| 1,000,000 | 1,000,000 | 987,856.1 | −1.2 % | 4.1 % | −9.7 % / +10.3 % |

Small cardinalities (reported separately, outside the asymptotic regime):

| True distinct | Mean occupied registers | Zero-estimate rate | Mean abs error (names) | RMSE |
|---:|---:|---:|---:|---:|
| 1 | 1 | 47 % | 1.0 | 100 % |
| 5 | 3 | 7 % | 1.9 | 46 % |
| 20 | 10 | 0 % | 3.5 | 21 % |
| 64 | 31 | 0 % | 6.5 | 13 % |
| 200 | 94 | 0 % | 13.4 | 8 % |

Estimates based on fewer than **32** occupied registers are flagged
`low_confidence` (engineering threshold from the table above). With a single
distinct name the estimate can only be about 0 (`zero_occupancy`) or about 2,
because only names with r ≥ 1 touch a register at T = 1.

Order: shuffled, ordered and Zipf-skewed streams with the same distinct set
gave identical results. This is expected: decrementing at promotion
reproduces the levels that later arrivals would get with the new T, except
when a level would have exceeded 3 (the paper notes this rare loss).

Memory at 1,000,000 distinct names: exact map ≈ 55.8 MB of live heap,
sketch 256 bytes.

## 7. Cost

| Operation | Cost |
|---|---|
| update | one hash + O(1) register work |
| promotion | O(M/4) byte operations + O(M/4) recount; happens about every 16× growth |
| estimate | O(1): one `log` and one `ldexp` |
| memory | M/4 bytes of registers (+ a few counters) |
