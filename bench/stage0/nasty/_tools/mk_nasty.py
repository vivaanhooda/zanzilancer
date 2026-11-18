#!/usr/bin/env python3
"""Write the six settings-study "nasty" models (zl-ir/2) and units (zl-unit/2); validate them against contracts/v2.

Run: python3 -I bench/stage0/nasty/_tools/mk_nasty.py   (from anywhere)

Outputs bench/stage0/nasty/<n>_<name>.ir.json (module only) and <n>_<name>.unit.json, plus four arrow-walk
probe units under probes/ (task 6).
generator="handwritten"; derived_from_bug=false except model 6 (GHSA-9m7r shape, derived from an advisory).

unit_id: u_ + sha256(canonical unit without unit_id)[:16]. The canonical form is a Stage-0 implementation of
the contracts/v2 README rules (same as the CVE reproductions' mk_units.py). Tuple order is preserved on purpose:
model 4 depends on write order. The core/ir canonicaliser is normative; re-derive ids with it once it lands.
"""

import copy
import hashlib
import json
import pathlib
import sys

from jsonschema import Draft202012Validator
from referencing import Registry, Resource

HERE = pathlib.Path(__file__).resolve().parent
OUT = HERE.parent
ROOT = OUT.parents[2]
CONTRACTS = ROOT / "contracts" / "v2"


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


def ref(t, relation=None, wildcard=False, condition=None):
    s = {"type": t}
    if relation:
        s["relation"] = relation
    if wildcard:
        s["wildcard"] = True
    if condition:
        s["condition"] = condition
    return s


def rel(name, expr, allowed=()):
    return {"name": name, "allowed": list(allowed), "expr": expr}


def typ(name, *rels):
    return {"name": name, "relations": list(rels)}


def module(types, conditions=()):
    return {"ir_version": "zl-ir/2", "types": list(types), "conditions": list(conditions)}


def cond_ge(name, a, b):
    return {
        "name": name,
        "params": [{"name": a, "type": "int"}, {"name": b, "type": "int"}],
        "body": {"op": ">=", "args": [{"param": a}, {"param": b}]},
    }


def cond_flag(name, p):
    return {
        "name": name,
        "params": [{"name": p, "type": "bool"}],
        "body": {"op": "==", "args": [{"param": p}, {"lit": True}]},
    }


def obj(t, i):
    return {"type": t, "id": i}


def subj(t, i, r=None):
    s = {"type": t, "id": i}
    if r:
        s["relation"] = r
    return s


def wild(t):
    return {"type": t, "wildcard": True}


def tup(o, r, s, cond=None, ctx=None):
    t = {"object": o, "relation": r, "subject": s, "origin": "handwritten"}
    if cond:
        t["condition"] = {"name": cond}
        if ctx is not None:
            t["condition"]["context"] = ctx
    return t


def chk(s, r, o, ctx=None):
    q = {"kind": "check", "subject": s, "relation": r, "object": o}
    if ctx is not None:
        q["context"] = ctx
    return q


def lo(s, r, t, ctx=None):
    q = {"kind": "list_objects", "subject": s, "relation": r, "object_type": t}
    if ctx is not None:
        q["context"] = ctx
    return q


def ls(o, r, st, ctx=None):
    q = {"kind": "list_subjects", "object": o, "relation": r, "subject_type": st}
    if ctx is not None:
        q["context"] = ctx
    return q


# ---------------------------------------------------------------- canonical form (Stage-0, README §Canonical form)
def dumps(x):
    return json.dumps(x, sort_keys=True, separators=(",", ":"), ensure_ascii=False)


def canon_expr(e):
    e = copy.deepcopy(e)
    if e["op"] in ("union", "intersect"):
        flat = []
        for a in e["args"]:
            a = canon_expr(a)
            flat.extend(a["args"] if a["op"] == e["op"] else [a])
        uniq = {dumps(a): a for a in flat}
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
    return "u_" + hashlib.sha256(dumps(u).encode()).hexdigest()[:16]


# ---------------------------------------------------------------- shape vector helpers
def count_ops(m):
    ops = {}

    def walk(e):
        ops[e["op"]] = ops.get(e["op"], 0) + 1
        for a in e.get("args", []):
            walk(a)
        if e["op"] == "exclude":
            walk(e["base"])
            walk(e["subtract"])

    for t in m["types"]:
        for r in t["relations"]:
            walk(r["expr"])
    return dict(sorted(ops.items()))


