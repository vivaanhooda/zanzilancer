# ZanziLancer: local checks. `make check` runs the same steps as CI
# (.github/workflows/ci.yml) and must pass on darwin/arm64 and linux/amd64.
SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c

GO            ?= go
PYTHON        ?= python3
GOLANGCI_LINT ?= golangci-lint
RUFF          ?= ruff
MARKDOWNLINT  ?= $(shell command -v markdownlint-cli2 2>/dev/null || echo npx --yes markdownlint-cli2@0.24.2)
ACTIONLINT    ?= $(shell command -v actionlint 2>/dev/null || echo $(GO) run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12)

# Engine adapters with their own Go module (they never enter the root
# go.mod). Each gets the same vet, lint, test and no-cgo build as the root.
# Their container tests are opt-in (ZL_CONTAINER=1) and do not run here.
ADAPTER_MODULES := adapters/openfga adapters/spicedb

.PHONY: check go python markdown leakguard rootdeps \
        org vet lint test nocgo contracts ruff mdlint actionlint hooks

## check: everything CI runs (Go, Python, Markdown, leak guard)
check: go python markdown leakguard
	@echo "make check: ALL OK"

go: org rootdeps vet lint test nocgo actionlint
python: contracts ruff
markdown: mdlint

org:
	scripts/org.sh check

## rootdeps: the root module must not depend on an engine
rootdeps:
	! $(GO) list -m all | grep -E '^github\.com/(openfga/openfga|authzed/spicedb) '

vet:
	$(GO) vet ./...
	for m in $(ADAPTER_MODULES); do (cd $$m && $(GO) vet ./...); done

lint:
	$(GOLANGCI_LINT) run ./...
	for m in $(ADAPTER_MODULES); do (cd $$m && $(GOLANGCI_LINT) run ./...); done

test:
	$(GO) test -race -count=1 ./...
	for m in $(ADAPTER_MODULES); do (cd $$m && $(GO) test -race -count=1 ./...); done

## nocgo: prove the tree builds without cgo, natively and cross-compiled
nocgo:
	for d in . $(ADAPTER_MODULES); do (cd $$d && \
	  CGO_ENABLED=0 $(GO) build ./... && \
	  CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build ./... && \
	  CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 $(GO) build ./... && \
	  CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 $(GO) build ./...); done

## contracts: current contract (v3), plus v2 and v1 as frozen-history checks
contracts:
	$(PYTHON) -I contracts/v3/tests/validate.py
	$(PYTHON) -I contracts/v2/tests/validate.py
	$(PYTHON) -I contracts/v1/tests/validate.py

# Lint tracked files only (same set CI sees). Other in-flight work is not linted.
ruff:
	git ls-files -z '*.py' | xargs -0 $(RUFF) check

mdlint:
	git ls-files -z '*.md' | xargs -0 $(MARKDOWNLINT)

actionlint:
	$(ACTIONLINT)

## leakguard: whole working tree locally (CI uses --tracked), plus the guard's own regression tests
leakguard:
	scripts/leak-guard.sh --worktree
	scripts/test-leak-guard.sh

## hooks: install scripts/hooks/pre-commit for this clone
hooks:
	git config core.hooksPath scripts/hooks
	@echo "pre-commit hook installed (core.hooksPath=scripts/hooks)"
