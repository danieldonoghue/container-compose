# Design

`container-compose` starts local development stacks from a Compose file on the Apple `container` runtime.
It is one Go binary. You can start it as `container compose <command>` (a CLI plugin) or as
`container-compose <command>`.

Read [APPLE_CONTAINER.md](APPLE_CONTAINER.md) first. This design follows from the functions that the
runtime has and does not have. [SECURITY.md](SECURITY.md) gives the security model.
[ROADMAP.md](ROADMAP.md) gives the plan.

## 1. Goals and non-goals

**Goals**

- Start the usual local development stacks from a `compose.yaml` without changes, where the runtime
  permits it. Typical stacks have databases, caches, message brokers and an application that a
  Dockerfile builds.
- Be predictable. The same input gives the same plan, the same names and the same output.
- Be small and easy to audit. Use few dependencies. Run external commands from one location only.
- Treat the Compose file as input that we cannot trust.
- Tell the user clearly about each function that we do not support. Do not ignore a setting silently.

**Non-goals**

- Production deployment, Swarm or `deploy`, scaling across hosts, rolling updates.
- A daemon. No process continues after a command completes. Exceptions: `logs -f` and attached `up`,
  while the user waits.
- Changes to macOS networking or DNS. `sudo` for normal use.
- Full compatibility with Docker Compose. We say "reads the Compose file format". We do not say
  "compatible with Docker Compose".

## 2. Decisions

