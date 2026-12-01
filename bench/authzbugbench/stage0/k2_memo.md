# Kill criterion K2: hand reproduction of three CVEs (2026-11-29)

K2 was a stop rule fixed before the work started: "if none of the three subjects is flagged by any specification-free oracle (O2/O3/O4), stop."

## Verdict: go

At least two of the three subjects are flagged by a spec-free oracle on their verbatim or fix-test trigger, with no help from O1. The third (CVE-2024-31452) is not flagged on its advisory-scope cycle trigger. A correction made on 2026-12-01: d1/d2 are a separate fault fixed in the same commit, not the same defect, so count CVE-2024-31452's advisory trigger as 0, not 0.5. K2 still passes on the other two.

| Subject | Locus | Flagged by spec-free oracle(s) | Needs | K2 contribution |
|---|---|---|---|---|
| CVE-2026-33729 (OpenFGA) | cache key | O2 (cache on vs off; also the consistency axis), O3 (Check vs ListObjects; Check vs BatchCheck) | Check: cache on, colliding pair in order within TTL. BatchCheck: pair in one request, cache on or off | flagged |
| GHSA-9m7r-g8hg-x3vr / CVE-2025-65111 (SpiceDB) | enumeration | O3 (Check ALLOW vs complete LR missing the object), O4-directional (adding a union branch shrank LR) | the right subject type (`special_user`, not the advisory-prose `user`) | flagged |
| CVE-2024-31452 (OpenFGA) | rewrite eval (exclusion reducer error/cycle handling) | advisory cycle trigger t3: none (O2 ✗, O3 ✗, O4 ✗). Separate fault, same commit, d1/d2: O2 (resolve-node-limit axis), O4 (inline chain), O3 (d1 only) | a deep chain past the resolve limit, plus the limit axis or the inline MR | not flagged (d1/d2 are a separate fault) |

Evidence: every observation below is a record in a committed log (`<subject>/logs/*.jsonl`, keyed by `seq`). See each subject's `README.md` §4–5.

## Oracle-by-hand (consolidated)

| Subject | O2 | O3 | O4 preserving | O4 directional |
|---|---|---|---|---|
| 33729 | yes, needs X = cache axis: v1.13.0 cache-off Check ctx2 = DENY vs cache-on Check ctx2 k=1 = ALLOW (`vuln-v1.13.0.cache-on.jsonl` seq 7). k-repeat alone: no | yes: Check ctx2 = ALLOW (seq 7) vs ListObjects ctx2 = `[]` (seq 10). Cache off: BatchCheck c2 = ALLOW (seq 34) vs Check ctx2 = DENY (seq 37). (Pair seq 7 vs 16 withdrawn) | no: α-renamed model is equally wrong (model id is in the key) | n/a |
| 9m7r | no: dispatch cache on/off, LR2/LR3 and k=3 all give `[]` | yes: Check = ALLOW (`vuln-v1.47.0-build.default.jsonl` seq 15) vs LR = `[]` complete (seq 12) | no: commute, extract and duplicate-branch are all `[]` | yes: `view = viewer` → LR `[somesystem]` vs `view = viewer + viewer->special_user` → LR `[]` |
| 31452 t3 (cycle) | no (cache, limit) | no: Check ALLOW = LO = Streamed `[document:1]` | no: extract, dup-subtract | no: both MR directions consistent |
| 31452 d1/d2 (depth) | yes, needs X = resolve-node-limit axis + limit-lattice rule: limit 25 → ALLOW vs limit 100 → DENY (`vuln-v1.5.2.cache-off.jsonl` vs `.cache-off.limit100.jsonl`, seq 160 and 184) | d1 yes: Check ALLOW (seq 160) vs LO `[]` (seq 163). d2 no | yes (inline): d1 ALLOW vs d1i DENY (seq 160 vs 172) | n/a |

## Measurement table

| Subject | Vulnerable / fixed image (arm64) | Configs | Processes | Query records (k=3) | Setup calls OK | Median query latency | Wrong on vulnerable | Right on fixed | Min. queries to flag (spec-free) |
|---|---|---|---|---|---|---|---|---|---|
| CVE-2026-33729 | v1.13.0 `7137d9d7…` / v1.13.1 `3378b2e8…` | cache on, off | 4 | 168 | 60/60 | 1.68 ms | yes (Check, cache on: order-dependent; BatchCheck: cache on and off) | yes, all configs | 2 (BatchCheck [ctx1,ctx2], Check ctx2) with cache off |
| GHSA-9m7r | v1.46.2 `f84a381f…` + built v1.47.0 `cdb005b3…` (same commit as v1.46.2) / v1.47.1 `25c5499a…` | default, dispatch-cache off, LR3 | 45 | 810 | 90/90 | 1.48 ms | yes (LR misses 1 of 1) | yes, all configs | 2 (Check + LR) |
| CVE-2024-31452 | v1.5.2 `746d3a54…` / v1.5.3 `382228b5…` | cache on, off, off + limit 100 | 6 | 918 | 306/306 | 1.27 ms | t3: yes (ALLOW, `[document:1]`); d1/d2: yes (ALLOW) | t3: DENY; d1/d2: error at limit 25, DENY at 100 | t3: not flaggable. d1: 2 (Check + LO); d2: 2 Checks across a config or MR pair |

