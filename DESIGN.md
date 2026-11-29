# Design

`container-compose` runs local development stacks described by a Compose file on Apple's `container`
runtime. It is a single Go binary that works as `container compose <command>` (a CLI plugin) and as
`container-compose <command>`.

Read [APPLE_CONTAINER.md](APPLE_CONTAINER.md) first: this design follows from what the runtime can and
can't do. The security model is in [SECURITY.md](SECURITY.md); the plan is in [ROADMAP.md](ROADMAP.md).

## 1. Goals and non-goals

**Goals**

- Run the common local development stacks (databases, caches, message brokers, an app built from a
  Dockerfile) from an unchanged `compose.yaml`, where the runtime allows it.
- Be predictable: the same input gives the same plan, the same names and the same output.
- Be small and auditable: few dependencies, one place that runs external commands.
- Treat the Compose file as untrusted input.
- Say clearly what is not supported. Never ignore a setting silently.

**Non-goals**

- Production deployment, Swarm/`deploy`, scaling across hosts, rolling updates.
- Being a daemon. Nothing keeps running after a command returns (except `logs -f` / attached `up`
  while the user waits).
- Changing macOS networking or DNS, or needing `sudo` for normal use.
- Full Docker Compose compatibility. We say "reads the Compose file format", not "compatible with Docker Compose".

## 2. Decisions

| # | Decision | Reason |
|---|---|---|
| D1 | Go, no CGO, `darwin/arm64` only | Apple Container runs only on Apple silicon |
| D2 | Drive only the public `container` CLI, never XPC or private APIs | The CLI is the supported interface; the XPC API is internal |
| D3 | Parse with `github.com/compose-spec/compose-go/v2` (pinned **v2.16.2**) | The reference parser: interpolation, `.env`, profiles, merging, `extends`, schema validation |
| D4 | CLI with `github.com/spf13/cobra` (pinned **v1.10.2**) | Standard; subcommands and help |
| D5 | Logging with the standard library `log/slog` | No dependency |
| D6 | Resources are found by **labels**, not by name patterns | The runtime has no project concept and no label filter; labels are reliable |
| D7 | Service discovery with a **generated `/etc/hosts`** per container (default) | No built-in DNS by default; needs no host change (see §8) |
| D8 | Optional `dns` mode using the runtime's own DNS when the user has set `[dns] domain` | Survives restarts; uses only supported features |
| D9 | Published ports bind to **127.0.0.1** when no host IP is given | Safer than the runtime's 0.0.0.0 default. A deviation from Docker, so it is documented and printed once |
| D10 | Health checks run by the orchestrator through `container exec` | No native health checks |
| D11 | One-shot services (needed by `service_completed_successfully`) run **attached** | The runtime does not report exit codes in `inspect` |
| D12 | `restart:` other than `no` is reported as unsupported (warning; `--strict` makes it an error) | No restart policy in the runtime, and no daemon by design |
| D13 | A failed `up` rolls back what **that** `up` created (containers, networks), never volumes | Leaves the system as it was; data is never lost. `--no-rollback` keeps it for debugging |
| D14 | State (generated files) under `~/Library/Application Support/container-compose/`, mode `0700` | Per-user, outside the project directory, never in a Compose-controlled path |
| D15 | Secret values go to `container` through the **process environment** (`-e KEY`), not argv | Values never appear in `ps` output or in our debug logs (to be confirmed, APPLE_CONTAINER.md open question 1) |
| D16 | The path to the `container` binary is fixed (`/usr/local/bin/container`), or set by an absolute path in `--container-bin` / `CONTAINER_COMPOSE_BIN` | No `$PATH` search that a hostile directory could hijack |

## 3. Package layout

```
cmd/container-compose/      main: wires everything; maps errors to exit codes
internal/cli/               cobra commands; flags → options structs; no business logic
internal/project/           load: compose-go → validated, normalised Project model
internal/validate/          identifier, hostname, IP, port, path and env-name checks (pure functions)
internal/plan/              dependency graph and execution plans (pure; no runtime calls)
internal/runtime/           Runtime interface + Apple CLI adapter (the ONLY package that runs commands)
internal/runtime/fake/      in-memory Runtime for unit tests
internal/orchestrate/       up/down/start/stop/...: executes plans against a Runtime
internal/discovery/         hosts-file content and the DNS-mode settings
internal/state/             the per-user state directory; safe file writes (os.Root)
internal/diag/              logging, redaction, user-facing error formatting
plugin/config.toml          the plugin manifest
```

Dependencies point one way: `cli → orchestrate → {plan, runtime, discovery, state} → validate`.
`project` uses `validate`. Nothing but `runtime` imports `os/exec`; a test enforces that.

## 4. Data flow of `up`

```
compose files + .env + environment
        │  internal/project (compose-go: parse, interpolate, merge, profiles, schema)
        ▼
  types.Project ──► normalise + validate ──► Model (only what we support, all names checked)
        │                                    + Findings (unsupported/ignored → warnings or errors)
        ▼
  internal/plan  ──► Graph (services, deps with conditions) ──► Plan (ordered, deterministic steps)
        │
        ▼
  internal/orchestrate (executes the plan with a Runtime; bounded concurrency; rollback journal)
        │
        ▼
  internal/runtime (argv builder → exec.CommandContext("container", argv...))
```