def unit(seed, mod, tuples, queries, rules, shape, tier="portable", features=None, from_bug=False, opseq=()):
    prov = {
        "generator": "handwritten",
        "generator_rules": rules,
        "shape_vector": {"operators": count_ops(mod), **shape},
        "derived_from_bug": from_bug,
    }
    if features:
        prov["extended_features"] = features
    u = {
        "unit_version": "zl-unit/2",
        "unit_id": "",
        "seed": seed,
        "module": mod,
        "tuples": tuples,
        "opseq": list(opseq),
        "queries": queries,
        "admitted_stratified": True,
        "provenance": prov,
        "ir_tier": tier,
    }
    u["unit_id"] = unit_id(u)
    return u


A, B, C = subj("user", "alice"), subj("user", "bob"), subj("user", "carol")

# ---------------------------------------------------------------- 1. exclusion under an arrow
m1 = module(
    [
        typ("user"),
        typ(
            "folder",
            rel("viewer", this(), [ref("user")]),
            rel("blocked", this(), [ref("user")]),
            rel("can_view", exclude(computed("viewer"), computed("blocked"))),
        ),
        typ(
            "doc",
            rel("parent", this(), [ref("folder")]),
            rel("blocked", this(), [ref("user")]),
            # arrow onto an exclusion, then excluded again locally
            rel("can_view", exclude(arrow("parent", "can_view"), computed("blocked"))),
            # exclusion whose both operands are arrows
            rel("audit", exclude(arrow("parent", "viewer"), arrow("parent", "blocked"))),
        ),
    ]
)
f1, d1 = obj("folder", "f1"), obj("doc", "d1")
u1 = unit(
    2001,
    m1,
    [
        tup(f1, "viewer", A),
        tup(f1, "viewer", B),
        tup(f1, "viewer", C),
        tup(f1, "blocked", B),
        tup(d1, "parent", subj("folder", "f1")),
        tup(d1, "blocked", C),
    ],
    [
        chk(A, "can_view", d1),  # ALLOW
        chk(B, "can_view", d1),  # DENY (blocked at folder, under the arrow)
        chk(C, "can_view", d1),  # DENY (blocked at doc)
        chk(A, "audit", d1),  # ALLOW
        chk(B, "audit", d1),  # DENY (subtract arrow)
        chk(C, "audit", d1),  # ALLOW (doc-level block not in audit)
        lo(A, "can_view", "doc"),  # [d1]
        lo(B, "can_view", "doc"),  # []
        ls(d1, "audit", "user"),  # [alice, carol]
    ],
    ["wp02c:nasty1:exclusion_under_arrow", "arrow_target_is_exclude", "exclude_of_two_arrows"],
    {
        "max_depth": 3,
        "arrow_over_exclude": True,
        "recursion": "none",
        "wildcard": "none",
        "condition": "none",
        "fanout": "f2_4",
        "query_class": ["point", "enumerate"],
    },
)

# ---------------------------------------------------------------- 2. conditioned wildcard with type restrictions
m2 = module(
    [
        typ("user"),
        typ("group", rel("member", this(), [ref("user")])),
        typ(
            "doc",
            rel(
                "viewer",
                this(),
                [ref("user"), ref("user", wildcard=True, condition="level_ok"), ref("group", relation="member")],
            ),
        ),
    ],
    [cond_ge("level_ok", "level", "min_level")],
)
d2 = obj("doc", "d2")
u2 = unit(
    2002,
    m2,
    [
        tup(d1, "viewer", wild("user"), "level_ok", {"min_level": 3}),
        tup(d1, "viewer", subj("group", "g1", "member")),
        tup(obj("group", "g1"), "member", B),
        tup(d2, "viewer", A),
    ],
    [
        chk(A, "viewer", d1, {"level": 5}),  # ALLOW via wildcard
        chk(A, "viewer", d1, {"level": 1}),  # DENY
        chk(A, "viewer", d1),  # COND (level unbound)
        chk(B, "viewer", d1),  # ALLOW via group (unconditioned path)
        chk(A, "viewer", d2),  # ALLOW direct
        chk(C, "viewer", d2),  # DENY
        lo(A, "viewer", "doc", {"level": 5}),  # [d1, d2]
        lo(C, "viewer", "doc", {"level": 1}),  # []
    ],
    ["wp02c:nasty2:conditioned_wildcard", "wildcard_with_condition_alongside_plain_and_userset"],
    {
        "max_depth": 1,
        "recursion": "none",
        "wildcard": "conditioned",
        "condition": "on_wildcard",
        "fanout": "f2_4",
        "query_class": ["point", "enumerate"],
    },
)

