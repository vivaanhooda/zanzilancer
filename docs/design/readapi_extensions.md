# Read API: behaviour, extensions and demo bundles

`zl serve` implements every route of the frozen contract `contracts/v3/readapi.openapi.yaml` (zl-readapi/3). It also adds the routes below, under `/api/v1/x/`. Nothing in the contract changes. Code: `runner/readapi/`, `cmd/zl/serve.go`.

Example responses for every route, recorded from `zl demo` on the bundles below, are in `readapi_examples.json` (lists cut to two items, long strings cut).

## Running

```text
zl serve -store FILE [-store FILE ...] [-bundle DIR ...] [-addr 127.0.0.1:7474] [-replay-speed 1] [-root .]
zl demo  [-dir demo-data] [-addr 127.0.0.1:7474] [-replay-speed 1]
```

- `-bundle` takes a bundle directory (it holds `bundle.json`) or a directory of bundles.
- `zl demo` serves every bundle under `demo-data/`. It refuses to start if any bundle has `kind: fixture` or any store has `store_meta('fixture')`.
- `-root` is the repository root. The `/x/` routes read result files below it.
- The server binds to localhost and needs no network: `zl demo` was checked with outbound traffic denied when it was built.
- CORS is open (`Access-Control-Allow-Origin: *`), so a front end on another port can call it.

## Behaviour every route shares

### Envelope and meta

Every response is `{data, meta}`. Errors are too: `data` is then `{"error": "..."}`. `meta` has every field the contract requires. Two optional fields are additive:

- `stores`: when a response read more than one store, the list of `{path, sha256}`. `store_sha256` is then the sha256 of the sorted lines `"<sha256>  <path>\n"`.
- `files`: the repository or bundle files an `/x/` response read, each with its sha256. For a file-only response, `store_sha256` is that file's sha256, or the combined hash if there are several files.

### `meta.source`

| Source | When |
|---|---|
| `fixture` | The store has `store_meta('fixture')`, or the bundle has `kind: fixture` |
| `replay` | The store is part of a recorded bundle, or it is a `-store` whose campaigns have all ended. `/x/` file routes are also `replay`: they serve recorded results |
| `live` | A `-store` with a campaign that has no `campaign_end` row, and the store (or a non-empty `-wal`) was written in the last 2 minutes |

A response that mixes sources carries the least trustworthy one: `fixture` over `replay` over `live`. `replay_of` lists `"<campaign_id> recorded <campaign_end.ended_at>"` for each campaign, and `"<path>@sha256:<12 hex>"` for each file.

### `query_id`

`meta.query_id` names a registered query. `GET /x/queries` lists every id with its SQL or a description of the computation, so any chart can cite exactly what produced it.

### The public filter

A discrepancy is visible only when its current triage event (the latest `triage_events` row for that `disc_id`, view `triage_current`) has `public_ok = 1`. A discrepancy with no triage event is not visible. So a discrepancy that was made public and later withdrawn (`public_ok = 0` in the latest event) is hidden again.

What this means for each kind of response:

- Visible discrepancies are the only ones listed, streamed, counted, or used in heatmaps and walkthroughs.
- Every response that aggregates discrepancies carries `meta.hidden_count`, the number of non-visible rows it left out.
- `GET /discrepancies/{id}` for a hidden id and for an id that does not exist return the same 404 body. That body has no campaign ids and no store sha256, and its source is `fixture` (the most cautious source).
- `campaign_end.summary_json.discrepancies` counts every row, so `/campaigns/{id}` drops it. When a campaign has hidden discrepancies, `/campaigns/{id}` also withholds `summary.measurements` and `counts.by_answer`, like `zl store summarize -counts-only`. It lists what it withheld in `data.withheld`.

### Witness graphs

Witness graphs come from `core/semantics.Evaluate`, run on the discrepancy's unit:

- The unit is the minimised one if `minimizations` names one (the minimiser is not built yet, so for now it is always the base unit).
- The query is the query of the first observation on that unit.
- The state is the final state for a final query. For an opseq query, it is the ops before that query (`runner/worker/protocol.go` `Slots`).

When there is no graph, `witness_note` says why: the unit is not stratified, an expand or error answer has no witness, or no observation is on the discrepancy's own unit. The reference does not evaluate conditions, so a conditioned answer is `COND` in `reference_answer`.

### Timeseries (`/campaigns/{id}/timeseries`)

The runner writes no `metrics_ts` or `coverage_samples` rows yet. If those rows exist, they are served as recorded (`data.basis: "metrics_ts"`). Otherwise the series are derived from store timestamps (`data.basis: "derived"`, `data.t0`):

