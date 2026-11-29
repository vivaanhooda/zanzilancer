#!/usr/bin/env python3
"""Migrate the Stage-0 units to zl-unit/3 (contracts v3, D15).

Covered:
  bench/authzbugbench/stage0/**/unit*.json   (the CVE reproductions, zl-unit/1)
  bench/stage0/nasty/**/*.unit.json          (the settings study, zl-unit/2)

Per unit:
  * unit_version -> zl-unit/3; module.ir_version (and any opseq update_model module) -> zl-ir/3;
  * ir_tier and provenance.extended_features are recomputed with core/ir.Typecheck (Extended mode);
  * unit_id is re-derived with the v3 canonical form (core/ir.UnitIDFromJSON).
Nothing that affects semantics changes: module (apart from ir_version), tuples, opseq, queries and
admitted_stratified are asserted equal before and after. A unit with v3 well-formedness violations
(e.g. a wildcard arrow tupleset, removed in v3) is SKIPPED and left untouched.

Typecheck and unit ids come from the Go helper scripts/unittool, so there is one implementation.

Usage (from the repo root):
  python3 -I scripts/migrate_units_v3.py            # migrate in place, print the table
  python3 -I scripts/migrate_units_v3.py --check    # exit 1 if any covered unit is not migrated
"""

import copy
import json
import pathlib
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
GLOBS = ["bench/authzbugbench/stage0/**/unit*.json", "bench/stage0/nasty/**/*.unit.json"]
UNIT_V, IR_V = "zl-unit/3", "zl-ir/3"


def unittool(binary, cmd, doc):
    out = subprocess.run(
        [binary, cmd],
        input=json.dumps(doc, ensure_ascii=False).encode(),
        capture_output=True,
        check=True,
    )
    return json.loads(out.stdout)


def semantic_view(u):
    """The fields that must not change, with version strings blanked."""
    v = {k: copy.deepcopy(u.get(k)) for k in ("module", "tuples", "opseq", "queries", "admitted_stratified")}
    if isinstance(v["module"], dict):
        v["module"].pop("ir_version", None)
    for op in v["opseq"] or []:
        if isinstance(op, dict) and isinstance(op.get("module"), dict):
            op["module"].pop("ir_version", None)
    return v


def migrate(binary, path):
    raw = path.read_text()
    u = json.loads(raw)
    old_id, old_v = u.get("unit_id"), u.get("unit_version")
    before = semantic_view(u)

    m = copy.deepcopy(u)
    m["unit_version"] = UNIT_V
    m["module"]["ir_version"] = IR_V
    for op in m.get("opseq", []):
        if isinstance(op.get("module"), dict):
            op["module"]["ir_version"] = IR_V

    info = unittool(binary, "inspect", m)
    if info["violations"]:
        return {"path": path, "old": old_id, "old_v": old_v, "status": "SKIPPED", "why": info["violations"][0]}

    feats = sorted(info["features"])
    prov = m.setdefault("provenance", {})
    if feats:
        m["ir_tier"] = "extended"
        prov["extended_features"] = feats
    else:
        m["ir_tier"] = "portable"
        prov.pop("extended_features", None)
    m["unit_id"] = ""
    m["unit_id"] = unittool(binary, "unitid", m)["unit_id"]

    assert semantic_view(m) == before, f"{path}: semantics-bearing field changed"
    out = json.dumps(m, indent=1, ensure_ascii=False) + "\n"
    changed = out != raw
    return {
        "path": path, "old": old_id, "old_v": old_v, "new": m["unit_id"], "tier": m["ir_tier"],
        "features": feats, "status": "MIGRATED" if changed else "UNCHANGED", "text": out,
        "tier_was": u.get("ir_tier"), "feats_was": sorted(u.get("provenance", {}).get("extended_features", []) or []),
    }


def main(argv):
    check = "--check" in argv
    paths = sorted({p for g in GLOBS for p in ROOT.glob(g)})
    with tempfile.TemporaryDirectory() as d:
        binary = str(pathlib.Path(d) / "unittool")
        subprocess.run(["go", "build", "-o", binary, "./scripts/unittool"], cwd=ROOT, check=True)
        rows = [migrate(binary, p) for p in paths]

    print("| file | old version | old id | new id | tier | features | status |")
    print("|---|---|---|---|---|---|---|")
    pending = 0
    for r in rows:
        rel = r["path"].relative_to(ROOT).as_posix()
        if r["status"] == "SKIPPED":
            print(f"| `{rel}` | {r['old_v']} | `{r['old']}` | — | — | — | SKIPPED: {r['why']} |")
            continue
        note = r["status"]
        if r["tier_was"] is not None and (r["tier_was"] != r["tier"] or r["feats_was"] != r["features"]):
            note += f" (was {r['tier_was']} {r['feats_was']})"
        feats = ", ".join(f"`{f}`" for f in r["features"]) or "—"
        print(f"| `{rel}` | {r['old_v']} | `{r['old']}` | `{r['new']}` | {r['tier']} | {feats} | {note} |")
        if r["status"] == "MIGRATED":
            pending += 1
            if not check:
                r["path"].write_text(r["text"])
    if check and pending:
        print(f"{pending} unit(s) not migrated", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
