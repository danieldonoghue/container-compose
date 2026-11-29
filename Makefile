# container-compose — build, test and install.
# Normal use needs no sudo. Only `install-plugin` / `uninstall-plugin` need an administrator,
# because the runtime's plugin directory is root-owned (SECURITY.md §6).

BINARY      := container-compose
PKG         := ./cmd/container-compose
DIST        := dist
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)
COMMIT      ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS     := -s -w -X container-compose/internal/version.Version=$(VERSION) -X container-compose/internal/version.Commit=$(COMMIT)
GOFLAGS_REL := -trimpath -buildvcs=true

PREFIX      ?= $(HOME)/.local
PLUGIN_ROOT ?= /usr/local/libexec/container-plugins
PLUGIN_DIR  := $(PLUGIN_ROOT)/compose

.PHONY: all build test check vet fmt-check integration clean install uninstall install-plugin uninstall-plugin checksums

all: check build

build:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(GOFLAGS_REL) -ldflags '$(LDFLAGS)' -o $(DIST)/$(BINARY) $(PKG)

test:
	go test ./...

vet:
	go vet ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt needed"; exit 1; }

check: fmt-check vet test

# Needs a running Apple container system. Creates and removes its own uniquely named projects.
integration:
	CONTAINER_COMPOSE_IT=1 go test -tags integration -count=1 ./...

checksums: build
	cd $(DIST) && shasum -a 256 $(BINARY) > SHA256SUMS

# Standalone install, no sudo.
install: build
	install -d -m 0755 $(PREFIX)/bin
	install -m 0755 $(DIST)/$(BINARY) $(PREFIX)/bin/$(BINARY)
	@echo "Installed $(PREFIX)/bin/$(BINARY). Make sure $(PREFIX)/bin is on your PATH."

uninstall:
	rm -f $(PREFIX)/bin/$(BINARY)

# One-time administrator step: register as `container compose`. Files are owned by root so that no
# unprivileged process can replace code that `container` may run (SECURITY.md §6).
install-plugin: build
	sudo install -d -o root -g wheel -m 0755 $(PLUGIN_ROOT) $(PLUGIN_DIR) $(PLUGIN_DIR)/bin
	sudo install -o root -g wheel -m 0644 plugin/config.toml $(PLUGIN_DIR)/config.toml
	sudo install -o root -g wheel -m 0755 $(DIST)/$(BINARY) $(PLUGIN_DIR)/bin/compose
	@echo "Registered. Try: container compose version"

uninstall-plugin:
	sudo rm -rf $(PLUGIN_DIR)

clean:
	rm -rf $(DIST)
