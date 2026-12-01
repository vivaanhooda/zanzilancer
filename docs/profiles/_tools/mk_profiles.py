#!/usr/bin/env python3
"""Write the settings-study capability profiles (draft status) (zl-profile/2) for OpenFGA and SpiceDB and validate them.

Run: python3 -I docs/profiles/_tools/mk_profiles.py [--src-openfga DIR] [--src-spicedb DIR]

Every repo evidence entry is `path:lines@<pinned sha>`. If the pinned clones are available (defaults
/tmp/zlsrc/openfga, /tmp/zlsrc/spicedb), the script checks that each clone's HEAD is the pinned sha and that
every cited file exists and has at least the cited number of lines. URLs are only ones the settings study opened
(listed in OPENED_URLS). Validation uses jsonschema + a referencing registry over contracts/v2 (urn:zanzilancer:v2:*).
"""

import argparse
import json
import pathlib
import re
import subprocess
import sys

from jsonschema import Draft202012Validator
from referencing import Registry, Resource

ROOT = pathlib.Path(__file__).resolve().parents[3]
OUT = ROOT / "docs" / "profiles"
CONTRACTS = ROOT / "contracts" / "v2"

OFGA = "d67ba7b1d2eaf945cffab3a9129ca1a4c7ad5251"  # openfga/openfga v1.23.0
SDB = "7074da7242e5aedfeb4586d93a403eca45388ada"  # authzed/spicedb v1.57.1
VERIFIED = (
    "the settings study (code read at pinned commit + in-process run matrix, 2026-11-29); no maintainer confirmation"
)

OPENED_URLS = {
    "https://openfga.dev/docs/interacting/consistency",
    "https://openfga.dev/docs/modeling/conditions",
    "https://authzed.com/docs/spicedb/concepts/consistency",
    "https://authzed.com/docs/spicedb/concepts/caveats",
    "https://authzed.com/docs/spicedb/modeling/recursion-and-max-depth",
}


def o(path):
    return f"{path}@{OFGA}"


def s(path):
    return f"{path}@{SDB}"


def feat(level, note=None, evidence=None):
    f = {"level": level}
    if note:
        f["note"] = note
    if evidence:
        f["evidence"] = evidence
    return f


def axis(id_, values, default, eq, pres, evidence, settable, condition=None, note=None):
    a = {
        "id": id_,
        "values": values,
        "default": default,
        "equivalence_class": eq,
        "preserving": pres,
        "inproc_settable": settable,
        "evidence": evidence,
        "verified_by": VERIFIED + (f". Note: {note}" if note else ""),
    }
    if condition:
        a["condition"] = condition
    return a


CACHE_COND = (
    "Equal only if no tuple/model write happens between a cache fill and a later read within the TTL, "
    "or every request uses consistency=HIGHER_CONSISTENCY (bypasses the caches). Static-state units qualify."
)

# Declared but inert at the pinned commit, so NOT listed as axes (listing them would inflate the >=4 axis count):
INERT = {
    "openfga": [
        (
            "experimentals.enable_check_optimizations",
            "stored in LocalChecker.optimizationsEnabled but never read",
            [o("internal/graph/check.go:57"), o("internal/graph/check.go:70-73")],
        ),
        (
            "experimentals.shadow_list_objects",
            "constant defined; no consumer in the server",
            [o("pkg/server/config/config.go:117")],
        ),
    ],
}

