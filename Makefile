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
GOFLAGS_REL := -trimpath -buildvcs=true
# The exact Go of go.mod, also when a newer Go is installed. Then the same commit gives the same binary.
GO_VERSION  := $(shell awk '/^go /{print $$2}' go.mod)

# Pinned (DESIGN.md D18). v1.10.0 was 12 days old at the time of selection.
GOVULNCHECK_VERSION := v1.9.0
# Pinned (DESIGN.md D22).
STATICCHECK_VERSION := v0.8.2

PREFIX      ?= $(HOME)/.local
PLUGIN_ROOT ?= /usr/local/libexec/container-plugins
PLUGIN_DIR  := $(PLUGIN_ROOT)/compose

.PHONY: all build test check vet fmt-check integration fuzz clean install uninstall install-plugin uninstall-plugin checksums vuln lint docs help sign-release

all: check build ## Run all checks and build the binary

build: ## Build the container-compose binary for Apple container
	GOTOOLCHAIN=go$(GO_VERSION) CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(GOFLAGS_REL) -ldflags '$(LDFLAGS)' -o $(DIST)/$(BINARY) $(PKG)

test: ## Run the Go test suite
	go test ./...

vet: ## Run go vet
	go vet ./...

fmt-check: ## Check Go formatting
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt needed"; exit 1; }

check: fmt-check vet test ## Run formatting, vet, and test checks

# Not part of check: it needs the network (vuln.go.dev), and a new database entry must not block commits.
vuln: ## Scan for known vulnerabilities in code that we call (needs network)
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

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

# Maintainer only, on the Mac with the Developer ID key (RELEASE.md). SIGN_DRY_RUN=1 does only the checks.
sign-release: ## Sign and notarize the binary of the draft release TAG
	@test -n "$(TAG)" || { echo "usage: make sign-release TAG=vX.Y.Z"; exit 2; }
	@scripts/sign-release.sh "$(TAG)"

checksums: build ## Build the binary and generate its SHA256 checksum
	cd $(DIST) && shasum -a 256 $(BINARY) > SHA256SUMS

# Standalone install, no sudo.
install: build ## Build and install to $(PREFIX)/bin
	install -d -m 0755 $(PREFIX)/bin
	install -m 0755 $(DIST)/$(BINARY) $(PREFIX)/bin/$(BINARY)
	@echo "Installed $(PREFIX)/bin/$(BINARY). Make sure $(PREFIX)/bin is on your PATH."

uninstall: ## Remove the binary from $(PREFIX)/bin
	rm -f $(PREFIX)/bin/$(BINARY)

# One-time administrator step: register as `container compose`. Files are owned by root so that no
# unprivileged process can replace code that `container` may run (SECURITY.md §6).
install-plugin: build ## Build and register the container compose plugin
	sudo install -d -o root -g wheel -m 0755 $(PLUGIN_ROOT) $(PLUGIN_DIR) $(PLUGIN_DIR)/bin
	sudo install -o root -g wheel -m 0644 plugin/config.toml $(PLUGIN_DIR)/config.toml
	sudo install -o root -g wheel -m 0755 $(DIST)/$(BINARY) $(PLUGIN_DIR)/bin/compose
	@echo "Registered. Try: container compose version"

uninstall-plugin: ## Remove the container compose plugin
	sudo rm -rf $(PLUGIN_DIR)

clean: ## Remove the dist directory
	rm -rf $(DIST)

help: ## Show this help message
	@awk 'BEGIN {FS = ":.*## "; printf "Usage:\n  make <target>\n\nTargets:\n"} /^[a-zA-Z_-]+:.*## / {printf "  %-16s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
