#!/usr/bin/env bash
# GHSA-9m7r-g8hg-x3vr / CVE-2025-65111 (SpiceDB LookupResources incomplete; union reusing a relation with an arrow).
# Images: v1.46.2 (last published vulnerable), v1.47.0 (built from tag, D7: never published), v1.47.1 (fixed).
# Configs (O2 axes): default (LR2, dispatch cache on) | dispatch-cache off | experimental LR3.
# One fresh in-memory SpiceDB process per (image, config, scenario). Localhost only.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
source "$HERE/../_tools/common.sh"
trap stop_engine EXIT
KEY=zl-stage0-local-only
V1462=authzed/spicedb@sha256:f84a381f5557d2dc9915aa2fffb4cedd5400d43e10e30c16f35b53afdf08a3b6
V1470=zl/spicedb:v1.47.0-build   # build/build.sh ; image id recorded in logs/image.vuln-v1.47.0-build.json
V1471=authzed/spicedb@sha256:25c5499a43fdb206b7b1b72da4ba7ca911d92fd80d4d08ce2e95bf7ea0709788
docker image inspect "$V1470" >/dev/null 2>&1 || "$HERE/build/build.sh" "${ZL_SPICEDB_SRC:-/tmp/zl02b/src/spicedb-v1.47.0}"
SCEN=$(python3 -I -c 'import json,sys;print(" ".join(s["name"] for s in json.load(open(sys.argv[1]))["scenarios"]))' "$HERE/native/plan.json")
mkdir -p "$HERE/logs"
for pair in "vuln-v1.46.2:$V1462" "vuln-v1.47.0-build:$V1470" "fixed-v1.47.1:$V1471"; do
  label=${pair%%:*}; img=${pair#*:}
  record_image "$img" "$HERE/logs/image.$label.json"
  for cfg in default dispatchcache-off lr3; do
    case $cfg in
      default) flags=() ;;
      dispatchcache-off) flags=(--dispatch-cache-enabled=false --dispatch-cluster-cache-enabled=false) ;;
      lr3) flags=(--experimental-lookup-resources-version=lr3) ;;
    esac
    out="$HERE/logs/$label.$cfg"; : >"$out.summary.txt"; : >"$out.jsonl"
    for sc in $SCEN; do
      start_spicedb "$img" "$KEY" ${flags[@]+"${flags[@]}"}
      drive spicedb "$HERE/native/plan.json" "$out.$sc.part" "$label $cfg" --token "$KEY" --scenario "$sc" >>"$out.summary.txt"
      cat "$out.$sc.part" >>"$out.jsonl"; rm "$out.$sc.part"
      save_engine_log "$out.$sc.engine.txt"
      stop_engine
    done
    cat "$out.summary.txt"
  done
done
