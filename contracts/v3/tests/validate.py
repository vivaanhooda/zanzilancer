#!/usr/bin/env python3
"""Validate contracts/v3 examples against the v3 JSON schemas, and smoke-test store.sql.

Usage: python3 -I contracts/v3/tests/validate.py
Exit 0 = all pass. Needs `jsonschema>=4.18` (uses the `referencing` registry).
Includes negative tests: inputs that MUST be rejected.
"""
import copy
import json
import pathlib
import sqlite3
import sys

ROOT = pathlib.Path(__file__).resolve().parents[1]

try:
    from jsonschema import Draft202012Validator
    from referencing import Registry, Resource
except ImportError:  # pragma: no cover
    print("SKIP: jsonschema/referencing not installed (pip install 'jsonschema>=4.18')")
    sys.exit(2)

SCHEMAS = {p.stem.replace(".schema", ""): json.loads(p.read_text()) for p in ROOT.glob("*.schema.json")}
registry = Registry().with_resources(
    [(s["$id"], Resource.from_contents(s)) for s in SCHEMAS.values()]
)


def validator(name):
    s = SCHEMAS[name]
    Draft202012Validator.check_schema(s)
    return Draft202012Validator(s, registry=registry)


PAIRS = {
    "module": "ir",
    "unit": "unit",
    "decision": "decision",
    "observation": "observation",
    "discrepancy": "discrepancy",
    "manifest": "manifest",
    "profile": "profile",
}

failures = 0


def check(label, schema, doc, expect_valid=True):
    global failures
    errs = sorted(validator(schema).iter_errors(doc), key=lambda e: list(e.path))
    ok = (not errs) if expect_valid else bool(errs)
    status = "PASS" if ok else "FAIL"
    print(f"{status}  {label}")
    if not ok:
        failures += 1
        for e in errs[:5]:
            print("      ", list(e.path), e.message[:200])


examples = {}
for stem, schema in PAIRS.items():
    doc = json.loads((ROOT / "examples" / f"{stem}.example.json").read_text())
    examples[stem] = doc
    check(f"example {stem} valid against {schema}", schema, doc)

# ---- negative tests ---------------------------------------------------------
bad = copy.deepcopy(examples["module"])
bad["types"][3]["relations"][2]["expr"] = {"op": "union", "args": [{"op": "this"}]}
check("reject union with 1 arg", "ir", bad, expect_valid=False)

bad = copy.deepcopy(examples["module"])
bad["types"][1]["relations"][0]["allowed"].append({"type": "user", "relation": "x", "wildcard": True})
check("reject SubjRef with both relation and wildcard", "ir", bad, expect_valid=False)

bad = copy.deepcopy(examples["manifest"])
bad["corpus_inputs"] = [{"path": "bench/x.json", "sha256": "0" * 64, "derived_from_bug": True}]
check("reject blind manifest with bug-derived corpus (clean-room)", "manifest", bad, expect_valid=False)

bad = copy.deepcopy(examples["manifest"])
bad["run_mode"] = "replay"
check("reject replay manifest without bench_subject", "manifest", bad, expect_valid=False)

bad = copy.deepcopy(examples["profile"])
bad["axes"][0]["evidence"] = []
check("reject preserving axis without evidence", "profile", bad, expect_valid=False)

bad = copy.deepcopy(examples["profile"])
bad["axes"][0]["preserving"] = "conditional"
check("reject conditional axis without condition", "profile", bad, expect_valid=False)

bad = copy.deepcopy(examples["profile"])
bad["axes"][0]["preserving"] = True
check("reject boolean preserving (v3 uses strings)", "profile", bad, expect_valid=False)

bad = copy.deepcopy(examples["unit"])
bad["ir_tier"] = "extended"
bad["provenance"]["extended_features"] = ["arrow_tupleset_wildcard"]
check("reject removed feature arrow_tupleset_wildcard (v3)", "unit", bad, expect_valid=False)

bad = copy.deepcopy(examples["unit"])
del bad["ir_tier"]
check("reject unit without ir_tier", "unit", bad, expect_valid=False)

bad = copy.deepcopy(examples["decision"])
bad["verdict"] = "MAYBE"
check("reject unknown verdict", "decision", bad, expect_valid=False)

bad = copy.deepcopy(examples["unit"])
bad["queries"][0]["consistency"]["token_ref"] = "3"
check("reject malformed token_ref", "unit", bad, expect_valid=False)

# ---- store.sql smoke test ---------------------------------------------------
db = sqlite3.connect(":memory:")
db.executescript((ROOT / "store.sql").read_text())
m = examples["manifest"]
db.execute("INSERT INTO campaigns VALUES (?,?,?,?,?,?,NULL)",
           (m["campaign_id"], "blind", json.dumps(m), "a" * 64, m["clean_room_sha"], m["started_at"]))


def expect_abort(label, sql, params=()):
    global failures
    try:
        db.execute(sql, params)
        print(f"FAIL  {label} (statement succeeded)")
        failures += 1
    except sqlite3.DatabaseError as e:
        print(f"PASS  {label} ({e})")


expect_abort("store rejects UPDATE on campaigns", "UPDATE campaigns SET run_mode='dev'")
expect_abort("store rejects DELETE on campaigns", "DELETE FROM campaigns")
db.execute("INSERT INTO store_meta VALUES ('fixture','1')")
expect_abort("store rejects DELETE on store_meta (fixture label cannot be removed)", "DELETE FROM store_meta WHERE key='fixture'")
u = examples["unit"]
expect_abort(
    "store rejects bug-derived unit in blind campaign",
    "INSERT INTO units VALUES (?,?,?,?,?,?,?,?,?,?,?,?)",
    (u["unit_id"], m["campaign_id"], 1, "handwritten", 1, 1, "s", 1, 1, 0, json.dumps(u), "t"),
)
db.execute("INSERT INTO units VALUES (?,?,?,?,?,?,?,?,?,?,?,?)",
           (u["unit_id"], m["campaign_id"], 1, "handwritten", 1, 0, "s", 1, 1, 0, json.dumps(u), "t"))
print("PASS  store accepts clean unit in blind campaign")

print(f"\n{'ALL PASS' if failures == 0 else f'{failures} FAILURE(S)'}")
sys.exit(1 if failures else 0)