| # | Decision | Reason |
|---|---|---|
| D1 | Go, no CGO, `darwin/arm64` only | Apple Container operates only on Apple silicon |
| D2 | Use only the public `container` CLI. Do not use XPC or private APIs | The CLI is the supported interface. The XPC API is internal |
| D3 | Parse with `github.com/compose-spec/compose-go/v2` (pinned to **v2.16.2**) | It is the reference parser. It does interpolation, `.env`, profiles, merges, `extends` and schema validation |
| D4 | CLI with `github.com/spf13/cobra` (pinned to **v1.10.2**) | It is the standard for subcommands and help |
| D5 | Logs with `log/slog` from the standard library | No dependency |
| D6 | Find resources by **labels**, not by name patterns | The runtime has no project concept and no label filter. Labels are reliable |
| D7 | Name resolution with a **generated `/etc/hosts`** for each container (default) | By default, the runtime has no DNS for containers. This method needs no change to the host (see §8) |
| D8 | An optional `dns` mode (`x-container-compose: {discovery: dns}`): a CoreDNS container for each project, image `docker.io/coredns/coredns:1.15.0` pinned by its digest `sha256:0a9d8c8ddf34347eb59aad9a8784f0710de88d6d112726d11d271f9bc6daca26` (released 2026-10-21) | The built-in DNS of the runtime needs `sudo container system dns create <domain>`, which changes macOS networking (rule 8). A DNS server in a container needs no change to the host. CoreDNS is mature, needs no image build, and has the `hosts` (with reload) and `view` plugins. The VM costs about 200 MB (APPLE_CONTAINER.md §4). The digest makes sure that the image is the tested one. See §8 |
| D9 | Published ports bind to **127.0.0.1** if the file gives no host IP | This is safer than the 0.0.0.0 default of the runtime. It is different from Docker, so we document it (docs/DIFFERENCES.md). A host IP that is not a loopback address gives a warning |
| D10 | The orchestrator does health checks with `container exec` | The runtime has no health checks |
| D11 | One-shot services (for `service_completed_successfully`) start **attached** | `inspect` does not give exit codes |
| D12 | Each `restart:` value other than `no` gives a warning ("not supported"). `--strict` makes it an error | The runtime has no restart policy, and by design we have no daemon |
| D13 | If `up` fails, it removes the resources that **this** `up` made (containers, networks). It never removes volumes | The system goes back to its prior condition, and no data is lost |
| D14 | We keep state (generated files) in `~/Library/Application Support/container-compose/`, mode `0700` | It is for each user. It is outside the project directory. A Compose file cannot control the path |
| D15 | Environment values go to `container` in an **env file** (`--env-file=PATH`): mode 0600, a random name in the project state directory, written through `os.Root`, deleted after `create`. Not in argv. Not in the environment of the `container` process | The first plan was `-e KEY` with the value in the environment of the child process. But then a Compose file could set variables such as `DYLD_INSERT_LIBRARIES`, `PATH`, `HOME` or `CONTAINER_*` in the environment of the `container` CLI itself. The env file has no such effect. The runtime stores the values anyway (APPLE_CONTAINER.md §8), so the short-lived file adds no new kind of exposure. The runtime reads each line raw, so a value with a line break is not supported |
| D16 | The path of the `container` binary is fixed (`/usr/local/bin/container`). You can change it only with an absolute path in `--container-bin` or `CONTAINER_COMPOSE_BIN` | No `$PATH` search, so a dangerous directory in `$PATH` cannot supply a different binary |
| D17 | (Replaced.) Milestone 2 used a temporary loader with `go.yaml.in/yaml/v4`. compose-go replaced it in Milestone 3. The YAML module stays as a dependency of compose-go | |
| D18 | `make vuln` runs `govulncheck` (`golang.org/x/vuln`, pinned to **v1.9.0**) with `go run`. It is not part of `make check` | The Go team makes it. It reports only vulnerabilities in code that we can call, also in the standard library. `go run` with a version checks the download against the checksum database and adds nothing to `go.mod`. The scan needs the network, so it stays out of `make check`. CI runs it |
| D19 | `internal/project` imports `github.com/sirupsen/logrus` (the version that compose-go needs) only to catch the warnings of compose-go. They become findings. Our own logs use `log/slog` (D5) | compose-go writes warnings through the global logrus logger. Without the hook they would go to stderr without escapes (SECURITY.md T13), and not with the other findings. compose-go already brings the module, so the binary gets no new code |
| D20 | External secrets (`secrets: {x: {external: true}}`) come from the macOS login keychain: a generic password with the service `container-compose <canonical project directory>` and the secret name (or `name:`) as the account. `container-compose secret set NAME` and `secret rm NAME` manage them; `/usr/bin/security` (a fixed path) asks for the value, so it is never in argv. The call is in `internal/runtime`, so rule 2 stays true | The keychain is the secret store of a Mac. The project directory scopes the names, like a Kubernetes namespace: a Compose file cannot choose its own directory, so a cloned file in another directory cannot read the secrets of other projects. The login keychain needs no extra password. Limit: each process of the user that runs `security` can read items that `security` made |
| D21 | (Changed after v0.1.0.) `internal/project/references.go` uses `loader.LoadModelWithContext` of compose-go, with include, extends, interpolation and validation off, to read the `include` and `extends` entries of each file before the full load | compose-go reads these files with its internal loader, and a hook cannot see all final paths (SECURITY.md §4a). v0.1.0 decoded the files with `go.yaml.in/yaml/v4` directly. A review showed that this decode can differ from compose-go (`!reset` with merge keys). The decode of compose-go itself sees the same values. compose-go applies include and extends to each YAML document, so the check counts the documents with `go.yaml.in/yaml/v4` (**v4.0.0-rc.4**, the version and the decoder that compose-go uses) and refuses a file with more than one. compose-go already brings the module |
| D22 | `make lint` runs `staticcheck` (`honnef.co/go/tools`, pinned to **v0.8.2**) with `go run`. It is not part of `make check`. `make build` uses the exact Go version of `go.mod` (`GOTOOLCHAIN`) | staticcheck finds more problems than `go vet`, for example unused code. `go run` with a version adds nothing to `go.mod`. The exact Go version makes the build reproducible: the same commit gives the same binary on each Mac |
| D23 | The binary registers itself as the plugin: `sudo container-compose plugin install` and `plugin uninstall` (`internal/plugin`). It copies its own executable and an embedded manifest. The user starts it with `sudo`; the tool never starts `sudo` | Homebrew cannot write to the plugin directory, because root owns it and Homebrew never runs as root. One command is simpler than three `install` commands, and it is the same for each installation method. The checks of SECURITY.md §6 keep it safe when it runs as root. It starts no process, so rule 2 stays true |
| D24 | Each release (from `v0.2.2`) has four files: `container-compose` and `container-compose-unsigned.pkg` from CI, and `container-compose-signed` and `container-compose-signed.pkg` from the maintainer's Mac. `SHA256SUMS` and `SHA256SUMS-signed` hold their hashes. The packages (`pkgbuild`, `scripts/build-pkg.sh`) install `/usr/local/bin/container-compose` and the same plugin files as `plugin install`. They have no install scripts. CI writes the release notes from a template and the commit subjects (`scripts/release-notes.sh`) | A package installs the tool and registers the plugin in one step, also for users without Homebrew. The Apple `container` release has the same signed and unsigned packages. Without scripts, the Installer only copies files, so no code of ours runs as root during installation. The unsigned files stay the reproducible output of CI. Signing only adds files, so the hashes of CI never change. Signing stays on the maintainer's Mac, so GitHub never holds a private key (SECURITY.md §7) |
| D25 | Build secrets go to `container build` only as `--secret id=<id>,src=<file>`. A value from `environment` or the keychain (`external: true`) goes into a temporary file (the same writer as the env file of D15: mode 0600, a random name, deleted after the build). The tool never uses `env=` | `env=` would put the value into the environment of the `container` process, and rule 6 forbids that. A file keeps the value out of argv and out of the environment. The runtime test showed that the image does not contain the value (APPLE_CONTAINER.md §6). The cleanup of stale `env-` files also removes a file that a crash leaves (SECURITY.md §3) |

