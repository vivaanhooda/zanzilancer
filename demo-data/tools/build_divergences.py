"""Build the cross-engine divergence catalogue (D1-D5) as data.

Reads the table in docs/research/engine-settings.md ("Cross-engine
differences") and attaches the
recorded divergence entries of the units each row names, from
bench/stage0/nasty/results/divergences.json and
bench/stage0/nasty/probes/results/divergences.json. Writes
demo-data/divergences/divergences.json. Run from the repository root:

    python3 -I demo-data/tools/build_divergences.py

Entries are candidates, never bug verdicts: the note says so, and so does the
output.
"""

import hashlib
import json
import re
from pathlib import Path

MEMO = Path("docs/research/engine-settings.md")
RAW = [Path("bench/stage0/nasty/results/divergences.json"), Path("bench/stage0/nasty/probes/results/divergences.json")]
OUT = Path("demo-data/divergences/divergences.json")


def sha(p: Path) -> str:
    return hashlib.sha256(p.read_bytes()).hexdigest()


def main() -> None:
    lines = MEMO.read_text().splitlines()
    start = next(i for i, x in enumerate(lines) if x.startswith("## Cross-engine differences"))
    rows = []
    for i, x in enumerate(lines[start:], start + 1):
        m = re.match(r"^\| (D\d) \| (.*) \|$", x)
        if m:
            cells = [c.strip() for c in m.group(2).split(" | ")]
            if len(cells) != 4:
                raise SystemExit(f"{MEMO}:{i}: want 5 cells, got {len(cells) + 1}")
            rows.append((i, m.group(1), cells))
        elif x.startswith("## ") and i > start + 1:
            break
    if [r[1] for r in rows] != ["D1", "D2", "D3", "D4", "D5"]:
        raise SystemExit(f"want D1-D5 in {MEMO}, got {[r[1] for r in rows]}")
    raw = {p: json.loads(p.read_text()) for p in RAW}
    entries = []
    for line, did, (units, openfga, spicedb, klass) in rows:
        # "m2 q2", "m5 batch item 3" name unit files by number; "probe pa" a probe.
        nums = sorted(set(re.findall(r"\bm(\d)\b", units)))
        probes = sorted(set(re.findall(r"\b(p[a-d])\b", units)))
        recorded = []
        for p, items in raw.items():
            for e in items:
                u = e["unit"]
                if any(u.startswith(n + "_") for n in nums) or any(u.startswith(pr + "_") for pr in probes):
                    recorded.append({"source": str(p), **e})
        entries.append(
            {
                "id": did,
                "units_and_queries": units,
                "openfga": openfga,
                "spicedb": spicedb,
                "class": klass,
                "verdict": "candidate divergence, never a bug verdict",
                "source": f"{MEMO}:{line}",
                "recorded": recorded,
            }
        )
    doc = {
        "title": "Cross-engine divergence catalogue (candidates, never bugs)",
        "engines": {"openfga": "v1.23.0", "spicedb": "v1.57.1"},
        "configs": "default configs",
        "statement": (
            "None of these is an ALLOW against DENY disagreement on a model and state"
            " that both engines accept with the same documented semantics."
        ),
        "statement_source": str(MEMO),
        "sources": [{"path": str(p), "sha256": sha(p)} for p in [MEMO, *RAW]],
        "entries": entries,
    }
    if doc["statement"] not in MEMO.read_text():
        raise SystemExit("the note no longer makes the closing statement")
    OUT.parent.mkdir(parents=True, exist_ok=True)
    OUT.write_text(json.dumps(doc, indent=1, ensure_ascii=False) + "\n")
    print(OUT, len(entries), "entries,", sum(len(e["recorded"]) for e in entries), "recorded items")


if __name__ == "__main__":
    main()
