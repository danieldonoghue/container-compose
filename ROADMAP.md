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
- [x] Answer the question about `stop -t` (APPLE_CONTAINER.md §2): the runtime kills the process after the time limit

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
- [x] Answer the question about attached one-shot services (APPLE_CONTAINER.md §2)
- [x] Raise the old dependencies of compose-go (`make vuln` finds no vulnerabilities)

At the end of this milestone, the supported service settings were: `image`, `command`, `entrypoint`, `working_dir`, `container_name`,
`depends_on` and `profiles`. Each other setting gives a finding (`config` shows them).

## ✅ Milestone 4: Runtime functions

- [x] Named networks (`internal`, `external`, `priority`) and volumes (labels, `external`, `down -v`),
  bind mounts with the T8 checks, tmpfs
- [x] Ports (127.0.0.1 by default, warnings for wider binding)
- [x] Health checks through `exec`, and `service_healthy`. A check in the image is read through
  `container image save`, with a cache for each image digest
- [x] Name resolution: generated hosts files (`depends_on`, aliases, `extra_hosts`), detection of stale
  files, and new containers for the dependent services. The built-in DNS of the runtime is not possible
  without an administrator step (APPLE_CONTAINER.md §4). The `dns` mode came later (D8)
- [x] Environment and `env_file` through a short-lived env file (D15, APPLE_CONTAINER.md §8); `env_file` and
  `label_file` only in the project directory
- [x] Integration tests (`make integration`): PostgreSQL with a migration and persistence after `down`
  and `up`, NATS, PostgreSQL + Redis + application with health checks, failure of a dependency, ports,
  name resolution after a restart
- [x] The open runtime questions of this milestone, with tests (APPLE_CONTAINER.md)

## ✅ Milestone 5: Developer experience

- [x] `logs` (a service prefix on each line, `-f`, `-n`, colors on a terminal), `exec` (`-T`, `-u`,
  `-w`, `-e` through an env file, the exit code of the command), `pull`
- [x] `build` and `up --build` (APPLE_CONTAINER.md §6): the T8 checks for the context and the Dockerfile, the
  image digest in the config hash. Build argument values are in argv (SECURITY.md T6)
- [x] Attached `up`: logs until Ctrl-C or until all containers exit; Ctrl-C stops the services
- [x] `start`, `stop` and `restart` in dependency sequence; `start` makes stale dependents again. `down`
  removes dependents first (since the vmnet fix, the stops run at the same time)
- [x] Diagnostics: the last log lines after a failure, `--debug` with secrets hidden, a warning for an
  untested runtime version

## ✅ Milestone 5.1: More Compose settings

- [x] `host.docker.internal`, `host.containers.internal` and `extra_hosts: host-gateway` (the gateway of
  the first network)
- [x] `cpus`, `mem_limit` and `deploy.resources.limits` (the size of the VM)
- [x] `hostname` (through the container name `<hostname>.<project>-<service>-1`)
- [x] `user`, `labels`, `label_file`, `cap_add`, `cap_drop`, `init`, `read_only`, `ulimits`, `platform`
  (also `linux/amd64` through Rosetta), `shm_size`
- [x] `stop_signal` and `stop_grace_period` (labels, so `stop` and `down` use them without the file)
- [x] `secrets` and `configs` (read-only file mounts; values from `environment` or `content` in files
  with HMAC names)
- [x] External secrets from the macOS login keychain, for each project directory; `secret set` and
  `secret rm` (D20)

## ✅ Milestone 6: Security and release

- [x] Full review against SECURITY.md by a second model with a fresh context. All findings with a
  code cause are fixed:
  - `COMPOSE_FILE` in `.env`, `include`, `extends` and `.env` symlinks cannot name files outside the
    project;
  - host paths outside the project need `--allow-outside-mounts`;
  - the sensitive-path check compares file identity (APFS firmlinks, letter case);
  - a `project-id` label for ownership;
  - the canonical project directory;
  - secret files with mode 0600, and state files removed after `down -p` and after a crash;
  - a warning when root does not own the plugin;
  - limits for networks and volumes.