## 3. Package layout

```
cmd/container-compose/      main: connects the packages; changes errors into exit codes
internal/cli/               cobra commands; changes flags into option structs; no logic
internal/project/           load: compose-go → validated, normalised Project model
internal/validate/          checks for identifiers, hostnames, IPs, ports, paths and env names (pure functions)
internal/plan/              dependency graph and execution plans (pure; no runtime calls)
internal/runtime/           Runtime interface and Apple CLI adapter (the ONLY package that runs commands)
internal/runtime/fake/      Runtime in memory, for unit tests
internal/orchestrate/       up, down, start, stop and others: runs plans with a Runtime; hosts files (hosts.go), the DNS container (dns.go)
internal/imagehealth/       reads the HEALTHCHECK of an image from its OCI tar
internal/state/             the state directory of the user; safe file writes (os.Root)
internal/version/           the version and commit, set by the linker
internal/archtest/          a test of the import rules
internal/plugin/            plugin install and uninstall (runs as root, SECURITY.md §6); config.toml is the manifest
scripts/                    release scripts: the package, the notes, signing (RELEASE.md, D24); make test-scripts tests them
```

Redaction of the debug log is in `internal/runtime/redact.go`. Dependencies go in one direction:
`cli → orchestrate → {plan, runtime, imagehealth, state} → validate`.
`project` uses `validate`. Only `runtime` imports `os/exec`. A test makes sure of this.

## 4. Data flow of `up`

```
compose files + .env + environment
        │  internal/project (compose-go: parse, interpolate, merge, profiles, schema)
        ▼
  types.Project ──► normalise + validate ──► Model (only supported settings, all names checked)
        │                                    + Findings (not supported or ignored → warnings or errors)
        ▼
  internal/plan  ──► Graph (services, dependencies with conditions) ──► Plan (steps in a fixed sequence)
        │
        ▼
  internal/orchestrate (runs the plan with a Runtime; limited concurrency; rollback journal)
        │
        ▼
  internal/runtime (argv builder → exec.CommandContext("container", argv...))
```

