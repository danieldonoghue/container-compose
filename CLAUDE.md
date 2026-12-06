# CLAUDE.md

These are the standing instructions for work in this repository. Read them first.

## Function of the tool

This Go tool starts local development stacks from a Compose file on the Apple `container` runtime. One
binary operates as `container compose <cmd>` (CLI plugin) and as `container-compose <cmd>`. It is for
local development only. It does not replace Docker Compose.

| Read | When |
|---|---|
| `APPLE_CONTAINER.md` | Before a change that calls the runtime. It tells what `container` can and cannot do, with sources and tests. The open questions are at the end |
| `DESIGN.md` | Before you add a package, a dependency or a command. It gives decisions D1 to D22, the package layout, names, labels and name resolution |
| `SECURITY.md` | Before you change input processing, files, processes, ports, mounts or installation. It gives the rules and the threats |
| `ROADMAP.md` | To find the current milestone, the next work and the known limits |
| `CONTRIBUTING.md` | Before a commit. It gives the commit rules and the `Changelog:` trailer |

## Rules (mandatory)

1. **Security is more important than functions.** If a change makes a rule in SECURITY.md weaker, write
   the reason in SECURITY.md.
2. **Only `internal/runtime` starts processes.** Use `exec.CommandContext` with argv only. Exception:
   interactive calls (`exec`, and `secret set` and `secret rm`) use `exec.Command`, because the user
   stops them with Ctrl-C (SECURITY.md §5). Never use `sh -c` on the host. `internal/archtest` makes
   sure of this.
3. **A string from a Compose file never becomes a path.** Files in the state directory get their names
   from a hash. Write them only through `os.Root`.
4. **Validate each identifier** with `internal/validate` before it goes into argv or a generated file.
   Quote rejected values in error messages (`strconv.Quote`).
5. **Never ignore a Compose setting silently.** Put each setting into one group: supported,
   orchestrator, ignored-harmless or unsupported (finding).
6. **No secrets in argv or logs.** Environment values go to the runtime in an env file (mode 0600,
   random name, deleted after `create`; D15). Never put them in argv or in the environment of the
   `container` process. The debug output hides secrets.
7. **Ports bind to 127.0.0.1**, if the Compose file does not give a host IP.
8. **Never change macOS networking or DNS. No daemons. No `sudo` for normal use.** Only the plugin
   registration (`plugin install` and `plugin uninstall`, also through `make install-plugin`) needs an
   administrator. The tool never starts `sudo` itself. Root owns the plugin files (SECURITY.md §6).
9. **Use only the public `container` CLI.** Do not use XPC or private APIs. Do not read the state files
   of the runtime.
10. **Do not say that the tool is compatible with Docker Compose** in documents, help text or messages.

## Writing and commits

- **Write all explanations and documentation in ASD-STE100 Simplified Technical English.** This rule
  applies to documents, help text, error messages, commit messages and replies. Use short sentences and
  the active voice. Write one instruction in each sentence. Use one word for one meaning.
- **Code comments:** a maximum of two or three lines. Write a comment only if it tells something that the
  code does not show clearly, for example the reason, a runtime fact or a security limit. Do not repeat
  the code.
- **Small commits.** Each commit contains one discrete change. Do not put unrelated changes in one commit.
  One change can include many files. For example, a change of style in all documents is one commit.
- **Changelog trailers.** CI makes the release notes from them. Each commit with a change that a user
  can see gets one or more lines `Changelog: <security|new|fix|behaviour> - <text for users>`. Put
  them in the last paragraph of the message, before `Co-Authored-By:`. Example:
  `Changelog: fix - A restarted service gets its new address in the hosts files of its dependents.`
  A change that users cannot see (tests, CI, development documents) gets none. Compare with the last
  release: a change to a feature that is not released yet gets no `fix` line. Put no empty line
  between the `Changelog:` lines and `Co-Authored-By:`, or Git does not read them as trailers.
  CONTRIBUTING.md and RELEASE.md ("Changelog trailers") have the rules.
- **Do not push without explicit consent.** Get consent for each push. Consent for one push does not
  apply to the next push or to the rest of the session.

## Work procedure

- Do `make check` (gofmt, vet, unit tests) before each commit. It must pass. Unit tests must not need
  the runtime. Use `internal/runtime/fake`.
- Do `make integration` after changes to `internal/runtime` or to the orchestrator. It needs
  `container system start`.
- Do the work one milestone at a time (ROADMAP.md). At the end of a milestone, do these steps:
  1. Make sure that all tests pass.
  2. Examine the code against SECURITY.md.
  3. Update ROADMAP.md (status, known limits) and the status in the README.
  4. Commit.
- Find answers about the runtime with tests, not with assumptions. Write the result in
  APPLE_CONTAINER.md with the mark [run]. Remove the question from the open questions.
- Tests on the runtime:
  - Give all resources a name that starts with `ccprobe-`.
  - Delete them after the test. First do `container delete --force`, then `container network delete`.
    You cannot delete a network while a container uses it, also if the container is stopped.
  - Never change containers, networks or volumes that you did not make.
