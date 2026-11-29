# Roadmap

At the end of each milestone, do these steps:

1. Make sure that all tests pass (`make check`).
2. Examine the code against [SECURITY.md](SECURITY.md).
3. Write the known limits in this document and in the README.

A milestone is not complete if a test fails.

Status: ✅ complete · 🔜 next · ⬜ planned

## ✅ Milestone 1: Research and architecture

- [x] Examine the Apple `container` CLI 1.7.1 (source at `a15b460`, and tests on the system): [APPLE_CONTAINER.md](APPLE_CONTAINER.md)
- [x] Plugin integration: discovery, manifest, argv, environment, installation location
- [x] Limits of the runtime. Decision for name resolution (a generated hosts file)
- [x] [DESIGN.md](DESIGN.md), [SECURITY.md](SECURITY.md) and this roadmap
- [x] Go skeleton: module, CLI with all commands registered, `validate` package with tests, plugin manifest, Makefile

## 🔜 Milestone 2: Minimal plugin that operates

- `internal/runtime`: the `Runtime` interface, the argv builder, the Apple adapter (`list`, `create`,
  `start`, `stop`, `delete`, networks), JSON parsing with fixtures recorded from 1.7.1
- `internal/runtime/fake`
- `internal/state`: checks of the state root, and writes through `os.Root`
- `ps`, a basic `up -d` (images only, one default network, no dependencies) and `down`
- `make install` (standalone, `~/.local/bin`) and `make install-plugin` (owned by root, `sudo` one time)
- Answer open question 5 (`stop -t`)

## ⬜ Milestone 3: Compose support

- `internal/project`: load with compose-go (`-f`, `.env`, interpolation, `-p`, profiles), the table that
  puts each field into a group, findings, the `config` command
- `internal/plan`: graph, cycle detection, plans with the same result each time, golden tests,
  `up --dry-run`
- Executor with a concurrency limit, `depends_on` conditions (`service_started`,
  `service_completed_successfully`)
- Rollback journal
- Answer open question 3 (attached one-shot services)

## ⬜ Milestone 4: Runtime functions

- Named networks and volumes (labels, `external`, `down -v`), bind mounts with the T8 checks
- Ports (127.0.0.1 by default, warnings for wider binding)
- Health checks through `exec`, and `service_healthy`
- Name resolution: `hosts` mode, detection of stale containers, and new containers for the dependent
  services. `dns` mode, if a test confirms open question 2
- Environment through `-e KEY` (open question 1)
- Integration tests: PostgreSQL + application, NATS + application, PostgreSQL + Redis + application, and
  a stack of more services with health checks. Persistence after `down` and `up`. Name resolution.
  Failure of a dependency

## ⬜ Milestone 5: Developer experience

- `logs` (lines from all services, `-f`, `-n`), `exec`, `build` (open question 6), `pull`, attached `up`
- `start`, `stop` and `restart` in dependency sequence
- Better diagnostics: the last log lines after a failure, `--debug` with secrets hidden, a check of the
  runtime version

## ⬜ Milestone 6: Security and release

- Full review against SECURITY.md. Fuzz tests of the validators, the hosts file and the argv builder
- All dangerous fixtures in the test suite
- `govulncheck` and `staticcheck` in CI. Reproducible release build, `SHA256SUMS`, provenance
- Documentation for installation, upgrade and removal

## Known limits (now)

- We tested only on macOS 27.2.1 with `container` 1.7.1, on Apple silicon.
- In `hosts` mode, a container cannot resolve the names of services that start after it. Put these
  services in `depends_on`.
- No restart policies, `hostname`, `network_mode`, `privileged`, `secrets`, `configs` or `deploy`.
- To register `container compose`, an administrator must do one step, because root owns the plugin
  directory of the runtime.