## 5. Load and validation of Compose files

- Files: `-f` (you can use it more than one time). Without `-f`, the tool uses the first of
  `compose.yaml`, `compose.yml`, `docker-compose.yml` and `docker-compose.yaml` in the working directory
  or in the nearest directory above it (the default search of compose-go). `--project-directory`, `--env-file`, `--profile`,
  `-p/--project-name`, `COMPOSE_PROJECT_NAME`, `COMPOSE_PROFILES` and `COMPOSE_FILE` obey the Compose
  specification through compose-go. Exception: a `COMPOSE_FILE` from a `.env` file can name only files
  in the directory of that `.env` file (SECURITY.md §4a).
- compose-go gives a `types.Project`. Then `project.Normalise` makes our own `Model`. Each field of
  `types.ServiceConfig` goes into one of four groups. One table in the code holds the groups. A test
  makes sure that each new compose-go field goes into a group.
  - **supported**: the tool changes it into a `container` option.
  - **orchestrator**: the tool does it itself (`depends_on`, `healthcheck`, `profiles`, `extra_hosts`
    and others).
  - **ignored-harmless**: it has no effect on a local stack. `container_name` is *not* in this group.
  - **unsupported**: it gives a finding. By default, a setting that changes behavior gives an error
    (`privileged`, `network_mode`, `devices`, `pid` and others). All other settings give a warning.
    With `--strict`, all findings are errors.
- The tool validates all names (SECURITY.md §4) before it runs a command.

## 6. Names and labels of resources

| Resource | Name | Notes |
|---|---|---|
| Project | `^[a-z0-9][a-z0-9_-]*$` (Compose rule), maximum 40 characters | Default: the directory name, normalised by compose-go |
| Container | `<project>-<service>-<n>`, or `<hostname>.<project>-<service>-<n>` with `hostname:` | It must obey the runtime rule and be 63 characters or less. A dot only separates the hostname: the runtime uses the first label of the name as the hostname. `container_name` from the file has no dots. If it is too long, the tool gives an error |
| Network | `<project>_<network>` (lowercase) | It must obey the runtime rule for networks |
| Volume | `<project>_<volume>`, or the `name:` of an `external` or named volume | It must obey the runtime rule for volumes |
| DNS container (`discovery: dns`) | `<project>-dns` | It has no service label. A `container_name` with this name is refused in dns mode |
| Image that we build | `<project>-<service>` (tag `latest`), if `image:` is not set | `up` builds it if it does not exist, or with `--build`. Builds run one at a time. The context and the Dockerfile get the T8 checks |

The tool accepts `container_name:` only if it passes the same validation. With `container_name:`, `n`
cannot be more than 1 (no scaling).

Labels. The keys obey the stricter rule for network labels. The values never contain `=`.

| Key | Value |
|---|---|
| `dev.container-compose.project` | project name |
| `dev.container-compose.service` | service name (containers) |
| `dev.container-compose.network` / `.volume` | Compose key (networks and volumes) |
| `dev.container-compose.config-hash` | sha256 of the normalised service model, and of the image digest for a service with `build`. `up` uses it to find changes |
| `dev.container-compose.hosts-hash` | sha256 of the hosts file of the container. The tool uses it to find stale name resolution |
| `dev.container-compose.version` | tool version |
| `dev.container-compose.project-id` | `state.ProjectID`: a hash of the canonical project directory and the project name |
| `dev.container-compose.container-name` | the container name, if `container_name` or `hostname` is set in the file |
| `dev.container-compose.role` | `dns` for the DNS container (the only value) |
| `dev.container-compose.stop-signal` / `.stop-timeout` | `stop_signal` and `stop_grace_period` (seconds), so `stop` and `down` use them also without the file |
| `dev.container-compose.network-name` | the `name:` of a network from the file (only if it is set and the network is not external) |
| `dev.container-compose.volume-name` | the `name:` of a volume from the file (only if it is set and the volume is not external) |

