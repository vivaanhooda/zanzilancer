#!/usr/bin/env python3
"""Validate generated units (JSON lines) against contracts/v3/unit.schema.json.

Usage: python3 -I validate_units.py CONTRACT_DIR FILE.jsonl [...]
Prints one line per file: <name> <valid>/<total>. Exit 1 if any unit is invalid,
2 if jsonschema is missing.
"""
import json
import multiprocessing
import pathlib
import sys

try:
    from jsonschema import Draft202012Validator
    from referencing import Registry, Resource
except ImportError:
    print("SKIP: jsonschema/referencing not installed")
    sys.exit(2)

VALIDATOR = None


def init(root):
    global VALIDATOR
    schemas = {p.name: json.loads(p.read_text()) for p in pathlib.Path(root).glob("*.schema.json")}
    registry = Registry().with_resources([(s["$id"], Resource.from_contents(s)) for s in schemas.values()])
    VALIDATOR = Draft202012Validator(schemas["unit.schema.json"], registry=registry)


def first_error(line):
    for e in VALIDATOR.iter_errors(json.loads(line)):
        return f"{list(e.path)}: {e.message[:200]}"
    return None


def main():
    root, files = sys.argv[1], sys.argv[2:]
    bad = 0
    with multiprocessing.Pool(initializer=init, initargs=(root,)) as pool:
        for name in files:
            lines = pathlib.Path(name).read_text().splitlines()
            errors = [e for e in pool.map(first_error, lines, chunksize=50) if e]
            bad += len(errors)
            print(f"{pathlib.Path(name).stem} {len(lines) - len(errors)}/{len(lines)} schema-valid")
            for e in errors[:3]:
                print("   ", e)
    sys.exit(1 if bad or not files else 0)


if __name__ == "__main__":
    main()
