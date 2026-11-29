# ZanziLancer CVE reproduction helpers (sourced by each subject's run.sh). Localhost only.
# One engine container at a time here (limit is 2 engines + 1 DB); memory datastore => no DB.
set -euo pipefail
STAGE0="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DRIVER="$STAGE0/_tools/zl_stage0_driver.py"
ZL_PORT="${ZL_PORT:-18080}"
ZL_NAME="zl-stage0-engine"

wait_http() { # url, max seconds
  local url=$1 n=${2:-60}
  for _ in $(seq 1 "$n"); do curl -fsS "$url" >/dev/null 2>&1 && return 0; sleep 1; done
  echo "engine did not become ready at $url" >&2; return 1
}

stop_engine() { docker rm -f "$ZL_NAME" >/dev/null 2>&1 || true; }

record_image() { # image ref, out file
  docker image inspect "$1" --format '{"ref":"{{index .RepoTags 0}}","id":"{{.Id}}","arch":"{{.Architecture}}","os":"{{.Os}}","repo_digests":{{json .RepoDigests}}}' >"$2"
}

# start_openfga <image> <logdir> [extra flags...]
start_openfga() {
  local img=$1 logdir=$2; shift 2
  stop_engine
  docker run -d --name "$ZL_NAME" --platform linux/arm64 -p "127.0.0.1:${ZL_PORT}:8080" "$img" \
    run --datastore-engine memory --playground-enabled=false --grpc-addr 0.0.0.0:8081 --log-format json "$@" >/dev/null
  wait_http "http://127.0.0.1:${ZL_PORT}/healthz" 60
}

# start_spicedb <image> <key> [extra flags...]
start_spicedb() {
  local img=$1 key=$2; shift 2
  stop_engine
  docker run -d --name "$ZL_NAME" --platform linux/arm64 -p "127.0.0.1:${ZL_PORT}:8443" "$img" \
    serve --grpc-preshared-key "$key" --datastore-engine memory --http-enabled --http-addr :8443 \
    --telemetry-endpoint "" --skip-release-check "$@" >/dev/null
  # gateway answers 401/404 on / once up; any HTTP reply means ready
  for _ in $(seq 1 60); do
    code=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${ZL_PORT}/v1/schema/read" -X POST \
      -H "Authorization: Bearer $key" -d '{}' || true)
    [ "$code" != "000" ] && return 0; sleep 1
  done
  echo "spicedb not ready" >&2; return 1
}

save_engine_log() { docker logs "$ZL_NAME" >"$1" 2>&1 || true; }

drive() { # engine plan log label [extra args]
  local engine=$1 plan=$2 log=$3 label=$4; shift 4
  python3 -I "$DRIVER" --engine "$engine" --base "http://127.0.0.1:${ZL_PORT}" --plan "$plan" --log "$log" \
    --run-label "$label" "$@"
}
