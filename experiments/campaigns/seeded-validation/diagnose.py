#!/usr/bin/env python3
"""Diagnose the seeded-fault validation campaigns whose answers changed but where no fault was detected.

Written after the run (it reads and reruns, and changes nothing the run used).
For every fault-on campaign with changed_slots > 0 and detected = false, it
rebuilds the campaign from its kept manifest with the same bin/zl, compares the
rebuilt store with the kept fault-off store, and classifies every differing
slot by the transition of its normalised decision (raw_sha256 left out).

    python3 -I experiments/campaigns/seeded-validation/diagnose.py

Writes experiments/results/seeded-validation-run1/diagnosis.json. Rebuilt stores go below
bin/g05/diag/ and are deleted afterwards.
"""

from __future__ import annotations

import collections
import json
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import seeded_validation as sv  # noqa: E402


def outcome(d: dict) -> str:
    """A short name for a normalised decision."""
    if d.get("error"):
        return "error:" + d["error"]["class"]
    if d.get("enum") is not None:
        e = d["enum"]
        return "enum[" + ",".join(e.get("item_verdicts") or []) + "]/" + str(e.get("partiality"))
    return str(d.get("verdict"))


def main() -> None:
    diag = sv.WORK / "diag"
    diag.mkdir(parents=True, exist_ok=True)
    todo = []
    for p in sorted((sv.WORK / "run" / "records").glob("*.json")):
        r = json.loads(p.read_text())
        if r["name"] not in ("off", "ref") and r["changed_slots"] and not r["detected"]:
            todo.append(r)
    # The rebuild must use the campaign's own binary: the one the records name.
    commit = {r["tool_commit"] for r in todo}
    if commit != {sv.binary_commit(sv.ZL)}:
        sys.exit(f"bin/zl is not the campaign binary {commit}")
    out = []
    for r in todo:
        arm, seed, fault = r["arm"], r["seed"], r["name"]
        src = sv.WORK / "run" / "stores" / arm / f"s{seed}"
        off = diag / f"{arm}_s{seed}_off.sqlite"
        if not off.exists():
            subprocess.run(["zstd", "-q", "-d", "-f", str(src / "off.sqlite.zst"), "-o", str(off)], check=True)
        on = diag / f"{arm}_s{seed}_{fault}.sqlite"
        for x in (on, Path(str(on) + "-wal"), Path(str(on) + "-shm")):
            x.unlink(missing_ok=True)
        cfg = sv.load_config()
        subprocess.run(
            [
                str(sv.ZL),
                "campaign",
                "run",
                "-manifest",
                str(src / f"{fault}.manifest.json"),
                "-store",
                str(on),
                "-workers",
                str(cfg["workers"]),
            ],
            check=True,
            capture_output=True,
            cwd=sv.REPO,
        )
        a, b = sv.read_store(off, True), sv.read_store(on, True)
        cmp = sv.compare(b, a)
        kinds: collections.Counter = collections.Counter()
        for k, v in b["slots"].items():
            w = a["slots"].get(k)
            if w == v:
                continue
            x, y = (json.loads(s) if s else {} for s in (w, v))
            x.pop("raw_sha256", None)
            y.pop("raw_sha256", None)
            kinds[f"{y.get('api') or x.get('api')}: {outcome(x)} -> {outcome(y)}" if x != y else "raw_sha256 only"] += 1
        out.append(
            {
                "arm": arm,
                "seed": seed,
                "fault": fault,
                "main_run": {
                    "changed_slots": r["changed_slots"],
                    "units_with_changed_answer": r["units_with_changed_answer"],
                    "wall_s": r["wall_s"],
                },
                "rebuild": {
                    "detected": cmp["detected"],
                    "changed_slots": cmp["changed_slots"],
                    "units_with_changed_answer": cmp["units_with_changed_answer"],
                },
                "reproduced": cmp["changed_slots"] == r["changed_slots"] and cmp["detected"] == r["detected"],
                "transitions": dict(kinds.most_common()),
            }
        )
        on.unlink()
        print(
            f"{arm} s{seed} {fault}: main {r['changed_slots']} rebuild {cmp['changed_slots']}",
            flush=True,
        )
    for p in diag.glob("*_off.sqlite*"):
        p.unlink()
    res = {"campaign_commit": commit.pop(), "diagnosis_commit": sv.git("rev-parse", "HEAD"), "campaigns": out}
    (sv.RESULTS / "diagnosis.json").write_text(json.dumps(res, indent=1, sort_keys=True) + "\n")


if __name__ == "__main__":
    main()