# ---------------------------------------------------------------- 3. recursion depth 3 (TTU cycle + self userset)
m3 = module(
    [
        typ("user"),
        typ("group", rel("member", this(), [ref("user"), ref("group", relation="member")])),
        typ(
            "folder",
            rel("parent", this(), [ref("folder")]),
            rel("viewer", union(this(), arrow("parent", "viewer")), [ref("user"), ref("group", relation="member")]),
        ),
    ]
)
F = {i: obj("folder", i) for i in ("f1", "f2", "f3")}
G = {i: obj("group", i) for i in ("g1", "g2", "g3")}
u3 = unit(
    2003,
    m3,
    [
        tup(F["f1"], "parent", subj("folder", "f2")),
        tup(F["f2"], "parent", subj("folder", "f3")),
        tup(F["f3"], "parent", subj("folder", "f1")),  # hierarchy cycle
        tup(F["f3"], "viewer", subj("group", "g1", "member")),
        tup(G["g1"], "member", subj("group", "g2", "member")),
        tup(G["g2"], "member", subj("group", "g3", "member")),
        tup(G["g3"], "member", A),
        tup(G["g3"], "member", subj("group", "g1", "member")),  # userset cycle
    ],
    [
        chk(A, "viewer", F["f1"]),  # ALLOW (3 arrow hops + 3 userset hops)
        chk(B, "viewer", F["f1"]),  # DENY (must terminate on both cycles)
        chk(A, "member", G["g1"]),  # ALLOW
        chk(B, "member", G["g1"]),  # DENY
        lo(A, "viewer", "folder"),  # [f1, f2, f3]
        lo(B, "viewer", "folder"),  # []
        ls(F["f1"], "viewer", "user"),  # [alice]
    ],
    ["wp02c:nasty3:recursion_depth3", "hierarchy_ttu_cycle", "self_userset_cycle"],
    {
        "max_depth": 3,
        "recursion": "hierarchy_cycle_3",
        "wildcard": "none",
        "condition": "none",
        "fanout": "f1",
        "query_class": ["point", "enumerate"],
    },
)

# ---------------------------------------------------------------- 4. duplicate and contradictory tuples
m4 = module(
    [
        typ("user"),
        typ("doc", rel("viewer", this(), [ref("user"), ref("user", condition="flag_on")])),
    ],
    [cond_flag("flag_on", "flag")],
)
u4 = unit(
    2004,
    m4,
    [
        tup(d1, "viewer", A),
        tup(d1, "viewer", A),  # exact duplicate
        tup(d1, "viewer", A, "flag_on"),  # same key, now conditioned (contradicts the unconditioned one)
        tup(d2, "viewer", B, "flag_on"),
        tup(d2, "viewer", B),  # reverse order: conditioned first, then unconditioned
    ],
    [
        chk(A, "viewer", d1),
        chk(A, "viewer", d1, {"flag": False}),
        chk(A, "viewer", d1, {"flag": True}),
        chk(B, "viewer", d2),
        chk(B, "viewer", d2, {"flag": False}),
        lo(A, "viewer", "doc", {"flag": False}),
    ],
    ["wp02c:nasty4:duplicate_and_contradictory_tuples", "write_order_matters"],
    {
        "max_depth": 1,
        "recursion": "none",
        "wildcard": "none",
        "condition": "on_direct",
        "fanout": "f1",
        "query_class": ["point", "enumerate"],
    },
)