- [x] Fuzz tests (`make fuzz`; `make check` runs their seeds): validators, argv builders, `Redact`,
  runtime JSON, the image tar parser, hosts files, the log prefix, `Escape` and the loader. They found
  two problems: a label key that starts with `-`, and `Redact` with a secret option name
- [x] 42 dangerous fixtures in `testdata/malicious` (48 after `v0.1.1`), and generated cases: each fails before the first
  runtime call
- [x] CI: `make check`, `staticcheck` and `govulncheck` on Linux, the release build on macOS
- [x] Reproducible release build (`GOTOOLCHAIN` from `go.mod`), `SHA256SUMS`, [RELEASE.md](RELEASE.md)
- [x] Documentation: installation, upgrade and removal (README), [docs/SETTINGS.md](docs/SETTINGS.md)
  (generated), [docs/DIFFERENCES.md](docs/DIFFERENCES.md),
  [docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md)
- [x] `ps` shows stale hosts files. `down -p` without a file removes the hosts and secret files

## ✅ v0.1.1: Fixes from more security reviews

- [x] Three more reviews by a second model after `v0.1.0`, and a documentation review. The `include`
  and `extends` check now uses the decode of compose-go, refuses files with more than one YAML
  document and relative paths in nested files, and examines `extends` in `jobs`
- [x] External volumes and networks of another project need `--allow-shared-resources`
- [x] More sensitive paths: parents of sensitive directories (also through `/System/Volumes/Data`),
  `/.vol`, and the data directory of the runtime
- [x] The files of `pre_start` hooks, a symlinked default Compose file, the plugin directories after
  symlinks, and shell characters in the version of the Makefile
- [x] A differential test (outside the repository) recorded each file that compose-go opened in about
  236,000 generated projects: no read outside the project after the check
- [x] Port ranges: a range is one `--publish` value (the runtime permits 64 for each container). A
  count on the raw YAML and a watchdog around the load (1 GiB of heap, 60 s or Ctrl-C) limit the cost
  of large ranges. The port conflict check knows `0.0.0.0`, `::` and IPv4-mapped addresses
- [x] Troubleshooting for a login to a private registry (`container registry login`)

## ✅ v0.2.0: DNS container, more settings, stops at the same time

- [x] After each `up`, the tool removes each secret file that no container mounts, so an old value does
  not stay until `down`
- [x] `discovery: dns`: a CoreDNS container for each project (pinned by digest), one view and one
  hosts file for each network, and a `resolv.conf` that changes in place. A new address of a service or
  of the DNS container makes no container again (DESIGN.md §8)
- [x] `down`, `stop` and the rollback stop the containers at the same time, and `down` deletes only
  after all stops. A restarted container on two networks that stopped after the other containers on
  its networks broke vmnet until a `sudo` repair (APPLE_CONTAINER.md §4)
- [x] Ctrl-C after an attached `up` of all services also stops the DNS container. `up` removes the
  `resolv-…` files that no container mounts
- [x] More settings (a review of docs/SETTINGS.md against the runtime): `dns`, `dns_search` and
  `dns_opt` (hosts mode); `mac_address` for a service and for a network; `build.labels`, `build.tags`,
  and `build.ssh: [default]` with `--allow-ssh-agent` (SECURITY.md T16)
- [x] The platform of the service (`linux/amd64` through Rosetta) for `pull`, the build and the image
  check. Before, they always used `linux/arm64`. `build.platforms` accepts one platform
- [x] docs/NAME_RESOLUTION.md, and a section for the top-level settings in docs/SETTINGS.md

## ✅ v0.2.1: Plugin registration and Homebrew

- [x] `sudo container-compose plugin install` and `plugin uninstall`: the binary registers itself as
  the plugin (D23, SECURITY.md §6). `make install-plugin` uses it. `version` tells when the registered
  plugin is a different binary
- [x] A Homebrew tap: `danieldonoghue/homebrew-tap`. The formula installs the release binary
- [x] CI does not run for a change to Markdown files only

## 🔜 v0.2.2: Signed releases and installer packages

Done:

- [x] Installer packages: `container-compose-unsigned.pkg` from CI and `container-compose-signed.pkg`
  from the maintainer's Mac. They install the binary and register the plugin. No install scripts (D24)
- [x] `make sign-release` signs and notarizes the binary and the package on the maintainer's Mac, and
  only adds `container-compose-signed`, `container-compose-signed.pkg` and `SHA256SUMS-signed`. It
  never replaces a file
- [x] CI writes the release notes from `scripts/release-notes.md`, the `Changelog:` trailers and the
  commit subjects
- [x] `make test-scripts` (part of `make check`) tests the release scripts with fake tools
- [x] CONTRIBUTING.md: the checks, the commit rules and the `Changelog:` trailer
- [x] `tty` and `stdin_open` (`--tty`, `--interactive`). `stdin_open` without `tty` gives a warning
  (APPLE_CONTAINER.md §8)
- [x] `pull_policy`: `missing`, `always`, `never` and `build`. The time-based values give a warning
- [x] `build.secrets` (`--secret id=,src=`). A value goes to the build only as a file (SECURITY.md T6,
  APPLE_CONTAINER.md §6)
- [x] A user review and a security review of these settings, and the fixes
- [x] A code review of all changes since v0.2.1, and a security review of the release workflow, with
  the fixes: `pull_policy` with an image that another service builds; `sign-release` checks all of the
  unsigned package (`build-pkg.sh --verify`), pins `TEAM_ID` and stops on two drafts with the same tag;
  the package modes do not depend on the umask; the notes escape commit text and read the summary only
  from the tag; CI releases only a tag on `master`, one run at a time

To do, in this sequence:

- [ ] Make the Developer ID Installer certificate, and add `INSTALLER_IDENTITY` and `TEAM_ID` to
  `release.env` (RELEASE.md, "One-time setup")
- [ ] Tag `v0.2.2`. Then `make sign-release`: the first real test of the package signature, the
  notarization of the package and the stapled ticket
- [ ] Install `container-compose-signed.pkg` on a Mac. Make sure that `container compose version` and
  `container-compose version` operate, and that root owns the files. The removal steps of the README
  must remove it
- [ ] Publish the release
- [ ] The Homebrew formula uses `container-compose-signed` (`url`, `sha256` from `SHA256SUMS-signed`,
  `bin.install "container-compose-signed" => "container-compose"`). Update the README of the tap

## ⬜ Later

- More settings that the tool could do (from the review of docs/SETTINGS.md): `links`, `post_start`
  and `pre_stop` (with `exec`), `volumes_from`, and labels and `ipam` subnets of networks and volumes.
- Ask Apple for a keychain source for `container build --secret` (an issue in apple/container first).
  Then a keychain secret needs no temporary file.