Ownership: a project owns a resource only if **both** the name and the project label agree. For a
container, the name must be `<project>-<service>-1`, or the value of the `container-name` label. The
DNS container must have the `role` label `dns`, no service label, and the name `<project>-dns`. For a
network or a volume, the name must be `<project>_<key>`, or the value of the `network-name` or
`volume-name` label. An external network or volume has no labels, so the project never owns it. `down` never
deletes a resource that has a correct name but no label. The `project-id` label must agree with the
loaded Compose file. A command with `-p` and no Compose file has no ID, and a resource without the
label is from an earlier version; both agree (SECURITY.md T9).

## 7. Plans and their execution

`internal/plan` is pure, and unit tests cover all of it.

- **Graph:** one node for each selected service (after profiles). The edges come from `depends_on`, with
  the condition (`service_started`, `service_healthy`, `service_completed_successfully`) and `required`.
  A cycle is an error. The error message gives the cycle.
- **Dependencies that are not in `depends_on`:** `links`, `volumes_from` and `network_mode: service:x` are
  not supported.
- **Same result each time:** topological sequence. If two services have the same position, the service
  name sets the sequence. Each list in a plan is sorted. `up --dry-run` shows the plan. Golden tests
  compare it with a known result.
- **Plan steps:** one step for each service, in topological sequence. A step tells if the service is a
  one-shot service, if a dependent needs its health, and for which dependencies it waits. The executor
  makes the networks and volumes, and builds or pulls the images, before the first step.
- **Execution:** the executor starts a service when all its dependencies have their conditions. It does
  not wait for a full level to complete. Concurrency has a limit (`--parallel`, default 4). Pulls and
  builds of images occur first. Builds occur one at a time, because one builder VM does all builds.
- **One-shot services:** if a selected service waits for a service with
  `service_completed_successfully`, the executor runs that service attached (`start --attach`) and reads
  the exit code (D11). Each dependent of a one-shot service waits until it completes, also with the
  condition `service_started`, because the tool cannot see the start inside an attached run.
  `--wait-timeout` limits the run. If the exit code is not 0, the error shows the last 20 lines of its
  output. A stopped one-shot container with the same configuration runs again at each `up`. If it runs,
  `up` gives an error.
- **Health checks:** if a selected service waits for a service with `service_healthy`, the executor runs
  the `healthcheck` test of that service with `container exec`, after the start and outside the
  `--parallel` limit. The timing is the same as in Docker: the first check after one `interval`; in the
  `start_period`, checks at `start_interval` and failures do not count; healthy at the first success;
  unhealthy after `retries` failures in a row. `timeout` limits each check, and `--wait-timeout` limits
  the full wait. A `service_started` dependent does not wait for the checks. If the Compose file has no
  `healthcheck` for the service, `up` reads the `HEALTHCHECK` of the image (`internal/imagehealth`):
  `container image inspect` drops it, so the tool runs `container image save` to a temporary file in
  the state directory and reads only `index.json`, the manifests and the config (APPLE_CONTAINER.md §7).
  It pulls the image first if it is not local; `create` would pull it anyway. The result goes into the
  cache file `imagehc-<digest>` (about 200 bytes), so each image is saved one time only. The key is the
  image digest, so an entry is never stale. The runtime has no event or hook for a deleted image, so
  each successful `up` lists the local images and removes the entries of images that are not local any
  more. `down` keeps the cache. The image is
  untrusted input: its check gets the same validation as a check from the file. If neither has a
  check, `up` gives an error.
- **Wait:** no fixed delays, except one: in dns mode, after a start that changes the names, the tool
  waits 1 s for the reload of CoreDNS (§8, item 6). Each other wait polls at a short fixed interval and stops at a time limit
  (`--wait-timeout`, default 120 s). Health checks use their own `interval`, `timeout`, `retries`,
  `start_period` and `start_interval`. Each wait stops when the context is cancelled (Ctrl-C).
