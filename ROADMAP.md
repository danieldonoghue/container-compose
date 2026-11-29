# Roadmap

Each milestone ends with: all tests passing (`make check`), a review of the code against
[SECURITY.md](SECURITY.md), and the known limitations written down (here and in README). A milestone
with failing tests is not finished.

Status: ✅ done · 🔜 next · ⬜ planned

## ✅ Milestone 1 — Research and architecture

- [x] Investigate the Apple `container` CLI 1.7.1 (source at `a15b460` and experiments): [APPLE_CONTAINER.md](APPLE_CONTAINER.md)
- [x] Plugin integration: discovery, manifest, argv, environment, install location
- [x] Runtime limitations; service discovery decision (generated hosts file)
- [x] [DESIGN.md](DESIGN.md), [SECURITY.md](SECURITY.md), this roadmap
- [x] Go skeleton: module, CLI with all commands registered, `validate` package with tests, plugin manifest, Makefile

## 🔜 Milestone 2 — Minimal working plugin

- `internal/runtime`: `Runtime` interface, argv builder, Apple adapter (`list`, `create`, `start`,
  `stop`, `delete`, networks), JSON parsing with recorded fixtures from 1.7.1
- `internal/runtime/fake`
- `internal/state`: state root checks and `os.Root` writes
- `ps`, basic `up -d` (images only, one default network, no dependencies) and `down`
- `make install` (standalone, `~/.local/bin`) and `make install-plugin` (root-owned, one-time sudo)
- Answer open question 5 (`stop -t`)

## ⬜ Milestone 3 — Compose support

- `internal/project`: compose-go loading (`-f`, `.env`, interpolation, `-p`, profiles), the field
  classification table and findings, `config` command
- `internal/plan`: graph, cycle detection, deterministic plans, golden tests, `up --dry-run`
- Executor with bounded concurrency, `depends_on` conditions (`service_started`, `service_completed_successfully`)
- Rollback journal
- Answer open question 3 (attached one-shot services)

## ⬜ Milestone 4 — Runtime features

- Named networks and volumes (labels, `external`, `down -v`), bind mounts with T8 checks
- Ports (127.0.0.1 default, warnings for wider binding)
- Health checks through `exec`; `service_healthy`
- Service discovery: `hosts` mode, staleness detection and dependant recreation; `dns` mode if open question 2 confirms it
- Environment through `-e KEY` (open question 1)
- Integration tests: PostgreSQL + app, NATS + app, PostgreSQL + Redis + app, multi-service with health checks;
  persistence across `down`/`up`; name resolution; failure of a dependency

## ⬜ Milestone 5 — Developer experience

- `logs` (multiplexed, `-f`, `-n`), `exec`, `build` (open question 6), `pull`, attached `up`
- `start`/`stop`/`restart` with dependency order
- Better diagnostics: last log lines on failure, `--debug` with redaction, runtime version check

## ⬜ Milestone 6 — Security and release

- Full review against SECURITY.md; fuzzing of validators, hosts renderer and argv builder
- Malicious fixture suite complete
- `govulncheck`, `staticcheck` in CI; reproducible release build, `SHA256SUMS`, provenance
- Install, upgrade and uninstall documentation

## Known limitations (current)

- Only tested on macOS 27.2.1 with `container` 1.7.1, Apple silicon.
- No service name resolution for services that start *after* a container in `hosts` mode; declare `depends_on`.
- No restart policies, no `hostname`, no `network_mode`, no `privileged`, no `secrets`/`configs`, no `deploy`.
- Registering `container compose` needs one administrator step (the runtime's plugin directory is root-owned).
