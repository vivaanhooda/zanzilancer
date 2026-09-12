#!/usr/bin/env bash
# Regression tests for scripts/leak-guard.sh and scripts/hooks/pre-commit.
# Runs in a throwaway clone (the working tree is never touched). The guard
# script and hook under test are copied from the working tree, so uncommitted
# edits to them get tested too.
set -euo pipefail
root="$(git rev-parse --show-toplevel)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
git clone -q "$root" "$tmp/r"
cp "$root/scripts/leak-guard.sh" "$root/scripts/leak-guard.allow" "$tmp/r/scripts/"
cp "$root/scripts/hooks/pre-commit" "$tmp/r/scripts/hooks/"
cd "$tmp/r"
git config core.hooksPath scripts/hooks
git config user.name test; git config user.email test@invalid
M="ZL-""EMBARGOED"
failures=0

expect() { # expect pass|fail <label> <cmd...>
  local want="$1" label="$2"; shift 2
  local got=pass
  "$@" >/dev/null 2>&1 || got=fail
  if [[ "$got" == "$want" ]]; then echo "PASS  $label (guard: $got)"
  else echo "FAIL  $label (wanted $want, got $got)"; failures=$((failures + 1)); fi
}
unstage() { git rm -rqf --cached "$@" >/dev/null 2>&1 || true; rm -rf "$@"; }

expect pass "clean tree, worktree mode" scripts/leak-guard.sh
expect pass "clean tree, tracked mode"  scripts/leak-guard.sh --tracked

echo "x $M y" > note.md; git add note.md
expect fail "staged file with marker"            scripts/leak-guard.sh --staged
expect fail "pre-commit blocks marker commit"    git commit -qm t
unstage note.md

echo clean > ok.md; git add ok.md
expect pass "staged clean file"                  scripts/leak-guard.sh --staged
expect pass "pre-commit allows clean commit"     git commit -qm ok

mkdir disclosure; echo a > disclosure/x
expect fail "untracked disclosure/x (worktree)"  scripts/leak-guard.sh
git add -f disclosure/x
expect fail "staged disclosure/x"                scripts/leak-guard.sh --staged
unstage disclosure

mkdir -p a/nondisclosure; touch a/nondisclosure/f
expect pass "nondisclosure/ is not disclosure/"  scripts/leak-guard.sh
rm -r a

touch exploit.poc.py
expect fail "*.poc.* file"                       scripts/leak-guard.sh
rm exploit.poc.py

mkdir -p x/quarantine; touch x/quarantine/f
expect fail "nested quarantine/"                 scripts/leak-guard.sh
rm -r x

echo "$M" > t.md; git add t.md; git -c core.hooksPath=/dev/null commit -qm t
expect fail "tracked file with marker (CI mode)" scripts/leak-guard.sh --tracked
git reset -q --hard HEAD~1

# Use the first allowlisted path, so this test follows the allowlist. With an
# empty allowlist, add a scratch entry (this is a throwaway clone).
allowed_path="$(grep -vE '^[[:space:]]*(#|$)' scripts/leak-guard.allow | head -1 || true)"
if [[ -z "$allowed_path" ]]; then
  allowed_path="scratch/allowed.md"; echo "$allowed_path" >> scripts/leak-guard.allow
fi
mkdir -p "$(dirname "$allowed_path")"
echo "mark \`$M\` like this" > "$allowed_path"
expect pass "allowlisted file, backticked mention" scripts/leak-guard.sh
echo "$M real finding" >> "$allowed_path"
expect fail "allowlisted file, bare marker"      scripts/leak-guard.sh
echo "mark \`$M\`" > other.md
expect fail "non-allowlisted file, backticked"   scripts/leak-guard.sh
git checkout -q -- "$allowed_path" 2>/dev/null || rm -f "$allowed_path"; rm -f other.md

if command -v gofmt >/dev/null; then
  printf 'package x\nfunc  F() {}\n' > bad.go; git add bad.go
  expect fail "pre-commit blocks unformatted Go" git commit -qm t
  unstage bad.go
fi

echo
if [[ $failures -eq 0 ]]; then echo "leak-guard tests: ALL PASS"; else echo "leak-guard tests: $failures FAILURE(S)"; exit 1; fi
