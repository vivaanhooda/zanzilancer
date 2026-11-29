#!/usr/bin/env python3
"""Write the CVE reproduction IR units (zl-unit/1) and validate them against contracts/v1.

Run: python3 -I bench/authzbugbench/stage0/_tools/mk_units.py   (from anywhere)
Every unit: provenance.generator="handwritten", derived_from_bug=true  => replay-only, never blind.

unit_id: u_ + sha256(canonical JSON of the unit without unit_id)[:16], using a Stage-0 implementation of the
README "Canonical form" (sort types/relations/allowed; flatten+sort+dedup union/intersect args; never reorder
exclude; sorted keys, no whitespace). The core/ir canonicaliser is normative; re-derive ids with it.
"""

import copy
import hashlib
import json
import pathlib
import sys

STAGE0 = pathlib.Path(__file__).resolve().parents[1]
ROOT = STAGE0.parents[2]
CONTRACTS = ROOT / "contracts" / "v1"


# ---------------------------------------------------------------- IR helpers
def this():
    return {"op": "this"}


def computed(r):
    return {"op": "computed", "relation": r}


def arrow(ts, r):
    return {"op": "arrow", "tupleset": ts, "relation": r}


def union(*a):
    return {"op": "union", "args": list(a)}


def exclude(b, s):
    return {"op": "exclude", "base": b, "subtract": s}


def rel(name, expr, allowed=()):
    return {"name": name, "allowed": list(allowed), "expr": expr}


def typ(name, *rels):
    return {"name": name, "relations": list(rels)}


def module(types, conditions=()):
    return {"ir_version": "zl-ir/1", "types": list(types), "conditions": list(conditions)}


def obj(t, i):
    return {"type": t, "id": i}


def subj(t, i, r=None):
    s = {"type": t, "id": i}
    if r:
        s["relation"] = r
    return s


def tup(o, r, s, cond=None):
    t = {"object": o, "relation": r, "subject": s, "origin": "handwritten"}
    if cond:
        t["condition"] = cond
    return t


def chk(s, r, o, **kw):
    return {"kind": "check", "subject": s, "relation": r, "object": o, **kw}


def lo(s, r, t, **kw):
    return {"kind": "list_objects", "subject": s, "relation": r, "object_type": t, **kw}


FC = {"consistency": {"mode": "fully_consistent"}}


# ---------------------------------------------------------------- canonical form + id
def canon_expr(e):
    e = copy.deepcopy(e)
    if e["op"] in ("union", "intersect"):
        flat = []
        for a in e["args"]:
            a = canon_expr(a)
            flat.extend(a["args"] if a["op"] == e["op"] else [a])
        uniq = {json.dumps(a, sort_keys=True, separators=(",", ":")): a for a in flat}
        e["args"] = [uniq[k] for k in sorted(uniq)]
        if len(e["args"]) == 1:
            return e["args"][0]
    elif e["op"] == "exclude":
        e["base"], e["subtract"] = canon_expr(e["base"]), canon_expr(e["subtract"])
    return e


def canon_module(m):
    m = copy.deepcopy(m)
    for t in m["types"]:
        for r in t["relations"]:
            r["allowed"].sort(
                key=lambda a: (a["type"], a.get("relation", ""), a.get("wildcard", False), a.get("condition", ""))
            )
            r["expr"] = canon_expr(r["expr"])
        t["relations"].sort(key=lambda r: r["name"])
    m["types"].sort(key=lambda t: t["name"])
    m.get("conditions", []).sort(key=lambda c: c["name"])
    return m