- **Failure and rollback:** the executor keeps a journal of the resources that it made. If a step fails,
  or if the user pushes Ctrl-C, the executor does these steps:
  1. It does not start new work.
  2. It waits until the steps in progress complete.
  3. It shows which service failed and why, with the last lines of the log.
  4. It reverses the journal. First it stops, at the same time, each running container that it made or
     only started (§8, item 7). Then it deletes the containers that it made (a new DNS container first),
     then the networks that it made. It never deletes volumes. The containers that it only started stay,
     stopped.
- **`up` more than one time:** if a container runs and its `config-hash` and `hosts-hash` agree, the tool
  does not change it. If the container is stopped, the tool starts it. If a hash is different, the tool
  makes the container again.

## 8. Name resolution between services

The runtime gives each container an IP address when it starts, and a new IP address at each restart.
By default, it has no name resolution (APPLE_CONTAINER.md §4). Thus the tool has two modes: generated
hosts files (the default), and a DNS container for each project (`discovery: dns`, D8).

### `hosts` mode (default)

1. A service starts only after its dependencies (the usual Compose sequence). Immediately before the tool
   makes or keeps a container, it reads the current addresses of the services in its `depends_on`
   (also the dependencies of those) with `container inspect`. For each one it uses the first network of
   the container that the dependency is also on.
2. It makes a hosts file with these lines:
   - the `localhost` lines;
   - the container name and the service name of the container itself, with the address `127.0.1.1`;
   - one line for each dependency that runs: `<ip> <service> <container-name> <aliases>`;
   - the validated `extra_hosts` (`host-gateway` is the gateway address of the first network);
   - `host.docker.internal` and `host.containers.internal` with the gateway address of the first network
     of the container. This is the Mac. Only a service on the Mac that listens on that address (or on
     all addresses) is reachable, not one on 127.0.0.1 only (APPLE_CONTAINER.md §4).

   A dependency that does not run (for example a completed one-shot service) has no line. The content
   is the same for the same input, so its hash is the same.
3. It writes the file to the state directory (SECURITY.md §3) with the name `hosts-<sha256>`, and mounts
   it read-only: `-v <state>/…/hosts-<hash>:/etc/hosts:ro`. It never writes a file again that exists,
   because a rename would break the mount of a running container.
4. It keeps the sha256 of the file in the `hosts-hash` label.

Properties and limits:

- A service resolves only the services in its `depends_on` (also the dependencies of those). It does
  **not** resolve other services, also when they run. The documentation tells the user: "Put each
  service that you connect to in `depends_on`." This rule keeps the content stable, so a changed hash
  always means a stale file.
- The tool does not change a mounted hosts file. A rename breaks the mount, and an in-place change is
  not atomic (APPLE_CONTAINER.md §4). If a dependency gets a new IP address (after a restart or after the tool makes
  it again), the hash of the dependent changes. `up` then makes the dependent container again, in
  dependency sequence ("Removed (name resolution changed)").
- `up` removes the hosts files that no container of the project uses. `down` removes all hosts files of
  the project. With only `-p`, it finds the state directories from the `project-id` labels.
- `ps` shows a running container whose hosts file is stale as `running (stale hosts)` (`hosts_stale` in JSON). It needs the Compose file, because the dependencies come from it. It changes nothing.
- The runtime has no `--hostname`. It uses the first label of the container name as the hostname.
  Thus a service with `hostname:` gets the container name `<hostname>.<project>-<service>-1` (§6).

### `dns` mode (`x-container-compose: {discovery: dns}`)

The tool runs one CoreDNS container for the project. A running container sees an in-place change of a
file that is mounted with `-v`, and a directory mount shows an atomic rename (APPLE_CONTAINER.md §4).
The design uses these two facts.

