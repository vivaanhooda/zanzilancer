#!/usr/bin/env bash
# The GitHub org/repo name lives in one place: project.env.
#
#   scripts/org.sh check            fail if go.mod or Go imports disagree with project.env
#   scripts/org.sh set <org> [repo] rewrite project.env, go.mod and every Go import
set -euo pipefail
cd "$(git rev-parse --show-toplevel 2>/dev/null || dirname "$0"/..)"

# shellcheck disable=SC1091
. ./project.env
want="github.com/${ZL_ORG}/${ZL_REPO}"
have="$(awk '$1=="module"{print $2; exit}' go.mod)"

go_files() { git ls-files -co --exclude-standard -- '*.go' 2>/dev/null || find . -name '*.go' -not -path './.git/*'; }

case "${1:-check}" in
check)
  if [[ "$have" != "$want" ]]; then
    echo "org: go.mod module '$have' != project.env '$want'" >&2; exit 1
  fi
  # Any import of github.com/<x>/<y>/(core|adapters|runner) must use $want.
  bad="$(go_files | xargs grep -nE '"github\.com/[^/"]+/[^/"]+/(core|adapters|runner)(/|")' 2>/dev/null | grep -v "\"${want}/" || true)"
  if [[ -n "$bad" ]]; then
    echo "org: imports not using ${want}:" >&2; echo "$bad" >&2; exit 1
  fi
  echo "org: OK (${want})"
  ;;
set)
  new_org="${2:?usage: scripts/org.sh set <org> [repo]}"; new_repo="${3:-$ZL_REPO}"
  new="github.com/${new_org}/${new_repo}"
  go mod edit -module "$new"
  go_files | xargs sed -i.bak "s#\"${have}/#\"${new}/#g"
  go_files | sed 's/$/.bak/' | xargs rm -f
  sed -i.bak -e "s/^ZL_ORG=.*/ZL_ORG=${new_org}/" -e "s/^ZL_REPO=.*/ZL_REPO=${new_repo}/" project.env && rm -f project.env.bak
  gofmt -l . >/dev/null
  echo "org: ${have} -> ${new}. Check README.md for prose mentions, then run 'make check'."
  ;;
*) echo "usage: $0 check | set <org> [repo]" >&2; exit 2 ;;
esac