def unit_id(u):
    u = copy.deepcopy(u)
    u.pop("unit_id", None)
    u["module"] = canon_module(u["module"])
    s = json.dumps(u, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
    return "u_" + hashlib.sha256(s.encode()).hexdigest()[:16]


def unit(seed, mod, tuples, opseq, queries, stratified, rules, shape, witness=None):
    u = {
        "unit_version": "zl-unit/1",
        "unit_id": "",
        "seed": seed,
        "module": mod,
        "tuples": tuples,
        "opseq": opseq,
        "queries": queries,
        "admitted_stratified": stratified,
        "provenance": {
            "generator": "handwritten",
            "generator_rules": rules,
            "shape_vector": shape,
            "derived_from_bug": True,
        },
    }
    if witness:
        u["provenance"]["witness_target"] = witness
    u["unit_id"] = unit_id(u)
    return u


def shape(ops, depth, recursion="none", condition="none", qc=("point",), **kw):
    s = {
        "operators": ops,
        "max_depth": depth,
        "recursion": recursion,
        "wildcard": "none",
        "condition": condition,
        "fanout": "f1",
        "query_class": list(qc),
    }
    s.update(kw)
    return s


UNITS = {}

# ---------------------------------------------------------------- CVE-2026-33729
U, D = "user", "document"
m = module(
    [typ(U), typ(D, rel("viewer", this(), [{"type": U, "condition": "ctx_match"}]))],
    [
        {
            "name": "ctx_match",
            "params": [{"name": "a", "type": "string"}],
            "body": {"op": "==", "args": [{"param": "a"}, {"lit": "x"}]},
        }
    ],
)
CTX1, CTX2 = {"a": "x", "b": "y"}, {"a": "x,'b:'y"}
u1, d1 = subj(U, "u1"), obj(D, "d1")
UNITS["cve-2026-33729/unit.json"] = unit(
    33729,
    m,
    [tup(d1, "viewer", u1, {"name": "ctx_match"})],
    # interleaved queries fix the ORDER that poisons the cache (op_cursor 0 then 1)
    [
        {"op": "query", "query": chk(u1, "viewer", d1, context=CTX1)},
        {"op": "query", "query": chk(u1, "viewer", d1, context=CTX2)},
    ],
    [
        chk(u1, "viewer", d1, context=CTX2),  # truth DENY; v1.13.0 cache-on: ALLOW
        lo(u1, "viewer", D, context=CTX2),  # truth []  (O3 partner)
        {"kind": "batch_check", "items": [chk(u1, "viewer", d1, context=CTX1), chk(u1, "viewer", d1, context=CTX2)]},
        chk(u1, "viewer", d1, context=CTX1),
    ],  # truth ALLOW (reverse-order partner)
    True,
    [
        "stage0:cve-2026-33729",
        "trigger:context-serialisation-collision",
        "src:fix-049b50c TestWriteStruct/incorrect_value",
        "needs-config:check-query-cache=on",
        "needs-order:ctx1-before-ctx2",
    ],
    shape({"this": 1}, 1, condition="on_direct", qc=("point", "batch", "enumerate")),
    {"query_index": 0, "verdict": "DENY"},
)

# ---------------------------------------------------------------- GHSA-9m7r-g8hg-x3vr / CVE-2025-65111
m = module(
    [
        typ("special_user"),
        typ(
            "user",
            rel("special_user", computed("special_user_mapping")),
            rel("special_user_mapping", this(), [{"type": "special_user"}]),
        ),
        typ(
            "group",
            rel("member", this(), [{"type": "user"}]),
            rel("membership", union(computed("member"), arrow("member", "special_user"))),
        ),
        typ(
            "system",
            rel("view", union(computed("viewer"), arrow("viewer", "special_user"))),
            rel("viewer", this(), [{"type": "user"}, {"type": "group", "relation": "membership"}]),
        ),
    ]
)
su, sys_ = subj("special_user", "specialuser"), obj("system", "somesystem")
UNITS["ghsa-9m7r-g8hg-x3vr/unit.json"] = unit(
    65111,
    m,
    [
        tup(sys_, "viewer", subj("group", "somegroup", "membership")),
        tup(obj("group", "somegroup"), "member", subj("user", "someuser1")),
        tup(obj("user", "someuser1"), "special_user_mapping", su),
    ],
    [],
    [
        lo(su, "view", "system", **FC),  # truth [system:somesystem]; vuln: []
        chk(su, "view", sys_, **FC),  # truth ALLOW (O3 partner; correct on vuln)
        {"kind": "list_subjects", "object": sys_, "relation": "view", "subject_type": "special_user", **FC},
        lo(subj("user", "someuser1"), "view", "system", **FC),
    ],  # advisory-prose subject: NOT affected
    True,
    [
        "stage0:ghsa-9m7r-g8hg-x3vr",
        "src:advisory+fix-8c2edbe arrowsublr.yaml",
        "ir-rule2-violation:arrow-tupleset-admits-userset(system.viewer allows group#membership)",
        "ir-rule2-violation:arrow-target-missing-on-allowed-type(group has no special_user)",
    ],
    shape({"this": 4, "computed": 3, "arrow": 2, "union": 2}, 2, recursion="none", qc=("point", "enumerate")),
    {"query_index": 1, "verdict": "ALLOW"},
)

# ---------------------------------------------------------------- CVE-2024-31452 (primary: advisory cycle trigger t3)
m = module(
    [
        typ(U),
        typ(
            D,
            rel("restricted", this(), [{"type": U}, {"type": D, "relation": "viewer"}]),
            rel("viewer", exclude(this(), computed("restricted")), [{"type": U}]),
        ),
    ]
)
jon, doc1 = subj(U, "jon"), obj(D, "1")
UNITS["cve-2024-31452/unit.json"] = unit(
    31452,
    m,
    [tup(doc1, "viewer", jon), tup(doc1, "restricted", subj(D, "1", "viewer"))],
    [],
    [chk(jon, "viewer", doc1), lo(jon, "viewer", D), lo(jon, "viewer", D, streaming=True)],
    False,  # negative cycle viewer -(subtract)-> restricted -(userset document#viewer)-> viewer
    [
        "stage0:cve-2024-31452",
        "src:fix-b6a6d99 consolidated_1_1_tests.yaml#true_butnot_cycle_return_false",
        "semantics:non-stratified; expected DENY is OpenFGA's cycle convention (v1.5.3), not least-fixpoint",
    ],
    shape({"this": 2, "computed": 1, "exclude": 1}, 2, recursion="self_userset", qc=("point", "enumerate")),
    {"query_index": 0, "verdict": "DENY"},
)


# ------------------------------------------------ CVE-2024-31452 supplementary: depth fail-open (same fix)
def chain_rels(n=26):
    rs = [rel(f"a{i}", computed(f"a{i + 1}")) for i in range(1, n)]
    rs.append(rel(f"a{n}", this(), [{"type": U}]))
    return rs


m = module(
    [
        typ(U),
        typ(
            D,
            *chain_rels(),
            rel("restricted", this(), [{"type": U}]),
            rel("viewer", exclude(computed("a1"), computed("restricted"))),
        ),
    ]
)
UNITS["cve-2024-31452/unit_depth_d1.json"] = unit(
    314521,
    m,
    [tup(doc1, "a26", subj(U, "maria"))],
    [],
    [chk(jon, "viewer", doc1), lo(jon, "viewer", D)],
    True,
    [
        "stage0:cve-2024-31452",
        "trigger:exclusion-base-error-falls-through-to-ALLOW",
        "src:fix-b6a6d99 commit 'fix: error handling leading to false positives' (ZL-derived trigger)",
        "needs-config:resolve-node-limit<=25",
        "o4-partner:d1i_o4_inlined (a1 inlined to a26)",
    ],
    shape({"this": 2, "computed": 27, "exclude": 1}, 27, qc=("point", "enumerate")),
    {"query_index": 0, "verdict": "DENY"},
)
m = module([typ(U), typ(D, *chain_rels(), rel("viewer", exclude(this(), computed("a1")), [{"type": U}]))])
UNITS["cve-2024-31452/unit_depth_d2.json"] = unit(
    314522,
    m,
    [tup(doc1, "viewer", jon), tup(doc1, "a26", jon)],
    [],
    [chk(jon, "viewer", doc1), lo(jon, "viewer", D)],
    True,
    [
        "stage0:cve-2024-31452",
        "trigger:exclusion-subtract-error-ignored-ALLOW",
        "src:fix-b6a6d99 commit 'fix: error handling leading to false positives' (ZL-derived trigger)",
        "needs-config:resolve-node-limit<=25",
        "o4-partner:d2i_o4_inlined (a1 inlined to a26)",
    ],
    shape({"this": 2, "computed": 26, "exclude": 1}, 27, qc=("point", "enumerate")),
    {"query_index": 0, "verdict": "DENY"},
)


# ---------------------------------------------------------------- write + validate
def main():
    from jsonschema import Draft202012Validator
    from referencing import Registry, Resource

    schemas = {p.stem.replace(".schema", ""): json.loads(p.read_text()) for p in CONTRACTS.glob("*.schema.json")}
    reg = Registry().with_resources([(s["$id"], Resource.from_contents(s)) for s in schemas.values()])
    v = Draft202012Validator(schemas["unit"], registry=reg)
    Draft202012Validator.check_schema(schemas["unit"])
    bad = 0
    for rel_path, u in UNITS.items():
        assert u["provenance"]["derived_from_bug"] is True and u["provenance"]["generator"] == "handwritten"
        assert unit_id(u) == u["unit_id"]
        p = STAGE0 / rel_path
        p.write_text(json.dumps(u, indent=1, ensure_ascii=False) + "\n")
        errs = list(v.iter_errors(u))
        print(("PASS" if not errs else "FAIL"), u["unit_id"], rel_path)
        for e in errs[:5]:
            print("     ", list(e.path), e.message[:200])
        bad += bool(errs)
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
