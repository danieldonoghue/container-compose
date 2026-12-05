# Security model

In this project, security is more important than the number of supported functions. This document tells
what we protect, from whom, and how. Use it also as the checklist for code review. If a change makes a
rule in this document weaker, write the reason here.

## 1. Assets and trust boundaries

**Assets**

- The files of the user. We must never write a file outside the state directory of the project.
- The secrets of the user: environment values, `.env` files, registry credentials.
- The Mac of the user. No privilege escalation. No change to the networking or DNS of the system. No
  background services.
- The integrity of the tool and of the plugin directory.

**Levels of trust**

| Input | Trust |
|---|---|
| Compose files, `.env` files, and the files that they include or `extends` | **Not trusted.** A developer can start a stack from a repository that they cloned a short time ago |
| Environment variables of the calling shell | Trusted as values. Not trusted as *names* in generated output |
| Output of the `container` CLI (JSON) | Partially trusted. We parse it strictly. We validate the values (IP addresses, names) again before we use them |
| Container images and the programs in them | Not trusted. The runtime isolates them (one VM for each container). We do not |
| The `container` binary | Trusted (signed by Apple, owned by root) |

## 2. Threats and responses

| # | Threat | Response |
|---|---|---|
| T1 | **Path traversal through names.** A service, container, network or volume name such as `../../.ssh/x` causes a write outside the state directory. (The `ProjectHosts.swift` file of an earlier Swift implementation had this type of bug.) | We never use a string from a Compose file as a path component (§3). Files get their names from a hash. All writes go through `os.Root`, which does not let a path go out of its directory |
| T2 | **Symlink attacks** on generated files. For example, a symlink to `~/.zshrc` replaces the state directory or a file in it | We make the state directory with mode `0700` and examine it: the user owns it, it is not a symlink, and the group and others cannot write to it. Writes go through `os.Root` (it does not follow links out of the root). New files use `O_CREAT\|O_EXCL\|O_NOFOLLOW`. Then an atomic rename in the root replaces the file |
| T3 | **Line injection into hosts files**, for example `extra_hosts: ["evil\n1.2.3.4 github.com"]` or dangerous names | We validate hostnames and IP addresses separately (§4). We reject control characters and whitespace. The renderer accepts only validated types, so a raw string cannot get to it |
| T4 | **Injection of arguments or options into `container`**. For example, a service name or an image `--mount=…`, or a value that starts with `-` | We never use a shell. We make argv as a slice from typed specs. Validation makes sure that identifiers cannot start with `-`. Positional arguments that the user can set (image, command) go after the options. We parse and normalise image references |
| T5 | **Shell injection** | We start processes with argv only (§5). We never use `sh -c` on the host. The only shell is the shell that Compose defines *in* a container (`CMD-SHELL` health checks, `command:` strings). It runs in the VM of the container, and it is the documented Compose behavior |
| T6 | **Secrets in logs, errors, `ps` output or debug output** | Environment values go to the runtime in an env file with mode 0600 and a random name. The tool deletes it after `create` (D15). They are not in argv and not in the environment of the `container` process. The runtime stores them, and `container inspect` shows them to the same user (APPLE_CONTAINER.md §8). Thus our output never shows the raw JSON of `list` or `inspect`. `config` hides `environment` values and build argument values, unless you use `--show-secrets`. It shows all other settings as they are. Interpolation can put a shell variable into such a setting, for example `command`. The `config-hash` label is a sha256 that includes the values. The debug log replaces secret values with `***`. **Exception: build arguments.** `container build` takes a value only as `--build-arg KEY=VALUE` in argv; `--build-arg KEY` does not read the environment (APPLE_CONTAINER.md §6). Thus build argument values are in the process list while a build runs. This is weaker than rule 6. The reason: Docker also stores build argument values in the image history, so they were never a place for secrets. A build argument with a secret-like name gives a warning that says so. Use build secrets for secrets. **Build secrets** (`build.secrets`) go to `container build` only as `--secret id=<id>,src=<file>`. A file secret gives its own path. A value from `environment` or the keychain (`external: true`) goes into a file with mode 0600 and a random name in the state directory, and the tool deletes it after the build, also after a failed build. The tool never uses `env=`, which would put the value in the environment of the `container` process. A path with a comma is refused, because a comma separates the fields. The runtime reads the file when the build starts (APPLE_CONTAINER.md §6), so the cleanup of stale files cannot remove it from a running build. If the delete fails, the tool shows a warning. The mounted secret is not in the image (APPLE_CONTAINER.md §6). But a `file:` secret in the build context goes into the image with `COPY . .`, the same as in Docker: exclude it with `.dockerignore`. A Dockerfile that prints the secret puts it in the build output; that is the responsibility of the Dockerfile |
| T7 | **Network exposure that the user did not intend** | A port without a host IP binds to `127.0.0.1` (D9). To bind to `0.0.0.0` or a LAN address, the Compose file must give the host IP. Then `up` shows a warning with the service and the port |
| T8 | **Mounts of sensitive host paths** (`/`, `~`, `~/.ssh`, `/var/run`) from a Compose file that is not trusted | We resolve bind sources (`filepath.EvalSymlinks`) and mount the resolved path. `config` shows it. The same rules apply to a build context and a Dockerfile. We refuse these sources, unless you use `--allow-sensitive-mounts`: `/`, the home directory and each directory above it, paths below `~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.config/gcloud`, `~/.config/gh`, `~/.kube`, `~/.docker`, `~/.netrc`, `~/.password-store`, `~/Library/Keychains`, the state directory of the tool and the data directory of the runtime (`~/Library/Application Support/com.apple.container`, with the volumes of all projects), paths below `/var/run` and below `/.vol` (it names each directory by its inode), and each directory that contains one of them (for example `~/.config`, `~/Library`, `/private/var` or `/System/Volumes/Data`). We refuse each other source outside the project directory, unless you use `--allow-outside-mounts`. The comparison uses the file identity of the path and of each directory above it, not only the string: an APFS firmlink (`/System/Volumes/Data/...`) or other letter case names the same directory with a different string. A source that does not exist gives an error: the tool never makes a host directory for a file that it does not trust |
| T9 | **Deletion of the wrong resources** | A resource is ours only if the name **and** the project label agree. The `project-id` label must also agree: it is a hash of the canonical project directory and the name. Thus a cloned file with the name of another project (`name: myapp`) cannot replace, mount or delete the resources of that project. Two exceptions: `-p NAME` without a Compose file (the user names the project), and a resource from a version before the label. `up` makes such a container again, with the label. **Limit:** the runtime cannot change labels. Thus a network or a volume from an earlier version gets the label only when the tool makes it again, for example after `down` (with `-v` for volumes) and `up`. An `external` volume or network that the tool made for another project (its labels name another project or ID) needs `--allow-shared-resources`: a cloned file must not mount the data of another project or join its network. Without `-v`, `down` never deletes volumes. It never deletes `external` volumes or networks. It shows the resources that it deleted |
| T10 | **A different binary through `$PATH`** | The path of the `container` binary is fixed, or it is an explicit absolute path (D16). We do not use `exec.LookPath` |
| T11 | **A dangerous plugin directory** | See §6 |
| T12 | **Denial of service** from a dangerous file (very large files, deep YAML, millions of services, cycles) | Size limit of 4 MiB for each Compose file and `.env` file. Limit of 256 services, networks and volumes, and of 256 files from `include` and `extends`. compose-go makes an entry for each port of a range, and `extends` can repeat a range. Thus the tool counts the ports on the raw YAML of each file before compose-go reads it (a maximum of 131,072), and a watchdog stops each load that uses more than 1 GiB of heap, takes more than 60 s, or gets Ctrl-C. The count adds a shared YAML node at each use. The heap measure includes objects that the garbage collector did not free yet, so the peak memory of the process is about 1.1 to 1.4 GiB, and a stop can occur from about 500 MiB of live data. A normal project uses less than 100 MiB, also with 256 services. Cycle detection. Each short runtime call has a deadline of 5 minutes. `down`, `stop` and the rollback start one `container stop` process for each container at the same time (up to 257 with the DNS container, APPLE_CONTAINER.md §4). If a process cannot start, the stop fails with a message, and the forced delete removes the container. Calls that stream (`logs -f`, attached `up`, `exec`, `build`) and the keychain prompt have no deadline: they run until they end or until the user stops them with Ctrl-C |
| T13 | **Terminal escape injection** (names or log lines with ANSI sequences) | We validate names. Our messages escape characters that cannot be printed in values from the file or the runtime. We do not change the log output of containers (Docker does the same), because it is the output of the user's own program |
| T14 | **Supply chain** | Few dependencies, pinned in `go.sum`. `govulncheck` in CI. Reproducible builds (`-trimpath`, fixed `-ldflags`, `CGO_ENABLED=0`). `SHA256SUMS` and `SHA256SUMS-signed` for each release. Signing only on the maintainer's Mac (§7). No build provenance attestations (§7). No self-update. No download and execution of scripts |
| T15 | **The DNS container** (`discovery: dns`, DESIGN.md §8) runs an image from a third party, and a dangerous value could change its configuration | The tool runs it only with `discovery: dns`. The image is CoreDNS 1.15.0, pinned by its digest (D8), so a changed tag cannot give another image. It publishes no port, gets no environment and no secret, and mounts only the `dns/` directory of the project read-only. That directory holds only generated files: the Corefile (subnets are parsed prefixes from the runtime, file names are hashes of network names) and hosts files (validated names and addresses, the same rules as T3). A Compose file cannot set the image, the command or the mounts of the DNS container. Limits: on an external network, a container of another project can ask the DNS container for the names and addresses of this project. If the DNS container starts again outside the tool, the `resolv-<h>` files keep its old address until the next `up`, `start` or `restart`. Another container on that network can get that address and answer the DNS queries; on an external network it can be a container of another project |
| T16 | **SSH agent in a build.** `build.ssh: [default]` gives the Dockerfile access to the SSH agent of the user. A hostile Dockerfile in a cloned repository could use the keys to authenticate to other hosts while the build runs | The tool passes `--ssh default` only with the option `--allow-ssh-agent`. Without it, `build.ssh` is an error that names the option. The runtime supports only `default`, so a Compose file cannot give a key path |

