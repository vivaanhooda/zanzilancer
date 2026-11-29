#!/usr/bin/env bash
# Build SpiceDB v1.47.0 (never published as an image) for linux/arm64 from the git tag.
# Usage: build.sh <empty-dir-for-clone>
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
SRC="${1:?clone dir}"
COMMIT=afd982cf7b0997eaa5ee60016e820b5d789d1c0a   # peeled commit of tag v1.47.0
[ -d "$SRC/.git" ] || git clone --quiet --depth 50 --branch v1.47.0 https://github.com/authzed/spicedb.git "$SRC"
test "$(git -C "$SRC" rev-parse HEAD)" = "$COMMIT"
docker build --platform linux/arm64 --build-arg ZL_VERSION=v1.47.0 \
  -f "$HERE/Dockerfile.zl" -t zl/spicedb:v1.47.0-build "$SRC"
docker image inspect zl/spicedb:v1.47.0-build --format '{{.Id}} {{.Architecture}}'
