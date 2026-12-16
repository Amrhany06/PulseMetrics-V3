# Quantile design: GK–KG sketch (2024)

Source: Elena Gribelyuk, Pachara Sawettamalya, Hongxun Wu, Huacheng Yu,
"Simple & Optimal Quantile Sketch: Combining Greenwald-Khanna with
Khanna-Greenwald", *Proc. ACM Manag. Data* 2(2), Article 109, PODS 2024.
DOI [10.1145/3651610](https://doi.org/10.1145/3651610). Open copy:
<https://par.nsf.gov/servlets/purl/10526808>.

Implementation: `internal/quantile/gkkg.go`. Baseline: `internal/quantile/exact.go`.

> Honesty note: this document was written alongside the code in one
> session, not strictly before it as plan section 5 asks. The paper was read
> first (Sections 3–4, Algorithms 3–4, Observation 17, Lemma 18, Section 4.4),
> and every choice below is traced to it or marked as our own.

## 1. Problem

Given a stream of n timer values, answer "what is the p-quantile?" (for
example P99) without storing all n values. An ε-approximate answer may be
off by at most ε·n rank positions. With ε = 0.005 and n = 1,000,000 that is
±5,000 positions out of a million.

Rank error is **not** latency error. If the distribution has a cliff (for
example 1 % of requests take 2 s), a small rank error at P99 can be a large
error in milliseconds. Our benchmark shows exactly this (section 7).

## 2. The data structure

The sketch keeps a sorted list of **representatives** x₁ < x₂ < … < x_k,
each a real sample. Each stores:

| Field (code) | Paper | Meaning |
|---|---|---|
| `value` | x_i | the sample |
| `seq` | t_i | insertion time (1, 2, 3, …); also breaks ties |
| `g` | g_i | deleted samples x_i stands for on its **left** (set S_i) |
| `d` | Δ_i | uncertainty bound for the left side |
| `gm` | g°_i | deleted samples x_i stands for on its **right** (set S°_i) |
| `dm` | Δ°_i | uncertainty bound for the right side ("mirrored") |

The original GK sketch (2001) only had the left pair. The 2024 paper adds a
mirrored copy of the same idea from the other direction (Khanna-Greenwald),
and requires that a representative is always **older** than every sample it
stands for (invariant B3). That combination gives an easier proof and a
better space constant: (2 + o(1))·ε⁻¹·log(εn) elements (Theorem 10).

### Invariants (paper Table 2)

- **B0** every sample in S_i is smaller than x_i; every sample in S°_i is larger.
- **B1** Δ_i and Δ°_i bound how many samples in other sets fall on the wrong side.
- **B2** g_i + Δ_i ≤ εC and g°_i + Δ°_i ≤ εC (C = samples seen so far).
- **B3** a representative is older than everything it represents.

Tests (`TestGKKGInvariants`) check B2, the represented mass
k + Σg + Σg° = C, Observation 17 and Lemma 18 against a brute-force record,
on five stream shapes, at many prefixes.

## 3. Insert (Algorithm 3)

```text
C ← C + 1
put x_C in sorted position i
(g_i, Δ_i)   ← (0, g_{i+1} + Δ_{i+1})      # from right neighbour
(g°_i, Δ°_i) ← (0, g°_{i−1} + Δ°_{i−1})    # from left neighbour
t_i ← C
merge at most once (below)
```

**Our choice (paper silent):** a missing neighbour (new minimum or maximum)
contributes 0. The tests confirm the invariants hold with this choice.

**Our choice (paper assumes distinct values):** samples are ordered by
(value, seq). A new sample goes after all equal values. This is a strict
total order, so duplicates are handled deterministically.

## 4. Merge (Algorithm 4) and schedule (Section 4.4)

For each adjacent pair (x_i, x_{i+1}) compute τ:

```text
if t_i > t_{i+1}:   # x_i is newer → merge x_i INTO x_{i+1}
    τ = g_i + g°_i + g_{i+1} + Δ_{i+1} + 1
    on merge: g_{i+1} ← τ − Δ_{i+1}; delete x_i
else:               # x_{i+1} is newer → merge x_{i+1} INTO x_i
    τ = g°_{i+1} + g_{i+1} + g°_i + Δ°_i + 1
    on merge: g°_i ← τ − Δ°_i; delete x_{i+1}
```

The "+1" counts the deleted representative itself. The survivor is always
the older sample (B3), and τ is exactly the survivor's new g + Δ, so τ ≤ εC
keeps B2.

Schedule: Section 4 does not say when to merge; Section 4.4 does: after each
insertion, take the pair with the **smallest τ** and merge it **once** if
τ ≤ εC ("we only perform this merge once per insertion"). Lemma 20's space
argument relies on this: if the smallest-τ pair cannot merge, no pair can.

**Deviation (data structure only):** the paper keeps a balanced tree plus a
priority queue to find the smallest τ in O(log(1/ε) + log log(εC)) time. We
use a sorted slice and a linear scan, O(k) per insert. The decision made is
identical; only the cost differs. The benchmark reports our real cost.

## 5. Queries

**Rank (Observation 17, Lemma 18).** With prefix sums,

```text
A_min(x_i) = i + Σ_{j≤i} g_j + Σ_{j<i} g°_j − Δ°_i
A_max(x_i) = i + Σ_{j≤i} g_j + Σ_{j<i} g°_j + Δ_i
```

and the true rank of x_i lies in [A_min, A_max]. For a value G with
x_i ⪯ G ≺ x_{i+1}: rank̂(G) = (A_min(x_i) + A_max(x_{i+1}) − 1)/2, error ≤ εC.
At the ends we use A_min(x₀) = 0 and A_max(x_{k+1}) = C + 1, the trivial
bounds.

**Quantile (our addition, justified).** The paper answers rank queries. For
a quantile we need the inverse. Target rank R = ceil(p·C) (nearest rank, as
the exact baseline). Then:

- R = 1 → exact minimum, R = C → exact maximum (tracked separately, because
  merges can delete the extreme samples);
- otherwise choose the representative minimising
  max(R − A_min(x_i), A_max(x_i) − R).

Because the true rank of x_i is inside [A_min, A_max], that maximum is a
**proven** bound on this answer's rank error. We return it as
`RankBound` with every result and store it per window
(`quantile_rank_bounds`). The paper gives no a-priori εC bound for this
inverse query, so we do not claim one. We measure it: the maximum observed
error over 6 workloads × 3 sizes × 100 quantiles × 6 checkpoints was
0.0040·n (ε = 0.005).

## 6. Worked example (ε = 0.5, tiny on purpose)

Insert 30, 10, 20, 40. εC grows by 0.5 per insert.

| Step | List after insert (value:g,Δ,g°,Δ°,t) | εC | Smallest τ | Merge? |
|---|---|---|---|---|
| 1: 30 | 30:0,0,0,0,1 | 0.5 | — | — |
| 2: 10 | 10:0,0,0,0,2 · 30:0,0,0,0,1 | 1.0 | pair (10,30): t₁=2 > t₂=1, τ = 0+0+0+0+1 = 1 | 1 ≤ 1 → merge 10 into 30: g(30)=1 |
| 3: 20 | 20:0,1,0,0,3 · 30:1,0,0,0,1 | 1.5 | (20,30): 20 newer, τ = 0+0+1+0+1 = 2 | 2 > 1.5 → no |
| 4: 40 | 20:0,1,0,0,3 · 30:1,0,0,0,1 · 40:0,0,0,0,4 | 2.0 | (20,30): τ=2; (30,40): 40 newer, τ = 0+0+0+0+1 = 1 | merge 40 into 30: g°(30)=1 |

Result: 20:(0,1,0,0) and 30:(1,0,1,0). Mass = 2 + 1 + 1 = 4 = C. ✓
A_min/A_max of 30: i=2, Σg = 0+1 = 1, Σ_{j<2} g° = 0 → [3, 3]; true rank of
30 among {10, 20, 30, 40} is 3. ✓

## 7. Cost and measured results

| Operation | Paper (tree + heap) | Ours (sorted slice) |
|---|---|---|
| insert | O(log(1/ε) + log log(εC)) | O(k): binary search + slice shift + τ scan |
| rank / quantile query | — | O(k) (prefix sums) |
| space | (2+o(1))·ε⁻¹·log(εC) | same list; 48 B per tuple |

From `benchmarks/quantile-report.md` (ε = 0.005, n = 1,000,000, this
cloud build machine, not the demo PC):

| Workload | Retained | Sketch bytes | Exact bytes | Insert ns | Max rank err / n |
|---|---:|---:|---:|---:|---:|
| uniform | 215 | 10,384 | 8,000,000 | 1,085 | 0.00324 |
| sorted | 2,244 | 107,776 | 8,000,000 | 7,098 | 0.00247 |
| reverse sorted | 2,466 | 118,432 | 8,000,000 | 13,339 | 0.00248 |
| long-tail latency | 211 | 10,192 | 8,000,000 | 1,072 | 0.00355 |

What this shows, and what it does not:

- Memory: 68–785× less than storing every sample (8 MB vs 10–118 KB).
- Accuracy: every measured rank error was below ε.
- **Speed: no speed-up.** Appending and sorting 1M values took about 0.2 s;
  our O(k) inserts took 1–13 s. A tree/heap version would be needed to
  compete on time.
- **Rank ≠ value.** Long-tail P99: rank error 127 positions (0.013 %), but
  the value was 1,023 ms against an exact 305.6 ms. P99 sits on the cliff
  where the 1 % slow cluster begins, so a tiny rank shift jumps across it.

## 8. Use in PulseMetrics

One sketch per timer per window, reset on seal; never merged or averaged
across windows (the paper does not define merging independent sketches).
Results are labelled `quantile_mode = "gk-kg-2024"` and `quantile_epsilon`.
`timer_mode = "exact"` switches every timer to the sorted baseline with a
100,000-sample cap per window; refused samples are counted, never dropped
silently.
