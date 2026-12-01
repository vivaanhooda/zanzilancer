#!/usr/bin/env python3
"""Validate docs/profiles/openfga.profile.json (zl-profile/3).

Schema: contracts/v3. Evidence: the settings-study checker in docs/profiles/_tools/mk_profiles.py, imported, not run
(running it would regenerate the zl-profile/2 drafts).

Run: python3 -I adapters/openfga/tools/check_profile.py [openfga clone, default /tmp/zlsrc/openfga]
"""

import importlib.util
import json
import pathlib
import sys

from jsonschema import Draft202012Validator
from referencing import Registry, Resource

ROOT = pathlib.Path(__file__).resolve().parents[3]


def main():
    src = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else "/tmp/zlsrc/openfga")
    if not src.is_dir():
        print(f"FAIL  no clone at {src}: citations cannot be checked")
        return 1
    spec = importlib.util.spec_from_file_location("mk_profiles", ROOT / "docs/profiles/_tools/mk_profiles.py")
    checker = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(checker)

    schemas = [json.loads(p.read_text()) for p in sorted((ROOT / "contracts/v3").glob("*.schema.json"))]
    registry = Registry().with_resources((x["$id"], Resource.from_contents(x)) for x in schemas)
    schema = json.loads((ROOT / "contracts/v3/profile.schema.json").read_text())
    profile = json.loads((ROOT / "docs/profiles/openfga.profile.json").read_text())

    errors = list(Draft202012Validator(schema, registry=registry).iter_errors(profile))
    for e in errors:
        print("FAIL ", list(e.path), e.message[:200])
    print(f"{'FAIL' if errors else 'PASS'}  openfga: {profile['profile_version']} schema")
    return 1 if errors or checker.check_evidence(profile, src) else 0


if __name__ == "__main__":
    sys.exit(main())
