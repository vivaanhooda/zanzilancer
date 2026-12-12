# Result: seeded-fault validation, run 1

The target was not met. The threshold arm `full` detected 13 of 30 seeded faults (Wilson 95% [0.27, 0.61]); the target was 24. False positives: 0 in every family, for the toy engine and the `adapters/ref` control, in every arm.

Every number below comes from files in this folder, written by code:

- `summary.json`, `records.json`, `REPORT.tables.md` and `manifests.jsonl.gz` (all 960 campaign manifests, each checked against its record's sha256) from `experiments/campaigns/seeded-validation/seeded_validation.py report`;
- `diagnosis.json` from `experiments/campaigns/seeded-validation/diagnose.py`;
- `rerun_check.json` from `seeded_validation.py rerun-check`;
- `pilot_summary.json` from `seeded_validation.py pilot`.

The plan is `experiments/campaigns/seeded-validation/PLAN.md`. Read it first: it states what this run can and cannot show.

## Run facts

| | |
|---|---|
| Plan commit (= campaign commit) | `01d5307`, 2026-12-02 10:50:20 +05:30 (05:20:20 UTC) |
| First fault-on campaign started | 2026-12-02 05:21:09 UTC (`records.json`, `started_at`): 49 s after the plan commit |
| Binary | `bin/zl` built at `01d5307`, clean; toy engine `seeded-01d5307…`, control `ref-01d5307…` |
| Campaigns | 960 of 960 completed: 3 arms × 10 seeds × (30 fault-on + 1 fault-off + 1 ref control). All at the campaign commit, `run_mode: validation`, 0 refused, 0 rejected |
| Size | 30 base units per seed, k = 3, 13 toy configs, executor limits 30000 ms / 1024 MiB, 8 workers |
| Campaign wall time | 8.57 h in total (`full` 3.98 h, `full_nohist` 3.18 h, `naive_filtered` 1.41 h); the plan estimated about 10 h |
| Clean room | 0 of the 30 trigger units in any corpus (`experiments/campaigns/seeded-validation/corpora.json`) |
| Reproducibility | `full` seed 1 (32 campaigns) run again with the same binary: identical in every field except timing, store size and ids (`rerun_check.json`) |

The run was stopped once by hand on 2026-12-02, after 28 campaigns, and resumed on 2026-12-11 from the same commit, binary and corpora. The campaign running at the stop (`full` seed 1, SF-27) left a partial store with no record. That store was deleted, and the campaign ran again from the start on resume. Nothing else changed between the two sessions.

## Detection, threshold arm first

| Arm | Detected | Wilson 95% | Detected on all 10 seeds |
|---|---|---|---|
| `full` (threshold arm) | 13 / 30 | [0.27, 0.61] | 4 |
| `full_nohist` | 8 / 30 | [0.14, 0.44] | 5 |
| `naive_filtered` | 6 / 30 | [0.10, 0.37] | 1 |

The faults detected in `full` are SF-01, 07, 13, 15, 16, 17, 20, 24, 25, 26, 28, 29 and 30. Three more are detected only in a secondary arm: SF-19 and SF-22 (`naive_filtered`) and SF-27 (`full_nohist`). That makes 16 of 30 over all arms. The threshold counts `full` alone.

The fault × family matrix, per-seed counts with Wilson intervals, time to first detection and the predicted-vs-seen families for every arm are in `REPORT.tables.md`.

### Time to first detection

The unit of measure is the corpus position of the first base unit with a new discrepancy, censored at 30 (`>30`). Two caveats:

- A position is an upper bound, because discrepancies on derived units are not positioned. `d` marks a seed whose new discrepancies are all on derived units.
- The first version of the report printed `>30` for those seeds. That was a reporting bug, fixed in the report code after the run. The data did not change.

In `full`, SF-07 and SF-29 are found within the first 7 units on all 10 seeds.

## Why 17 faults went undetected in `full`

| Reason | Faults (threshold arm) |
|---|---|
| No unit reached it (static precondition never met) | SF-10: the generator never emits `update_model` (stated in the plan) |
| The answer never changed on any seed | SF-02, 03, 04, 05, 06, 08, 09, 11, 18, 19, 22, 23 |
| Changed only in the main run, not on rebuild | SF-12, 14, 21: see "Answers that did not reproduce" below. On rebuild the answer never changes |
| Changed, reproducibly, and no oracle flagged it | SF-27 |

So in the threshold arm, 16 of the 17 misses are generator reach: no unit ever made the faulty engine answer differently from the correct one. The oracles had nothing to see. As stated in the plan, SF-04 and SF-18 act inside cycles, and no unit contains cyclic data. SF-14 also needs a cycle, and its answer never changes on rebuild.

### Changed answers that no oracle flagged (all arms, `diagnosis.json`)

`diagnose.py` rebuilt every fault-on campaign that changed answers without being detected (18 campaigns). It used the campaign binary and kept manifest, and compared each rebuild with the kept fault-off store. Twelve reproduced exactly; the transitions fall into three groups:

1. COND is not compared. The answer moves between a definite verdict and COND: SF-20 (`full` seeds 9 and 10; batch items ALLOW → COND and DENY → COND) and SF-27 (`full` seed 8, `full_nohist` seed 5; ListSubjects item verdicts ALLOW → COND). The oracles flag ALLOW ↔ DENY, and the reference does not evaluate conditions, so these are not violations under the current rules.
2. An error becomes an answer. SF-15 (`full` seed 7), SF-25 (`full` seed 7) and part of SF-24 (`full` seed 10): the fault-free engine answers `resource_exhausted` (DEPTH), and the faulty one answers ALLOW, DENY or a list. Under the error lattice a decision against a depth error is measured (`error_vs_answer`), not flagged. The README predicted exactly this shape for SF-15 and SF-25. Both were still detected on one seed each, by O1 and O2.
3. ListObjects drops or adds items, and no oracle flags it. SF-26 (`full` seed 9; `full_nohist` seeds 4, 6, 7 and 10): complete lists lose objects. Part of SF-24 (`full` seed 10): empty lists gain ALLOW items. On other seeds the same faults are detected by O1 and O3. The cause is not determined. Candidates are queries the oracles skip (for example `skipped_stale_permitted`), or conditioned items. This question is still open.

### Answers that did not reproduce

Six campaigns changed answers in the main run but not on rebuild, where they changed nothing: SF-12, SF-14 and SF-21 in `full`, and SF-11, SF-19 and SF-26 in `full_nohist` (`diagnosis.json`, `reproduced: false`).

- In each case the change was on a single unit, in 30–57 slots: the size of one unit × config job.
- The two slowest of them ran at 68–76 s, against a median of about 45 s, while the machine was in use.
- This fits a worker that hit its wall limit. The runner then stores every slot of that job as a `harness` error, and no oracle ever sees those.
- The fault-on stores were deleted after their records were written (as the plan says), so this cannot be confirmed.
- Harness slots are never oracle inputs, so a limit hit removes evidence. None of the six is detected on rebuild either, so the detection count is unaffected.
- The planned reproducibility check (`full` seed 1) is identical. Strictly, though, the main run was not deterministic in these 6 of 900 fault-on campaigns.

## Predicted vs seen families (`full`)

| Fault | Seen, not expected | Expected, not seen |
|---|---|---|
| SF-07 | O3, O4 | |
| SF-13 | | O5 |
| SF-15 | | O4 |
| SF-16 | O3 | |
| SF-24 | O4 | |
| SF-25 | | O3 |
| SF-26 | O4 | |
| SF-28 | O4 | |
| SF-29 | O1, O3 | |
| SF-30 | O1, O2 | |

The other three detected faults (SF-01, 17 and 20) were seen exactly in their predicted families. The secondary arms' mismatches are in `REPORT.tables.md`.

## False positives (all faults off)

0 discrepancies in every family (O1–O6), every arm, for both the seeded toy engine and the `adapters/ref` control:

- `full`: 11.96 M comparisons on the toy engine and 2.39 M on the control, over 300 base units each.
- Over all arms: 38.8 M comparisons.

Per-family comparisons and Wilson intervals are in `REPORT.tables.md`. The 95% upper bounds per comparison range from 5.2e-7 (O2, toy engine, `full`) to 1.7e-4 (O5, control, `full_nohist`); per unit the bound is 1.26% (0 of 300). O5 made 0 comparisons in `naive_filtered`, so its rate there is not measured. Wilson intervals are printed to 4 significant figures. The first version rounded them to 4 decimals, which printed these bounds as 0. That was fixed in the report code after the run; the data did not change.

## What this does and does not show

The faults and the history knobs were both modelled on the same historical bugs. A detection rate here therefore says the tester works on this class of fault. It does not estimate bug-finding on real engines.

In this run:

- The oracles were not the bottleneck.
  - In `full`, every fault whose answer changed reproducibly was caught on some seed, except SF-27, where the change is COND-only.
  - There were no false positives.
- The generator's reach was the bottleneck.
  - 12 faults never changed an answer at 30 units × 10 seeds.
  - SF-10 cannot be reached at all.
- The history knobs helped. `full` detected 13 faults against 8 for `full_nohist`.
- A wider net would not reach the target either. Even counting a fault detected in any arm gives 16 of 30, still below 24.

As the plan says, the result stands as reported. Nothing was tuned or rerun to change it.