# --------------------------------------------------------------------------------------------- OpenFGA
openfga = {
    "profile_version": "zl-profile/2",
    "engine": "openfga",
    "version_range": ">=1.23.0 <1.24.0",
    "pinned_commit": OFGA,
    "features": {
        "this": feat(
            "supported", "DSL `[types]`; parsed by language/pkg/go v0.3.2 transformer. Round trip 5/5 portable."
        ),
        "computed": feat("supported"),
        "arrow": feat(
            "supported",
            "`r from ts`. The tupleset relation must be direct-only (no rewrite) and may not admit usersets or "
            "wildcards; r' must exist on at least one tupleset type.",
            [o("pkg/typesystem/typesystem.go:1339-1366"), o("pkg/typesystem/typesystem.go:1429-1438")],
        ),
        "union": feat("supported", "`or`"),
        "intersect": feat("supported", "`and`"),
        "exclude": feat("supported", "`but not`; base and subtract may both be arrows (nasty model 1)."),
        "userset_restriction": feat("supported", "`T#r` in type restrictions"),
        "wildcard": feat("supported", "`T:*`"),
        "conditions": feat(
            "relaxed",
            "CEL conditions. A tuple whose condition params are unbound returns an ERROR (code 2000, "
            "'missing context parameters'), never a COND verdict; in BatchCheck it is a per-item error. "
            "Params live in a map, so the written param order is lost on a round trip. Tuple context takes "
            "precedence over request context.",
            [o("internal/condition/eval/eval.go:125-140"), "https://openfga.dev/docs/modeling/conditions"],
        ),
        "conditioned_wildcard": feat("supported", "`user:* with cond` alongside `user` and `group#member` (model 2)"),
        "contextual_tuples": feat("supported", evidence=[o("pkg/server/check.go:195")]),
        "cycles": feat(
            "supported",
            "Data cycles are detected and resolve to allowed=false (model 3: DENY, LO/LU complete).",
            [o("internal/graph/check.go:416-425")],
        ),
        "batch_check": feat("supported", "BatchCheck with correlation ids; duplicates with different contexts OK"),
        "list_objects": feat("relaxed", "see relaxations list_objects_deadline, enum_unordered"),
        "list_subjects": feat("supported", "ListUsers", [o("pkg/server/list_users.go:36")]),
        "expand": feat("supported", evidence=[o("pkg/server/expand.go:20")]),
        "streaming_list": feat("supported", "StreamedListObjects", [o("pkg/server/list_objects.go:213")]),
        "pagination": feat("unsupported", "ListObjects/ListUsers return a bounded list, no continuation token"),
        "revision_tokens": feat(
            "unsupported",
            "Only MINIMIZE_LATENCY / HIGHER_CONSISTENCY; no zookie/revision token on reads",
            ["https://openfga.dev/docs/interacting/consistency"],
        ),
        "arrow_tupleset_userset": feat(
            "unsupported",
            "WriteAuthorizationModel rejects a tupleset relation admitting T#r (code 2056). The DSL parser "
            "accepts it; the typesystem does not. Nasty model 6 and probe pa.",
            [o("pkg/typesystem/typesystem.go:1429-1438")],
        ),
        "arrow_tupleset_wildcard": feat(
            "unsupported",
            "Same rule as arrow_tupleset_userset (probe pb, code 2056).",
            [o("pkg/typesystem/typesystem.go:1429-1438")],
        ),
        "arrow_target_partial": feat(
            "supported",
            "Accepted if r' exists on >=1 tupleset type (probe pd with zero such types is rejected). At run "
            "time a tupleset subject whose type lacks r' is skipped: that branch contributes DENY (probe pc), "
            "in Check and in the ListObjects edge builder.",
            [
                o("pkg/typesystem/typesystem.go:1355-1366"),
                o("internal/graph/default_resolver.go:172-177"),
                o("internal/graph/graph.go:241-247"),
            ],
        ),
        "nil": feat("unsupported", "No DSL form for an empty relation; the spike refuses to emit IR nil."),
        "duplicate_tuple_write": feat(
            "relaxed",
            "Writing an existing tuple errors (2017) by default; on_duplicate=ignore ignores exact duplicates "
            "but still rejects the same key with a different condition (Aborted). First write wins (model 4).",
            [o("pkg/storage/errors.go:44-75"), o("pkg/server/commands/write.go:58-66")],
        ),
    },
    "relaxations": [
        {
            "id": "enum_unordered",
            "api": "list_objects",
            "description": "Result order is unspecified; compare as sets.",
            "weakening": "enum_unordered",
            "evidence": [o("pkg/server/list_objects.go:32")],
        },
        {
            "id": "list_objects_deadline",
            "api": "list_objects",
            "description": "ListObjects stops at the deadline (default 3s) or at max results (default 1000) and "
            "returns what it has.",
            "weakening": "limit_may_underfill",
            "evidence": [o("pkg/server/config/config.go:27-28"), o("pkg/server/server.go:361-375")],
        },
        {
            "id": "condition_unbound_is_error",
            "api": "check",
            "description": "COND (unbound condition parameter) is reported as an evaluation error, not a "
            "conditional verdict. O1/O3 must map ERROR(missing params) to COND.",
            "weakening": "cond_as_error",
            "evidence": [o("internal/condition/eval/eval.go:131-138")],
        },
    ],
    "axes": [
        axis(
            "experimentals.enable_list_objects_optimizations",
            [False, True],
            False,
            "openfga.list_objects",
            "preserving",
            [o("pkg/server/config/config.go:110"), o("pkg/server/commands/list_objects.go:272-274")],
            True,
            note="vendor intent (optimisation); run matrix: 0 diffs",
        ),
        axis(
            "experimentals.pipeline_list_objects",
            [False, True],
            True,
            "openfga.list_objects",
            "preserving",
            [
                o("pkg/server/config/config.go:871"),
                o("cmd/run/run.go:987"),
                o("pkg/server/commands/list_objects.go:276-278"),
                o("pkg/server/commands/list_objects_shadow.go:97-125"),
            ],
            True,
            note="the vendor ships a shadow mode that runs pipeline and non-pipeline ListObjects side by side "
            "and logs differences, i.e. it treats them as equal. DEFAULT TRAP: `openfga run` default is on, "
            "but an embedded NewServerWithOpts starts with experimentals=[] and so runs it OFF.",
        ),
        axis(
            "experimentals.pipeline_optimizations",
            [False, True],
            False,
            "openfga.list_objects",
            "preserving",
            [o("pkg/server/config/config.go:120"), o("pkg/server/commands/list_objects.go:280-282")],
            True,
            note="sets pipeline.FlagOptimizeSubtract; vendor intent (optimisation); run matrix: 0 diffs",
        ),
        axis(
            "experimentals.shadow_check",
            [False, True],
            False,
            "openfga.check",
            "preserving",
            [o("pkg/server/check.go:473"), o("internal/graph/shadow_resolver.go:47-112")],
            True,
            note="code-proven: the response is always the main resolver's; the shadow only logs",
        ),
        axis(
            "experimentals.shadow_weighted_graph_check",
            [False, True],
            False,
            "openfga.check",
            "preserving",
            [o("pkg/server/check.go:312-316")],
            True,
            note="code-proven: shadow v2 check runs in a goroutine after the response is built",
        ),
        axis(
            "experimentals.weighted_graph_check",
            [False, True],
            False,
            "openfga.check",
            "conditional",
            [
                o("pkg/server/check.go:78-83"),
                o("pkg/server/commands/v2breaking/v2breaking.go:1-31"),
                o("pkg/server/commands/v2breaking/v2breaking.go:104-117"),
            ],
            True,
            condition="Only for checks whose user is a plain object (not T:id#r) and whose target rewrite has "
            "no Difference whose base reaches a T:* wildcard. The vendor catalogues v1->v2 divergences for "
            "userset users (self_referential/alias/computed_userset_self_object/ttu_userset) and for "
            "userset/wildcard under exclusion.",
            note="Question for maintainers: is v2breaking's shape catalogue complete?",
        ),
        axis(
            "resolve_node_breadth_limit",
            [1, 10, 100],
            10,
            "openfga.check",
            "preserving",
            [o("pkg/server/config/config.go:26"), o("pkg/server/server.go:326-336"), o("pkg/server/check.go:460")],
            True,
            note="bounds concurrent sub-evaluations per level; the union/intersection reducers are order-independent",
        ),
        axis(
            "check.resolution_strategy",
            ["default", "weight2", "recursive"],
            "planner-selected",
            "openfga.check",
            "preserving",
            [
                o("internal/graph/check.go:920-934"),
                o("internal/planner/config.go:8"),
                o("pkg/server/server.go:644-648"),
            ],
            False,
            note="Thompson-sampling runtime planner picks among equivalent resolvers; WithPlanner takes an "
            "internal type, so not settable from outside the module. Exercised only by repetition (k).",
        ),
        axis(
            "resolve_node_limit",
            [5, 25, 100],
            25,
            "openfga.check",
            "preserving_modulo_errors",
            [
                o("pkg/server/config/config.go:25"),
                o("pkg/server/server.go:318-324"),
                o("internal/graph/check.go:413-415"),
                o("internal/graph/graph.go:23"),
            ],
            True,
            note="a lower limit turns a decision into 'resolution depth exceeded' "
            "(the CVE reproductions: deep-chain wrong ALLOW became an error)",
        ),
        axis(
            "experimentals.datastore_throttling",
            [False, True],
            False,
            "openfga.check",
            "preserving_modulo_errors",
            [o("pkg/server/check.go:185-189"), o("internal/throttler/throttler.go:96-104")],
            True,
            note="blocks until a token is available; can only add latency/deadline errors",
        ),
        axis(
            "check_dispatch_throttling.enabled",
            [False, True],
            False,
            "openfga.check",
            "preserving_modulo_errors",
            [o("pkg/server/config/config.go:70"), o("pkg/server/server.go:598-604")],
            True,
        ),
        axis(
            "check_query_cache.enabled",
            [False, True],
            False,
            "openfga.check",
            "conditional",
            [
                o("pkg/server/config/config.go:43-44"),
                o("pkg/server/server.go:477-482"),
                o("internal/graph/cached_resolver.go:151"),
                "https://openfga.dev/docs/interacting/consistency",
            ],
            True,
            condition=CACHE_COND,
        ),
        axis(
            "check_iterator_cache.enabled",
            [False, True],
            False,
            "openfga.check",
            "conditional",
            [
                o("pkg/server/config/config.go:46"),
                o("pkg/server/server.go:513-519"),
                o("pkg/storage/storagewrappers/cached_datastore.go:167-169"),
            ],
            True,
            condition=CACHE_COND,
        ),
        axis(
            "list_objects_iterator_cache.enabled",
            [False, True],
            False,
            "openfga.list_objects",
            "conditional",
            [o("pkg/server/config/config.go:51"), o("pkg/server/server.go:536-542")],
            True,
            condition=CACHE_COND,
        ),
        axis(
            "shared_iterator.enabled",
            [False, True],
            False,
            "openfga.check",
            "conditional",
            [o("pkg/server/config/config.go:93"), o("pkg/server/server.go:811-816")],
            True,
            condition=CACHE_COND,
        ),
        axis(
            "cache_controller.enabled",
            [False, True],
            False,
            "openfga.check",
            "conditional",
            [o("pkg/server/config/config.go:58"), o("pkg/server/server.go:491-496")],
            True,
            condition=CACHE_COND,
        ),
        axis(
            "request.consistency",
            ["MINIMIZE_LATENCY", "HIGHER_CONSISTENCY"],
            "MINIMIZE_LATENCY",
            "openfga.check",
            "conditional",
            [
                o("internal/graph/cached_resolver.go:151"),
                o("pkg/storage/storagewrappers/cached_datastore.go:167-169"),
                "https://openfga.dev/docs/interacting/consistency",
            ],
            True,
            condition="Equal if all caches are off (default), or if state is static across the cache lifetime. "
            "Sound O2 pair for cache on/off: HIGHER_CONSISTENCY on both sides, or MINIMIZE_LATENCY with static state.",
        ),
        axis(
            "list_objects.max_results_and_deadline",
            ["defaults(1000,3s)", "large"],
            "defaults(1000,3s)",
            "openfga.list_objects",
            "conditional",
            [o("pkg/server/config/config.go:27-28"), o("pkg/server/server.go:361-375")],
            True,
            condition="Compare only results whose partiality is complete (limit lattice); otherwise items ⊆ truth.",
        ),
        axis(
            "datastore.engine",
            ["memory", "sqlite", "postgres", "mysql"],
            "memory",
            "openfga.datastore",
            "conditional",
            [o("cmd/run/run.go:208"), o("cmd/run/flags.go:95")],
            False,
            condition="Object ids must not differ only by case or trailing space (MySQL collation, "
            "CVE-2026-55170 class). Only memory was exercised in the settings study "
            "(out of scope: non-memory backends).",
            note="Question for maintainers: is backend choice declared semantics-preserving apart from collation?",
        ),
    ],
    "consistency_modes": [
        {
            "mode": "minimize_latency",
            "native_name": "MINIMIZE_LATENCY",
            "promise": "may_be_stale",
            "evidence": ["https://openfga.dev/docs/interacting/consistency"],
        },
        {
            "mode": "fully_consistent",
            "native_name": "HIGHER_CONSISTENCY",
            "promise": "linearizable_reads",
            "evidence": [
                "https://openfga.dev/docs/interacting/consistency",
                o("internal/graph/cached_resolver.go:151"),
            ],
        },
    ],
    "limits": {
        "max_resolution_depth": 25,
        "max_resolution_breadth": 10,
        "max_batch_items": 50,
        "default_list_limit": 1000,
        "list_objects_deadline_ms": 3000,
        "store_name_pattern": "^[a-zA-Z0-9\\s\\.\\-\\/^_&@]{3,64}$",
    },
    "error_map": [
        {"engine_code": "Code(2000):missing context parameters", "class": "invalid_input"},
        {"engine_code": "Code(2017):tuple already exists", "class": "invalid_input"},
        {"engine_code": "Code(2056):invalid relation type / undefined relation", "class": "unsupported_feature"},
        {"engine_code": "Aborted:transactional write failed due to conflict", "class": "invalid_input"},
        {"engine_code": "resolution depth exceeded", "class": "resource_exhausted"},
    ],
}

