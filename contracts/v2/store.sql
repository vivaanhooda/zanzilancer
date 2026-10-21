-- ZanziLancer result store, contract v2 (zl-store/2). SQLite >= 3.35.
-- One file per campaign bundle (or a merged file with many campaigns).
-- Append-only: every table rejects UPDATE and DELETE via triggers. Triage state is
-- derived from triage_events (latest event per disc_id wins); nothing is ever edited.
-- JSON columns hold documents valid against contracts/v2/*.schema.json.

PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS store_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
INSERT OR IGNORE INTO store_meta(key, value) VALUES ('store_version', 'zl-store/2');

CREATE TABLE IF NOT EXISTS campaigns (
  campaign_id     TEXT PRIMARY KEY CHECK (campaign_id GLOB 'c_*'),
  run_mode        TEXT NOT NULL CHECK (run_mode IN ('replay','blind','validation','dev')),
  manifest_json   TEXT NOT NULL CHECK (json_valid(manifest_json)),
  manifest_sha    TEXT NOT NULL CHECK (length(manifest_sha) = 64),
  clean_room_sha  TEXT NOT NULL,
  started_at      TEXT NOT NULL,
  rejected_reason TEXT            -- non-NULL => startup rejected (e.g. clean-room violation); no rows follow
);

CREATE TABLE IF NOT EXISTS campaign_end (
  campaign_id TEXT PRIMARY KEY REFERENCES campaigns(campaign_id),
  ended_at    TEXT NOT NULL,
  status      TEXT NOT NULL CHECK (status IN ('completed','budget_exhausted','aborted','crashed')),
  summary_json TEXT CHECK (summary_json IS NULL OR json_valid(summary_json))
);

CREATE TABLE IF NOT EXISTS engine_builds (
  engine_build_id TEXT PRIMARY KEY,
  engine          TEXT NOT NULL,
  version         TEXT NOT NULL,
  source          TEXT NOT NULL,      -- go:mod@ver | image@sha256:... | build:repo@commit
  mode            TEXT NOT NULL CHECK (mode IN ('inproc','container')),
  arch            TEXT,
  emulated        INTEGER NOT NULL DEFAULT 0 CHECK (emulated IN (0,1)),
  backend         TEXT,
  backend_version TEXT
);

CREATE TABLE IF NOT EXISTS configs (
  config_id  TEXT PRIMARY KEY CHECK (config_id GLOB 'k_*'),
  engine     TEXT NOT NULL,
  axes_json  TEXT NOT NULL CHECK (json_valid(axes_json))
);

CREATE TABLE IF NOT EXISTS units (
  unit_id     TEXT NOT NULL CHECK (unit_id GLOB 'u_*'),
  campaign_id TEXT NOT NULL REFERENCES campaigns(campaign_id),
  seed        INTEGER NOT NULL,
  generator   TEXT NOT NULL,
  admitted_stratified INTEGER NOT NULL CHECK (admitted_stratified IN (0,1)),
  derived_from_bug    INTEGER NOT NULL CHECK (derived_from_bug IN (0,1)),
  shape_sha   TEXT NOT NULL,
  n_tuples    INTEGER NOT NULL,
  n_relations INTEGER NOT NULL,
  n_ops       INTEGER NOT NULL,
  unit_json   TEXT NOT NULL CHECK (json_valid(unit_json)),
  created_at  TEXT NOT NULL,
  PRIMARY KEY (campaign_id, unit_id)
);

CREATE TABLE IF NOT EXISTS observations (
  obs_id          TEXT PRIMARY KEY CHECK (obs_id GLOB 'o_*'),
  campaign_id     TEXT NOT NULL REFERENCES campaigns(campaign_id),
  unit_id         TEXT NOT NULL,
  engine_build_id TEXT NOT NULL REFERENCES engine_builds(engine_build_id),
  config_id       TEXT NOT NULL REFERENCES configs(config_id),
  query_source    TEXT NOT NULL DEFAULT 'final' CHECK (query_source IN ('final','opseq')),
  query_index     INTEGER NOT NULL,
  batch_item_index INTEGER,
  repeat_index    INTEGER NOT NULL CHECK (repeat_index >= 1),
  op_cursor       INTEGER NOT NULL,
  revision_token  TEXT,
  clock_ns        INTEGER,
  api             TEXT NOT NULL,
  verdict         TEXT CHECK (verdict IS NULL OR verdict IN ('ALLOW','COND','DENY')),
  error_class     TEXT,
  decision_json   TEXT NOT NULL CHECK (json_valid(decision_json)),
  latency_us      INTEGER NOT NULL,
  FOREIGN KEY (campaign_id, unit_id) REFERENCES units(campaign_id, unit_id)
);
CREATE INDEX IF NOT EXISTS obs_by_unit ON observations(campaign_id, unit_id, query_index, config_id, repeat_index);

CREATE TABLE IF NOT EXISTS discrepancies (
  disc_id        TEXT PRIMARY KEY CHECK (disc_id GLOB 'd_*'),
  campaign_id    TEXT NOT NULL REFERENCES campaigns(campaign_id),
  unit_id        TEXT NOT NULL,
  family         TEXT NOT NULL CHECK (family IN ('O1','O2','O3','O4','O5','O6')),
  invariant_id   TEXT NOT NULL,
  direction      TEXT NOT NULL,
  resolved_by    TEXT NOT NULL CHECK (resolved_by IN ('O1','majority','none')),
  fault_class    TEXT NOT NULL CHECK (fault_class IN ('F1','F2','F3','F4','F5','F6')),
  signature_sha  TEXT NOT NULL,
  run_mode       TEXT NOT NULL CHECK (run_mode IN ('replay','blind','validation','dev')),
  disc_json      TEXT NOT NULL CHECK (json_valid(disc_json)),
  created_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS disc_by_sig ON discrepancies(signature_sha);
CREATE INDEX IF NOT EXISTS disc_by_family ON discrepancies(campaign_id, family);

CREATE TABLE IF NOT EXISTS triage_events (
  event_id   INTEGER PRIMARY KEY AUTOINCREMENT,
  disc_id    TEXT NOT NULL REFERENCES discrepancies(disc_id),
  state      TEXT NOT NULL CHECK (state IN ('new','known','documented_relaxation','harness_defect',
                                            'reference_defect','confirmed','reported','fixed','wontfix')),
  public_ok  INTEGER NOT NULL DEFAULT 0 CHECK (public_ok IN (0,1)),
  locus      TEXT,                    -- parser_typesystem|rewrite_eval|cache|planner|enumeration|backend|batching|state
  fp_cause   TEXT,                    -- documented_relaxation|profile_gap|translation_defect|reference_defect|oracle_over_strength|flaky_env
  author     TEXT NOT NULL,           -- who wrote the note; public_ok=1 only after disclosure review (enforced in app + review)
  minutes_spent INTEGER,
  note       TEXT,
  at         TEXT NOT NULL
);

-- Current triage state view (latest event wins). The read-API exposes ONLY rows with public_ok = 1.
CREATE VIEW IF NOT EXISTS triage_current AS
SELECT t.* FROM triage_events t
JOIN (SELECT disc_id, MAX(event_id) AS m FROM triage_events GROUP BY disc_id) l
  ON t.disc_id = l.disc_id AND t.event_id = l.m;

CREATE TABLE IF NOT EXISTS minimizations (
  disc_id        TEXT NOT NULL REFERENCES discrepancies(disc_id),
  phase          INTEGER NOT NULL CHECK (phase BETWEEN 1 AND 5),  -- 1 slice, 2 HDD model, 3 ddmin tuples/ops, 4 config pair, 5 normalise
  tuples_before  INTEGER NOT NULL, tuples_after INTEGER NOT NULL,
  relations_before INTEGER NOT NULL, relations_after INTEGER NOT NULL,
  ops_before     INTEGER NOT NULL, ops_after INTEGER NOT NULL,
  configs_before INTEGER NOT NULL, configs_after INTEGER NOT NULL,
  predicate_calls INTEGER NOT NULL,
  result_unit_id TEXT,
  wall_ms        INTEGER NOT NULL,
  PRIMARY KEY (disc_id, phase)
);

CREATE TABLE IF NOT EXISTS coverage_samples (
  sample_id   INTEGER PRIMARY KEY AUTOINCREMENT,
  campaign_id TEXT NOT NULL REFERENCES campaigns(campaign_id),
  kind        TEXT NOT NULL CHECK (kind IN ('shape','rule_path','engine')),
  at_units    INTEGER NOT NULL,        -- units executed so far
  at_ms       INTEGER NOT NULL,        -- ms since campaign start
  covered     INTEGER NOT NULL,
  total       INTEGER,                 -- NULL when the universe is unknown (rule paths)
  detail_json TEXT CHECK (detail_json IS NULL OR json_valid(detail_json))
);

CREATE TABLE IF NOT EXISTS metrics_ts (
  campaign_id TEXT NOT NULL REFERENCES campaigns(campaign_id),
  at_ms       INTEGER NOT NULL,
  metric      TEXT NOT NULL CHECK (metric IN ('units','decisions','discrepancies','distinct_signatures','throughput_dps')),
  value       REAL NOT NULL,
  PRIMARY KEY (campaign_id, at_ms, metric)
);

CREATE TABLE IF NOT EXISTS bench_subjects (
  subject_id     TEXT PRIMARY KEY,        -- e.g. CVE-2026-33729
  engine         TEXT NOT NULL,
  aliases        TEXT,                    -- GHSA ids etc.
  affected       TEXT NOT NULL,
  fixed          TEXT NOT NULL,
  locus          TEXT NOT NULL,
  fault_class    TEXT NOT NULL,
  verification   TEXT NOT NULL CHECK (verification IN ('V','S','U')),
  advisory_url   TEXT NOT NULL,
  oracle_labels  TEXT NOT NULL CHECK (json_valid(oracle_labels)),   -- families expected to detect
  trigger_manifest_sha TEXT,              -- replay-only material; never a blind-run input
  public         INTEGER NOT NULL DEFAULT 1 CHECK (public IN (0,1))  -- bench holds only fixed+public issues
);

CREATE TABLE IF NOT EXISTS seeded_faults (
  fault_id    TEXT PRIMARY KEY,           -- e.g. SF-07
  mechanism   TEXT NOT NULL,              -- cache_key_omission|cycle_cached|type_restriction_dropped|...
  modelled_on TEXT NOT NULL,              -- advisory id it imitates
  expected_families TEXT NOT NULL CHECK (json_valid(expected_families))
);

-- Append-only enforcement -------------------------------------------------------
CREATE TRIGGER IF NOT EXISTS ro_campaigns_u BEFORE UPDATE ON campaigns BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_campaigns_d BEFORE DELETE ON campaigns BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_campaign_end_u BEFORE UPDATE ON campaign_end BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_campaign_end_d BEFORE DELETE ON campaign_end BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_engine_builds_u BEFORE UPDATE ON engine_builds BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_engine_builds_d BEFORE DELETE ON engine_builds BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_configs_u BEFORE UPDATE ON configs BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_configs_d BEFORE DELETE ON configs BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_units_u BEFORE UPDATE ON units BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_units_d BEFORE DELETE ON units BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_observations_u BEFORE UPDATE ON observations BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_observations_d BEFORE DELETE ON observations BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_discrepancies_u BEFORE UPDATE ON discrepancies BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_discrepancies_d BEFORE DELETE ON discrepancies BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_triage_u BEFORE UPDATE ON triage_events BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_triage_d BEFORE DELETE ON triage_events BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_min_u BEFORE UPDATE ON minimizations BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_min_d BEFORE DELETE ON minimizations BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_cov_u BEFORE UPDATE ON coverage_samples BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_cov_d BEFORE DELETE ON coverage_samples BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_mts_u BEFORE UPDATE ON metrics_ts BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_mts_d BEFORE DELETE ON metrics_ts BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_bench_u BEFORE UPDATE ON bench_subjects BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_bench_d BEFORE DELETE ON bench_subjects BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_sf_u BEFORE UPDATE ON seeded_faults BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_sf_d BEFORE DELETE ON seeded_faults BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_meta_u BEFORE UPDATE ON store_meta BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER IF NOT EXISTS ro_meta_d BEFORE DELETE ON store_meta BEGIN SELECT RAISE(ABORT,'append-only'); END;

-- Clean-room guard: a blind campaign may not contain units derived from bugs.
CREATE TRIGGER IF NOT EXISTS clean_room_units BEFORE INSERT ON units
WHEN NEW.derived_from_bug = 1 AND (SELECT run_mode FROM campaigns WHERE campaign_id = NEW.campaign_id) = 'blind'
BEGIN SELECT RAISE(ABORT,'clean-room violation: bug-derived unit in blind campaign'); END;
