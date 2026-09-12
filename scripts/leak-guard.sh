#!/usr/bin/env bash
# Leak guard (Rule 4: embargoed findings never enter the public repo).
#
# Fails if any path has a component named `disclosure` or `quarantine`, or a
# basename matching `*.poc.*`, or if a file contains the embargo marker
# (spelled out in MARKER below; it is split here so this script does not
# match itself).
#
# Modes:
#   --worktree (default, `make check`): paths = whole working tree (even
#              ignored files); content = tracked + untracked-not-ignored files.
#   --tracked  (CI):         paths and content of `git ls-files`.
#   --staged   (pre-commit): paths and content of the index (what will be committed).
#
# Files in scripts/leak-guard.allow may MENTION the marker, but only as inline
# code (the marker wrapped in backticks). Any other occurrence still fails.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

MARKER="ZL-""EMBARGOED"
ALLOW_FILE="scripts/leak-guard.allow"
mode="${1:---worktree}"
fail=0
checked=0

allowed=()
if [[ -f "$ALLOW_FILE" ]]; then
  while IFS= read -r line; do
    line="${line%%#*}"; line="${line%"${line##*[![:space:]]}"}"
    [[ -n "$line" ]] && allowed+=("$line")
  done < "$ALLOW_FILE"
fi

is_allowed() {
  local a
  for a in "${allowed[@]+"${allowed[@]}"}"; do [[ "$a" == "$1" ]] && return 0; done
  return 1
}

check_path() {
  case "/$1/" in
    */disclosure/*) echo "leak-guard: forbidden path (disclosure/ lives in the private sibling repo): $1" >&2; fail=1 ;;
    */quarantine/*) echo "leak-guard: forbidden path (quarantine/): $1" >&2; fail=1 ;;
  esac
  case "${1##*/}" in
    *.poc.*) echo "leak-guard: forbidden proof-of-concept file (*.poc.*): $1" >&2; fail=1 ;;
  esac
}

# check_content <path>  (content on stdin)
check_content() {
  checked=$((checked + 1))
  local hit
  if is_allowed "$1"; then
    hit=$(sed "s/\`${MARKER}\`//g" | LC_ALL=C grep -cIF -- "$MARKER" || true)
  else
    hit=$(LC_ALL=C grep -cIF -- "$MARKER" || true)
  fi
  if [[ "${hit:-0}" != "0" ]]; then
    echo "leak-guard: embargo marker found in: $1" >&2; fail=1
  fi
}

case "$mode" in
--staged)
  while IFS= read -r -d '' p; do
    check_path "$p"
    # Process substitution, not a pipe: a pipe would run check_content in a
    # subshell and lose its fail flag.
    check_content "$p" < <(git show ":$p")
  done < <(git diff --cached --name-only -z --diff-filter=ACMR)
  ;;
--tracked)
  while IFS= read -r -d '' p; do
    check_path "$p"
    [[ -f "$p" ]] && check_content "$p" < "$p"
  done < <(git ls-files -z)
  ;;
--worktree)
  while IFS= read -r -d '' p; do
    check_path "${p#./}"
  done < <(find . -path ./.git -prune -o -name node_modules -prune -o -print0)
  while IFS= read -r -d '' p; do
    [[ -f "$p" ]] && check_content "$p" < "$p"
  done < <(git ls-files -z -co --exclude-standard)
  ;;
*) echo "usage: $0 [--worktree|--tracked|--staged]" >&2; exit 2 ;;
esac

if [[ $fail -ne 0 ]]; then
  echo "leak-guard: FAILED ($mode). Move embargoed material to the private disclosure repo." >&2
  exit 1
fi
echo "leak-guard: OK ($mode, $checked files content-checked)"
