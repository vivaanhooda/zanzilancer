# GHSA-9m7r-g8hg-x3vr / CVE-2025-65111: SpiceDB LookupResources incomplete (union reusing a relation through an arrow)

Replay-only bench seed (`derived_from_bug=true`). It is never fed to a blind run.

## 1. Advisory and fix (read 2026-11-29)

| Field | Value (source) |
|---|---|
| Advisory | <https://github.com/authzed/spicedb/security/advisories/GHSA-9m7r-g8hg-x3vr> (copy: `../_sources/advisories/GHSA-9m7r-g8hg-x3vr.json`) |
| CVE | CVE-2025-65111 (newly assigned; our baseline listed GHSA only) |
| Affected / fixed | `< 1.47.1` / 1.47.1 |
| Severity | low. CVSS v4 2.9 (`AV:N/AC:L/AT:P/PR:N/UI:N/VC:N/VI:L/VA:N/SC:N/SI:N/SA:N/E:P`). CWE-277 |
| Preconditions | a permission is a union (`+`) that references the same relation on both sides, with one side arrowing to a different permission. Only LookupResources is affected; "other APIs calculate permissionship correctly" |
| Fix | commit `8c2edbe` (`../_sources/fix_diffs/9m7r.diff`): `pkg/schema/reachabilitygraph.go` splits `encounteredRelations` into `allEncounteredRelations` and `encounteredRelationsForComputation`, plus `pkg/query/build_tree.go` handles arrows whose right side is missing on some subject types. Test `internal/services/integrationtesting/testconfigs/arrowsublr.yaml` |
| Mechanism (one sentence) | `addEntrypoints` wrote an arrow's tupleset key (`system#viewer`) into the same set `collectEntrypoints` uses to skip already-visited relations, so the reachability walk for `view` never expanded the userset path `viewer → group#membership → member->special_user`, and LR silently dropped resources reachable only that way. |

Advisory prose vs fix test: they don't match. The advisory says LR for `user:someuser1` misses `system:somesystem`. That does not reproduce on any vulnerable build (LR returns `[somesystem]`, seq 3). The fix's own assertion is `system:somesystem#view@special_user:specialuser`. That subject does reproduce. Our trigger uses the fix-test subject and keeps the prose subject as a negative control.

## 2. Images (D7)

| Role | Image | linux/arm64 | Source |
|---|---|---|---|
| vulnerable (published) | `authzed/spicedb@sha256:f84a381f5557d2dc9915aa2fffb4cedd5400d43e10e30c16f35b53afdf08a3b6` (v1.46.2) | `sha256:4dd450de6330838c27d8e474e3332873b845852dfd7e587fa7b4f3ddfb868eb1` | registry, native |
| vulnerable (second build of the same commit) | `zl/spicedb:v1.47.0-build`, image id `sha256:cdb005b3aa06b2fcd9959507852175a2e8758a7d4063fcecc97e00799afeea2a` | built arm64 | `build:github.com/authzed/spicedb@afd982cf7b0997eaa5ee60016e820b5d789d1c0a` (peeled tag v1.47.0) |
| fixed | `authzed/spicedb@sha256:25c5499a43fdb206b7b1b72da4ba7ca911d92fd80d4d08ce2e95bf7ea0709788` (v1.47.1) | `sha256:5b2a261cff814ee77a83f6ce944469a35e97741c283bc0f1e519c0ef104dc18e` | registry, native |

Why we built: v1.47.0 has a git tag (2025-10-27) but no GitHub release and no image on Docker Hub or GHCR (`../_sources/manifests/*1.47.0*.txt`: `not found`). Correction (2026-12-01): tags v1.46.2 and v1.47.0 both peel to `afd982cf` (GitHub compare: 0 ahead, 0 behind), so this build is not an independent vulnerable version and not a tighter pair. v1.46.2/v1.47.0 → v1.47.1 is 55 commits; only fix → v1.47.1 is one commit. `reachabilitygraph.go` is identical (`diff` rc=0) in v1.46.2, v1.47.0 and the fix's parent `b13788c`. Attribution to the fix therefore rests on the fix diff and its test, not on a one-commit A/B; building `b13788c` vs `8c2edbe` would give that.
Build recipe: `build/build.sh <empty clone dir>` → `build/Dockerfile.zl` uses the same pinned `golang:1.25.1-alpine@sha256:b6ed3f…` builder and `cgr.dev/chainguard/static@sha256:b2e1c3…` runtime as upstream, with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -X …cobrautil/v2.Version=v1.47.0" ./cmd/spicedb`. The upstream grpc-health-probe stage is dropped because it clones `master` (non-reproducible). Log: `build/build.txt`. `docker run … version` prints `spicedb v1.46.2 / v1.47.0 / v1.47.1` (`logs/version_check.txt`).
Not emulated. SpiceDB runs with `--skip-release-check --telemetry-endpoint ""`, so there are no outbound calls.

## 3. Trigger (verbatim advisory/fix-test schema and relationships; `native/s1_advisory.zed`, `native/relationships.txt`)

```
definition special_user {}
definition user   { relation special_user_mapping: special_user
                    permission special_user = special_user_mapping }
definition group  { relation member: user
                    permission membership = member + member->special_user }
definition system { relation viewer: user | group#membership
                    permission view = viewer + viewer->special_user }      // problematic
system:somesystem#viewer@group:somegroup#membership
group:somegroup#member@user:someuser1
user:someuser1#special_user_mapping@special_user:specialuser
```