## 5. Compose loading and validation

- Files: `-f` (repeatable), else the first of `compose.yaml`, `compose.yml`, `docker-compose.yaml`,
  `docker-compose.yml` in the working directory (compose-go's default search). `--project-directory`,
  `--env-file`, `--profile`, `-p/--project-name`, `COMPOSE_PROJECT_NAME`, `COMPOSE_PROFILES`,
  `COMPOSE_FILE` follow the Compose specification through compose-go.
- After compose-go returns a `types.Project`, `project.Normalise` builds our own `Model`. Every field of
  `types.ServiceConfig` falls into one of four groups, kept in one table in the code (and tested so a new
  compose-go field can't slip through unclassified):
  - **supported** — translated to a `container` option;
  - **orchestrator** — handled by us (`depends_on`, `healthcheck`, `profiles`, `extra_hosts`, …);
  - **ignored-harmless** — no effect on a local stack (`container_name` is *not* in this group);
  - **unsupported** — produces a finding. Default: an error for anything that changes behaviour
    (`privileged`, `network_mode`, `devices`, `secrets`…), a warning for the rest; `--strict` makes all
    findings errors.
- All names are validated (SECURITY.md §4) before any command is run.

## 6. Resource naming and labels

| Resource | Name | Notes |
|---|---|---|
| Project | `^[a-z0-9][a-z0-9_-]*$` (Compose rule), max 40 characters | Default: directory name, normalised by compose-go |
| Container | `<project>-<service>-<n>` | Must match the runtime rule and be ≤ 63; **no dots**; error if too long |
| Network | `<project>_<network>` (lowercase) | Must match the runtime network rule |
| Volume | `<project>_<volume>`, or the `name:` given for an `external`/named volume | Must match the runtime volume rule |
| Image built by us | `<project>-<service>:latest` unless `image:` is set | |

`container_name:` is accepted only if it passes the same validation; it disables `n > 1` (no scaling).

Labels (keys meet the stricter network-label rule; values never contain `=`):

| Key | Value |
|---|---|
| `dev.container-compose.project` | project name |
| `dev.container-compose.service` | service name (containers) |
| `dev.container-compose.network` / `.volume` | Compose key (networks / volumes) |
| `dev.container-compose.config-hash` | sha256 of the normalised service model (detects drift for `up`) |
| `dev.container-compose.hosts-hash` | sha256 of the hosts file the container got (detects stale discovery) |
| `dev.container-compose.version` | tool version |

Ownership: a resource is managed by a project only if **both** the name and the project label match.
`down` never deletes a resource with a matching name but no label.

## 7. Planning and execution

`internal/plan` is pure and fully unit-tested.

- **Graph:** one node per selected service (profiles applied). Edges from `depends_on` with the
  condition (`service_started`, `service_healthy`, `service_completed_successfully`) and `required`.
  Cycles are an error that names the cycle.
- **Implicit dependencies:** `links` and `volumes_from` are unsupported. `network_mode: service:x` is
  unsupported.
- **Determinism:** topological order with ties broken by service name; every list in a plan is sorted.
  `up --dry-run` prints the plan, and golden tests compare it.
- **Plan steps:** `EnsureNetwork`, `EnsureVolume`, `Pull`/`Build` image, `Create`, `Start`,
  `WaitStarted|Healthy|Completed`, and for `down`: `Stop`, `Delete`, `DeleteNetwork`, `DeleteVolume`.
- **Execution:** the executor starts a service as soon as all of its dependencies have reached their
  conditions (not level by level). Concurrency is bounded (`--parallel`, default 4). Image pulls and
  builds run first (builds one at a time, since one builder VM serves them all).
- **Waiting:** no fixed sleeps. Each wait polls with a fixed short interval but stops at a deadline
  (`--wait-timeout`, default 120 s; health checks use their own `interval`, `timeout`, `retries`,
  `start_period`, `start_interval`). Every wait respects context cancellation (Ctrl-C).
- **Failure and rollback:** the executor writes a journal of what it created. On failure or Ctrl-C it
  stops starting new work, waits for running steps to finish, prints which service failed and why (with
  the last log lines), then undoes the journal in reverse order: containers it created are stopped and
  deleted, networks it created are deleted. Volumes are never deleted by rollback. Existing resources it
  only started are stopped again.
- **Idempotent `up`:** a container whose `config-hash` and `hosts-hash` match and is running is left
  alone; if stopped it is started; if a hash differs it is recreated (`--force-recreate`,
  `--no-recreate` override).

## 8. Service discovery

The runtime gives each container an IP when it starts and a new IP on each restart, and has no
name resolution by default (APPLE_CONTAINER.md §4). Two modes:

### `hosts` mode (default)

1. A service is started only after its dependencies (normal Compose order). Just before **creating**
   a container, the orchestrator reads the current IPs of all *running* containers of the project
   (`container list --format json`, filtered by label).
2. It renders a hosts file: `localhost` lines; one line per running service with
   `<ip> <service> <container-name>` plus validated `extra_hosts`; the container's own service name
   mapped to `127.0.1.1`. Lines are sorted, so the content (and its hash) is deterministic.
3. The file is written to the state directory (SECURITY.md §3) and mounted read-only:
   `-v <state>/…/hosts-<hash>:/etc/hosts:ro`.
4. The file's sha256 is stored in the `hosts-hash` label.

Properties and limits:

- A service always resolves the services it **depends on**. It also resolves any service that was
  already running when it was created. It does **not** resolve services that start after it; this is
  documented ("declare `depends_on` for every service you connect to").
- The mounted file can't be updated in place (APPLE_CONTAINER.md §4 experiment). When a dependency gets
  a new IP (restart, recreate), the containers whose hosts file contains the old IP are **stale**.
  `restart`, `start` and `up` detect this by comparing what the file would contain now with the
  `hosts-hash` label and recreate the stale dependants in dependency order (`--no-deps` turns it off and
  prints a warning instead). `ps` shows stale containers.
- The hostname inside a container stays the container name (the runtime has no `--hostname`).

### `dns` mode (opt-in: `--discovery=dns` or `x-container-compose: {discovery: dns}`)

Only if the runtime reports a default DNS domain. Each container gets the alias
`<service>.<project>.<domain>` on each project network and `--dns-search <project>.<domain>`, so bare
service names resolve through the runtime's DNS, and restarts don't make anything stale. The aliases
must be unique across the system, which the project-qualified name gives. We never create or change the
domain ourselves. This mode is only offered after the experiment in APPLE_CONTAINER.md open question 2
confirms it.

## 9. Runtime adapter

```go
type Runtime interface {
    Info(ctx) (Info, error)                         // version, status, dns domain
    ListContainers(ctx, all bool) ([]Container, error)
    Inspect(ctx, id string) (Container, error)
    Create(ctx, ContainerSpec) (id string, err error)
    Start(ctx, id string) error
    RunAttached(ctx, id string, out io.Writer) (exitCode int, err error)  // start -a
    Stop(ctx, id string, timeout time.Duration) error
    Delete(ctx, id string, force bool) error
    Exec(ctx, id string, ExecSpec) (exitCode int, err error)
    Logs(ctx, id string, LogOptions, io.Writer) error
    ListNetworks / CreateNetwork / DeleteNetwork
    ListVolumes  / CreateVolume  / DeleteVolume
    ImageExists / Pull / Build
}
```

- `ContainerSpec` is a typed struct (image, entrypoint, command, env, mounts, ports, networks, labels,
  resources…), never a list of raw flags. A pure function `argv(ContainerSpec) []string` turns it into
  arguments and is golden-tested.
- The Apple adapter runs `exec.CommandContext(ctx, containerBin, argv...)` with an explicit environment,
  sets `cmd.Cancel` to send SIGTERM and `cmd.WaitDelay` to escalate, and parses `--format json` output into
  internal structs with unknown fields ignored. It checks the runtime version at start and warns outside
  the tested range.
- `internal/runtime/fake` implements the interface in memory (states, IPs that change on restart,
  injected failures) for orchestrator tests.

## 10. Commands

| Command | Behaviour |
|---|---|
| `up [-d] [svc…]` | §7. Without `-d`, follow logs of the started services until Ctrl-C, then stop them |
| `down [-v] [--remove-orphans]` | Stop and delete project containers, delete project networks; `-v` also deletes project volumes (never `external`) |
| `start` / `stop` / `restart [svc…]` | In dependency order (reverse for stop); discovery staleness handled (§8) |
| `ps [-a] [--format json]` | Project containers from labels, with state, ports, stale marker |
| `logs [-f] [-n N] [svc…]` | Prefixed, coloured if a TTY; one goroutine per container |
| `exec [-T] svc cmd…` | `container exec -i [-t]` on the first container of the service; exit code passed through |
| `build [svc…]` / `pull [svc…]` | Images only |
| `config` | Print the normalised model and the findings (useful for reviewing a file) |
| `version` | Tool version, runtime version, Go version, build info |

Exit codes: 0 success; 1 operation failed; 2 usage or validation error; for `exec`, the command's code.

## 11. Configuration specific to this tool

Only through the top-level extension `x-container-compose` (ignored by other tools) and flags:
`discovery: hosts|dns`, `strict: true|false`. No other config files.

## 12. Testing

- Unit tests per package; table tests for validation; fuzz tests (`go test -fuzz`) for the validators
  and the hosts renderer.
- Golden tests for plans and argv.
- Orchestrator tests against `runtime/fake`.
- Integration tests behind a build tag (`//go:build integration`) and `CONTAINER_COMPOSE_IT=1`, run
  against the real runtime with uniquely named projects and full cleanup; examples under `examples/`.
- A test that fails if any package other than `internal/runtime` imports `os/exec`.
