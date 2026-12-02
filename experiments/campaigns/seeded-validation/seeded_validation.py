#!/usr/bin/env python3
"""Seeded-fault validation run: corpora, pilot, campaigns and report.

Everything heavy goes below bin/g05/ (git-ignored), so validation campaigns
see a clean tree. Only small summaries are written to tracked paths.

    python3 -I experiments/campaigns/seeded-validation/seeded_validation.py corpora -n 20 --seeds 1-10
    python3 -I experiments/campaigns/seeded-validation/seeded_validation.py pilot
    python3 -I experiments/campaigns/seeded-validation/seeded_validation.py run [--only ARM:SEED]
    python3 -I experiments/campaigns/seeded-validation/seeded_validation.py report

The binaries are bin/zl and bin/genstat, built at HEAD with `go build`. A
campaign is one `zl manifest` + `zl campaign run` into its own store file.

Definitions (fixed in PLAN.md before any fault was switched on):

- A discrepancy's *key* is (unit_id, invariant_id, config set), where the
  config set is the set of axis maps of the observations it cites, with the
  fault.* keys removed. Faults are config keys, so fault-on and fault-off
  config ids differ while the axes they stand for are the same.
- A fault is *detected on a seed* if its campaign has a discrepancy whose key
  does not occur in the fault-off campaign of the same arm, seed and corpus.
- An observation *slot* is (unit_id, config axes without faults, query_source,
  query_index, batch_item_index, repeat_index, op_cursor). The fault *changed
  an answer* if some slot's decision_json differs from the fault-off run, or
  a slot exists in only one of the two runs.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import re
import sqlite3
import subprocess
import sys
import time
from pathlib import Path

REPO = Path(__file__).resolve().parents[3]
ZL = REPO / "bin" / "zl"
GENSTAT = REPO / "bin" / "genstat"
WORK = REPO / "bin" / "g05"  # git-ignored; run 1 recorded its paths below this directory
CAMPAIGN_DIR = REPO / "experiments" / "campaigns" / "seeded-validation"
RESULTS = REPO / "experiments" / "results" / "seeded-validation-run1"
CATALOGUE = REPO / "bench" / "seeded_faults" / "catalogue.json"
TRIGGERS = REPO / "bench" / "seeded_faults" / "triggers"

# Reporting order: the full arm first.
ARMS = ["full", "full_nohist", "naive_filtered"]
FAMILIES = ["O1", "O2", "O3", "O4", "O5", "O6"]


# ---------------------------------------------------------------- helpers


def sha256_file(p: Path) -> str:
    h = hashlib.sha256()
    with open(p, "rb") as f:
        for b in iter(lambda: f.read(1 << 20), b""):
            h.update(b)
    return h.hexdigest()


def rel(p: Path) -> str:
    return p.resolve().relative_to(REPO).as_posix()


def git(*args: str) -> str:
    return subprocess.run(["git", "-C", str(REPO), *args], check=True, capture_output=True, text=True).stdout.strip()


def tree_clean() -> bool:
    return git("status", "--porcelain") == ""


def binary_commit(p: Path) -> str:
    out = subprocess.run(["go", "version", "-m", str(p)], check=True, capture_output=True, text=True).stdout
    rev = re.search(r"vcs\.revision=(\w+)", out)
    mod = re.search(r"vcs\.modified=(\w+)", out)
    if not rev or not mod or mod.group(1) != "false":
        sys.exit(f"{p} is not a clean, stamped build")
    return rev.group(1)


def check_binaries() -> str:
    head = git("rev-parse", "HEAD")
    for b in (ZL, GENSTAT):
        if binary_commit(b) != head:
            sys.exit(f"{b} was not built at HEAD {head}: rebuild it")
    if not tree_clean():
        sys.exit("the tree is not clean")
    return head


def seeds_arg(s: str) -> list[int]:
    out: list[int] = []
    for part in s.split(","):
        a, _, b = part.partition("-")
        out += list(range(int(a), int(b or a) + 1))
    return out


def load_config() -> dict:
    return json.loads((CAMPAIGN_DIR / "config.json").read_text())


def faults() -> list[dict]:
    return json.loads(CATALOGUE.read_text())["faults"]


def wilson(k: int, n: int, z: float = 1.959964) -> list[float]:
    """95% Wilson score interval for k successes in n trials."""
    if n == 0:
        return [0.0, 1.0]
    p = k / n
    d = 1 + z * z / n
    c = (p + z * z / (2 * n)) / d
    h = z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n)) / d
    # Four significant figures: false-positive bounds are far below 1e-4.
    lo = 0.0 if k == 0 else max(0.0, c - h)  # exact for k = 0; avoids float noise
    hi = 1.0 if k == n else min(1.0, c + h)
    return [float(f"{lo:.4g}"), float(f"{hi:.4g}")]


# ---------------------------------------------------------------- corpora


def corpus_dir(tag: str, seed: int) -> Path:
    return WORK / tag / f"s{seed}"


def trigger_ids() -> set[str]:
    return {json.loads(p.read_text())["unit_id"] for p in sorted(TRIGGERS.glob("*.unit.json"))}


def corpus_stats(path: Path) -> dict:
    """Unit ids and the static preconditions the seeded-fault README names."""
    ids, n_update_model, tok = [], 0, {"at_least_as_fresh": 0, "at_exact_snapshot": 0}
    for line in path.read_text().splitlines():
        if not line.strip():
            continue
        u = json.loads(line)
        ids.append(u["unit_id"])
        ops = u.get("opseq") or []
        n_update_model += any(o.get("op") == "update_model" for o in ops)
        qs = list(u.get("queries") or []) + [o["query"] for o in ops if o.get("query")]
        for mode in tok:
            tok[mode] += any(
                (q.get("consistency") or {}).get("mode") == mode and (q.get("consistency") or {}).get("token_ref")
                for q in qs
            )
    return {
        "units": len(ids),
        "unit_ids": ids,
        "units_with_update_model": n_update_model,
        "units_with_token_" + "at_least_as_fresh": tok["at_least_as_fresh"],
        "units_with_token_" + "at_exact_snapshot": tok["at_exact_snapshot"],
    }


def make_corpora(tag: str, n: int, seeds: list[int]) -> dict:
    """genstat -units for every seed; returns the hash manifest of the arms we use."""
    trig = trigger_ids()
    deny = {
        line.split()[0]
        for line in (REPO / "bench/seeded_faults/denylist.sha256.proposed").read_text().splitlines()
        if line.strip() and not line.startswith("#")
    }
    out = {"genstat_commit": binary_commit(GENSTAT), "n_per_arm": n, "seeds": {}}
    for s in seeds:
        d = corpus_dir(tag, s)
        d.mkdir(parents=True, exist_ok=True)
        subprocess.run(
            [str(GENSTAT), "-n", str(n), "-seed", str(s), "-units", str(d), "-out", str(d / "genstat.json")],
            check=True,
            capture_output=True,
            cwd=REPO,
        )
        arms = {}
        for a in ARMS:
            p = d / f"{a}.jsonl"
            st = corpus_stats(p)
            line_hashes = {hashlib.sha256(x.encode()).hexdigest() for x in p.read_text().splitlines()}
            clash = sorted(set(st["unit_ids"]) & trig) + sorted(line_hashes & deny)
            if clash or sha256_file(p) in deny:
                sys.exit(f"clean-room: {p} contains a trigger unit: {clash}")
            st.pop("unit_ids")
            arms[a] = {"path": rel(p), "sha256": sha256_file(p), **st}
        out["seeds"][str(s)] = {"genstat_summary_sha256": sha256_file(d / "genstat.json"), "arms": arms}
    out["clean_room"] = {
        "trigger_units": len(trig),
        "trigger_units_in_any_corpus": 0,
        "denylist_hashes_checked": len(deny),
    }
    return out


# ---------------------------------------------------------------- campaigns


def run_campaign(store: Path, corpus: str, seed: int, version: str, fault: str | None, cfg: dict) -> dict:
    """zl manifest + zl campaign run into a fresh store. Returns timings."""
    if store.exists():
        sys.exit(f"{store} exists; refusing to append")
    man = store.with_suffix(".manifest.json")
    args = [
        str(ZL),
        "manifest",
        "-run-mode",
        "validation",
        "-engine-version",
        version,
        "-corpus",
        corpus,
        "-seeds",
        str(seed),
        "-k",
        str(cfg["k"]),
        "-wall-ms",
        str(cfg["wall_ms"]),
        "-rss-mib",
        str(cfg["rss_mib"]),
        "-host-label",
        "g05",
        "-out",
        str(man),
    ]
    if fault:
        args += ["-faults", fault]
    subprocess.run(args, check=True, capture_output=True, cwd=REPO)
    t0 = time.monotonic()
    p = subprocess.run(
        [
            "/usr/bin/time",
            "-l",
            str(ZL),
            "campaign",
            "run",
            "-manifest",
            str(man),
            "-store",
            str(store),
            "-workers",
            str(cfg["workers"]),
        ],
        capture_output=True,
        text=True,
        cwd=REPO,
    )
    wall = time.monotonic() - t0
    if p.returncode != 0:
        # A refusal is recorded in the store; the caller stops (PLAN.md: a runner bug).
        sys.exit(f"campaign failed ({store.name}): {p.stdout}{p.stderr}")
    rss = re.search(r"(\d+)\s+maximum resident set size", p.stderr)
    return {
        "wall_s": round(wall, 2),
        "max_rss_bytes": int(rss.group(1)) if rss else None,
        "manifest_sha256": sha256_file(man),
        "store_bytes": store.stat().st_size,
        "stdout": p.stdout.strip(),
    }


def _cfgkey(axes_json: str) -> str:
    a = {k: v for k, v in json.loads(axes_json).items() if not k.startswith("fault.")}
    return json.dumps(a, sort_keys=True, separators=(",", ":"))


def read_store(store: Path, with_slots: bool) -> dict:
    """The facts the report needs from one single-campaign store."""
    con = sqlite3.connect(f"file:{store}?mode=ro", uri=True)
    try:
        ((cid, mode, mjson, rej),) = con.execute(
            "SELECT campaign_id, run_mode, manifest_json, rejected_reason FROM campaigns"
        )
        if rej:
            sys.exit(f"{store}: campaign rejected: {rej}")
        status, summary = con.execute("SELECT status, summary_json FROM campaign_end").fetchone()
        cfg = {cid_: _cfgkey(ax) for cid_, ax in con.execute("SELECT config_id, axes_json FROM configs")}
        obs_cfg = dict(con.execute("SELECT obs_id, config_id FROM observations"))
        m = json.loads(mjson)
        corpus_units = []
        for c in m["corpus_inputs"]:
            corpus_units += [json.loads(x)["unit_id"] for x in (REPO / c["path"]).read_text().splitlines() if x.strip()]
        order = {u: i for i, u in enumerate(corpus_units)}
        discs = []
        for uid, fam, inv, direction, dj, created in con.execute(
            "SELECT unit_id, family, invariant_id, direction, disc_json, created_at"
            " FROM discrepancies ORDER BY created_at"
        ):
            d = json.loads(dj)
            cfgs = sorted({cfg[obs_cfg[o]] for o in d["observation_ids"]})
            discs.append(
                {
                    "unit_id": uid,
                    "family": fam,
                    "invariant": inv,
                    "direction": direction,
                    "configs": cfgs,
                    "created_at": created,
                    "config_axis_pair": d["signature"]["config_axis_pair"],
                }
            )
        unit_created = dict(con.execute("SELECT unit_id, created_at FROM units"))
        out = {
            "campaign_id": cid,
            "run_mode": mode,
            "status": status,
            "summary": json.loads(summary or "null"),
            "faults": m.get("seeded_fault_set", []),
            "engine_version": m["engines"][0]["version"],
            "seed": m["seeds"][0],
            "started_at": m["started_at"],
            "corpus": m["corpus_inputs"],
            "k": m["k_repeats"],
            "executor": m["generator_policy"]["executor"],
            "configs": len(m["config_matrix"]),
            "discrepancies": discs,
            "base_order": order,
            "first_unit_at": min(unit_created.values()) if unit_created else None,
        }
        if with_slots:
            slots = {}
            for uid, cid_, qs, qi, bi, ri, oc, dj in con.execute(
                "SELECT unit_id, config_id, query_source, query_index, batch_item_index, repeat_index, op_cursor,"
                " decision_json FROM observations"
            ):
                slots[(uid, cfg[cid_], qs, qi, bi, ri, oc)] = dj
            out["slots"] = slots
        return out
    finally:
        con.close()


def dkey(d: dict) -> tuple:
    return (d["unit_id"], d["invariant"], tuple(d["configs"]))


def compare(on: dict, off: dict) -> dict:
    """Detection and answer change of one fault-on campaign against its fault-off twin."""
    off_keys = {dkey(d) for d in off["discrepancies"]}
    new = [d for d in on["discrepancies"] if dkey(d) not in off_keys]
    changed_slots, changed_units, missing = 0, set(), 0
    for k, v in on["slots"].items():
        w = off["slots"].get(k)
        if w is None:
            missing += 1
        if w != v:
            changed_slots += 1
            changed_units.add(k[0])
    missing_on = sum(1 for k in off["slots"] if k not in on["slots"])
    changed_slots += missing_on
    fams = {f: 0 for f in FAMILIES}
    invs: dict[str, int] = {}
    for d in new:
        fams[d["family"]] += 1
        invs[d["invariant"]] = invs.get(d["invariant"], 0) + 1
    # First detection, in corpus order of the base unit the discrepancy is on
    # (derived units carry their own ids; their base is found through the
    # store's discrepancy unit id, which the runner sets to the base unit).
    order = on["base_order"]
    idx = [order[d["unit_id"]] for d in new if d["unit_id"] in order]
    first_t = None
    if new and on["first_unit_at"]:
        t0 = _ts(on["first_unit_at"])
        first_t = round(min(_ts(d["created_at"]) for d in new) - t0, 3)
    return {
        "detected": bool(new),
        "new_discrepancies": len(new),
        "by_family": fams,
        "by_invariant": invs,
        "units_with_new_discrepancy": len({d["unit_id"] for d in new}),
        "first_detection_corpus_index": (min(idx) + 1) if idx else None,
        "first_detection_unit_not_in_corpus": bool(new) and not idx,
        "first_detection_s_after_first_unit": first_t,
        "changed_slots": changed_slots,
        "slots_only_in_one_run": missing + missing_on,
        "units_with_changed_answer": len(changed_units),
        "total_slots": len(on["slots"]),
    }


def _ts(s: str) -> float:
    from datetime import datetime

    return datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()


def fp_stats(c: dict) -> dict:
    """Fault-off discrepancies per family, with comparisons from the measurements."""
    comps = {f: 0 for f in FAMILIES}
    for m in (c["summary"] or {}).get("measurements") or []:
        if m["kind"] == "comparisons":
            comps[m["family"]] += m["count"]
    disc = {f: 0 for f in FAMILIES}
    units = {f: set() for f in FAMILIES}
    for d in c["discrepancies"]:
        disc[d["family"]] += 1
        units[d["family"]].add(d["unit_id"])
    base_units = len(c["base_order"])
    return {
        "comparisons": comps,
        "discrepancies": disc,
        "units_with_discrepancy": {f: len(units[f]) for f in FAMILIES},
        "base_units": base_units,
    }


def campaign_record(c: dict, timing: dict) -> dict:
    s = c["summary"] or {}
    return {
        "campaign_id": c["campaign_id"],
        "started_at": c["started_at"],
        "status": c["status"],
        "faults": c["faults"],
        "engine_version": c["engine_version"],
        "seed": c["seed"],
        "configs": c["configs"],
        "corpus_sha256": [x["sha256"] for x in c["corpus"]],
        "plan": s.get("plan"),
        "refused": s.get("refused"),
        "discrepancies": len(c["discrepancies"]),
        **{k: v for k, v in timing.items() if k != "stdout"},
    }


def compress(store: Path) -> str:
    """zstd the store (and drop its WAL files) so the run fits the disk; returns the sha256 of the store."""
    for suf in ("-wal", "-shm"):
        x = Path(str(store) + suf)
        if x.exists() and x.stat().st_size == 0:
            x.unlink()
    h = sha256_file(store)
    subprocess.run(["zstd", "-q", "-6", "--rm", "-f", str(store)], check=True)
    return h


def drop(store: Path) -> str:
    """Delete a fault-on store after its record is made (disk: PLAN.md); returns its sha256."""
    h = sha256_file(store)
    for x in (store, Path(str(store) + "-wal"), Path(str(store) + "-shm")):
        x.unlink(missing_ok=True)
    return h


# ---------------------------------------------------------------- pilot


def cmd_pilot(a: argparse.Namespace) -> None:
    head = check_binaries()
    cfg = {"k": a.k, "wall_ms": a.wall_ms, "rss_mib": a.rss_mib, "workers": a.workers}
    seeds = seeds_arg(a.seeds)
    corp = make_corpora("pilot", a.n, seeds)
    runs = []
    out_dir = WORK / "pilot" / "stores"
    out_dir.mkdir(parents=True, exist_ok=True)
    for s in seeds:
        for arm in ARMS:
            for ver in ("seeded", "ref"):
                store = out_dir / f"{arm}_s{s}_{ver}.sqlite"
                t = run_campaign(store, corp["seeds"][str(s)]["arms"][arm]["path"], s, ver, None, cfg)
                c = read_store(store, with_slots=False)
                plan = c["summary"]["plan"]
                runs.append(
                    {
                        "arm": arm,
                        "seed": s,
                        "engine": ver,
                        **campaign_record(c, t),
                        "fp": fp_stats(c),
                        "wall_s_per_base_unit": round(t["wall_s"] / max(len(c["base_order"]), 1), 3),
                        "store_bytes_per_base_unit": t["store_bytes"] // max(len(c["base_order"]), 1),
                        "observations_per_s": round(plan["observations"] / t["wall_s"], 1),
                    }
                )
                print(
                    f"pilot {arm} s{s} {ver}: {t['wall_s']}s, {c['summary']['plan']['observations']} obs, "
                    f"{len(c['discrepancies'])} disc",
                    flush=True,
                )
    # Determinism: run the first seeded campaign again from the same manifest.
    first = out_dir / f"{ARMS[0]}_s{seeds[0]}_seeded.sqlite"
    again = out_dir / "rerun.sqlite"
    if again.exists():
        again.unlink()
    p = subprocess.run(
        [
            str(ZL),
            "campaign",
            "run",
            "-manifest",
            str(first.with_suffix(".manifest.json")),
            "-store",
            str(again),
            "-workers",
            str(a.workers),
        ],
        capture_output=True,
        text=True,
        cwd=REPO,
    )
    if p.returncode != 0:
        sys.exit(p.stderr)
    x, y = read_store(first, True), read_store(again, True)
    same = x["slots"] == y["slots"] and sorted(map(dkey, x["discrepancies"])) == sorted(map(dkey, y["discrepancies"]))
    summary = {
        "tool_commit": head,
        "host": {"cpus": os.cpu_count(), "mem_gb": 16},
        "settings": cfg,
        "corpora": corp,
        "runs": runs,
        "determinism": {"campaign": str(first.name), "slots": len(x["slots"]), "identical": same},
    }
    RESULTS.mkdir(parents=True, exist_ok=True)
    (RESULTS / "pilot_summary.json").write_text(json.dumps(summary, indent=1, sort_keys=True) + "\n")
    print(json.dumps({"determinism": summary["determinism"]}))


# ---------------------------------------------------------------- the campaign


def cmd_corpora(a: argparse.Namespace) -> None:
    check_binaries()
    cfg = load_config()
    corp = make_corpora("corpus", cfg["units_per_seed"], seeds_arg(cfg["seeds"]))
    (CAMPAIGN_DIR / "corpora.json").write_text(json.dumps(corp, indent=1, sort_keys=True) + "\n")
    print(f"corpora written: {len(corp['seeds'])} seeds")


def cmd_run(a: argparse.Namespace) -> None:
    """Every campaign of PLAN.md. Resumable: finished campaigns are skipped."""
    head = check_binaries()
    cfg = load_config()
    # The corpora were written before the plan; PLAN.md binds them by hash.
    corp = json.loads((CAMPAIGN_DIR / "corpora.json").read_text())
    for v in corp["seeds"].values():
        for x in v["arms"].values():
            if sha256_file(REPO / x["path"]) != x["sha256"]:
                sys.exit(f"corpus {x['path']} changed since it was recorded")
    out = WORK / a.out
    (out / "records").mkdir(parents=True, exist_ok=True)
    ids = [f["id"] for f in faults()]
    jobs = [(arm, int(s)) for arm in ARMS for s in sorted(corp["seeds"], key=int)]
    if a.only:
        jobs = [(x.split(":")[0], int(x.split(":")[1])) for x in a.only.split(",")]
    log = open(out / "run.log", "a")
    for arm, s in jobs:
        corpus = corp["seeds"][str(s)]["arms"][arm]["path"]
        base = out / "stores" / arm / f"s{s}"
        base.mkdir(parents=True, exist_ok=True)

        def record_path(name: str, arm: str = arm, s: int = s) -> Path:
            return out / "records" / f"{arm}_s{s}_{name}.json"

        # The fault-off twin and the ref control first; they stay uncompressed
        # until every fault of this arm and seed has been compared with them.
        for name, ver in (("off", "seeded"), ("ref", "ref")):
            if record_path(name).exists():
                continue
            store = base / f"{name}.sqlite"
            if store.exists():
                sys.exit(f"{store} exists without a record: a campaign was interrupted; remove it by hand")
            t = run_campaign(store, corpus, s, ver, None, cfg)
            c = read_store(store, with_slots=False)
            rec = {
                "arm": arm,
                "seed": s,
                "name": name,
                "tool_commit": head,
                **campaign_record(c, t),
                "fp": fp_stats(c),
                # Sorted: the store's order follows the workers' timing.
                "discrepancy_list": sorted(
                    (
                        {k: d[k] for k in ("unit_id", "family", "invariant", "direction", "config_axis_pair")}
                        for d in c["discrepancies"]
                    ),
                    key=lambda d: json.dumps(d, sort_keys=True),
                ),
            }
            record_path(name).write_text(json.dumps(rec, indent=1, sort_keys=True) + "\n")
            print(
                f"{time.strftime('%H:%M:%S')} {arm} s{s} {name}: {t['wall_s']}s {len(c['discrepancies'])} disc",
                file=log,
                flush=True,
            )
        off = None
        for f in ids:
            if record_path(f).exists():
                continue
            if off is None:
                off = read_store(base / "off.sqlite", with_slots=True)
            store = base / f"{f}.sqlite"
            if store.exists():
                sys.exit(f"{store} exists without a record: a campaign was interrupted; remove it by hand")
            t = run_campaign(store, corpus, s, "seeded", f, cfg)
            c = read_store(store, with_slots=True)
            rec = {"arm": arm, "seed": s, "name": f, "tool_commit": head, **campaign_record(c, t), **compare(c, off)}
            rec["store_sha256"] = drop(store)
            record_path(f).write_text(json.dumps(rec, indent=1, sort_keys=True) + "\n")
            print(
                f"{time.strftime('%H:%M:%S')} {arm} s{s} {f}: {t['wall_s']}s new={rec['new_discrepancies']} "
                f"changed={rec['changed_slots']}",
                file=log,
                flush=True,
            )
        for name in ("off", "ref"):
            st = base / f"{name}.sqlite"
            if st.exists():
                r = json.loads(record_path(name).read_text())
                r["store_sha256"] = compress(st)
                record_path(name).write_text(json.dumps(r, indent=1, sort_keys=True) + "\n")
    log.close()


# ---------------------------------------------------------------- report


def cmd_report(a: argparse.Namespace) -> None:
    cfg = load_config()
    recs = {}
    for p in sorted((WORK / "run" / "records").glob("*.json")):
        r = json.loads(p.read_text())
        recs[(r["arm"], r["seed"], r["name"])] = r
    seeds = sorted({k[1] for k in recs})
    cat = faults()
    commits = sorted({r["tool_commit"] for r in recs.values()})
    out: dict = {"campaign_commit": commits, "settings": cfg, "seeds": seeds, "arms": {}}
    for arm in ARMS:
        per_fault = []
        for f in cat:
            rs = [recs.get((arm, s, f["id"])) for s in seeds]
            missing = sum(r is None for r in rs)
            rs = [r for r in rs if r]
            det = [r for r in rs if r["detected"]]
            fams = {x: sum(r["by_family"][x] > 0 for r in rs) for x in FAMILIES}
            seen = sorted(x for x in FAMILIES if fams[x])
            secs = [r["first_detection_s_after_first_unit"] for r in rs]
            budget = cfg["units_per_seed"]
            if det:
                why = None
            elif not any(r["changed_slots"] for r in rs):
                why = "answer never changed"
            else:
                why = "answer changed, no oracle flagged it"
            pre = static_precondition(f["id"], arm)
            if not det and pre is not None and pre == 0:
                why = "no unit reached it (static precondition never met)"
            per_fault.append(
                {
                    "number": f["number"],
                    "id": f["id"],
                    "expected": f["expected_families"],
                    "seen": seen,
                    "detected": bool(det),
                    "seeds_detected": len(det),
                    "seeds_run": len(rs),
                    "seeds_missing": missing,
                    "seed_rate_wilson95": wilson(len(det), len(rs)),
                    "seeds_detected_by_family": fams,
                    "new_discrepancies": sum(r["new_discrepancies"] for r in rs),
                    "first_detection_units": [first_detection(r, budget) for r in rs],
                    "first_detection_s": [x if x is not None else "censored" for x in secs],
                    "units_with_changed_answer": [r["units_with_changed_answer"] for r in rs],
                    "changed_slots": sum(r["changed_slots"] for r in rs),
                    "unexpected_families": sorted(set(seen) - set(f["expected_families"])),
                    "expected_not_seen": sorted(set(f["expected_families"]) - set(seen)),
                    "static_precondition_units": pre,
                    "why_undetected": why,
                }
            )
        n_det = sum(x["detected"] for x in per_fault)
        fp = {
            "seeded": fp_table([recs[(arm, s, "off")] for s in seeds if (arm, s, "off") in recs]),
            "ref": fp_table([recs[(arm, s, "ref")] for s in seeds if (arm, s, "ref") in recs]),
        }
        out["arms"][arm] = {
            "faults_detected": n_det,
            "faults_total": len(cat),
            "threshold_24_of_30": n_det >= 24,
            "fault_rate_wilson95": wilson(n_det, len(cat)),
            "faults": per_fault,
            "false_positives": fp,
            "wall_s_total": round(sum(r["wall_s"] for k, r in recs.items() if k[0] == arm), 1),
        }
    RESULTS.mkdir(parents=True, exist_ok=True)
    (RESULTS / "summary.json").write_text(json.dumps(out, indent=1, sort_keys=True) + "\n")
    (RESULTS / "records.json").write_text(
        json.dumps(
            [
                {k: v for k, v in r.items() if k != "discrepancy_list"}
                | {"fault_off_discrepancies": r.get("discrepancy_list")}
                for _, r in sorted(recs.items())
            ],
            indent=1,
            sort_keys=True,
        )
        + "\n"
    )
    (RESULTS / "REPORT.tables.md").write_text(render(out))
    bundle_manifests(recs)
    print(f"report: {', '.join(f'{arm} {v["faults_detected"]}/30' for arm, v in out['arms'].items())}")


# Fields that legitimately differ between two runs of the same campaign.
VOLATILE = {
    "wall_s",
    "max_rss_bytes",
    "store_bytes",
    "store_sha256",
    "campaign_id",
    "manifest_sha256",
    "first_detection_s_after_first_unit",
    "started_at",
}


def cmd_rerun_check(a: argparse.Namespace) -> None:
    """Compare the records of a re-run (`run --out rerun --only ARM:SEED`) with the main run."""
    out = {}
    for p in sorted((WORK / a.out / "records").glob("*.json")):
        x = json.loads(p.read_text())
        y = json.loads((WORK / "run" / "records" / p.name).read_text())
        diff = sorted(k for k in set(x) | set(y) if k not in VOLATILE and x.get(k) != y.get(k))
        out[p.stem] = diff
    same = all(not d for d in out.values())
    res = {
        "campaigns_compared": len(out),
        "identical_except_timing": same,
        "ignored_fields": sorted(VOLATILE),
        "differences": {k: v for k, v in out.items() if v},
    }
    (RESULTS / "rerun_check.json").write_text(json.dumps(res, indent=1, sort_keys=True) + "\n")
    print(json.dumps(res))


def bundle_manifests(recs: dict) -> None:
    """Every campaign manifest, checked against its record, as one gzipped JSON-lines file."""
    import gzip
    import io

    lines = []
    for (arm, seed, name), r in sorted(recs.items()):
        b = (WORK / "run" / "stores" / arm / f"s{seed}" / f"{name}.manifest.json").read_bytes()
        if hashlib.sha256(b).hexdigest() != r["manifest_sha256"]:
            sys.exit(f"manifest of {arm} s{seed} {name} differs from its record")
        doc = {
            "arm": arm,
            "seed": seed,
            "name": name,
            "manifest_sha256": r["manifest_sha256"],
            "manifest": json.loads(b),
        }
        lines.append(json.dumps(doc, sort_keys=True, separators=(",", ":")))
    buf = io.BytesIO()
    with gzip.GzipFile(fileobj=buf, mode="wb", mtime=0, filename="") as g:  # mtime 0: same bytes every time
        g.write(("\n".join(lines) + "\n").encode())
    (RESULTS / "manifests.jsonl.gz").write_bytes(buf.getvalue())


def first_detection(r: dict, budget: int) -> int | str:
    """Time to first detection of one seed, in base units of the corpus.

    The run recorded the corpus position of base units only, and derived units
    carry no link to their base unit. A recorded position N is therefore the
    first base unit whose own discrepancy is new: an upper bound, because a
    discrepancy on a derived unit of an earlier base unit is not positioned.
    "d" means every new discrepancy of the seed is on a derived unit (detected,
    position not recorded). Added after the run as a report-only change; the
    first version printed ">30" for "d", which was wrong. See REPORT.md.
    """
    if not r["detected"]:
        return f">{budget}"
    i = r["first_detection_corpus_index"]
    return "d" if i is None else i


_static_cache: dict = {}


def static_precondition(fid: str, arm: str) -> int | None:
    """Units (all seeds) meeting the precondition the README states, or None if it names none."""
    key = {
        "unconditioned_wildcard_honoured": "units_with_update_model",
        "revision_token_ignored": "units_with_token_at_least_as_fresh",
        "exact_snapshot_reads_head": "units_with_token_at_exact_snapshot",
    }.get(fid)
    if key is None:
        return None
    if "c" not in _static_cache:
        _static_cache["c"] = json.loads((CAMPAIGN_DIR / "corpora.json").read_text())
    return sum(v["arms"][arm][key] for v in _static_cache["c"]["seeds"].values())


def fp_table(rs: list[dict]) -> dict:
    t = {"campaigns": len(rs), "base_units": sum(r["fp"]["base_units"] for r in rs), "families": {}}
    for f in FAMILIES:
        comps = sum(r["fp"]["comparisons"][f] for r in rs)
        disc = sum(r["fp"]["discrepancies"][f] for r in rs)
        units = sum(r["fp"]["units_with_discrepancy"][f] for r in rs)
        t["families"][f] = {
            "comparisons": comps,
            "discrepancies": disc,
            "per_comparison": disc / comps if comps else None,
            "per_comparison_wilson95": wilson(disc, comps) if comps else None,
            "units_with_discrepancy": units,
            "per_unit_wilson95": wilson(units, t["base_units"]),
        }
    return t


def render(s: dict) -> str:
    L = ["# Seeded-fault validation tables (generated by seeded_validation.py report; do not edit)", ""]
    for arm, v in s["arms"].items():
        L += [
            f"## Arm `{arm}`: {v['faults_detected']}/{v['faults_total']} detected "
            f"(target ≥24: {'PASS' if v['threshold_24_of_30'] else 'FAIL'}; Wilson 95% {v['fault_rate_wilson95']})",
            "",
            "| # | Fault | Seeds | Wilson 95% | "
            + " | ".join(FAMILIES)
            + " | Expected | Seen, not expected | Expected, not seen | First detection (units) | Why undetected |",
            "|---|---|---|---|" + "---|" * len(FAMILIES) + "---|---|---|---|---|",
        ]
        for x in v["faults"]:
            fam = " | ".join(str(x["seeds_detected_by_family"][f]) for f in FAMILIES)
            L.append(
                f"| {x['number']} | `{x['id']}` | {x['seeds_detected']}/{x['seeds_run']} | "
                f"{x['seed_rate_wilson95']} | {fam} | {','.join(x['expected'])} | "
                f"{','.join(x['unexpected_families'])} | {','.join(x['expected_not_seen']) if x['detected'] else ''} | "
                f"{' '.join(map(str, x['first_detection_units']))} | {x['why_undetected'] or ''} |"
            )
        L += [
            "",
            f"False positives, `{arm}` (all faults off):",
            "",
            "| Engine | Family | Comparisons | Discrepancies | Per comparison (Wilson 95%) "
            "| Units with one / base units |",
            "|---|---|---|---|---|---|",
        ]
        for eng, t in v["false_positives"].items():
            for f, r in t["families"].items():
                L.append(
                    f"| {eng} | {f} | {r['comparisons']} | {r['discrepancies']} | {r['per_comparison_wilson95']} | "
                    f"{r['units_with_discrepancy']}/{t['base_units']} |"
                )
        L.append("")
    return "\n".join(L).rstrip("\n") + "\n"


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("pilot")
    p.add_argument("-n", type=int, default=20)
    p.add_argument("--seeds", default="101-102")
    p.add_argument("-k", type=int, default=3)
    p.add_argument("--wall-ms", type=int, default=30000)
    p.add_argument("--rss-mib", type=int, default=1024)
    p.add_argument("--workers", type=int, default=8)
    p.set_defaults(fn=cmd_pilot)
    sub.add_parser("corpora").set_defaults(fn=cmd_corpora)
    p = sub.add_parser("run")
    p.add_argument("--only", help="ARM:SEED[,ARM:SEED...]")
    p.set_defaults(fn=cmd_run)
    p.add_argument("--out", default="run", help="directory below bin/g05")
    sub.add_parser("report").set_defaults(fn=cmd_report)
    p = sub.add_parser("rerun-check")
    p.add_argument("--out", default="rerun")
    p.set_defaults(fn=cmd_rerun_check)
    a = ap.parse_args()
    a.fn(a)


if __name__ == "__main__":
    main()