# ---------------------------------------------------------------- 5. batch with duplicates
m5 = module(
    [typ("user"), typ("doc", rel("viewer", this(), [ref("user", condition="level_ok")]))],
    [cond_ge("level_ok", "level", "min_level")],
)
hi, lo_ = {"level": 5}, {"level": 1}
u5 = unit(
    2005,
    m5,
    [tup(d1, "viewer", A, "level_ok", {"min_level": 3})],
    [
        {
            "kind": "batch_check",
            "items": [
                chk(A, "viewer", d1, hi),  # ALLOW
                chk(A, "viewer", d1, lo_),  # DENY: same triple, different context
                chk(A, "viewer", d1, hi),  # ALLOW: exact duplicate of item 0
                chk(A, "viewer", d1),  # COND: no context
                chk(A, "viewer", d1, lo_),  # DENY: duplicate of item 1
            ],
        },
        chk(A, "viewer", d1, hi),
        chk(A, "viewer", d1, lo_),
        chk(A, "viewer", d1),
    ],
    ["wp02c:nasty5:batch_duplicates", "same_check_different_context"],
    {
        "max_depth": 1,
        "recursion": "none",
        "wildcard": "none",
        "condition": "on_direct",
        "fanout": "f1",
        "query_class": ["point", "batch"],
    },
)

# ---------------------------------------------------------------- 6. GHSA-9m7r shape (extended tier)
m6 = module(
    [
        typ("special_user"),
        typ(
            "user",
            rel("special_user_mapping", this(), [ref("special_user")]),
            rel("special_user", computed("special_user_mapping")),
        ),
        typ(
            "group",
            rel("member", this(), [ref("user")]),
            rel("membership", union(computed("member"), arrow("member", "special_user"))),
        ),
        typ(
            "system",
            rel("viewer", this(), [ref("user"), ref("group", relation="membership")]),
            rel("view", union(computed("viewer"), arrow("viewer", "special_user"))),
        ),
    ]
)
SU, U1, SYS = subj("special_user", "specialuser"), subj("user", "someuser1"), obj("system", "somesystem")
u6 = unit(
    65111,
    m6,
    [
        tup(SYS, "viewer", subj("group", "somegroup", "membership")),
        tup(obj("group", "somegroup"), "member", U1),
        tup(obj("user", "someuser1"), "special_user_mapping", SU),
    ],
    [
        chk(SU, "view", SYS),  # truth ALLOW (fix-test assertion)
        lo(SU, "view", "system"),  # truth [somesystem]; [] on SpiceDB < 1.47.1
        chk(U1, "view", SYS),  # ALLOW (advisory-prose subject, negative control)
        lo(U1, "view", "system"),  # [somesystem]
        ls(SYS, "view", "special_user"),  # [specialuser]
    ],
    [
        "wp02c:nasty6:ghsa_9m7r_shape",
        "advisory:GHSA-9m7r-g8hg-x3vr",
        "rule2_violation:arrow_tupleset_userset(system.viewer admits group#membership)",
        "rule2_violation:arrow_target_partial(special_user missing on group)",
    ],
    {
        "max_depth": 3,
        "recursion": "none",
        "wildcard": "none",
        "condition": "none",
        "fanout": "f1",
        "query_class": ["point", "enumerate"],
    },
    tier="extended",
    features=["arrow_tupleset_userset", "arrow_target_partial"],
    from_bug=True,
)

UNITS = [
    ("1_exclusion_under_arrow", u1),
    ("2_conditioned_wildcard", u2),
    ("3_recursion_depth3", u3),
    ("4_duplicate_contradictory_tuples", u4),
    ("5_batch_duplicates", u5),
    ("6_ghsa_9m7r_shape", u6),
]


