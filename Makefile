# container-compose — build, test and install.
# Normal use needs no sudo. Only `install-plugin` / `uninstall-plugin` need an administrator,
# because the runtime's plugin directory is root-owned (SECURITY.md §6).

BINARY      := container-compose
PKG         := ./cmd/container-compose
DIST        := dist
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)
COMMIT      ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS     := -s -w -X github.com/danieldonoghue/container-compose/internal/version.Version=$(VERSION) -X github.com/danieldonoghue/container-compose/internal/version.Commit=$(COMMIT)
# VERSION goes into a quoted shell word below. A tag name with a quote or a shell character must stop
# here, before the shell sees it.
UNSAFE_CHARS := ' " ` $$ \ ; | & ( ) < > *
$(foreach c,$(UNSAFE_CHARS),$(if $(findstring $(c),$(VERSION)$(COMMIT)),$(error unsafe character in VERSION or COMMIT)))
$(if $(filter-out 1,$(words $(VERSION)) $(words $(COMMIT))),$(error VERSION and COMMIT must be one word))
# TAG goes into a recipe, so it gets the same check before the shell sees it.
$(foreach c,$(UNSAFE_CHARS),$(if $(findstring $(c),$(TAG)),$(error unsafe character in TAG)))
$(if $(filter-out 0 1,$(words $(TAG))),$(error TAG must be one word))
GOFLAGS_REL := -trimpath -buildvcs=true
# The exact Go of go.mod, also when a newer Go is installed. Then the same commit gives the same binary.
GO_VERSION  := $(shell awk '/^go /{print $$2}' go.mod)

# Pinned (DESIGN.md D18). v1.10.0 was 12 days old at the time of selection.
GOVULNCHECK_VERSION := v1.9.0
# Pinned (DESIGN.md D22).
STATICCHECK_VERSION := v0.8.2

PREFIX      ?= $(HOME)/.local

.PHONY: all build test test-scripts check vet fmt-check integration fuzz clean install uninstall install-plugin uninstall-plugin pkg checksums release-notes vuln lint docs help sign-release

all: check build ## Run all checks and build the binary

build: ## Build the container-compose binary for Apple container
	GOTOOLCHAIN=go$(GO_VERSION) CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(GOFLAGS_REL) -ldflags '$(LDFLAGS)' -o $(DIST)/$(BINARY) $(PKG)

test: ## Run the Go test suite
	go test ./...

vet: ## Run go vet
	go vet ./...

fmt-check: ## Check Go formatting
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt needed"; exit 1; }

# The release scripts, with fake gh, codesign, xcrun and pkgbuild. No network, no key.
test-scripts: ## Test the release scripts
	@scripts/test-release.sh

check: fmt-check vet test test-scripts ## Run formatting, vet, and test checks

# Not part of check: it needs the network (vuln.go.dev), and a new database entry must not block commits.
vuln: ## Scan for known vulnerabilities in code that we call (needs network)
	@# The tool is for the host (CI runs on Linux). The scan uses the Go version and the platform of the build.
	GOBIN="$(CURDIR)/$(DIST)/tools" go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	GOTOOLCHAIN=go$(GO_VERSION) GOOS=darwin GOARCH=arm64 $(DIST)/tools/govulncheck ./...

# check fails when docs/SETTINGS.md does not agree with the field tables in internal/project.
docs: ## Generate docs/SETTINGS.md from the field tables
	UPDATE_DOCS=1 go test ./internal/project -run '^TestSettingsDoc$$' -count=1

# Not part of check: the first run downloads staticcheck.
lint: ## Run staticcheck (needs network the first time)
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

# Not part of check: it takes FUZZTIME for each target, and its results can change from run to run.
# check runs the seeds and the saved failures in testdata/fuzz. Save each new failure there.
FUZZTIME ?= 30s
fuzz: ## Run each fuzz test for FUZZTIME (default 30s)
	@for pkg in $$(go list ./...); do \
		for fn in $$(go test -list '^Fuzz' $$pkg | grep '^Fuzz'); do \
			echo "== $$pkg $$fn"; \
			go test $$pkg -run '^$$' -fuzz "^$$fn\$$" -fuzztime $(FUZZTIME) || exit 1; \
		done; \
	done

# Needs a running Apple container system. Creates and removes its own uniquely named projects.
integration: ## Run integration tests against Apple container
	CONTAINER_COMPOSE_IT=1 go test -tags integration -count=1 ./...

# Maintainer only, on the Mac with the Developer ID keys (RELEASE.md). Never in CI (SECURITY.md §7).
# SIGN_DRY_RUN=1 does only the checks.
sign-release: ## Sign and notarize the files of the draft release TAG
	@test -n "$(TAG)" || { echo "usage: make sign-release TAG=vX.Y.Z"; exit 2; }
	@scripts/sign-release.sh "$(TAG)"

pkg: build ## Build the unsigned installer package (macOS only)
	scripts/build-pkg.sh $(DIST)/$(BINARY) $(DIST)/$(BINARY)-unsigned.pkg $(VERSION)

checksums: pkg ## Build the binary and the package, and generate SHA256SUMS
	cd $(DIST) && shasum -a 256 $(BINARY) $(BINARY)-unsigned.pkg > SHA256SUMS

release-notes: ## Write the release notes of TAG to dist/release-notes-TAG.md
	@test -n "$(TAG)" || { echo "usage: make release-notes TAG=vX.Y.Z"; exit 2; }
	@mkdir -p $(DIST)
	scripts/release-notes.sh "$(TAG)" > $(DIST)/release-notes.tmp || { rm -f $(DIST)/release-notes.tmp; exit 1; }
	mv $(DIST)/release-notes.tmp $(DIST)/release-notes-$(TAG).md

# Standalone install, no sudo.
install: build ## Build and install to $(PREFIX)/bin
	install -d -m 0755 $(PREFIX)/bin
	install -m 0755 $(DIST)/$(BINARY) $(PREFIX)/bin/$(BINARY)
	@echo "Installed $(PREFIX)/bin/$(BINARY). Make sure $(PREFIX)/bin is on your PATH."

uninstall: ## Remove the binary from $(PREFIX)/bin
	rm -f $(PREFIX)/bin/$(BINARY)

# One-time administrator step: register as `container compose`. The binary copies itself and the
# manifest; root owns them, so no unprivileged process can replace code that `container` runs (SECURITY.md §6).
install-plugin: build ## Build and register the container compose plugin
	sudo $(DIST)/$(BINARY) plugin install

uninstall-plugin: build ## Remove the container compose plugin
	sudo $(DIST)/$(BINARY) plugin uninstall

clean: ## Remove the dist directory
	rm -rf $(DIST)

help: ## Show this help message
	@awk 'BEGIN {FS = ":.*## "; printf "Usage:\n  make <target>\n\nTargets:\n"} /^[a-zA-Z_-]+:.*## / {printf "  %-16s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
