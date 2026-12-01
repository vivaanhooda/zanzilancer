# Hand reproductions of three published bugs

These are replay material only. Every unit here has `provenance.derived_from_bug=true` and must never seed a blind run. `denylist.sha256.proposed` lists the sha256 of every unit and every native plan and model, for use as `bench/denylist.sha256`.

| Subject | Engine | Vulnerable → fixed | Reproduced | Spec-free oracle flags | Dir |
|---|---|---|---|---|---|
| CVE-2026-33729 / GHSA-h6c8-cww8-35hf | OpenFGA | v1.13.0 → v1.13.1 | yes | O2 (Check, cache axis), O3 (cache on or off) | `cve-2026-33729/` |
| CVE-2025-65111 / GHSA-9m7r-g8hg-x3vr | SpiceDB | v1.46.2 (v1.47.0 build is the same commit) → v1.47.1 | yes (fix-test subject; advisory-prose subject is not affected) | O3, O4-directional | `ghsa-9m7r-g8hg-x3vr/` |
| CVE-2024-31452 / GHSA-8cph-m685-6v6r | OpenFGA | v1.5.2 → v1.5.3 | yes | cycle trigger: none. Separate fault, same commit (depth): O2 (limit axis), O3, O4 | `cve-2024-31452/` |

- `k2_memo.md`: the K2 verdict (go), the oracle-by-hand table, the measurement table and the arm64 table.
- `s_to_v.md`: re-verification of the 10 advisories first taken from secondary sources.
- `_tools/`: `zl_stage0_driver.py` (stdlib HTTP driver that refuses non-localhost targets and logs every request and response as JSONL), `common.sh` (container helpers), `mk_units.py` (writes and validates all `unit*.json`).
- `_sources/`: primary sources as fetched (advisory JSON, fix-commit diffs, manifest inspections), plus `SHA256SUMS`.

## Run

Requirements: Docker (linux/arm64 native), `python3` with `jsonschema>=4.18`, `jq`, `curl`. Everything binds to `127.0.0.1:18080`, and only one engine container runs at a time.

```sh
bench/authzbugbench/stage0/cve-2026-33729/run.sh        # ~1 min
bench/authzbugbench/stage0/cve-2024-31452/run.sh        # ~2 min
bench/authzbugbench/stage0/ghsa-9m7r-g8hg-x3vr/run.sh   # ~4 min; builds spicedb v1.47.0 if missing
python3 -I bench/authzbugbench/stage0/_tools/mk_units.py   # regenerate + validate units
```

Each `run.sh` overwrites its `logs/` in place. Each `native/gen_plan.py` regenerates `plan.json` byte-identically.
Log files: `<label>.<config>.jsonl` (raw request/response, one record per issuance, `repeat_index` 1..3), `*.summary.txt` (verdicts derived from the JSONL only), `*.engine.txt` (engine stdout/stderr; named `.txt` because the repo `.gitignore` ignores `*.log`), and `image.*.json` (local image id and digests).