1. **The DNS container** has the name `<project>-dns` and the labels `project`, `project-id`, `role=dns`,
   `version` and `config-hash`. It has no service label. It uses the image of D8, 1 CPU and 256 MiB.
   It is on each network of each service of the project, so `up` makes all these networks, also for
   `up <service>`. It publishes no port. Its command is `-conf /etc/ccdns/corefile`.
2. **The DNS directory** `<state>/…/dns/` is mounted read-only at `/etc/ccdns`. It holds:
   - `corefile` (the Corefile of CoreDNS): for each network (sorted by name), one server block with a `view` for the subnet of
     the network (`incidr(client_ip(), '<subnet>')`), the `hosts` plugin for the file of that network
     (`ttl 5`, `reload 500ms`, `fallthrough`) and `forward . /etc/resolv.conf`. A last block without a
     view only forwards. The subnets come from `network list` and are parsed as prefixes;
   - `hosts-<h>` for each network (`<h>` is from the sha256 of the network name). The tool writes it
     with an atomic rename. CoreDNS reloads it.
3. **The hosts file of a network N** has a line `<ip> <service> <container> <aliases on that network>`
   for each running container of the project on N. Then it has the containers on the other networks of
   the services whose first network is N, with the address on that network. The first network of a
   client chooses its DNS address (item 4), so this gives a client the names on all its networks. The
   first network is the one with the highest `priority`, then the first key in alphabetical sequence
   (the loader sorts them so). A name
   that is already in the file is not added again. Thus a client on N can also resolve a service that
   is only on another network M, if another client with first network N is on M. The address is then
   not reachable. Docker Compose gives no address in that case.
4. **Each service container** mounts `<state>/…/resolv-<h>` (for its first network) read-only at
   `/etc/resolv.conf`. The file has one line: `nameserver <address of the DNS container on N>`. The tool
   changes the file **in place** (it must not rename it, which breaks a one-file mount). The mount
   path never changes, so a new DNS address does not make a container again. The change is not atomic,
   but the tool changes it only after a restart of the DNS container.
5. **The generated `/etc/hosts`** of each service stays, without the lines of other services. It has
   `localhost`, the names of the container itself, `extra_hosts` and `host.docker.internal`. Its content
   does not depend on addresses, so it never becomes stale.
6. **Sequence of `up`** (also `start` and `restart`): make the networks; make or start the DNS
   container (make it again if its `config-hash` changed: the image, the networks or the `corefile`);
   read its addresses; write the `resolv-<h>` files; write the hosts files. Then the services start in
   the usual sequence. After each start, the tool writes the hosts files again. If a file changed, the
   tool waits 1 s before it continues, so the reload of CoreDNS (500 ms) is complete before a dependent
   starts.
7. `down` removes the DNS container and the DNS directory. `stop` without services stops it too, and
   so does Ctrl-C after an attached `up` of all services: that Ctrl-C stops each container of the
   project, the same as `stop` (also a service of another profile and an orphan). After `up <service>`, Ctrl-C leaves it for
   the other services. `up` writes a `resolv-<h>` file only for a first network of a service, and
   removes each one that no container mounts. `down` and `stop`
   start all stops **at the same time** (`stopAll`), and `down` deletes only after all stops. A
   restarted container on two networks that stopped after the other containers on its networks broke
   vmnet (APPLE_CONTAINER.md §4). The DNS container is first in the sequence of the starts and the
   messages. A rollback also stops at the same time, then removes a new DNS container first. A new
   DNS container that replaced an earlier one stays after a rollback, because running services can use
   its address already.
8. In hosts mode, `up` removes the DNS container and its files only when no container of the project
   mounts a `resolv-<h>` file. After `up <service>`, the other services can still use it.

Properties and limits:

- Each service resolves each running service on its networks, not only its `depends_on` services.
- A restarted service gets a new address, and the other services see it after the next `up`, `start` or
  `restart`, with no new container. A `container start` outside the tool does not update the files.