# --------------------------------------------------------------------------------------------- SpiceDB
spicedb = {
    "profile_version": "zl-profile/2",
    "engine": "spicedb",
    "version_range": ">=1.57.1 <1.58.0",
    "pinned_commit": SDB,
    "features": {
        "this": feat(
            "relaxed",
            "No `this` inside a permission. IR relation with expr==this -> `relation`; without this -> "
            "`permission`; mixed -> split into `relation zlt_r` + `permission r` (tuples go to zlt_r). The "
            "split is invisible to queries but visible to tuple writes and ReadRelationships.",
        ),
        "computed": feat("supported"),
        "arrow": feat(
            "supported",
            "`ts->r`. ts must be a relation (not a permission) and may not reach a wildcard.",
            [s("pkg/schema/typesystem_validation.go:93-116")],
        ),
        "union": feat("supported", "`+`"),
        "intersect": feat("supported", "`&`"),
        "exclude": feat(
            "supported",
            "`-`, left-associative SetOperation with >=2 children",
            [s("pkg/schemadsl/compiler/translator.go:604-610")],
        ),
        "userset_restriction": feat("supported", "`T#r`; r may be a permission"),
        "wildcard": feat("supported", "`T:*`"),
        "conditions": feat(
            "supported",
            "Caveats. Unbound params -> CONDITIONAL_PERMISSION (COND). The compiler stores serialised CEL; the "
            "round trip uses caveats.ExprString. Params are a map (order lost). Relationship context takes precedence.",
            [s("pkg/caveats/compile.go:40-43"), "https://authzed.com/docs/spicedb/concepts/caveats"],
        ),
        "conditioned_wildcard": feat("supported", "`user:* with cond`"),
        "contextual_tuples": feat(
            "unsupported",
            "CheckPermissionRequest has no contextual-relationships field at this version",
            [s("internal/services/v1/permissions.go:62")],
        ),
        "cycles": feat(
            "unsupported",
            "Documented: cyclic relationship data is not supported; dispatch loops to max depth (50) and "
            "returns FailedPrecondition 'max depth exceeded' (model 3 DENY queries, LR, LS). With "
            "experimental-query-plan the same queries answer correctly (DENY / full sets).",
            [
                s("internal/dispatch/errors.go:25-27"),
                "https://authzed.com/docs/spicedb/modeling/recursion-and-max-depth",
            ],
        ),
        "batch_check": feat("supported", "CheckBulkPermissions", [s("internal/services/v1/permissions.go:194")]),
        "list_objects": feat("supported", "LookupResources", [s("internal/services/v1/permissions.go:453")]),
        "list_subjects": feat("supported", "LookupSubjects", [s("internal/services/v1/permissions.go:816")]),
        "expand": feat("supported", "ExpandPermissionTree", [s("internal/services/v1/permissions.go:243")]),
        "streaming_list": feat("supported", "LookupResources/LookupSubjects are server-streaming"),
        "pagination": feat(
            "supported", "optional_limit + optional_cursor", [s("internal/services/v1/permissions.go:463")]
        ),
        "revision_tokens": feat("supported", "ZedTokens", ["https://authzed.com/docs/spicedb/concepts/consistency"]),
        "arrow_tupleset_userset": feat(
            "supported",
            "Accepted. A tupleset subject T:id#rel is NOT expanded: the arrow evaluates r' on object T:id "
            "(subject relation dropped). Probe pa: Check/LR/LS agree.",
            [
                s("internal/graph/checkdispatchset.go:68-90"),
                s("internal/graph/checkdispatchset.go:125-129"),
                s("internal/graph/check.go:640-646"),
            ],
        ),
        "arrow_tupleset_wildcard": feat(
            "unsupported",
            "WriteSchema rejects an arrow whose tupleset reaches a wildcard (probe pb).",
            [s("pkg/schema/typesystem_validation.go:101-116"), s("pkg/schema/typesystem_validation.go:322-341")],
        ),
        "arrow_target_partial": feat(
            "supported",
            "A target type lacking r' contributes no members (DENY for that branch), in Check, the "
            "reachability graph (LR2) and the query-plan builder. Accepted even if NO target type has r' (probe pd).",
            [
                s("internal/graph/check.go:667-680"),
                s("pkg/schema/reachabilitygraphbuilder.go:196-211"),
                s("pkg/query/build_tree.go:353-363"),
            ],
        ),
        "nil": feat("supported", "`nil`"),
        "identifier_min_length_3": feat(
            "relaxed",
            "Type, relation and caveat names must match [a-z][a-z0-9_]{1,62}[a-z0-9] (>=3 chars, no trailing "
            "_); IR Ident allows 1-char names and a trailing underscore. Object ids exclude '.' and '@'.",
            [s("pkg/tuple/parsing.go:18-24")],
        ),
        "duplicate_tuple_write": feat(
            "relaxed",
            "TOUCH upserts: last write wins, including replacing/removing a caveat (model 4). CREATE rejects "
            "an existing relationship (AlreadyExists) regardless of caveat.",
        ),
    },
    "relaxations": [
        {
            "id": "enum_unordered",
            "api": "list_objects",
            "description": "LookupResources/LookupSubjects stream order is unspecified; compare as sets.",
            "weakening": "enum_unordered",
            "evidence": [s("internal/services/v1/permissions.go:453")],
        },
        {
            "id": "cycle_is_error",
            "api": "check",
            "description": "Cyclic data yields max-depth errors on the dispatch path instead of a decision.",
            "weakening": "error_on_cycle",
            "evidence": ["https://authzed.com/docs/spicedb/modeling/recursion-and-max-depth"],
        },
    ],
    "axes": [
        axis(
            "dispatch_cache.enabled",
            [True, False],
            True,
            "spicedb.dispatch",
            "preserving",
            [
                s("pkg/cmd/server/server.go:205"),
                s("pkg/cmd/server/server.go:362"),
                s("internal/dispatch/keys/computed.go:41-53"),
            ],
            True,
            note="cache keys include the evaluation revision, so a hit is the answer at that revision. "
            "External, unreviewed report (authz-proof README, credited per D9): order-dependent answers "
            "with the cache on. Not our finding; O2 on this axis is exactly how it would surface.",
        ),
        axis(
            "cluster_dispatch_cache.enabled",
            [True, False],
            True,
            "spicedb.dispatch",
            "preserving",
            [
                s("pkg/cmd/server/server.go:206"),
                s("pkg/cmd/server/server.go:426-433"),
                s("internal/dispatch/keys/computed.go:41-53"),
            ],
            False,
            note="only built when the dispatch server is enabled (cluster); inert in a single in-process node",
        ),
        axis(
            "namespace_cache.enabled",
            [True, False],
            True,
            "spicedb.dispatch",
            "preserving",
            [s("pkg/cmd/server/server.go:204")],
            True,
            note="schema cache; evidence is the default + revisioned schema reads, weaker than the dispatch keys",
        ),
        axis(
            "experimental_lookup_resources_version",
            ["lr2", "lr3"],
            "lr2",
            "spicedb.lookup_resources",
            "preserving",
            [s("pkg/cmd/server/server.go:567"), s("internal/services/v1/permissions.go:483-492")],
            True,
            note="alternative implementation of the same API. the CVE reproductions: "
            "LR3 shared the 9m7r bug (a bug, not design).",
        ),
        axis(
            "dispatch_chunk_size",
            [1, 100, 1000],
            100,
            "spicedb.dispatch",
            "preserving",
            [s("pkg/cmd/server/server.go:121"), s("internal/graph/checkdispatchset.go:92-130")],
            True,
            note="batching of subject ids per dispatch; results are unioned",
        ),
        axis(
            "global_dispatch_concurrency_limit",
            [1, 50],
            50,
            "spicedb.dispatch",
            "preserving",
            [s("pkg/cmd/server/server.go:108"), s("pkg/cmd/server/server.go:340-341")],
            True,
        ),
        axis(
            "dispatch.topology",
            ["local", "cluster_dispatch"],
            "local",
            "spicedb.dispatch",
            "preserving",
            [s("pkg/cmd/server/server.go:110"), s("pkg/cmd/server/server.go:393")],
            False,
            note="needs >=2 nodes (upstream addr); not exercised in-process",
        ),
        axis(
            "experimental_query_plan",
            [[], ["check", "lr", "ls"]],
            [],
            "spicedb.check",
            "preserving_modulo_errors",
            [
                s("pkg/cmd/server/server.go:146"),
                s("pkg/cmd/server/server.go:568-572"),
                s("internal/services/v1/permissions.go:483-485"),
            ],
            True,
            note="measured: on cyclic data (model 3) the default path errors (max depth) where the query plan "
            "answers DENY / complete sets; no ALLOW<->DENY change in any unit. Classified from one run, not by "
            "vendor declaration. Question for maintainers: is the query plan meant to be decision-equivalent?",
        ),
        axis(
            "dispatch_max_depth",
            [10, 50, 200],
            50,
            "spicedb.dispatch",
            "preserving_modulo_errors",
            [s("pkg/cmd/server/server.go:107"), s("internal/dispatch/errors.go:25-27")],
            True,
        ),
        axis(
            "request.consistency",
            ["minimize_latency", "at_least_as_fresh", "at_exact_snapshot", "fully_consistent"],
            "minimize_latency",
            "spicedb.consistency",
            "conditional",
            [
                s("pkg/middleware/consistency/consistency.go:143-200"),
                "https://authzed.com/docs/spicedb/concepts/consistency",
            ],
            True,
            condition="Equal only if no write lands within the revision-quantization window (default 5s) "
            "before the read, or all sides use fully_consistent / the same at_exact_snapshot token.",
        ),
        axis(
            "datastore.revision_quantization",
            ["0s", "5s"],
            "5s",
            "spicedb.consistency",
            "conditional",
            [s("pkg/cmd/datastore/dsconfig/config.go:83"), "https://authzed.com/docs/spicedb/concepts/consistency"],
            True,
            condition="Only affects minimize_latency reads; preserving under fully_consistent.",
        ),
        axis(
            "watchable_schema_cache.enabled",
            [False, True],
            False,
            "spicedb.dispatch",
            "conditional",
            [s("pkg/cmd/server/server.go:88"), s("pkg/cmd/server/server.go:298")],
            True,
            condition="Only with no WriteSchema racing the reads (schema is static within the unit).",
            note="Question for maintainers: is this cache revision-keyed like the dispatch cache?",
        ),
        axis(
            "datastore.engine",
            ["memory", "postgres", "cockroachdb", "mysql", "spanner"],
            "memory",
            "spicedb.datastore",
            "conditional",
            [s("pkg/cmd/datastore/dsconfig/config.go:27-31"), s("pkg/cmd/datastore/dsconfig/config.go:79")],
            False,
            condition="Under fully_consistent and quiescent state; collation/id-encoding differences not "
            "studied. Only memory was exercised in the settings study.",
            note="Question for maintainers: is backend choice declared decision-preserving?",
        ),
    ],
    "consistency_modes": [
        {
            "mode": "minimize_latency",
            "native_name": "minimize_latency",
            "promise": "may_be_stale",
            "evidence": ["https://authzed.com/docs/spicedb/concepts/consistency"],
        },
        {
            "mode": "at_least_as_fresh",
            "native_name": "at_least_as_fresh",
            "promise": "read_your_writes_at_token",
            "evidence": ["https://authzed.com/docs/spicedb/concepts/consistency"],
        },
        {
            "mode": "at_exact_snapshot",
            "native_name": "at_exact_snapshot",
            "promise": "exact_snapshot",
            "evidence": ["https://authzed.com/docs/spicedb/concepts/consistency"],
        },
        {
            "mode": "fully_consistent",
            "native_name": "fully_consistent",
            "promise": "linearizable_reads",
            "evidence": [
                "https://authzed.com/docs/spicedb/concepts/consistency",
                s("pkg/middleware/consistency/consistency.go:161-172"),
            ],
        },
    ],
    "limits": {
        "max_resolution_depth": 50,
        "max_lookup_resources_limit": 1000,
        "max_caveat_context_bytes": 4096,
        "max_relationship_context_bytes": 25000,
        "max_updates_per_write": 1000,
    },
    "error_map": [
        {"engine_code": "FailedPrecondition:max depth exceeded", "class": "resource_exhausted"},
        {
            "engine_code": "FailedPrecondition:schema validation (e.g. wildcard on left of arrow)",
            "class": "unsupported_feature",
        },
        {"engine_code": "AlreadyExists:could not CREATE relationship", "class": "invalid_input"},
        {"engine_code": "InvalidArgument", "class": "invalid_input"},
    ],
}