# ---------------------------------------------------------------- arrow-walk probes (task 6; extended tier)
# Each isolates one shape. Expected answers are NOT asserted: the point is to observe each engine.
fo = typ("folder", rel("viewer", this(), [ref("user")]))
D1, D2 = obj("doc", "d1"), obj("doc", "d2")
pa = unit(
    3001,
    module(
        [
            typ("user"),
            fo,
            typ("group", rel("member", this(), [ref("folder")]), rel("viewer", this(), [ref("user")])),
            typ(
                "doc",
                rel("parent", this(), [ref("folder"), ref("group", relation="member")]),
                rel("view", arrow("parent", "viewer")),
            ),
        ]
    ),
    [
        tup(D1, "parent", subj("group", "g1", "member")),
        tup(
            obj("group", "g1"), "viewer", A
        ),  # alice: reached iff the arrow drops '#member' and evaluates group:g1#viewer
        tup(obj("group", "g1"), "member", subj("folder", "f1")),
        tup(obj("folder", "f1"), "viewer", C),  # carol: iff the arrow expands the userset to its members
    ],
    [chk(A, "view", D1), chk(C, "view", D1), lo(A, "view", "doc"), lo(C, "view", "doc"), ls(D1, "view", "user")],
    ["wp02c:probe:arrow_tupleset_userset"],
    {
        "max_depth": 2,
        "recursion": "none",
        "wildcard": "none",
        "condition": "none",
        "fanout": "f1",
        "query_class": ["point", "enumerate"],
    },
    tier="extended",
    features=["arrow_tupleset_userset"],
)
pb = unit(
    3002,
    module(
        [
            typ("user"),
            fo,
            typ(
                "doc",
                rel("parent", this(), [ref("folder"), ref("folder", wildcard=True)]),
                rel("view", arrow("parent", "viewer")),
            ),
        ]
    ),
    [tup(D1, "parent", wild("folder")), tup(obj("folder", "f1"), "viewer", A)],
    [chk(A, "view", D1), lo(A, "view", "doc")],
    ["wp02c:probe:arrow_tupleset_wildcard"],
    {
        "max_depth": 2,
        "recursion": "none",
        "wildcard": "plain",
        "condition": "none",
        "fanout": "f1",
        "query_class": ["point", "enumerate"],
    },
    tier="extended",
    features=["arrow_tupleset_wildcard"],
)
pc = unit(
    3003,
    module(
        [
            typ("user"),
            fo,
            typ("doc", rel("parent", this(), [ref("folder"), ref("user")]), rel("view", arrow("parent", "viewer"))),
        ]
    ),
    [
        tup(D1, "parent", A),  # target type user lacks 'viewer'
        tup(D1, "parent", subj("folder", "f1")),
        tup(obj("folder", "f1"), "viewer", C),
        tup(D2, "parent", B),
    ],
    [
        chk(A, "view", D1),
        chk(C, "view", D1),
        chk(B, "view", D2),
        lo(C, "view", "doc"),
        lo(A, "view", "doc"),
        ls(D1, "view", "user"),
    ],
    ["wp02c:probe:arrow_target_partial"],
    {
        "max_depth": 2,
        "recursion": "none",
        "wildcard": "none",
        "condition": "none",
        "fanout": "f2_4",
        "query_class": ["point", "enumerate"],
    },
    tier="extended",
    features=["arrow_target_partial"],
)
pd = unit(
    3004,
    module([typ("user"), typ("doc", rel("parent", this(), [ref("user")]), rel("view", arrow("parent", "viewer")))]),
    [tup(D1, "parent", A)],
    [chk(A, "view", D1), lo(A, "view", "doc")],
    ["wp02c:probe:arrow_target_absent_everywhere"],
    {
        "max_depth": 2,
        "recursion": "none",
        "wildcard": "none",
        "condition": "none",
        "fanout": "f1",
        "query_class": ["point", "enumerate"],
    },
    tier="extended",
    features=["arrow_target_partial"],
)
PROBES = [
    ("pa_arrow_tupleset_userset", pa),
    ("pb_arrow_tupleset_wildcard", pb),
    ("pc_arrow_target_partial", pc),
    ("pd_arrow_target_absent", pd),
]


def main():
    registry = Registry().with_resources(
        (json.loads(p.read_text())["$id"], Resource.from_contents(json.loads(p.read_text())))
        for p in sorted(CONTRACTS.glob("*.schema.json"))
    )

    def validator(name):
        return Draft202012Validator(json.loads((CONTRACTS / f"{name}.schema.json").read_text()), registry=registry)

    vir, vunit = validator("ir"), validator("unit")
    bad = 0
    (OUT / "probes").mkdir(exist_ok=True)
    for name, u in UNITS + PROBES:
        dest = OUT / "probes" if name.startswith("p") else OUT
        for label, v, doc in (("ir", vir, u["module"]), ("unit", vunit, u)):
            errs = sorted(v.iter_errors(doc), key=str)
            print(f"{'PASS' if not errs else 'FAIL'}  {name}.{label}.json" + (f"  {errs[0].message}" if errs else ""))
            bad += bool(errs)
        (dest / f"{name}.ir.json").write_text(json.dumps(u["module"], indent=1) + "\n")
        (dest / f"{name}.unit.json").write_text(json.dumps(u, indent=1) + "\n")
        print(
            f"      unit_id={u['unit_id']} tier={u['ir_tier']} derived_from_bug={u['provenance']['derived_from_bug']}"
        )
    n = 2 * len(UNITS + PROBES)
    print(f"{n - bad}/{n} valid")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
