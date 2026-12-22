.PHONY: build test clean run help fmt vet check coverage \
	build-all dist sha256sum version-info \
	build-linux-amd64 build-linux-arm64 build-darwin-amd64 build-darwin-arm64 \
	build-windows-amd64 build-windows-arm64 \
	license-check license-add english-check zg-linux-amd64-bundle

BINARY_NAME := opencodereview
GO          := go
DIST_DIR    := ./dist
EXE         := $(if $(filter Windows_NT,$(OS)),.exe,)

# Version info — use git tag if available, fallback to short commit hash
GIT_TAG     := $(shell git describe --tags --abbrev=0 2>/dev/null || echo "")
GIT_COMMIT  := $(shell git rev-parse --short HEAD)
BUILD_DATE  := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

VERSION     ?= $(if $(GIT_TAG),$(GIT_TAG),v0.0.0-$(GIT_COMMIT))

LD_FLAGS    := \
	-X main.Version=$(VERSION) \
	-X main.GitCommit=$(GIT_COMMIT) \
	-X main.BuildDate=$(BUILD_DATE)

RELEASE_LD_FLAGS := -s -w $(LD_FLAGS)

define BUILD_PLATFORM
	GOOS=$(1) GOARCH=$(2) CGO_ENABLED=0 $(GO) build -ldflags "$(RELEASE_LD_FLAGS)" \
		-o $(DIST_DIR)/$(BINARY_NAME)-$(1)-$(2)$(3) \
		./cmd/opencodereview
endef

define BUILD_OCR
	@set -eu; \
	$(1) \
	goos="$$($(GO) env GOOS)"; \
	goarch="$$($(GO) env GOARCH)"; \
	set --; \
	if [ "$$goos/$$goarch" = linux/amd64 ] || [ -n "$(strip $(ZG_SOURCE)$(ZG_MODEL_DIR))" ]; then \
		bash scripts/stage-zg.sh "$(ZG_SOURCE)" "$(ZG_MODEL_DIR)" "$$goos" "$$goarch"; \
		set -- -tags zg_embedded; \
	fi; \
	$(GO) build "$$@" -ldflags "$(2)" -o "$(3)" ./cmd/opencodereview
endef

# ── Development targets ──────────────────────────────────────────────────────
build:
	$(call BUILD_OCR,,$(LD_FLAGS),$(DIST_DIR)/$(BINARY_NAME)$(EXE))

# No node_modules filter is needed for the docs site: pages/go.mod puts it in a
# module of its own, so `go list ./...` skips that subtree entirely -- see that
# file for why a module boundary is used instead of a per-command grep. Deleting
# it brings pages/node_modules/flatted/golang back into this list.
# The /extensions/ filter still earns its keep: extensions/vscode has no Go code
# of ours, but its eslint dependency installs another copy of flatted's.
PACKAGES := $(shell $(GO) list ./... | grep -v /extensions/)

test:
	LC_ALL=C OCR_HOME= $(GO) test -v -race -count=1 $(PACKAGES)

COVERAGE_THRESHOLD := 90

coverage:
	LC_ALL=C OCR_HOME= $(GO) test -count=1 -coverprofile=coverage.out $(PACKAGES)
	$(GO) tool cover -func=coverage.out | grep total:
	@COVERAGE=$$($(GO) tool cover -func=coverage.out | grep total: | awk '{print $$3}' | sed 's/%//'); \
	if awk "BEGIN {exit !($$COVERAGE < $(COVERAGE_THRESHOLD))}"; then \
		echo "FAIL: Coverage $${COVERAGE}% is below $(COVERAGE_THRESHOLD)% threshold"; \
		exit 1; \
	fi; \
	echo "PASS: Coverage $${COVERAGE}% meets $(COVERAGE_THRESHOLD)% threshold"

clean:
	rm -rf $(DIST_DIR) coverage.out

run: build
	$(DIST_DIR)/$(BINARY_NAME)$(EXE) --staged

help: build
	$(DIST_DIR)/$(BINARY_NAME)$(EXE) -h

fmt:
	gofmt -s -w .

vet:
	LC_ALL=C $(GO) vet $(PACKAGES)

check: license-check english-check
	$(GO) mod tidy
	gofmt -s -w .
	LC_ALL=C $(GO) vet $(PACKAGES)
	@echo "check passed"

license-check:
	@bash scripts/verify-license.sh

english-check:
	@$(GO) run scripts/verify-english-only.go

license-add:
	@bash scripts/add-license.sh

# ── Cross-platform targets ───────────────────────────────────────────────────
build-linux-amd64:
	$(call BUILD_OCR,export GOOS=linux GOARCH=amd64 CGO_ENABLED=0;,$(RELEASE_LD_FLAGS),$(DIST_DIR)/$(BINARY_NAME)-linux-amd64)

zg-linux-amd64-bundle:
	@bash scripts/stage-zg.sh "$(ZG_SOURCE)" "$(ZG_MODEL_DIR)" linux amd64 "$(DIST_DIR)/zg-linux-amd64.tar.gz"

build-linux-arm64:
	$(call BUILD_PLATFORM,linux,arm64)

build-darwin-amd64:
	$(call BUILD_PLATFORM,darwin,amd64)

build-darwin-arm64:
	$(call BUILD_PLATFORM,darwin,arm64)

build-windows-amd64:
	$(call BUILD_PLATFORM,windows,amd64,.exe)

build-windows-arm64:
	$(call BUILD_PLATFORM,windows,arm64,.exe)

build-all: build-linux-amd64 build-linux-arm64 build-darwin-amd64 build-darwin-arm64 build-windows-amd64 build-windows-arm64

# Generate SHA256 checksums for all release binaries
sha256sum: build-all
	cd $(DIST_DIR) && shasum -a 256 $(BINARY_NAME)-* | sort > sha256sum.txt

# Full release: clean → build all platforms → checksums
dist: clean build-all sha256sum
	@echo $(VERSION) > $(DIST_DIR)/VERSION

version-info:
	@echo "Version:   $(VERSION)"
	@echo "GitCommit: $(GIT_COMMIT)"
	@echo "BuildDate: $(BUILD_DATE)"
	@echo "LD_FLAGS:  $(LD_FLAGS)"