- A name resolves only while the DNS container runs. A query to an unknown name goes to the DNS of the
  runtime (the gateway).
- The DNS container is also on external networks of the project. A container of another project on such
  a network can ask it for the names of this project.

## 9. Runtime adapter

`internal/runtime/runtime.go` has the `Runtime` interface. It has methods for containers (list,
inspect, create, start, attached start, stop, stop with a signal, exec, interactive exec, logs, delete),
networks and volumes (list, create, delete), and images (digest, the digests of all local images, pull,
save, build; pull, save and build take a platform).

- `ContainerSpec` is a typed struct (image, entrypoint, command, env file, mounts, ports, networks,
  labels, resources and others). It is never a list of raw flags. Pure functions such as
  `CreateArgs(ContainerSpec) ([]string, error)` change it into arguments. Golden tests examine them.
- The Apple adapter runs `exec.CommandContext(ctx, containerBin, argv...)` with an explicit environment.
  Interactive `exec` uses `exec.Command`: the terminal sends Ctrl-C to the child, and the user stops it.
  It sets `cmd.Cancel` to send SIGTERM and `cmd.WaitDelay` to kill the process if it does not stop. It
  parses the `--format json` output into internal structs and ignores unknown fields. At the start, it
  examines the runtime version. If the version is outside the tested range, it shows a warning.
- `internal/runtime/fake` has the same interface in memory. It has states, IP addresses that change at a
  restart, and failures that a test can cause. Orchestrator tests use it.

## 10. Commands

| Command | Behavior |
|---|---|
| `up [-d] [svc…]` | See §7. Without `-d`, it shows the logs of the started services until Ctrl-C. Then it stops them |
| `down [-v]` | It stops and deletes the project containers. It deletes the project networks. With `-v`, it also deletes the project volumes (never `external` volumes) |
| `start` / `stop` / `restart [svc…]` | `start` in dependency sequence. `stop` stops the containers at the same time (§8, item 7). It processes stale name resolution (§8) |
| `ps [-a] [--format json]` | Project containers from labels, with state, ports and a stale mark |
| `logs [-f] [-n N] [svc…]` | Each line has a service prefix. It uses colors on a TTY. One goroutine for each container. `logs` and `ps` take `dns` (or `(dns)`, if a service has the name `dns`) for the DNS container |
| `exec [-T] svc cmd…` | `container exec -i [-t]` on the first container of the service. It gives the exit code of the command |
| `build [svc…]` / `pull [svc…]` | Images only. They use the platform of the service |
| `secret set NAME` / `secret rm NAME` | An external secret in the macOS login keychain (D20). `/usr/bin/security` asks for the value |
| `config` | Shows the normalised model and the findings. Use it to examine a file |
| `version` | Tool version, commit and Go version. A note on stderr if the registered plugin is a different binary |
| `plugin install` / `plugin uninstall` | Only with `sudo`. Copies this binary and the manifest into the plugin directory, or removes it (D23, SECURITY.md §6) |

Exit codes: 0 for success. 1 if the operation failed. 2 for a usage or validation error. For `exec`, the
exit code of the command.

## 11. Configuration for this tool only

The only configuration is the top-level extension `x-container-compose` (other tools ignore it) and the
flags. The settings are `discovery: hosts|dns` (§8) and `strict: true|false`. There are no other configuration
files.

## 12. Tests

- Unit tests for each package. Table tests for validation. Fuzz tests (`make fuzz`; SECURITY.md §9
  lists them).
- Golden tests for plans and argv.
- Orchestrator tests with `runtime/fake`.
- Integration tests with a build tag (`//go:build integration`) and `CONTAINER_COMPOSE_IT=1`. They use the
  real runtime, projects with unique names, and full cleanup. The scenarios are in
  `internal/cli/integration_test.go`.
- A test fails if a package other than `internal/runtime` imports `os/exec`.