- A new dependency needs a reason in DESIGN.md and an exact version. If possible, use a version that is
  a minimum of two weeks old.

## Facts that are easy to get wrong

| Item | Value |
|---|---|
| Tested runtime | `container` 1.7.1, Apple commit `a15b460`, macOS 27.2.1, arm64 |
| Go | 1.26.11 (`go.mod`; the `auto` toolchain setting downloads it if the installed Go is older), `CGO_ENABLED=0`, darwin/arm64 only |
| Pinned dependencies | cobra v1.10.2. compose-go/v2 **v2.16.2** (v2.17.0 was 13 days old at the time of selection). logrus v1.10.1 (only to catch compose-go warnings, D19). go.yaml.in/yaml/v4 v4.0.0-rc.4 (only to count YAML documents, D21). Other modules come from compose-go. Tools with `go run`: govulncheck v1.9.0, staticcheck v0.8.2 |
| Module path | `github.com/danieldonoghue/container-compose`. The repository is public |
| Plugin location | `/usr/local/libexec/container-plugins/compose/{config.toml,bin/compose}`. argv[0] is the absolute path of the binary |
| `container` binary | `/usr/local/bin/container`, or an absolute path in `--container-bin`. Never a `$PATH` search |
| Keychain tool | `/usr/bin/security` (fixed path) for external secrets, called from `internal/runtime/keychain.go` (D20) |
| DNS image (dns mode) | `docker.io/coredns/coredns:1.15.0`, pinned by digest in `internal/orchestrate/dns.go` (D8) |
| Label prefix | `dev.container-compose.` (keys: lowercase letters, digits, `.` and `-`; values: no `=`) |
| State directory | `~/Library/Application Support/container-compose/`, mode 0700 |
| Release files (from v0.2.2) | CI: `container-compose`, `container-compose-unsigned.pkg`, `SHA256SUMS`. Maintainer's Mac (`make sign-release`, never CI): `container-compose-signed`, `container-compose-signed.pkg`, `SHA256SUMS-signed` (D24, RELEASE.md) |
| Commit email | `27728290+danieldonoghue@users.noreply.github.com` (set in the repository config). Never the private address |

## Current status

- **Complete:** Milestones 1 to 6. Milestone 6: a review by a second model with fixes (`references.go`
  checks `include`, `extends` and `.env` paths; `--allow-outside-mounts`; identity checks for paths;
  the `project-id` label), fuzz tests (`make fuzz`), `testdata/malicious`, CI in
  `.github/workflows/ci.yml`, a reproducible build, [RELEASE.md](RELEASE.md), and `docs/` (SETTINGS.md
  is generated with `make docs`; `make check` fails if it is not current). compose-go loads the project (`internal/project`, the field tables in
  `fields.go` and `build.go`). `internal/plan` makes the plan. The executor in `internal/orchestrate/up.go`
  handles `depends_on`, one-shot services, health checks (also from the image, `internal/imagehealth`),
  builds, networks, volumes, the env file (D15) and generated hosts files (`hosts.go`). `logs.go` has
  logs, exec, pull, build and attached up. All commands operate; `--debug` logs each runtime call.
- **Released:** `v0.1.0`; `v0.1.1` with the fixes of three more security reviews; `v0.2.0`
  (ROADMAP.md): `discovery: dns` (`dns.go`, a CoreDNS
  container for each project, D8, docs/NAME_RESOLUTION.md); `down`, `stop` and the rollback stop the
  containers at the same time (the vmnet trigger in APPLE_CONTAINER.md §4); removal of unused secret
  and `resolv-…` files; `dns`, `dns_search`, `dns_opt`, `mac_address`, `build.labels`, `build.tags`,
  `build.ssh` (only with `--allow-ssh-agent`, T16); the platform of the service for pull, build and
  the image check (`linux/amd64` through Rosetta); `v0.2.1`: `plugin install` and `plugin uninstall`
  (`internal/plugin`, D23), and the Homebrew tap `danieldonoghue/homebrew-tap` (update it after each
  release, RELEASE.md step 7); `v0.2.2`: signed and notarized files from `make sign-release`, the
  installer packages (D24), release notes from `Changelog:` trailers, `tty`, `stdin_open`,
  `pull_policy` and `build.secrets` (D25). The Homebrew formula installs `container-compose-signed`.
- **Next:** the "Later" items of ROADMAP.md.
- Before each commit: `make check`. Also `make lint` after Go changes. A new fuzz failure goes into
  `testdata/fuzz` of its package. A new dangerous case goes into `testdata/malicious`.
- Global options go before the command (`TraverseChildren`), so a command can reuse a short option,
  for example `logs -f`.
- If `network create` does not complete, read the vmnet note in APPLE_CONTAINER.md §4 before you
  restart anything. The repair needs `sudo`, so the user must do it. Do not stop the containers of a
  test one after the other: that can cause the failure.
- The runtime keeps the values of `~/.config/container/config.toml` after the file is deleted
  (APPLE_CONTAINER.md §4). Restore a test change with an explicit empty value, then a restart.

Update this section at the end of each milestone.