Latencies are localhost wall-clock per HTTP call, recorded by the driver (`ms` field). They are not a benchmark. All engines ran natively on linux/arm64 (Docker Desktop 28.5.2, M1 Pro). There was no emulation, so emulated timing is not a concern (D7). At most 1 engine container ran at a time and no DB container was used (memory datastore).

## arm64 availability (D7)

| Image | Index digest | linux/arm64 variant | Action |
|---|---|---|---|
| openfga/openfga:v1.13.0 | `sha256:7137d9d76507e0734541d96117a12de147cfb6c6f5180266aca90df004bb468c` | yes, `sha256:80530226b7a116a0729f5cc0227e28137a64340c79ca21be2496c977e93ce5c0` | pull |
| openfga/openfga:v1.13.1 | `sha256:3378b2e87dbef5771130bc774e75e9df8316e627fd71cd6381959e6b76e27182` | yes, `sha256:6420425667deb2455b8ee4d4b9ddd05bb006b40e90d95d0b30cc2b13a0530d4c` | pull |
| openfga/openfga:v1.5.2 | `sha256:746d3a540f505acd33a6990a0a31ce1f7cf8cf2861a9a722bcd5a57a0dead84f` | yes, `sha256:340fc433d6ba9c8bf8d82498f8f7b00b14219e13022728dd8081e7fa608743d9` | pull |
| openfga/openfga:v1.5.3 | `sha256:382228b531e2937e16727b6acd5b1ac9c352a79bca8b04aeba7a12ab2ac096a8` | yes, `sha256:dd322fe9b95c471f4dda1fed197af6bf25abaae881ee6bb4f0c253a0c82e14ab` | pull |
| authzed/spicedb:v1.46.2 | `sha256:f84a381f5557d2dc9915aa2fffb4cedd5400d43e10e30c16f35b53afdf08a3b6` | yes, `sha256:4dd450de6330838c27d8e474e3332873b845852dfd7e587fa7b4f3ddfb868eb1` | pull |
| authzed/spicedb:v1.47.0 | — | image does not exist (Docker Hub and GHCR, with and without `v`; git tag only, no release) | build `build:github.com/authzed/spicedb@afd982cf7b0997eaa5ee60016e820b5d789d1c0a` → `zl/spicedb:v1.47.0-build` id `sha256:cdb005b3aa06b2fcd9959507852175a2e8758a7d4063fcecc97e00799afeea2a` (recipe `ghsa-9m7r-g8hg-x3vr/build/`) |
| authzed/spicedb:v1.47.1 | `sha256:25c5499a43fdb206b7b1b72da4ba7ca911d92fd80d4d08ce2e95bf7ea0709788` | yes, `sha256:5b2a261cff814ee77a83f6ce944469a35e97741c283bc0f1e519c0ef104dc18e` | pull |

Raw inspections: `_sources/manifests/*.txt` (`docker buildx imagetools inspect`). The index digests were cross-checked with `docker manifest inspect <image>@<digest>`.

## What this does and does not support

- It supports going ahead with O2/O3/O4 as primary oracles. Two of three loci (cache key, enumeration) are caught by cheap pairs of ≤3 queries.
- It does not support a claim that spec-free oracles catch rewrite-evaluation convention faults. The 31452 cycle fault is invisible to O2–O4 because the vulnerable engine is consistently wrong. Detection needs a reference convention for non-stratified models or a cross-engine differential. This is evidence for the framing of H1: the spec-free oracles earn their keep in optimisation/state layers, and not in core semantics.
- Oracle design requirements found here: (1) the limit lattice must cover `resolve-node-limit` (error ⊑ decision, never decision → other decision). (2) O2 axes must include `consistency` (HIGHER_CONSISTENCY bypasses the OpenFGA cache) and `resolve-node-limit`. (3) O4-directional must apply to enumeration results, not just Check. (4) Each O3 pair must be co-located in one process and one cache lifetime with the query that poisons the cache.
- A caution for K6 and H3: none of the three triggers is likely to come out of a naive random generator. They need delimiter-injected contexts (33729), rare subject types reached only through userset-plus-arrow reuse that violates IR rule 2 (9m7r), or limit-straddling depth (31452 d-triggers). See each README §6.
