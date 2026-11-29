# container-compose

Run local development stacks described by a Compose file on Apple's native
[`container`](https://github.com/apple/container) runtime, without Docker Desktop.

```bash
container compose up -d      # as a plugin of Apple's CLI
container-compose up -d      # standalone
```

> **Status: early development (Milestone 1 of 6).** The architecture and the research are done; the
> commands are registered but not implemented yet. See [ROADMAP.md](ROADMAP.md).

It reads the Compose file format with the reference parser (`compose-go`). It is **not** a drop-in
Docker Compose replacement: the runtime differs (one VM per container, no built-in service DNS, no
restart policies, no health checks), and anything that can't be translated is reported, never silently
ignored.

## Requirements

- A Mac with Apple silicon, macOS 26 or later
- Apple `container` 1.7.1 (the tested version), with `container system start` run once
- Go 1.26 to build

## Install

Standalone (no administrator rights):

```bash
make install
```

This installs `~/.local/bin/container-compose`. Add `~/.local/bin` to your `PATH` if needed.

Register as `container compose`. This is a one-time step that needs an administrator, because Apple's plugin
directory `/usr/local/libexec/container-plugins` is root-owned:

```bash
make install-plugin
```

Upgrade: run the same command again. Uninstall: `make uninstall` and `make uninstall-plugin`.

## Documents

| Document | Contents |
|---|---|
| [APPLE_CONTAINER.md](APPLE_CONTAINER.md) | What the runtime can and can't do (findings, with sources) |
| [DESIGN.md](DESIGN.md) | Architecture and decisions |
| [SECURITY.md](SECURITY.md) | Threat model and rules |
| [ROADMAP.md](ROADMAP.md) | Milestones and known limitations |

## Development

```bash
make check         # gofmt, go vet, unit tests (no runtime needed)
make integration   # against a running container system
```