- When Apple releases macOS 27.3 (not released on 2026-12-05; Apple says that it fixes
  apple/container#2051): test the vmnet trigger again with stops one after the other
  (APPLE_CONTAINER.md §4).
- Go 1.27 (1.27.4 or later), before Go 1.26 gets no more fixes (about February 2027). One change by
  itself, with all checks.
- Release hardening from the review of v0.2.2:
  - Check `.github/workflows` with actionlint in CI (a new tool: a reason in DESIGN.md and a pinned
    version).
  - A separate signing keychain that stays locked while `make build` of the tag runs.
  - A package for Apple silicon only (`productbuild` with `hostArchitectures`), so an Intel Mac cannot
    install it.

## Known limits (now)

- We tested only on macOS 27.2.1 with `container` 1.7.1, on Apple silicon.
- Name resolution: a container resolves only the services in its `depends_on` (also the dependencies of
  those). When a dependency gets a new address, `up` makes the dependent containers again. Between two
  `up` runs, a dependent of a restarted service has a stale hosts file. `ps` shows it as
  `running (stale hosts)`. The `dns` mode does not have this limit.
- vmnet: the parallel stops avoid the failure in APPLE_CONTAINER.md §4 in the tested cases. The fix
  relies on the time when each stop begins. A restarted container that the runtime must kill after its
  time limit, 7 to 14 s after the others stopped, did not cause the failure (two runs). A container
  that ends by itself on its stop signal, but only after the others have stopped, is not tested. On
  an external network, a `down` of another project can stop the last other container on it. Manual
  `container stop` and `container delete` commands can also cause the failure. The repair is in
  docs/TROUBLESHOOTING.md.
- Two `up` runs of one project at the same time are not supported: there is no lock. One run can remove
  a secret or `resolv-…` file that the other run wrote but did not mount yet.
- `dns` mode: names change only at `up`, `start` or `restart`, not after a `container start` outside the
  tool. The DNS container uses about 200 MB. A client on network N can resolve a service that is only
  on another network, if another service with first network N is on that network (DESIGN.md §8).
- The root of a runtime volume has `lost+found`. Programs that need an empty directory fail, for
  example PostgreSQL at its default data path. Use a subdirectory, for example
  `PGDATA=/var/lib/postgresql/data/pgdata` (APPLE_CONTAINER.md §5).
- No restart policies (no daemon), `network_mode`, `privileged`, `devices`, `pid`, `ipc`, `sysctls` and
  some others; external configs; `uid`, `gid` and `mode` of secrets and configs. They give
  findings; `config` shows them.
- The runtime gives whole CPUs (a fractional `cpus` is rounded up) and at least 200 MiB of memory to the
  VM of a container, and it adds one CPU and some memory for itself.
- A `hostname` with dots: only its first label is the hostname.
- A value with a line break in `environment` is not supported (the env file of the runtime has one
  line for each variable).
- `host.docker.internal` is the gateway address of the network of the container. It reaches only a
  service on the Mac that listens on that address (or on all addresses), not one on 127.0.0.1 only.
- A service that depends on a one-shot service waits until the one-shot service completes, also with
  the condition `service_started`.
- `down` with only `-p` (no Compose file) removes the containers in reverse name sequence.
- After a change of `platform` (or `build.platforms`), `up` does not build an existing image again. Use
  `up --build`.
- `additional_contexts` and cache settings are not supported.
  `build.ssh` accepts only `default`, and only with `--allow-ssh-agent`.
  Build argument values are visible in the process list during a build.
- `logs` has no timestamps, and lines that a program writes to stdout and stderr at the same time can
  come in the wrong sequence (a limit of the runtime, APPLE_CONTAINER.md §2).
- The global options (`-f`, `-p`, `--profile` and others) go before the command, as in Docker Compose.
- `include` and `extends` cannot use interpolation in their paths, and their files must be in the
  project directory (SECURITY.md §4a).
- A network or a volume from a version before Milestone 6 has no `project-id` label, because the
  runtime cannot change labels. The tool accepts it. `down` (with `-v` for volumes) and `up` give it the label.
- The tool checks the path of an `env_file` before compose-go reads it, and it reads each Compose file
  for the `include` and `extends` check before the full load. A local process of the same user could
  change a file between the two steps.
- The count of published ports before the load (a maximum of 131,072) also counts services of inactive
  profiles, ranges that a later file removes, and a file that occurs in more than one context. Thus a
  project with many large port ranges can be refused by mistake. The watchdog of the load stops it at
  1 GiB of heap or 60 s.
- With `-p NAME`, `down` and other commands still load a Compose file in the current directory. If that
  file is hostile, the watchdog stops the tool, also for `down -p`. Do the command from another
  directory.
- If the home directory is a symlink to another volume, the directories above its target are not
  sensitive. `--allow-outside-mounts` is necessary to mount them.
- `v0.2.1` and earlier releases have no Developer ID signature. From `v0.2.2`, each release has signed
  files (RELEASE.md).
- The installer package does not do the directory checks of `plugin install`. The Installer makes root
  the owner of `/usr/local/bin` and the directories below `/usr/local/libexec`, also if they exist
  (SECURITY.md §6).
- To register `container compose`, an administrator must do one step, because root owns the plugin
  directory of the runtime.
- If the macOS daemon `InternetSharing` stops to answer, `container network create` does not complete,
  and `up` stops at the time limit of 5 minutes. APPLE_CONTAINER.md §4 tells how to repair it.