O4 variants (same relationships): `s2` commute (`viewer->special_user + viewer`), `s3` extract (`viewer_p = viewer; view = viewer_p + viewer->special_user`), `s4` duplicate branch (`viewer + viewer + viewer->special_user`), `s5` drop the arrow branch (`view = viewer`).
Matrix: 3 builds × 3 configs {default (LR2, dispatch cache on), `--dispatch-cache-enabled=false --dispatch-cluster-cache-enabled=false`, `--experimental-lookup-resources-version=lr3`} × 5 scenarios. Each cell gets a fresh in-memory process, every query uses `fullyConsistent`, k=3. That's 45 processes and 810 query records; all 90 setup calls returned 200.

## 4. Results (k=1,2,3 identical in every cell; source `logs/<build>.<config>.jsonl`)

| Query (s1) | v1.46.2 (all 3 configs) | v1.47.0-build (all 3) | v1.47.1 (all 3) | truth |
|---|---|---|---|---|
| LR view, subject special_user:specialuser | `[]` | `[]` (seq 12) | `[somesystem]` (seq 12) | `[somesystem]` |
| Check view special_user:specialuser | ALLOW | ALLOW (seq 15) | ALLOW | ALLOW |
| LookupSubjects view, type special_user | `[specialuser]` | `[specialuser]` (seq 18) | `[specialuser]` | `[specialuser]` |
| LR view, subject user:someuser1 (advisory prose) | `[somesystem]` | `[somesystem]` (seq 3) | `[somesystem]` | `[somesystem]` |

O4 variants on the vulnerable builds (LR view @special_user:specialuser): s2 commute `[]`, s3 extract `[]`, s4 duplicate `[]`, s5 drop-arrow `[somesystem]`. Check is ALLOW in all of them. On v1.47.1 every variant gives `[somesystem]`.
The LR3 flag was really applied (`"ExperimentalLookupResourcesVersion":"lr3"` in the engine log), and so was the dispatch cache setting (`"DispatchCacheConfig.Enabled":false`). LR3 is also affected on v1.46.2 and v1.47.0. The advisory does not say so.

## 5. Oracle-by-hand

| Oracle | Flags? | Exact disagreeing pair |
|---|---|---|
| O2 config differential | NO | dispatch cache on vs off: both `[]`. LR2 vs LR3: both `[]`. k=3 repeats identical. No declared-equivalent config separates them |
| O3 API redundancy | YES (no extra condition) | `vuln-v1.47.0-build.default.jsonl` seq 15 Check(special_user:specialuser, view, system:somesystem) = ALLOW vs seq 12 LR(special_user:specialuser, view, system) = `[]` with no cursor/limit (partiality `complete`). Also LookupSubjects ∋ specialuser (seq 18) vs LR ∌ somesystem |
| O4 preserving | NO | commute / extract / duplicate-branch are all equally wrong (`[]`) |
| O4 directional | YES | `s5` (`view = viewer`) LR = `[somesystem]` vs `s1` (`view = viewer + viewer->special_user`) LR = `[]`. Adding a union branch shrank an enumeration result (it may only raise). Pair: `vuln-*.s5_o4_drop_arrow` vs `vuln-*.s1_advisory`, LR special_user:specialuser |
| (O1 reference) | yes, but not spec-free | — |

## 6. What a blind generator must produce

- Shape (all needed together): a relation `R` whose `allowed` contains a userset (`group#membership`) and that is also used as an arrow tupleset in the same union (`R + R->p`). The arrowed permission `p` must be missing on at least one of `R`'s allowed types (here `group` lacks `special_user`), and there's ≥1 more arrow level inside the userset's type (`member->special_user`). `max_depth ≥ 3`.
- Query: LR / ListObjects for a subject type reachable only through the userset path. Here that's `special_user`, a type that appears only deep in the graph, not the "obvious" `user`. The generator should enumerate every subject type that is reachable per the type graph, not just leaf user types.
- Witness: a positive Check witness (ALLOW) for the same triple, as the O3 partner. A 3-tuple chain is enough.
- MR: "drop a union branch" directional pairs on enumeration APIs.
- IR contract gap (blocking for blind generation): this schema violates normative IR rule 2. (a) The arrow tupleset `system.viewer` admits a userset, and rule 2 requires plain object types only. (b) `special_user` does not exist on `group ∈ viewer.allowed`, and rule 2 requires `r'` on every allowed type. SpiceDB accepts both, and the second is exactly the case the fix's `build_tree.go` change handles. A rule-2-compliant generator cannot produce this trigger. `unit.json` still validates against `unit.schema.json` (rule 2 is not in JSON Schema) and records both violations in `provenance.generator_rules`. Contracts v3 later resolved this by making both shapes extended-tier features (D15).

## 7. Files

`unit.json` (`u_24040c63cfb5c31f`), `native/{s1..s5}.zed`, `native/relationships.{txt,json}`, `native/plan.json`, `native/gen_plan.py`, `build/{build.sh,Dockerfile.zl,build.txt}`, `run.sh`, and `logs/<build>.<config>.{jsonl,summary.txt}`, `logs/<build>.<config>.<scenario>.engine.txt`, `logs/image.*.json`, `logs/version_check.txt`.
Run: `./run.sh` (it builds v1.47.0 first if `zl/spicedb:v1.47.0-build` is missing; set `ZL_SPICEDB_SRC` to an empty dir for the clone). Takes about 4 min.