EV = re.compile(r"^(?P<path>[A-Za-z0-9_./-]+?)(:(?P<a>[0-9]+)(-(?P<b>[0-9]+))?)?@(?P<sha>[0-9a-f]{7,40})$")


def evidence_entries(p):
    for k, f in p["features"].items():
        for e in f.get("evidence", []):
            yield f"features.{k}", e
    for r in p["relaxations"]:
        for e in r["evidence"]:
            yield f"relaxations.{r['id']}", e
    for a in p["axes"]:
        for e in a["evidence"]:
            yield f"axes.{a['id']}", e
    for c in p["consistency_modes"]:
        for e in c["evidence"]:
            yield f"consistency_modes.{c['mode']}", e


def check_evidence(p, src):
    bad = 0
    head = None
    if src.is_dir():
        head = subprocess.run(
            ["git", "-C", str(src), "rev-parse", "HEAD"], capture_output=True, text=True
        ).stdout.strip()
        if head != p["pinned_commit"]:
            print(f"FAIL  {p['engine']}: clone {src} HEAD {head} != pinned {p['pinned_commit']}")
            return 1
    n = 0
    for where, e in evidence_entries(p):
        n += 1
        if e.startswith("http"):
            if e not in OPENED_URLS:
                print(f"FAIL  {p['engine']} {where}: URL not in the opened set: {e}")
                bad += 1
            continue
        m = EV.match(e)
        if not m or m["sha"] != p["pinned_commit"]:
            print(f"FAIL  {p['engine']} {where}: bad evidence form or sha: {e}")
            bad += 1
            continue
        if head is None:
            continue
        f = src / m["path"]
        if not f.is_file():
            print(f"FAIL  {p['engine']} {where}: missing file {m['path']}")
            bad += 1
            continue
        last = int(m["b"] or m["a"] or 0)
        nlines = len(f.read_text(errors="replace").splitlines())
        if last > nlines:
            print(f"FAIL  {p['engine']} {where}: {m['path']} has {nlines} lines < {last}")
            bad += 1
    state = "checked against clone" if head else "FORM ONLY (no clone)"
    print(f"{'PASS' if not bad else 'FAIL'}  {p['engine']}: {n} evidence entries, {state}")
    return bad


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--src-openfga", default="/tmp/zlsrc/openfga")
    ap.add_argument("--src-spicedb", default="/tmp/zlsrc/spicedb")
    args = ap.parse_args()
    schemas = [json.loads(p.read_text()) for p in sorted(CONTRACTS.glob("*.schema.json"))]
    registry = Registry().with_resources((x["$id"], Resource.from_contents(x)) for x in schemas)
    prof = json.loads((CONTRACTS / "profile.schema.json").read_text())
    Draft202012Validator.check_schema(prof)
    v = Draft202012Validator(prof, registry=registry)
    bad = 0
    for p, src in ((openfga, pathlib.Path(args.src_openfga)), (spicedb, pathlib.Path(args.src_spicedb))):
        errs = sorted(v.iter_errors(p), key=lambda e: list(e.path))
        print(f"{'PASS' if not errs else 'FAIL'}  docs/profiles/{p['engine']}.profile.json  (zl-profile/2)")
        for e in errs[:10]:
            print("      ", list(e.path), e.message[:200])
        bad += len(errs) + check_evidence(p, src)
        counts = {}
        for a in p["axes"]:
            counts[a["preserving"]] = counts.get(a["preserving"], 0) + 1
        inproc = sum(1 for a in p["axes"] if a["preserving"] == "preserving" and a["inproc_settable"])
        print(f"      axes: {dict(sorted(counts.items()))}  (the >=4 threshold counts only 'preserving')")
        print(f"      preserving and in-process settable: {inproc}")
        for id_, why, ev in INERT.get(p["engine"], []):
            print(f"      inert, not counted: {id_} ({why}; {', '.join(ev)})")
        out = OUT / f"{p['engine']}.profile.json"
        # The committed profiles moved to zl-profile/3 and are maintained by
        # hand since; this zl-profile/2 generator must never replace them.
        have = json.loads(out.read_text()).get("profile_version") if out.exists() else None
        if have is not None and have != p["profile_version"]:
            print(f"REFUSED  docs/profiles/{out.name} is {have}, not {p['profile_version']}; not overwritten")
            bad += 1
            continue
        out.write_text(json.dumps(p, indent=1, ensure_ascii=False) + "\n")
    print("ALL OK" if not bad else f"{bad} problem(s)")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
