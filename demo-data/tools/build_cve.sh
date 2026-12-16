#!/usr/bin/env bash
# Record the CVE replay bundle: CVE-2026-33729 on the OpenFGA container
# adapter, the pinned vulnerable v1.13.0 and fixed v1.13.1 images, with the
# check query cache on and off in each campaign (O2 compares the two configs).
#
# run_mode dev: both versions are outside the OpenFGA profile's version_range,
# so the runner refuses a reported mode and marks the campaign
# outside_profile_range (D26). Usage, from the repository root, with Docker
# running and binaries built from one clean commit:
#
#   (cd <clean worktree> && go build -o /tmp/zlhead ./cmd/zl &&
#    cd adapters/openfga && go build -o /tmp/zl-worker-openfga ./cmd/zl-worker)
#   demo-data/tools/build_cve.sh /tmp/zlhead /tmp/zl-worker-openfga
set -euo pipefail

ZL=${1:?usage: build_cve.sh <zl> <openfga zl-worker>}
WORKER=${2:?usage: build_cve.sh <zl> <openfga zl-worker>}
OUT=demo-data/cve-2026-33729
UNIT=bench/authzbugbench/stage0/cve-2026-33729/unit.json

# Image digests (openfga/openfga) from bench/authzbugbench/stage0/cve-2026-33729/README.md §2.
image() {
  case $1 in
  v1.13.0) echo image@sha256:7137d9d76507e0734541d96117a12de147cfb6c6f5180266aca90df004bb468c ;;
  v1.13.1) echo image@sha256:3378b2e87dbef5771130bc774e75e9df8316e627fd71cd6381959e6b76e27182 ;;
  esac
}

mkdir -p "$OUT/manifests"
for v in v1.13.0 v1.13.1; do
  s="$OUT/openfga-$v.sqlite"
  m="$OUT/manifests/openfga-$v.manifest.json"
  rm -f "$s" "$s-wal" "$s-shm"
  "$ZL" manifest -run-mode dev -bug-corpus "$UNIT" -engine openfga -engine-version "$v" -mode container \
    -source "$(image "$v")" -axes check_query_cache.enabled -k 3 -workers 1 -worker "openfga=$WORKER" -out "$m"
  "$ZL" campaign run -manifest "$m" -store "$s" -workers 1 -worker "openfga=$WORKER"
  "$ZL" store summarize -store "$s"
done
