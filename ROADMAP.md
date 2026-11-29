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

## ✅ Milestone 2: Minimal plugin that operates

- [x] `internal/runtime`: the `Runtime` interface, the argv builder (golden tests), the Apple adapter
  (`list`, `inspect`, `create`, `start`, `stop`, `delete`, networks), JSON parsing with fixtures recorded
  from 1.7.1
- [x] `internal/runtime/fake`: new IP addresses at each start, the same as the runtime
- [x] `internal/state`: checks of the state root, and writes through `os.Root` (tests for symlinks and
  traversal)
- [x] `ps`, a basic `up -d` (images only, one default network, no dependencies) and `down`, with
  ownership by labels and names. Tested on the runtime: `up -d`, a second `up -d`, a stopped and a
  changed service, `down`, and a container with our name but without our labels
- [x] `make install` (standalone, `~/.local/bin`) and `make install-plugin` (owned by root, `sudo` one
  time)
- [x] Answer open question 5 (`stop -t`): the runtime kills the process after the time limit

Until Milestone 3, a temporary loader reads the Compose file (DESIGN.md D17). It reads only `name`,
`services.<name>.image` and `services.<name>.command` (list form).

## ✅ Milestone 3: Compose support

- [x] `internal/project`: load with compose-go (`-f`, `.env`, `--env-file`, interpolation, `-p`,
  profiles, merges, `extends`, `include`), the table that puts each field into a group (a test finds new
  compose-go fields), findings, `--strict`, the `config` command
- [x] `internal/plan`: graph, cycle detection, plans with the same result each time, golden tests,
  `up --dry-run`
- [x] Executor with a concurrency limit (`--parallel`), `depends_on` conditions (`service_started`,
  `service_completed_successfully`), `--wait-timeout`
- [x] Rollback journal. Conflicts are found before the first change
- [x] Answer open question 3 (attached one-shot services)
- [x] Raise the old dependencies of compose-go (`make vuln` finds no vulnerabilities)

Supported service settings now: `image`, `command`, `entrypoint`, `working_dir`, `container_name`,
`depends_on` and `profiles`. Each other setting gives a finding (`config` shows them).

## 🔜 Milestone 4: Runtime functions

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
- Many settings are not supported yet: `ports`, `volumes`, `environment`, `env_file`, `healthcheck`,
  `build`, named networks and others. They give findings. Each finding that changes behavior stops
  `up`. `config` shows the findings.
- A service that depends on a one-shot service waits until the one-shot service completes, also with
  the condition `service_started`.
- `down` stops the containers in reverse name sequence, not in reverse dependency sequence
  (Milestone 5).
- `up` operates only with `-d`. `start`, `stop`, `restart`, `logs`, `exec`, `build` and `pull` are not
  implemented yet. `--debug` is not implemented yet.
- The size limit of 4 MiB does not apply to the files of `include` and `extends` (SECURITY.md §4a).
- If the macOS daemon `InternetSharing` stops to answer, `container network create` does not complete,
  and `up` stops at the time limit of 5 minutes. APPLE_CONTAINER.md §4 tells how to repair it.
