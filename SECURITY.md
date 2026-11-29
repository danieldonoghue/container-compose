# Security model

Security comes before feature coverage in this project. This document describes what we protect, from
whom, and how. It's also the checklist for code review: a change that weakens one of the rules below needs
a reason written here.

## 1. Assets and trust boundaries

**Assets**

- The user's files: anything outside the project's own state directory must never be written by us.
- The user's secrets: environment values, `.env` files, registry credentials.
- The user's Mac: no privilege escalation, no change to system networking or DNS, no background services.
- The integrity of the tool itself and of the plugin directory.

**Trust levels**

| Input | Trust |
|---|---|
| Compose files, `.env` files, files they include or `extends` | **Untrusted.** A developer may run a stack from a repository they only just cloned |
| Environment variables of the calling shell | Trusted for values, untrusted as *names* used in generated output |
| Output of the `container` CLI (JSON) | Semi-trusted: parsed strictly; values (IPs, names) are validated again before use |
| Container images and what runs in them | Untrusted; isolated by the runtime (one VM per container), not by us |
| The `container` binary | Trusted (Apple-signed, root-owned) |

## 2. Threats and responses

| # | Threat | Response |
|---|---|---|
| T1 | **Path traversal through names.** A service, container, network or volume name such as `../../.ssh/x` makes us write outside the state directory. (The earlier Swift implementation's `ProjectHosts.swift` had this class of bug.) | No Compose-controlled string is ever used as a path component (§3). Files are named by a hash. All writes go through `os.Root`, which refuses to leave its directory |
| T2 | **Symlink attacks** on generated files (state directory or a file in it replaced by a link to `~/.zshrc`) | State directory created `0700` and checked: owned by the user, not a symlink, not group/world-writable. Writes through `os.Root` (no following links out of the root), new files with `O_CREAT\|O_EXCL\|O_NOFOLLOW`, then an atomic rename inside the root |
| T3 | **Line injection into hosts files** (`extra_hosts: ["evil\n1.2.3.4 github.com"]`, hostile names) | Hostnames and IPs validated separately (§4); control characters and whitespace rejected; the renderer only accepts validated types, so a raw string can't reach it |
| T4 | **Argument / option injection into `container`** (a service name or image `--mount=…`, a value starting with `-`) | No shell is ever used. argv is built as a slice from typed specs. Identifiers are validated so they can't start with `-`. Positional arguments that can be user-chosen (image, command) go after the options. Image references are parsed and normalised |
| T5 | **Shell injection** | `exec.CommandContext` with argv only. No `sh -c` on the host. The only shell is the one Compose defines *inside* a container (`CMD-SHELL` health checks, `command:` strings), which runs in the container's VM and is the documented Compose behaviour |
| T6 | **Secret leakage** in logs, errors, `ps` output, debug output | Env values are passed through the child process's environment (`-e KEY`), not argv (D15). The debug log prints argv with values of `-e`, `--build-arg`, and any label or option containing a secret-like key replaced by `***`. `config` output redacts `environment` values unless `--show-secrets` |
| T7 | **Unintended network exposure** | Ports with no host IP are bound to `127.0.0.1` (D9). Binding to `0.0.0.0` or a LAN address needs an explicit host IP in the Compose file, and `up` prints a warning naming the service and port |
| T8 | **Mounting sensitive host paths** (`/`, `~`, `~/.ssh`, `/var/run`) from an untrusted Compose file | Bind sources are resolved (`filepath.EvalSymlinks`) and shown in `config`. Mounting `/`, the home directory itself, or a path under `~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.config/gcloud`, `~/Library/Keychains` is refused unless `--allow-sensitive-mounts`. Relative sources must stay inside the project directory unless they are explicitly absolute |
| T9 | **Deleting the wrong resources** | A resource is ours only if name **and** project label match. `down` never deletes volumes without `-v`, never deletes `external` volumes or networks, and prints what it removed |
| T10 | **Binary hijacking** through `$PATH` | The `container` binary is a fixed absolute path or an explicit absolute override (D16). `exec.LookPath` is not used |
| T11 | **Malicious plugin directory** | See §6 |
| T12 | **Denial of service** from a hostile file (huge files, deep YAML, millions of services, cycles) | Size limit on Compose and `.env` files (4 MiB each); service/network/volume count limits (256); cycle detection; every runtime call has a context deadline |
| T13 | **Terminal escape injection** (names or log lines with ANSI sequences) | Names are validated; our own messages escape non-printable characters in values from the file or runtime. Container log output is passed through unchanged (as Docker does), since it is the user's own program output |
| T14 | **Supply chain** | Few dependencies, pinned in `go.sum`; `govulncheck` in CI; reproducible builds (`-trimpath`, fixed `-ldflags`, `CGO_ENABLED=0`); checksums and build provenance for releases; no self-update; no download-and-run |

## 3. Filesystem rules

1. **State root:** `~/Library/Application Support/container-compose/` (from `os.UserConfigDir`).
   Created `0700`. On every run: `Lstat` must show a directory (not a symlink) owned by the current uid
   with no group/other write bit; otherwise stop with an error.
2. **Project directory:** `projects/<id>/` where `<id>` = first 32 hex characters of
   `sha256("v1\x00" + canonical project directory + "\x00" + project name)`. No Compose string becomes
   a path component.
3. **Generated files:** named by content or purpose, for example `hosts-<sha256 of content>`, never by
   a service or container name. A map from service to file is kept in memory and in labels only.
4. **All file operations under the state root use `os.Root`** (Go 1.24+), which rejects `..`, absolute
   paths and symlinks that leave the root. Writes: create a temporary file with `O_EXCL|O_NOFOLLOW`,
   mode `0600` (hosts files `0644` because the container reads them), write, `fsync`, `Rename` inside the
   root.
5. **Cleanup** deletes only files that match our own naming pattern, again through `os.Root`.
6. **Defence in depth:** even though names never reach paths, `validate` rejects `/`, `\`, `..`, NUL and
   control characters in every identifier, and a test asserts that every path we produce is inside the
   state root.

## 4. Input validation

Run after interpolation, before any planning. All rules are allow-lists.

| Input | Rule |
|---|---|
| Project name | `^[a-z0-9][a-z0-9_-]{0,39}$` |
| Service name | `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$` (Compose allows `.`; we reject it, because dots change DNS meaning in the runtime) |
| Container name (derived or `container_name`) | runtime rule `^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`, ≤ 63, and no `.` |
| Network name (final) | `^[a-z0-9](?:[a-z0-9._-]{0,61}[a-z0-9])?$` |
| Volume name (final) | `^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$` |
| Hostname (`extra_hosts`, aliases) | RFC 1123: labels `^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`, total ≤ 253 |
| IP address | `net/netip.ParseAddr`, no zone; rendered from the parsed value, not the input string |
| Environment variable name | `^[A-Za-z_][A-Za-z0-9_]*$`; values: any bytes except NUL |
| Label key/value (ours) | key: network-label rule; value: printable, no `=`, ≤ 1024 |
| Port | 1–65535; protocol `tcp`/`udp`; host IP via `netip`; ranges of equal length |
| Image reference | parsed with the distribution reference grammar; no leading `-`; ≤ 255 |
| Bind source | absolute after resolution relative to the project directory; must exist; T8 checks |
| Container path (mount target, `working_dir`) | absolute, clean (`path.Clean` equal), no NUL/control characters |
| Durations / sizes | parsed by compose-go; bounded (timeouts ≤ 1 h) |

Errors name the file, the service and the field, and show the rejected value escaped
(`strconv.Quote`), never raw.

## 5. Process execution

- `exec.CommandContext` only, in `internal/runtime` only (enforced by a test).
- `cmd.Env` is built explicitly: the caller's environment plus the service variables needed by `-e KEY`.
  Nothing else is added.
- `cmd.Cancel` sends SIGTERM; `cmd.WaitDelay` (10 s) then kills. Ctrl-C cancels the root context, so all
  children are stopped and rollback runs.
- stdin is attached only for `exec -i` and attached `up`; otherwise `/dev/null`.
- stderr of `container` is captured (bounded to 64 KiB) for error messages, after redaction.

## 6. Plugin installation

The runtime looks for user plugins in `/usr/local/libexec/container-plugins/`, which is under a
root-owned directory and does not exist by default (APPLE_CONTAINER.md §1). Rules:

- **Normal use never needs `sudo`.** The standalone `container-compose` binary installs to
  `~/.local/bin` (or any directory the user chooses).
- Registering as `container compose` is a **separate, explicit, one-time** step that needs an
  administrator, done by `make install-plugin` (or the commands in README). It installs the binary and
  manifest **owned by root, mode 0755/0644**, with `install -o root -g wheel`.
- We do **not** recommend making the plugin directory user-writable. `container` is sometimes run with
  `sudo` (for example `sudo container system dns create`), and a user-writable plugin directory would
  let any process running as the user plant code that a later `sudo container <name>` runs as root.
- The plugin binary checks at start (in plugin mode, detected from `argv[0]`) that its own file and
  directory are not group/world-writable and warns if they are.
- Upgrade = install again; uninstall = remove the `compose` directory. No post-install scripts.

## 7. Release and supply chain

- Dependencies pinned in `go.mod`/`go.sum`; new dependencies need a reason in DESIGN.md.
- CI runs `go vet`, `staticcheck`, `govulncheck`, unit and fuzz-seed tests.
- Releases: `CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -buildvcs=true -ldflags='-s -w -X …version=…'`,
  `SHA256SUMS` next to the binaries, GitHub artifact attestation (SLSA provenance) when published from CI,
  and a note on how to rebuild and compare.
- The binary never contacts the network itself (only `container` does, for images), never updates
  itself, and never downloads scripts.

## 8. Reporting a vulnerability

Until the project has a public home, report security issues privately to the maintainer rather than in a
public issue.

## 9. Security tests

The test suite includes malicious fixtures in `testdata/malicious/` and checks that each is rejected
before any runtime call (the fake runtime records zero calls):

`../` and absolute paths in service, container, network and volume names; names with `/`, `\`, NUL,
newline, tab, ANSI escapes; names starting with `-`; shell metacharacters (`;`, `|`, `` ` ``, `$()`)
in names and image references; `extra_hosts` with newlines or invalid IPs; environment names with `=` or
spaces; malicious values (newlines, NUL, `--flag` lookalikes) passed safely as values; symlinked state
directory and symlinked files inside it; bind mounts of sensitive paths; oversized files and dependency
cycles.
