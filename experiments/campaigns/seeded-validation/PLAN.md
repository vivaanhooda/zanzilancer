# Plan: seeded-fault validation run

Fixed before any seeded fault is switched on. After the first fault-on campaign, nothing here changes, and neither do the generator, oracles, toy engine or runner. If something turns out to be broken, the run stops and is reviewed. A fix means rerunning everything and reporting both runs.

## What this run shows, and what it does not

The 30 seeded faults (`bench/seeded_faults/catalogue.json`) and the generator's history knobs (D22) were both modelled on historical bugs. Detecting the faults therefore shows that the tester works: its oracles catch this class of mistake when it is present. It does not estimate how many bugs the tester finds in real engines. No real engine runs in this validation.

## Threshold (unchanged, never lowered)

- At least 24 of the 30 seeded faults detected in the threshold arm.
- All 30 faults stay in the denominator, including those no arm can reach (see Known limits).
- The false-positive rate is measured per oracle family.

## Code and binaries

- Reviewed code: `934d3e2`. The checkout's code equalled it at the start: `git diff --quiet 934d3e2 HEAD -- . ':!*.md'`.
- The run tool is `experiments/campaigns/seeded-validation/seeded_validation.py`. The settings are in `config.json` next to it, and the corpus hashes in `corpora.json`.
- The pilot ran at `a9b3c28` and its summary was committed at `092715d` (`experiments/results/seeded-validation-run1/pilot_summary.json`).
- Campaign commit = the commit that adds this file. `bin/zl` and `bin/genstat` are rebuilt at it with `go build`. `seeded_validation.py run` refuses binaries that are dirty or not built at `HEAD`, and refuses a dirty tree. The toy build is stamped `seeded-<campaign commit>`, and the control is `ref-<campaign commit>`.
- Every output stays under `bin/g05/` (git-ignored) until the results commit.

## Arms (threshold arm first)

| Arm | Role | Policy |
|---|---|---|
| `full` | threshold arm | `generate.ArmPolicy("full")`: the default policy at the campaign commit (shape covering, witness and state sequences; history knobs on) |
| `full_nohist` | secondary, always reported | as `full`, with the history knobs inspired by the CVE reproductions off (D22) |
| `naive_filtered` | secondary, always reported | random baseline, modules filtered by the engine constraints |

The verdict is taken from `full` alone. The secondary arms are reported next to it, never in place of it.

## Corpora and clean-room

- Units come from `genstat -units` (`bin/genstat -n 30 -seed S`, S = 1..10). `genstat` writes one JSON-lines file per arm under the merged OpenFGA + SpiceDB constraints. Only the three arms above are used.
- `corpora.json` records the sha256 of every corpus file. `seeded_validation.py run` refuses to start if any of them differs.
- Clean room: none of the 30 hand-written trigger units (`bench/seeded_faults/triggers/`) is in any corpus. `seeded_validation.py` checks every unit id against the triggers' unit ids, and every line against `denylist.sha256.proposed`, before writing `corpora.json`. Result: 0 of 30 trigger units in any corpus.

## Size (from the pilot)

Pilot, all faults off: 20 units per arm, seeds 101 and 102, k = 3, 8 workers, 13 configs for the toy engine.

| Arm (toy, faults off) | Wall time per unit | Peak RSS (one process) |
|---|---|---|
| `full` | 1.32–1.35 s | ≤ 287 MiB |
| `full_nohist` | 1.20–1.35 s | ≤ 265 MiB |
| `naive_filtered` | 0.69–0.78 s | ≤ 191 MiB |

The `adapters/ref` control (3 configs) costs about 0.2 s per unit. All 12 pilot campaigns gave 0 discrepancies and 0 refusals. A re-run of the same manifest gave identical observations (150,813 slots) and identical discrepancies.

Fixed sizes (`config.json`):

| Setting | Value | Why |
|---|---|---|
| Seeds per arm | 10 (1..10) | fixed in advance |
| Units per seed | 30 base units | the largest size that fits one working day at the pilot cost (below) |
| `k` | 3 | repeats are what the cache faults and O2 `repeat_stable` need; 3 is the `zl` default |
| Config matrix | the toy profile's full planned matrix, as `zl manifest` selects it (13 configs on the pilot corpora) | no axis is dropped; the seed drives the planner, so the fault-on and fault-off twins share configs |
| `generator_policy.executor` | `wall_ms` 30000, `rss_mib` 1024, for every arm | the `zl` defaults; pilot peak RSS < 300 MiB, and every pilot campaign completed |
| Workers | 8 (of 10 CPUs) | leaves headroom on a shared machine |

Campaigns: 3 arms × 10 seeds × (1 fault-off + 30 fault-on + 1 ref control) = 960 campaigns, of which 900 have a fault on.

Estimated time: about 1.3 s per unit × 30 units × 31 toy campaigns per seed for each of `full` and `full_nohist`, about 0.75 s for `naive_filtered`, plus about 5 s of tool overhead per campaign. That comes to about 1 hour per seed for all three arms, so about 10 hours in total on one M1 Pro with 16 GB. Nothing else heavy runs on the machine meanwhile. The run is not cut short if it takes longer.

Disk: fault-off and ref stores are kept, zstd-compressed, under `bin/g05/run/stores/`. A fault-on store is deleted once its record is written, and the record keeps the store's sha256: 900 compressed stores would take about 9 GB of a shared disk. Any campaign can be rebuilt from its manifest (corpus hash, seed, fault, commit).