## 3. Rules for files

1. **State root:** `~/Library/Application Support/container-compose/` (from `os.UserConfigDir`). We make
   it with mode `0700`. At each start, `Lstat` must show a directory, not a symlink. The current uid must
   own it. The group and others must not have write permission. If one of these conditions is not
   correct, the tool stops with an error.
2. **Project directory:** `projects/<id>/`. `<id>` is the first 32 hex characters of
   `sha256("v1\x00" + canonical project directory + "\x00" + project name)`. No string from a Compose
   file becomes a path component.
3. **Generated files:** their names come from their content or function, for example
   `hosts-<sha256 of content>`. A file name never contains a service name or a container name. The
   relation between a service and its file is only in memory and in labels.
4. **All file operations below the state root use `os.Root`** (Go 1.24 or later). `os.Root` rejects `..`,
   absolute paths and symlinks that go out of the root. To write a file:
   1. Make a temporary file with `O_EXCL|O_NOFOLLOW` and mode `0600`. Hosts files, the files in `dns/`
      and the `resolv-…` files use mode `0644`, because a container reads them. They hold no secret.
   2. Write the content.
   3. Do `fsync`.
   4. Do `Rename` in the root.

   Exception: the `resolv-<hash>` files of the `dns` mode change **in place**, because a rename breaks
   the one-file mount of a running container (APPLE_CONTAINER.md §4). The tool opens them through
   `os.Root` with `O_NOFOLLOW`, accepts only a regular file, writes the new content, then truncates.
   They hold only a `nameserver` line.
