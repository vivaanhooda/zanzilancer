# ZanziLancer analysis plan (pre-registration)

This analysis plan is a draft and was never finalised. It would have become the pre-registration only once a commit said so and its hash was recorded as `analysis_plan_commit` in every final-campaign manifest, before those campaigns ran. The project stopped before the final campaigns, so it never did.

The research questions, designs and methods below are condensed from the original research plan. Nothing here adds numbers that were not in that plan. Undecided items are marked TBD.

## Research questions and designs

| RQ | Question | Design | Notes |
|---|---|---|---|
| RQ1 locus | Where do published semantic faults in ReBAC engines live, and what input/configuration conditions are needed to observe them? | Corpus study over all advisories and changelogs of five engines. Locus and trigger coded by two raters | Output: locus distribution and trigger-condition table. Empirical basis of H1 |
| RQ2 detection vs practice | Does ZanziLancer detect faults that the engines' own test suites, the AuthZEN interop scenarios and naive random testing do not? | AuthzBugBench replay: ZanziLancer vs baselines 1–2, 24 h budget per subject per tool, 10 seeds | Report detection and time-to-detection, with survival curves |
| RQ3 value of a specification | How much does an executable reference semantics add over specification-free oracles, in faults, false positives and engineering cost? | Ablation: full vs O1-only vs no-O1, on AuthzBugBench and mutants | "The Cedar question". Also report the engineering cost (lines, person-hours) of O1 |
| RQ4 generation ablation | What is the marginal contribution of shape-covering generation, witness-directed synthesis, state/op-sequence generation and coverage feedback? | Factorial ablation of those generator components, 10–20 seeds, fixed budget | Main-effects and interaction analysis |
| RQ5 false positives and triage | FP rate per oracle family, causes, triage cost per true fault | Sample of n ≥ 150 discrepancies stratified by family. Two-rater classification, with time recorded | FP rate with CIs, plus an agreement statistic |
| RQ6 mutation sensitivity | Against fault injections distilled from real fix diffs, what is the detection rate per family, and which fault classes stay invisible? | Mutant detection per family per engine | Also report the mutants killed by vendor suites |
| RQ7 scalability | How do detection rate and throughput vary with model size, graph size, recursion depth and configuration width? | Scaling sweep over model size, graph size, recursion depth and configuration width | Detection-rate and cost curves. Minimum input size per detected fault |
| RQ8 realism | Do generated models resemble real ones structurally, and does detection hold inside the real-model envelope? | Shape-distribution comparison to the real-model corpus. Re-run RQ2 restricted to the real envelope | Answers the "artificial benchmark" objection |
| RQ9 blind discovery | Under a clean-room protocol, does the approach find previously unknown faults in current releases, and how severe are they? | Blind campaigns on current releases under the clean-room protocol, plus the disclosure pipeline | Report found/confirmed/fixed counts with dates and CVE/GHSA ids where issued |

## Seeds per arm

- Randomized techniques are compared over 10–20 independent seeds per arm (target 20), with identical budgets ("≥ 10, preferably 20", following Arcuri & Briand 2011).
- TBD: the RQ2 row says "10 seeds", the lower end of this range. Whether RQ2 uses 10 or 20 must be decided before the plan is committed.
- TBD: the budget per RQ, other than RQ2's 24 h per subject per tool.

## Statistical tests

| Quantity | Method |
|---|---|
| Time-to-detection | Kaplan–Meier survival curves + log-rank tests. Runs that exhaust the budget are right-censored at the budget. No means over completed runs only |
| Detection counts | Mann–Whitney U + Vargha–Delaney Â12 effect size |
| Proportions (mutation score, FP rate) | Wilson confidence intervals (confidence level: TBD) |
| Paired per-subject comparisons | Exact McNemar test |
| Multiple comparisons across the RQ4 factorial arms | Holm correction (family-wise α: TBD) |
| Rater agreement (locus coding, FP classification, mutant realism) | Cohen's κ, with disagreements settled by a documented adjudication rule (see below) |

### Adjudication rule

TBD. It has to be written down here before any rating starts, and has to say who adjudicates, whether the adjudicator sees the raters' labels, and how ties are recorded. Both raw κ and post-adjudication labels are reported.

## Exclusion rules

TBD. To be decided before the final campaigns: how harness-error observations (error class `harness`) are treated, campaigns rejected at startup (`rejected_reason`), crashed runs, and flaky environments. Every exclusion must be counted and reported.

## Replay and blind results are reported separately

- Replay campaigns (`run_mode=replay`, which may use bench-derived inputs) and blind campaigns (`run_mode=blind`, clean-room: no corpus input or unit with `derived_from_bug=true`, plus the denylist check) are analysed and reported separately. They are never pooled.
- `validation` and `dev` runs are never reported as results.
- Each reported number cites the campaign ids, `config_matrix_sha`, `policy_sha` and `clean_room_sha` from its manifests.

## Primary vs secondary outcomes

TBD. The primary outcome per RQ has to be picked before committing (for example, for RQ2: detected subjects and time-to-detection). Everything else is secondary and labelled as exploratory.

## Kill criteria

Thresholds and kill criteria (K1–K8) are never lowered silently. Any change needs a recorded decision (`docs/decisions.md`) made before the affected campaigns run.