## One campaign

For each arm and seed:

1. fault-off twin: toy engine `seeded-<commit>`, `run_mode: validation`, `seeded_fault_set: []`.
2. ref control: `ref-<commit>` (`adapters/ref`), same corpus, `run_mode: validation`, no faults.
3. one campaign per fault: `seeded-<commit>`, `run_mode: validation`, `seeded_fault_set: [<fault id>]`. The planner switches `fault.<id>` on in every config.

All campaigns use all six oracle families (`O1`..`O6`), the injected clock, and the same seed for planner and corpus. A campaign refused at startup (version range, replay, clean-room or any other reason) stops the run. A version-range or replay refusal is treated as a runner bug and reported.

## Definitions

- Discrepancy key: (unit_id, invariant_id, config set). The config set is the set of axis maps of the observations the discrepancy cites, with the `fault.*` keys removed.
- Detected on a seed: the fault-on campaign has at least one discrepancy whose key does not occur in the fault-off twin, which has the same arm, seed, corpus and configs.
- Detected: detected on at least one of the 10 seeds of the arm. Per-seed detection is reported too, as k/10 with a 95% Wilson interval.
- Families of a fault: the families of its new discrepancies, counted per seed.
- Time to first detection: the 1-based corpus position of the first base unit that carries a new discrepancy, per seed, censored at 30 (shown as `>30`). Wall seconds from the first stored unit are reported as secondary, because workers run in parallel.
- Why undetected, for each undetected fault:
  - no unit reached it: only where the README names a static precondition that no unit of the arm meets: SF-10 needs `update_model`; SF-29 needs `at_least_as_fresh` with a token; SF-30 needs `at_exact_snapshot` with a token. The toy engine has no reach counter, so reach is not measured otherwise.
  - answer never changed: no observation slot differs from the fault-off twin, on any seed.
  - changed, no oracle flagged: some slot differs, and no new discrepancy appeared.
  - A slot is (unit, config axes without faults, query source, query index, batch item, repeat, op cursor). It differs if its `decision_json` differs, or if it exists in only one run.
- Predicted vs seen: every fault's seen families are compared with the catalogue's `expected_families`. Both "seen, not expected" and "expected, not seen" are listed.
- False positives, all faults off, per arm, per family, for the toy engine and for the `adapters/ref` control:
  - per comparison: discrepancies ÷ the `comparisons` measurement of that family, with a Wilson interval;
  - per unit: base units with at least one discrepancy of the family ÷ base units.

## Known limits, stated before the run

These are not fixed for this run. The generator and faults stay as they are.

1. Conditions: the reference does not evaluate conditions, so O1 cannot catch the conditioned-only faults (SF-01, 02, 03, 05, 06, 16, 20, 21). Those need O2 or O3.
2. SF-10 needs an `update_model` op after the write. The generator never emits `update_model`: 0 units in any corpus (`corpora.json`). SF-10 is unreachable in every arm and stays in the denominator.
3. Revision tokens: `naive_filtered` has no token reads (0 units with `at_least_as_fresh` or `at_exact_snapshot`), so SF-29 and SF-30 are unreachable in that arm. In `full` and `full_nohist`, 0–7 units per seed carry an `at_exact_snapshot` token, and 5–17 an `at_least_as_fresh` token.
4. No cyclic data: `CyclicData` is off in the default policy, and `genstat` counts 0 units with cyclic data in every corpus (`cyclic_data_units` in each seed's `genstat.json`, whose hash is in `corpora.json`). The faults that act inside a cycle (SF-04 data cycle, SF-14 cycle below a subtract, SF-18 cyclic component under strategy B) are therefore expected to stay undetected unless the model alone makes a cycle. They are not switched to "unreachable" automatically, because the toy engine has no reach counter. Each is reported with the answer-change test above.
5. Rare triggers: other faults need shapes that random units seldom have: depth above the limit (SF-15, SF-25), list-valued context (SF-06, SF-21) and duplicate batch items (SF-22). They may go undetected at 30 units × 10 seeds.
6. The faults and the history knobs share their origin (see the top of this file). A high detection rate in `full` is therefore expected to exceed the rate on real engines.

## If the threshold is missed

The result is reported as it is, with the per-fault reasons. Nothing is tuned and nothing is rerun to change the outcome.

## Reproducibility check

After the main run, one seed (`full`, seed 1: off, ref and all 30 faults) is run again into `bin/g05/rerun/` with the same binary. `seeded_validation.py rerun-check` compares every record field except timing, store size and campaign id. The result is committed as `experiments/results/seeded-validation-run1/rerun_check.json`.

## Outputs (`experiments/results/seeded-validation-run1/`)

- `summary.json`: the fault × family matrix, per-seed counts with Wilson intervals, time to first detection, the FP tables, the undetected reasons, and the mismatches with the catalogue, for every arm, threshold arm first.
- `records.json`: one record per campaign (manifest sha256, corpus sha256, plan counts, refusals, the comparison with the fault-off twin, and the store sha256).
- `REPORT.tables.md`: the tables, generated by `seeded_validation.py report`.
- `REPORT.md`: the written report, quoting only those files.

The first fault-on campaign's start time is taken from its record. This file's commit time comes from `git log`. Both are shown in the report.