| Metric | Derived from |
|---|---|
| `units` | `units.created_at`. The runner writes a job's units when the job starts |
| `decisions` | observations, counted at their unit's `created_at` |
| `throughput_dps` | `decisions` per bucket (not cumulative), divided by the bucket length in seconds |
| `discrepancies` | visible discrepancies at `created_at` |
| `distinct_signatures` | the first visible discrepancy of each signature |
| `*_coverage` | `coverage_samples` only. When there are none, `points` is `[]` and `data.note` says it was not recorded |

- Cumulative series run from bucket 1 to the last event. Each point is `[bucket end ms, value]`.
- `t0` is the campaign's first unit, not `campaigns.started_at`. `started_at` is when the manifest was made, and for the rebuilt seeded campaigns that is the original 2026-12-02 run.

### SSE (`/campaigns/{id}/events`)

Recorded campaigns are replayed with these events:

- one `metric` event per 1000 ms bucket: `data: {at_ms, values: {units, decisions, discrepancies, distinct_signatures}}`;
- one `discrepancy` event per visible discrepancy at its `created_at`: `data: {at_ms, discrepancy}`;
- a final `end` event.

The pace is `-replay-speed`; `?speed=` overrides it for one stream. Live campaigns are polled once a second and end when `campaign_end` appears. Every event's `data` is an Envelope. There are no `coverage` events, because no coverage is recorded.

### Other contract routes

| Route | Behaviour |
|---|---|
| `/oracle-power` | The columns are campaign groups: the seeded fault set, `fault-off`, `ref control`, or `engine@version`. `detected` = campaigns in the column with at least one visible discrepancy of the family (the row). `total` = campaigns in the column |
| `/bench/subjects` | `bench_subjects` rows with `public = 1`, plus the `bench_subject` of each bundle, with the number of replay campaigns |
| `/bench/subjects/{id}/replays` | The CVE replay data, described below |
| `/divergences` | The bundle file with role `divergences` |

## Additive routes (`/api/v1/x/...`)

| Route | Data | Source |
|---|---|---|
| `/x/validation` | `threshold` (arm `full`: detected, total, needed 24, passed, Wilson 95%); `arms.<arm>`: per-fault matrix rows (id, SF number, mechanism, modelled on, expected and seen families, seeds detected / run, seeds detected by family, why undetected), false-positive comparisons and discrepancies per side (`ref`, `seeded`) and family; `false_positive_comparisons_total` (38,811,382) and `false_positive_discrepancies_total` (0) | `experiments/results/seeded-validation-run1/summary.json`, `bench/seeded_faults/catalogue.json` (catalogue triggers are not served) |
| `/x/facts` | `items[]: {id, label, value, source, sha256}`. Each value is read from its source file on every request, by a pattern in `runner/readapi/ext.go` (`Facts`). If a file stops saying it, the item gets `error` and a `null` value | the fact-sheet sources |
| `/x/findings` | `items[]`: class-level findings from `docs/design/findings_public.json`. The server rejects the file if a finding has any key outside `label, class, engine, layer, symptom, default_config, severity_reasoning, how_found, how_validated, disclosure_status, credit`, or a non-string value. So a model, tuples, queries, seeds or ids cannot slip in | `docs/design/findings_public.json` (reviewed by the disclosure lead) |
| `/x/bundles` | Every served `bundle.json`: provenance, commits, sha256s and campaign labels | bundles |
| `/x/queries` | `items[]: {query_id, sql}` | the registry in `runner/readapi` |
| `/x/walkthrough/unit` | A real unit: the unit of a visible discrepancy, with its size, shape sha and generator | store |
| `/x/walkthrough/witness` | That unit's reference witness graph for the disagreeing query, the reference answer and the engine's answer | store + `core/semantics` |
| `/x/walkthrough/comparison` | That discrepancy's observations and their configs (the oracle comparison) | store |
| `/x/walkthrough/pipeline` | Pipeline stages with real counts for that campaign: generator (base units), witness synthesis, planner (configs, derived units), engine (issued queries, observations), oracles (comparisons per family, withheld if anything is hidden), store (visible discrepancies by family), minimiser (`"next: not built yet"`, with the `minimizations` row count) | store |
| `/x/walkthrough/oracles` | For O1–O6: the first visible discrepancy of the family, its observations and config axes, or `example: null` with a note | store |

The walkthrough routes pick the discrepancy that drives a scene this way:

- `?disc=<id>` picks a visible discrepancy directly.
- Otherwise the route takes the first visible discrepancy by `disc_id` of `?family=` (default `O2`), in `?campaign=` or else in the served seeded-fault campaigns, that has an observation on its own unit. That rule keeps the choice deterministic.
- A caller can pin a scene with `?disc=`. The default O2 example is from SF-01 and involves a conditioned tuple, so its reference answer is `COND`.

## CVE replay data (`/bench/subjects/CVE-2026-33729/replays`)

`data.subject` is the subject row, plus:

- `unit_id`: the replay unit;
- `expected`: the hand-derived correct answer per request context, from the subject README §3–§4.

`data.replays[]` has one entry per campaign (v1.13.0, then v1.13.1). Each entry carries `campaign`, `engine_builds` (image digest, arch, emulated), `configs`, `discrepancies[]` (visible, with their observation ids) and `units[]`.

Each unit is `{unit_id, role ("subject unit" | "derived: <rule>"), unit, steps[]}`. Steps are in issue order (`runner/worker/protocol.go` `Slots`), per config: opseq queries in place, then final queries, each k = 3 times in a row, with batch items in order. Each config ran in its own engine process.

Each step has these fields:

- `seq`, `config_id`, `query_source`, `query_index`, `batch_item_index`, `repeat_index`, `op_cursor`, `api`;
- `request`: the query, with its context;
- `verdict` or `items` (`items` is `null` for answers that are not lists), `error_class`, `decision`, `latency_us`, `obs_id`;
- `expected`, and `wrong` (`null` when no expected answer applies; list expectations apply to the subject unit only);
- `discrepancies`: the visible disc ids that name this observation.

The recorded run reproduces the subject README:

- On v1.13.0 with the cache on, Check ctx2 after ctx1 answers ALLOW (expected DENY).
- BatchCheck [ctx1, ctx2] answers ALLOW for both items, with the cache on and off (README §4, correction of 2026-12-01).
- O2 flags 13 discrepancies and O3 flags 5.
- v1.13.1 answers every step as expected, with 0 discrepancies.

## Bundles (`demo-data/`)

A bundle is a directory with `bundle.json` (`bundle_version: zl-bundle/1`):

- `name`, `kind` (`replay` or `fixture`), `title`, `description`, `campaign_labels`, and an optional `bench_subject`;
- `stores[]: {path, sha256, bytes, campaign_ids}` and `files[]: {path, role, sha256, bytes}`;
- `tool_commits` (from the campaigns' manifests), `recorded_at` (the newest `campaign_end`), `sealed_by_commit` and `sealed_at`.

`zl bundle seal -dir DIR` writes the pinned fields. The server checks every sha256 and size at startup and refuses a bundle that changed, or one whose store still has a non-empty `-wal`. Stores are git-ignored (`*.sqlite`): `bundle.json` pins them by sha256, and each bundle has a rebuild script in `demo-data/tools/`.

| Bundle | Contents | Rebuild |
|---|---|---|
| `seeded` | Seeded-fault validation run 1, arm `full`, seed 1, 7 campaigns: fault-off twin, ref control, SF-01, SF-07, SF-20, SF-24, SF-30. Rebuilt from the kept manifests (sha256 checked against `manifests.jsonl.gz`) with zl built clean at `01d5307`, then `zl oracles`. Discrepancy counts equal `records.json` (1672, 1891, 364, 56, 145; 0 and 0) | `tools/build_seeded.sh /tmp/zl01` |
| `cve-2026-33729` | Two dev campaigns on the OpenFGA container adapter: v1.13.0 and v1.13.1 at their pinned digests, native arm64, `check_query_cache.enabled` off and on, k = 3. Both are marked `outside_profile_range` (D26) | `tools/build_cve.sh /tmp/zlhead /tmp/zl-worker-openfga` |
| `divergences` | D1–D5 from the "Cross-engine differences" table of `docs/research/engine-settings.md`, each with the recorded entries of `bench/stage0/nasty/{,probes/}results/divergences.json`. Candidates, never bug verdicts | `python3 -I tools/build_divergences.py` |

Triage in the demo stores: every discrepancy in the `seeded` and `cve-2026-33729` stores was marked public by `zl triage publish -author vivaan`. These are seeded faults in the toy engine and a public, fixed advisory. `zl triage publish` enforces three rules:

- it accepts only the disclosure lead as `-author`;
- it refuses any campaign on an engine build inside its profile's version range, so it cannot publish findings on current releases;
- it only appends rows.
