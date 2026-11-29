# CLAUDE.md

Standing instructions for working in this repository. Read this first.

## What this is

A Go tool that runs local development stacks from a Compose file on Apple's `container` runtime. One
binary works as `container compose <cmd>` (CLI plugin) and `container-compose <cmd>`. Local development
only; not a Docker Compose replacement.

| Read | When |
|---|---|
| `APPLE_CONTAINER.md` | Before any change that calls the runtime. What `container` can and can't do, with sources and experiments; open questions at the end |
| `DESIGN.md` | Before adding a package, a dependency or a command. Decisions D1–D16, package layout, naming, labels, discovery |
| `SECURITY.md` | Before touching input handling, files, processes, ports, mounts or installation. Rules and threat list |
| `ROADMAP.md` | To see the current milestone, what is next and the known limitations |

## Rules (non-negotiable)

1. **Security over features.** A change that weakens a rule in SECURITY.md needs the reason written there.
2. **Only `internal/runtime` starts processes.** `exec.CommandContext` with argv only; never `sh -c` on the
   host. `internal/archtest` enforces it.
3. **No Compose-controlled string becomes a path.** Files in the state directory are named by hash and
   written only through `os.Root`.
4. **Validate every identifier** with `internal/validate` before it reaches argv or generated output.
   Quote rejected values in errors (`strconv.Quote`).
5. **Never ignore a Compose setting silently.** Classify it: supported, orchestrator, ignored-harmless or
   unsupported (finding).
6. **No secrets in argv or logs.** Env values go through the child's environment (`-e KEY`); debug output
   is redacted.
7. **Ports bind to 127.0.0.1** unless the Compose file gives a host IP.
8. **Never change macOS networking or DNS, no daemons, no `sudo` for normal use.** Only `make install-plugin`
   needs an administrator; plugin files are root-owned (SECURITY.md §6).
9. **Public `container` CLI only.** No XPC, no private APIs, no reading the runtime's state files.
10. **Don't claim Docker Compose compatibility** in docs, help text or messages.

## How to work

- `make check` (gofmt, vet, unit tests) before every commit; it must pass. Unit tests never need the
  runtime: use `internal/runtime/fake`.
- `make integration` after changes to `internal/runtime` or the orchestrator (needs `container system start`).
- Work milestone by milestone (ROADMAP.md). At the end of a milestone: all tests pass, review against
  SECURITY.md, update ROADMAP.md (status, known limitations) and README status, commit.
- Commit logical steps on the current branch. **Never push**; there is no remote yet.
- Answer runtime questions by experiment, not assumption. Record the result in APPLE_CONTAINER.md (mark
  it [run]) and remove it from the open questions.
- Experiments: name everything `ccprobe-*` and delete it afterwards (`container delete --force`, then
  `container network delete`; a network can't be deleted while any container, even stopped, uses it).
  Never touch containers, networks or volumes you didn't create.
- New dependency: only with a reason in DESIGN.md, an exact version, and preferably at least two weeks old.

## Facts that are easy to get wrong

| Item | Value |
|---|---|
| Tested runtime | `container` 1.7.1, Apple commit `a15b460`, macOS 27.2.1, arm64 |
| Go | 1.26 (`go.mod`), `CGO_ENABLED=0`, darwin/arm64 only |
| Pinned dependencies | cobra v1.10.2; compose-go/v2 **v2.16.2** (v2.17.0 was 13 days old when chosen); added to `go.mod` in Milestone 3 |
| Module path | `container-compose`, a placeholder until the repository has a public home |
| Plugin location | `/usr/local/libexec/container-plugins/compose/{config.toml,bin/compose}`; argv[0] is the binary's absolute path |
| `container` binary | `/usr/local/bin/container`, or an absolute `--container-bin`; never a `$PATH` lookup |
| Label prefix | `dev.container-compose.` (keys: lowercase, digits, `.`, `-`; values: no `=`) |
| State directory | `~/Library/Application Support/container-compose/`, mode 0700 |

## Where things stand

- **Done:** Milestone 1 (research, design docs, skeleton). Commands are registered but return "not
  implemented yet" (exit 2), except `version`.
- **Next:** Milestone 2: `internal/runtime` (interface, argv builder, Apple adapter, JSON fixtures from
  1.7.1), `internal/runtime/fake`, `internal/state`, `ps`, basic `up -d`/`down`, install targets.

Update this section at the end of every milestone.
