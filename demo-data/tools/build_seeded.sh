#!/usr/bin/env bash
# Rebuild the seeded-fault demo bundle: seven run-1 campaigns (fault-off twin, ref control, five detected faults) of the seeded-fault validation
# validation run (arm `full`, seed 1), from their kept manifests, with the
# run-1 binary. Usage, from the repository root:
#
#   git worktree add --detach /tmp/zl01wt 01d5307
#   (cd /tmp/zl01wt && go build -o /tmp/zl01 ./cmd/zl)
#   demo-data/tools/build_seeded.sh /tmp/zl01
#
# The corpus bin/g05/corpus/s1/full.jsonl must be the one the manifests name
# (sha256 checked by the runner). Stores go to demo-data/seeded/
# (git-ignored: *.sqlite); demo-data/seeded/bundle.json records them.
set -euo pipefail

ZL=${1:?usage: build_seeded.sh <run-1 zl binary>}
OUT=demo-data/seeded
WANT=01d5307bda9b6e2b3d3fdb484608dde10baca9a8

have=$(go version -m "$ZL" | sed -n 's/.*vcs.revision=//p')
dirty=$(go version -m "$ZL" | sed -n 's/.*vcs.modified=//p')
if [[ $have != "$WANT" || $dirty != false ]]; then
  echo "build_seeded: $ZL is $have (modified=$dirty), want clean $WANT" >&2
  exit 1
fi

# name -> campaign id in experiments/results/seeded-validation-run1/records.json (arm full, seed 1)
CAMPAIGNS=(
  off
  ref
  cache_key_omits_context
  cache_key_omits_revision
  list_objects_intersection_unverified
  exact_snapshot_reads_head
  batch_drops_item_context
)
mkdir -p "$OUT/manifests"
# The kept run-1 manifest files (bin/g05/run/stores/full/s1/, written by
# seeded_validation.py) are copied byte for byte, and each must match the manifest_sha256
# recorded in experiments/results/seeded-validation-run1/manifests.jsonl.gz.
python3 -I - "$OUT/manifests" "${CAMPAIGNS[@]}" <<'EOF'
import gzip, hashlib, json, shutil, sys
out, names = sys.argv[1], set(sys.argv[2:])
for line in gzip.open("experiments/results/seeded-validation-run1/manifests.jsonl.gz", "rt"):
    r = json.loads(line)
    if r["arm"] != "full" or r["seed"] != 1 or r["name"] not in names:
        continue
    names.discard(r["name"])
    src = f"bin/g05/run/stores/full/s1/{r['name']}.manifest.json"
    sha = hashlib.sha256(open(src, "rb").read()).hexdigest()
    if sha != r["manifest_sha256"]:
        sys.exit(f"{src}: sha256 {sha}, recorded {r['manifest_sha256']}")
    shutil.copyfile(src, f"{out}/{r['name']}.manifest.json")
    print(r["name"], r["manifest"]["campaign_id"], sha)
if names:
    sys.exit(f"not found: {sorted(names)}")
EOF

for n in "${CAMPAIGNS[@]}"; do
  s="$OUT/$n.sqlite"
  rm -f "$s" "$s-wal" "$s-shm"
  /usr/bin/time -p "$ZL" campaign run -manifest "$OUT/manifests/$n.manifest.json" -store "$s" -workers 8
  "$ZL" oracles -store "$s" -workers 8
done
