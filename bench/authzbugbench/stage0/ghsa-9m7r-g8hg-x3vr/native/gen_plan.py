#!/usr/bin/env python3
"""Generate SpiceDB schemas + plan.json for GHSA-9m7r-g8hg-x3vr (deterministic; run with python3 -I from native/).
s1 schema+relationships are verbatim from the advisory and fix commit 8c2edbe testconfigs/arrowsublr.yaml.
s2..s5 are ZanziLancer O4 variants (commute / extract / duplicate branch / drop arrow branch).
"""

import json

HEAD = """definition special_user {}

definition user {
	relation special_user_mapping: special_user
	permission special_user = special_user_mapping
}

definition group {
	relation member: user
	permission membership = member + member->special_user
}

definition system {
	relation viewer: user | group#membership
"""
V = {
    "s1_advisory": "\tpermission view = viewer + viewer->special_user\n}\n",
    "s2_o4_commute": "\tpermission view = viewer->special_user + viewer\n}\n",
    "s3_o4_extract": "\tpermission viewer_p = viewer\n\tpermission view = viewer_p + viewer->special_user\n}\n",
    "s4_o4_dup_branch": "\tpermission view = viewer + viewer + viewer->special_user\n}\n",
    "s5_o4_drop_arrow": "\tpermission view = viewer\n}\n",
}
for k, tail in V.items():
    open(f"{k}.zed", "w").write(HEAD + tail)


def obj(t, i):
    return {"objectType": t, "objectId": i}


def subj(t, i, rel=None):
    s = {"object": obj(t, i)}
    if rel:
        s["optionalRelation"] = rel
    return s


R = [
    {
        "resource": obj("system", "somesystem"),
        "relation": "viewer",
        "subject": subj("group", "somegroup", "membership"),
    },
    {"resource": obj("group", "somegroup"), "relation": "member", "subject": subj("user", "someuser1")},
    {
        "resource": obj("user", "someuser1"),
        "relation": "special_user_mapping",
        "subject": subj("special_user", "specialuser"),
    },
]
json.dump(R, open("relationships.json", "w"), indent=1)
open("relationships.txt", "w").write(
    "system:somesystem#viewer@group:somegroup#membership\ngroup:somegroup#member@user:someuser1\nuser:someuser1#special_user_mapping@special_user:specialuser\n"
)


def steps():
    out = []
    for st, sid in (("user", "someuser1"), ("special_user", "specialuser")):
        out.append(
            {
                "label": f"LR view {st}:{sid}",
                "api": "lookup_resources",
                "repeat": 3,
                "body": {"resourceObjectType": "system", "permission": "view", "subject": subj(st, sid)},
            }
        )
        out.append(
            {
                "label": f"check system:somesystem#view@{st}:{sid}",
                "api": "check",
                "repeat": 3,
                "body": {"resource": obj("system", "somesystem"), "permission": "view", "subject": subj(st, sid)},
            }
        )
        out.append(
            {
                "label": f"LS system:somesystem#view type={st}",
                "api": "lookup_subjects",
                "repeat": 3,
                "body": {"resource": obj("system", "somesystem"), "permission": "view", "subjectObjectType": st},
            }
        )
    return out


plan = {"scenarios": [{"name": k, "model": open(f"{k}.zed").read(), "tuples": R, "steps": steps()} for k in V]}
json.dump(plan, open("plan.json", "w"), indent=1)