5. **Cleanup** deletes only files with our own name pattern. It also uses `os.Root`. A temporary
   `env-` file (an env file or a build secret value), an `image-` tar and a `.tmp-` file that are older
   than one hour are from a process that stopped before its cleanup. The commands that open the state
   directory (`up`, `start`, `restart`, `build`, `down`, and `exec` with `-e`) delete them, in all
   project directories.
6. **Defence in depth:** names never get into paths. But `validate` also rejects `/`, `\`, `..`, NUL and
   control characters in all identifiers. A test makes sure that each path that we make is in the state
   root.

## 4. Input validation

Validation occurs after interpolation and before the plan. All rules are allow-lists.

| Input | Rule |
|---|---|
| Project name | `^[a-z0-9][a-z0-9_-]{0,39}$` |
| Service name | `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`. Compose permits `.`. We reject it, because a dot changes the DNS name in the runtime |
| Container name (derived, or from `container_name`) | Runtime rule `^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`, 63 characters or less, and no `.` |
| Network name (final) | `^[a-z0-9](?:[a-z0-9._-]{0,61}[a-z0-9])?$` |
| Volume name (final) | `^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$` |
| Hostname (`extra_hosts`, aliases) | RFC 1123. Each label: `^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`. Total: 253 characters or less |
| IP address | `net/netip.ParseAddr`, no zone. We write the parsed value to the output, not the input string |
| Environment variable name | `^[A-Za-z_][A-Za-z0-9_]*$`. Values: all bytes except NUL, CR and LF (the env file has one line for each variable, D15) |
| Label key and value (our labels) | Key: the rule for network labels. Value: printable characters, no `=`, 1024 characters or less |
| `dns` | IP addresses (`netip`), 8 or less. The parsed value goes to argv as `--dns=<ip>` |
| `dns_search` | Host names (the hostname rule), 6 or less, as `--dns-search=<name>` |
| `dns_opt` | `^[a-z][a-z0-9-]{0,31}(:[0-9]{1,4})?$` (for example `ndots:2`), 16 or less, as `--dns-option=<opt>` |
| MAC address (`mac_address`) | Six hexadecimal pairs with `:`, unicast, not all zeros. The lowercase form goes into `--network <name>,mac=<mac>`, so no `,` can add an option. Unique on each network |
| Build tags and labels | Tags: the image reference rule, 16 or less. Labels: the rule of service labels |
| Port | 1 to 65535. Protocol `tcp` or `udp`. Host IP through `netip`. Ranges must have the same length |
| Image reference | Letters, digits and `._-/:@` only. It must not start with `-`. 255 characters or less. The runtime parses the full grammar of distribution references; this check only makes the value safe in argv |
| Bind source | Absolute after resolution relative to the project directory. It must exist. The T8 checks apply |
| Path in a container (mount target, `working_dir`) | Absolute and clean (equal to `path.Clean`). No NUL or control characters |
| Durations and sizes | compose-go parses them. They have limits (time limits 1 h or less) |

An error message gives the file, the service and the field. It shows the rejected value escaped
(`strconv.Quote`), never raw.

## 4a. Risks from compose-go

compose-go (D3) parses the Compose files. It makes no network access: we do not register its remote
loaders (git, OCI). It limits the YAML nodes that it visits, and it validates the schema. These risks
stay:

- **`env_file` and `label_file`** can name a file outside the project directory, for example
  `../../.aws/credentials`, or a symlink in a cloned repository that points out. The tool tells
  compose-go not to read these files. It refuses each path that is not in the project directory after
  symlinks are resolved. The tool reads the files itself, after this check. The same check applies to
  the `env_file` and `label_file` of `pre_start` hooks, because compose-go reads them before the
  finding for `pre_start` stops `up`.
- **`secrets` and `configs` with `file:`** get the same rule: the file must be in the project directory
  after symlinks. Values from `environment:` or `content:` go to files in the project state directory.
  Their names are an HMAC of the value with a random key of the project (`hmac-key`, mode 0600), so a
  name does not help to guess a weak secret. `config` never shows these values, and `down` removes the
  files. After each `up`, the tool also removes each of these files that no container mounts, so an old
  value does not stay. If the runtime does not give the mounts of a container, the files stay until
  `down`. A read-only bind mount does not keep the host permissions: a user in the container could
  read a file with mode 0600 (APPLE_CONTAINER.md §5).
- **External secrets** come from the login keychain (D20), with the canonical project directory in the
  service name. A Compose file can only name a secret of its own directory. The value goes into a file
  with an HMAC name, the same as an `environment` secret. `/usr/bin/security` gets only the service and
  the account in argv, never a value.
- **`include` and `extends`** can name a file, a `project_directory` or an `env_file` outside the
  project directory. An `include` also reads the `.env` file of its project directory. Each of these
  could bring values from another project into a container. compose-go reads them with its internal
  loader, so a hook cannot see all final paths. Thus the tool examines the `include` and `extends`
  entries of each file before the full load (`internal/project/references.go`), also in nested files.
  compose-go decodes each file for this check, with `!reset`, `!override` and merge keys, so the check
  sees the values that compose-go uses. The rules:
  - Each path must be in the project directory after symlinks. The tool checks a relative path against
    each directory that compose-go can use as its base.
  - Each of these files must have one YAML document. compose-go applies `include` and `extends` to
    each document, so a later document could hide an entry from the check.
  - The check examines `extends` in `services` and in `jobs`.
  - An include entry can have only the keys `path`, `project_directory` and `env_file`, in lowercase.
    compose-go also accepts other letter case.
  - These settings cannot use interpolation (`$`).
  - In a file from `include`, an include entry cannot have a relative `env_file` or
    `project_directory`. In a file from `extends`, no include path or `extends.file` can be relative.
    In these nested files, compose-go joins such a path with a relative working directory, so the
    result depends on the current directory of the process. Use the first Compose file for these
    settings.
  - Each of these files gets the size limit, to a maximum of 256 files.
- **A panic in compose-go** (for example from a value of the wrong type) gives an error, not a stack
  trace.
- **`.env` files.** The `.env` file that compose-go finds itself must be in its directory after
  symlinks. A `COMPOSE_FILE` in a `.env` file can name only files in the directory of that `.env` file.
  Otherwise a cloned repository could choose the Compose file, and thus the directory, of another
  project (D20). A Compose file that the default search finds must also be in its directory after
  symlinks: a cloned `compose.yaml` can be a symlink to the file of another project. A file from `-f`
  or `--env-file`, or a variable from the shell, is the choice of the user.
- **Interpolation can use each variable of the calling shell,** for example `${AWS_SECRET_ACCESS_KEY}`
  in a `command`. Docker Compose has the same behavior, because the format needs it. A variable name
  that looks like a secret gives a warning.
- **The size limit of 4 MiB applies to each Compose file and `.env` file,** also to the files of
  `include` and `extends`.
- **Its messages can contain parts of the file.** We escape them (T13). Its warnings go through a
  logrus hook into the findings (D19).
- **Its dependencies can be old.** We require newer versions in `go.mod` when `make vuln` finds a
  problem.

## 5. Process execution

- Only `internal/runtime` starts processes (`os/exec`). A test makes sure of this. Each call uses
  `exec.CommandContext`, with two exceptions: interactive `exec` and the keychain calls of
  `secret set` and `secret rm` use `exec.Command`. The terminal sends Ctrl-C to the child, and the
  user stops it. A cancel must not kill it. The test also forbids the `syscall` package, because it
  can start processes. There are two exceptions. `cmd/` uses `syscall` for signal names and for
  `Stat_t` (the owner check of the plugin files). `internal/state/state.go` uses it for `Stat_t` (the owner check of the
  state root) and for `O_NOFOLLOW`. The standard library has no other access to these values. A review
  must examine each new use of `syscall` in these files.
- We make `cmd.Env` explicitly. It is the environment of the caller (`os.Environ()`) and nothing more.
  The values of services and of `exec -e` go into an env file (D15).
- `cmd.Cancel` sends SIGTERM. After 10 s, `cmd.WaitDelay` kills the process. Ctrl-C cancels the root
  context. Then all child processes stop and the rollback starts.
- stdin is attached only for `exec` and for `secret set`. In all other cases, stdin is `/dev/null`.
- We keep the stderr of `container` (maximum 64 KiB) for error messages. It cannot contain environment
  values, because they are not in argv or in the environment of the process (rule 6). The exception is
  a build argument (T6). We escape stderr before it goes to the terminal (T13).

## 6. Plugin installation

The runtime looks for user plugins in `/usr/local/libexec/container-plugins/`. This directory is below a
directory that root owns, and it does not exist after installation (APPLE_CONTAINER.md §1). The rules
are:

- **Normal use never needs `sudo`.** The standalone binary `container-compose` goes into `~/.local/bin`
  or into a directory that the user selects.
- Registration as `container compose` is a **separate, explicit step that occurs one time**. It needs an
  administrator: `sudo container-compose plugin install` (`make install-plugin` does the same). The
  binary copies itself and the manifest (embedded in the binary) into
  `/usr/local/libexec/container-plugins/compose/`. **Root owns them. The modes are 0755 and 0644.**
- The tool **never starts `sudo` itself**. Without root, `plugin install` and `plugin uninstall` stop,
  change nothing, and show the full command. The commands take no arguments and read no Compose file.
  They write only to the fixed plugin directory.
- Before a change, the command examines each directory from `/` to `/usr/local/libexec`, and each
  directory that it makes or uses below it. Each must be a real directory (not a symlink) that root
  owns, and the group and others must not have write permission. Thus only root can change the paths
  while the command operates. It writes each file to a temporary file (`O_EXCL|O_NOFOLLOW`, through
  `os.Root`), sets the owner and the mode, does `fsync`, and renames it. It writes the binary first,
  then the manifest, and it removes temporary files of an earlier install that was stopped. It copies only a 64-bit Mach-O
  file. `plugin uninstall` removes only a real `compose` directory, not the target of a symlink.
- **Limit:** the source is the binary that you start with `sudo`. A Homebrew binary or a binary in
  `~/.local/bin` belongs to you. Each process of your user can replace it before the copy. Each other
  user that can write to the file or to a directory above it can do the same: for example, the group
  `staff` can write to `/opt/homebrew/bin`. `plugin install` shows one note that names each such file or
  directory, also on the way through each symlink, and the command that removes the plugin again.
  Paths that root owns give no note: root can change everything. Register only a binary that you trust. After the copy, root owns the plugin.
- **Limit:** the checks read the mode bits and the owner. They do not read macOS ACLs (`ls -le`), which
  can also give write access.
- We do **not** recommend that the user gets write permission on the plugin directory. Users sometimes
  start `container` with `sudo` (for example `sudo container system dns create`). If the user can write
  to the plugin directory, each process of the user can put code there. A later `sudo container <name>`
  then runs this code as root.
- In plugin mode (we find it from `argv[0]`), the plugin binary examines its own file and each directory
  above it, up to `/`, at the start. It follows each symlink on the way one step at a time, and examines
  the directories of each link target too. The owner of a parent directory can rename and replace the
  directories in it. If root does not own them, or the group or others can write to them, it shows a warning.
- **The installer package** (`container-compose-signed.pkg` or `container-compose-unsigned.pkg`, D24)
  is a second way to register the plugin. The macOS Installer asks for an administrator and copies the
  binary to `/usr/local/bin` and the plugin files to the plugin directory. Root owns them, with the
  same modes as `plugin install`. The package has **no install scripts**, so no code of ours runs as
  root during installation. `scripts/build-pkg.sh` sets the umask to 022 and gives each directory its
  mode, so the modes do not depend on the caller. Then it checks the package that it made: the bill of
  materials (each path, mode, owner and group), the install location, no scripts, no symbolic link,
  and the contents of the two binaries and the manifest. It stops if one is not as expected. It
  removes the extended attributes that it can, and it stops on a quarantine attribute. macOS does not
  permit the removal of `com.apple.provenance`, so the package can carry it for the expected paths.
- **Limit of the package:** the Installer does not do the directory checks of `plugin install`. It also
  sets the owner and the mode of each directory in the payload (`/usr/local/bin`, `/usr/local/libexec`
  and below) to root and 0755, also when the directory exists. Apple's `container` package does the
  same. On a standard Mac, root owns these directories already. The check of plugin mode (below) shows
  a warning if a directory above the plugin is not safe.
- To upgrade, do `plugin install` again. `container-compose version` tells when the registered plugin is
  a different binary. To uninstall, do `sudo container-compose plugin uninstall`. There are no scripts
  after installation.

## 7. Release and supply chain

- Dependencies are pinned in `go.mod` and `go.sum`. Each new dependency needs a reason in DESIGN.md.
- CI runs `go vet`, `staticcheck`, `govulncheck`, the unit tests and the fuzz seed tests.
- Releases use
  `CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -buildvcs=true -ldflags='-s -w -X …version=…'`.
  CI makes a draft release with the unsigned binary, the unsigned package and `SHA256SUMS`.
- **Signing is always a manual step on the maintainer's Mac** (`make sign-release`, RELEASE.md). The
  private keys of the Developer ID certificates and the notary credentials stay in the keychain of that
  Mac. They never go to GitHub, to CI, to a file in the repository or to argv (the notary password is a
  keychain profile). Do not add a signing step to CI.
- Before it signs, the script builds the tag from a fresh clone and stops if the hash of the release
  binary or the line in `SHA256SUMS` is different. It checks the unsigned package with
  `build-pkg.sh --verify` of the tag (all checks of §6), so a package with another plugin binary or
  with install scripts stops the run. The draft must be the only release with the tag, and it must have
  exactly the three files of CI. The script only adds the signed files and `SHA256SUMS-signed`, and it
  never replaces a file (no `--clobber`). After the upload, it checks that the release ID is the same,
  that the release has exactly six files, and that the GitHub digests of the unsigned files did not
  change.
- `TEAM_ID` pins the team: each identity must name it, and the script stops if the signature of the
  binary or of the package has another team. So a certificate of another team in the same keychain
  cannot sign a release.
- The release notes come from commit messages, which contributors write. `release-notes.sh` escapes
  the Markdown and HTML characters, puts each `@name` into a code span (no notification), and warns
  about web addresses. It reads the summary only from the commit of the tag, and only as a regular
  file. The maintainer reads the draft before publishing (RELEASE.md).
- The `release` job runs only for a tag on `master`, one run at a time. It stops if a release with the
  tag exists, and it checks the downloaded files against `SHA256SUMS`. The build job does not use the Go
  cache.
- **Limit:** the signing run executes the `Makefile` and `build-pkg.sh` of the tag on the Mac with the
  keys, while the keychain is open. A malicious commit on `master` can therefore run there. Review each
  commit before the tag.
- RELEASE.md tells each user how to build the binary again and compare it.
- There are no GitHub artifact attestations. An attestation can come only from CI, so it could cover
  only the unsigned files. Users install the signed files, and the Developer ID signature and the
  notarization identify them. An attestation would also give the `release` job two more permissions.
- The binary never connects to the network itself. Only `container` does, for images. The binary never
  updates itself, and it never downloads scripts.

## 8. Report a vulnerability

Report a security problem privately: on GitHub, open the **Security** tab of
`github.com/danieldonoghue/container-compose`, and select **Report a vulnerability**. Do not open a
public issue for a security problem. Give the version (`container-compose version`), the `container`
version, and the steps or the Compose file that shows the problem.

## 9. Security tests

The test suite has dangerous fixtures in `testdata/malicious/`. For each fixture, a test makes sure that
the tool rejects it before a runtime call. (The fake runtime records zero calls.) The fixtures contain:

- `../` and absolute paths in service, container, network and volume names;
- names with `/`, `\`, NUL, newline, tab and ANSI escapes;
- names that start with `-`;
- shell metacharacters (`;`, `|`, `` ` ``, `$()`) in names and image references;
- `extra_hosts` with newlines or incorrect IP addresses;
- environment names with `=` or spaces;
- environment values with a newline or NUL, which the tool refuses;
- values that look like `--flag` or shell syntax, which must go through safely as values;
- a state directory that is a symlink, and symlinks in it;
- bind mounts of sensitive paths and of paths outside the project, also through a symlink;
- `env_file`, secret files, `include`, `extends` and `COMPOSE_FILE` in `.env` that name a file outside
  the project, and a `.env` symlink that points out;
- labels with the prefix of the tool, or a key that starts with `-`;
- dangerous settings (`privileged`, `network_mode: host`, `devices`);
- very large files and dependency cycles.

`internal/cli/malicious_test.go` runs them. It also makes the cases with symlinks and a very large
file. compose-go normalises a hostile project name (`name: "-p"` becomes `p`), so that case is a
test of the loader. The fuzz tests (`make fuzz`; `make check` runs their seeds) cover the validators,
the argv builders, `Redact`, the runtime JSON, the image tar parser, the hosts files, the log prefix,
`Escape` and the loader.
