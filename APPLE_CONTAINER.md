# Apple Container: capabilities and limitations

Technical findings that the design of `container-compose` is based on.

| | |
|---|---|
| Runtime examined | `container` CLI **1.7.1**, commit `a15b460` (release build) |
| Host | macOS 27.2.1 (26B131), arm64 |
| Source | <https://github.com/apple/container> at `a15b460`; paths below are relative to that tree |
| Date | 2026-11-29 |

Each finding is marked **[src]** (read in the source or `docs/`), **[run]** (observed on the running
system) or **[both]**. Anything not yet confirmed is listed under [Open questions](#open-questions).
Re-check this document when the supported `container` version changes.

---

## 1. CLI plugins

### Discovery [src]

When `container <word>` is not a built-in command, the hidden `DefaultCommand`
(`Sources/ContainerCommands/DefaultCommand.swift:36-101`) asks the plugin loader for a plugin named
`<word>`. The loader (`Sources/Services/ContainerAPIService/Client/Utility+PluginLoader.swift`)
searches these directories **in order**:

1. **User plugins:** `<install-root>/libexec/container-plugins` (used only if the directory exists)
   — `PluginLoader.userPluginsDir`, `Sources/ContainerPlugin/PluginLoader.swift:62-67`.
2. Plugins inside an app bundle (`Bundle.main.resourceURL/plugins`).
3. **Built-in plugins:** `<install-root>/libexec/container/plugins`.

The install root is reported by the **API server** (`ClientHealthCheck.ping` → `health.installRoot`),
not by the client environment. For the standard installer it is `/usr/local`, so:

| Directory | Owner on this Mac | Exists by default |
|---|---|---|
| `/usr/local/libexec/container-plugins` | `/usr/local/libexec` is `root:wheel 755` | **No** |
| `/usr/local/libexec/container/plugins` | `root:wheel` | Yes (Apple's plugins) |

**Consequence:** despite the name "user plugins", there is **no per-user plugin directory**. Registering
a plugin needs one privileged step (create the directory and copy two files). The plugin directory
**cannot** be pointed at `$HOME`. `CONTAINER_INSTALL_ROOT` changes the install root of the client, but
the loader uses the root that the API server reports.

The plugins are loaded only while the system services are running. Otherwise the CLI prints
`Plugins are unavailable. Start the container system services` (`DefaultCommand.swift:69-81`).

### Layout and manifest [both]

```
/usr/local/libexec/container-plugins/
└── compose/
    ├── config.toml          # manifest (legacy config.json is still read, with a warning)
    └── bin/
        └── compose          # executable; MUST have the same name as the directory
```

- The **plugin name is the directory name** (`PluginFactory.swift:79`). It must be a single regular
  path component (`validatePluginName`, `PluginFactory.swift:33-37`).
- `config.toml` fields (`Sources/ContainerPlugin/PluginConfig.swift`):

  | Field | Required | Meaning |
  |---|---|---|
  | `abstract` | yes | One-line help text shown in `container --help` |
  | `author` | no | Metadata only |
  | `version` | no | Present in Apple's manifests but not in `PluginConfig` (ignored) |
  | `servicesConfig` | no | **Leave it out for a CLI plugin.** If present, the plugin is a launchd/XPC service plugin and is *not* dispatched as a CLI command (`isCLI == servicesConfig == nil`) |

- An optional `resources/` directory next to `bin/` is exposed as `Plugin.resourceURL`.
- No signature, ownership or permission check is made on the binary in the loader.

Minimum manifest for this project:

```toml
abstract = "Run multi-container development stacks from a Compose file"
author = "container-compose"
```

### Invocation [src]

`Plugin.exec` (`Sources/ContainerPlugin/Plugin.swift:102-111`):

- Uses **`execvp` with no fork**: the plugin *replaces* the `container` process, so the exit status,
  stdin, stdout, stderr and TTY are the plugin's own.
- **argv:** `argv[0]` is the **absolute path of the plugin binary**. `argv[1:]` are the words after
  the plugin name, unchanged. `container compose up -d` gives
  `["/usr/local/libexec/container-plugins/compose/bin/compose", "up", "-d"]`.
- **Environment:** inherited unchanged from the user's shell. No `CONTAINER_*` variables are added for
  CLI plugins (`CONTAINER_APP_ROOT` / `CONTAINER_INSTALL_ROOT` / `CONTAINER_LOG_ROOT` are set only for
  service plugins loaded by launchd, `PluginLoader.swift:270-290`).
- SIGINT and SIGTERM are reset to their defaults before `exec` (`DefaultCommand.swift:97-107`), so
  the plugin handles signals normally.
- The hidden `--debug` option is consumed by `container` (`DefaultCommand.logOptions`). The plugin sees
  `CONTAINER_DEBUG` only if the user set it in the environment.
- Built-in commands win: a plugin can't shadow `run`, `build`, etc. The built-ins `build`,
  `builder`, `cluster` are themselves plugins in the built-in directory, searched *after* the user directory.
  Do not choose those names.
- CLI plugins are listed under `OTHER SUBCOMMANDS:` in `container --help` (`PluginLoader.alterCLIHelpText`).

**Consequence:** one Go binary can serve both `container compose …` and `container-compose …`; it does
not need to know how it was called except to print the right usage name.

---

## 2. Lifecycle commands [both]

| Command | Notes |
|---|---|
| `run` / `create` | `create` makes a stopped container. `run -d` prints the ID |
| `start` | Detached by default. `-a`/`-i` attach and **return the process's exit code**. Fails if a bind-mount source has gone |
| `stop` | `-s` signal (default SIGTERM), `-t` seconds (default 5), `--all` |
| `kill` | `-s` (default KILL) |
| `delete` / `rm` | `-f/--force`, `--all` |
| `exec` | `-i -t -d -e -u -w`. **Exit code of the process is returned**; 127 if the process could not start |
| `logs` | `-f`, `-n N`, `--boot` (VM boot log) |
| `list` / `ls` | `-a`, `-q`, `--format json\|yaml\|toml\|table`. **No filters** |
| `inspect` | JSON array, same object as `list --format json` |
| `stats`, `export`, `commit`, `cp`, `prune` | Not needed by this project yet |

**Not available:** `wait`, restart policies (`--restart`), health checks, `--add-host`, `--hostname`,
label filters on any `list` command, a `--project` concept.

Each container is a lightweight VM. Default resources are 4 CPUs and 1 GiB (from `container system
property list`, `[container]`). The first start of an image can take tens of seconds (observed: 35 s for
the first `alpine` start, about 1 s afterwards).

### Container JSON (`list --format json`, `inspect`) [both]

The fields we use (`ContainerConfiguration.swift`, `RuntimeStatus.swift`, `Attachment.swift`):

```jsonc
{
  "id": "proj-db-1",
  "configuration": {
    "labels": { "k": "v" },
    "image": { "reference": "docker.io/library/postgres:17" },
    "publishedPorts": [{ "hostAddress": "127.0.0.1", "hostPort": 5432, "containerPort": 5432, "proto": "tcp", "count": 1 }],
    "mounts": [ ... ],
    "networks": [{ "network": "proj_default", "options": { "hostname": "proj-db-1" } }]
  },
  "status": {
    "state": "running",          // unknown | stopped | running | stopping
    "networks": [{ "network": "proj_default", "ipv4Address": "192.168.65.3/24", "ipv4Gateway": "192.168.65.1" }],
    "startedDate": "2026-11-29T16:46:08Z"
  }
}
```

There is **no exit code** in the status. To learn whether a one-shot service succeeded we run it attached
(`start -a` or `run` without `-d`) and read the process's exit status.

---

## 3. Names, IDs and labels [src]

| Item | Rule | Source |
|---|---|---|
| Container name (= ID) | `^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`, 2–63 characters, unique; without `--name` a lowercase UUID | `ManagedContainer.swift:45-52` |
| Network name | `^[a-z0-9](?:[a-z0-9._-]{0,61}[a-z0-9])?$` (lowercase) | `NetworkResource.swift:57-60` |
| Volume name | `^[A-Za-z0-9][A-Za-z0-9_.-]*$` | `VolumeConfiguration.swift:138` |
| Network label key | lowercase letters, digits, `-`, `.` (`/` in OCI form); ≤128; whole label ≤4096 | `ResourceLabels.swift:21-60` |
| Container label | `k=v`; split with `maxSplits: 2`, so **a value containing `=` is rejected** | `Parser.swift:311-328` |

A container name that contains a dot is used as its DNS name as-is (`Utility.swift:285-294`), so we
never put dots in container names. The container's hostname is the first DNS label of its ID.

**Grouping into projects:** there is no project concept. We group resources with labels and filter the
JSON output of `list` ourselves. Label keys used by this project must satisfy the stricter network-label
rule, and values must not contain `=`.

---

## 4. Networking

### Networks [both]

- `container network create [--internal] [--label] [--option] [--plugin] [--subnet] [--subnet-v6] <name>`.
  User-defined networks need macOS 26 or later.
- `--internal` makes a host-only network (no outside access).
- Containers on the same network reach each other **by IP** [run: ping between two containers on a new
  network]. Different networks are isolated from each other.
- A network that still has containers attached (even stopped ones) can't be deleted
  [run: `cannot delete subnet … with referring containers`].
- `--network <name>[,mac=…][,mtu=…][,alias=NAME]…` attaches a container. Published ports forward to
  the **first** network's interface.

### IP addresses [run]

- The address is allocated **when the container starts**, not when it is created (a created container
  has no address).
- **The address changes on every restart** (observed: `.3` → `.4` after `stop`/`start`).
- There is no option to request a fixed address.

### Name resolution between containers [both]

**Default behaviour: there is none.** On a fresh install (`[dns]` empty, `container system dns list`
empty), `nslookup <other-container>` from inside a container returns `NXDOMAIN` [run].

- `/etc/resolv.conf` points at the network gateway (`nameserver 192.168.65.1`) [run].
- `/etc/hosts` is generated with only `localhost` and the container's own hostname and IP. The source
  says user entries are not supported yet, and there is no `--add-host` (`RuntimeService.swift:279-290`).
- `/etc/hosts` inside the container is writable by root [run].

**Built-in DNS (opt-in)** [src, not yet run]:

- The API server runs a DNS server (127.0.0.1:2053 on the host, answered through the gateway) that resolves
  `<container-id>.<domain>` **only if** a default domain is set: `[dns] domain = "test"` in
  `~/.config/container/config.toml`, followed by `container system stop` / `start`
  (`docs/networking.md:11-49`, `Utility.swift:283-324`). This is a **user-level** setting. Making the
  *Mac* resolve those names as well needs `sudo container system dns create <domain>`, which writes
  `/etc/resolver/<domain>` — a change to macOS networking that we must not make.
- Lookups are **not scoped to a network**: the handler searches every network (`NetworksService.swift:302-328`).
- `alias=` names must be fully qualified with at least two labels [run: `alias "svc-a" must be a fully
  qualified name with at least 2 labels`], must be unique across **all** containers, are fixed at
  creation, at most 32 per network.
- Docs note that bare names do not resolve on custom networks (apple/container#1809); use the
  domain-qualified name (`docs/networking.md:93-103`).

**Conclusion:** the runtime does **not** provide Compose-style service-name resolution by default.
`container-compose` must provide it (see DESIGN.md §8). The built-in DNS can be an opt-in mode for users who
have already set a domain.

### Mounting a generated `/etc/hosts` [run]

| Experiment | Result |
|---|---|
| `-v <file>:/etc/hosts:ro` (single file) | Works: the container resolves names from the file (`getent hosts`) |
| Change the file on the host in place after start | **Not seen** in the container (content stays as at start) |
| Replace the file on the host with an atomic rename | The mount **breaks** (`/etc/hosts: No such file or directory`) |
| `--mount type=bind,source=<dir>,…,readonly`, then atomic rename of a file in it | The new content **is** seen |

Note: the source says `--mount type=bind` needs a directory (`Parser.swift:454-583`); a single file
works with `-v`. Our integration tests must keep checking this, because a runtime update could change it.

### Port publishing [src]

- `-p [host-ip:]host-port:container-port[/tcp|udp]`; IPv6 host addresses in brackets; ranges `a-b:c-d`
  of equal length. **The default host IP is 0.0.0.0** (all interfaces).
- `--publish-socket host-path:container-path` for Unix sockets.

### Container → host [src]

Documented only through `sudo container system dns create host.container.internal --localhost <ip>`
(`docs/host-integration.md:52-88`), which adds packet-filter rules. That is a privileged host change and
out of scope. Whether the gateway IP reaches host services is not documented; see open questions.

---

## 5. Volumes and mounts [both]

- `container volume create [--label] [--opt size=…|journal=…] [-s size] <name>`: a sparse ext4 image
  (default maximum 512 GiB). Volumes persist until `volume delete`.
- `-v src:dst[:opts]`: a source with `/` (or `.`, `..`) is a **bind mount**, otherwise a **named
  volume**. `-v /path` alone creates an anonymous volume with a UUID name. The host path must exist.
- `--mount type=bind|virtiofs|volume|tmpfs,source=…,target=…[,readonly]`; `size`/`mode` for tmpfs.
- A named volume that does not exist is **created implicitly** on use — so we always create volumes
  explicitly first, with our labels, and pass names we have validated.
- `volume delete` refuses a volume used by any container (running or stopped).
- `--rm` does not delete anonymous volumes.
- `volume list --format json` works; labels are at `.configuration.labels`.

---

## 6. Images and build [src]

- `container image pull [--platform|--arch|--os] [--scheme] <ref>`; `image list --format json`.
- `container build -t <tag> [-f file] [--build-arg k=v] [--target] [--no-cache] [--pull] [--platform] [-l] <context>`.
  Uses `Dockerfile`, then `Containerfile`. `build` starts the builder VM itself (2 CPUs, 2 GiB by default).
- The default registry domain is `docker.io` (`[registry] domain`), so short names like `postgres:17` work.

---

## 7. Health checks [src]

There is **no native health check** and no health status in the JSON. `exec` returns the exit
code of the command it runs. A Compose `healthcheck` can therefore be carried out by the orchestrator:
it runs the test command with `container exec` at the configured interval, with a timeout per
attempt.

---

## 8. Process options available to Compose services [src]

`--entrypoint` (a single string), `-w`, `-e KEY=VALUE` or **`-e KEY` (inherit the value from the
calling process's environment)**, `--env-file`, `-u name|uid[:gid]`, `--uid`, `--gid`, `-c/--cpus`,
`-m/--memory`, `--platform`, `--read-only`, `--tmpfs`, `--cap-add`, `--cap-drop`, `--ulimit`,
`--shm-size`, `--init`, `-i`, `-t`, `--rm`, `--cidfile`.

---

## 9. Comparison with what Docker Compose relies on

| Docker feature | Apple Container 1.7.1 | Effect on container-compose |
|---|---|---|
| Embedded DNS for service names | None by default; opt-in global domain | We provide name resolution (generated hosts file) |
| Stable IPs across restart | No | Hosts files go stale; dependants are recreated (DESIGN.md §8) |
| `--add-host`, `--hostname` | No | `extra_hosts` goes into the generated hosts file; `hostname` unsupported |
| Network aliases | FQDN only, needs domain | `aliases` only in DNS mode |
| Health checks | No | Done by the orchestrator through `exec` |
| Restart policies | No | `restart` other than `no` is reported as unsupported |
| Label filters | No | Filter `list --format json` ourselves |
| Exit code in inspect | No | Run one-shot services attached |
| `wait` | No | As above |
| Default port binding | 0.0.0.0 | We default to 127.0.0.1 unless a host IP is given |
| Shared kernel | No (one VM per container) | Higher memory use; slower first start |
| `network_mode`, `ipc`, `pid`, `devices`, `privileged`, `secrets`, `configs`, `deploy` | No equivalent | Reported as unsupported |
| Container → host (`host.docker.internal`) | Only via privileged DNS setup | Not provided; documented |

---

## Open questions

To be answered by experiment in the milestone that needs them:

1. Does `-e KEY` (no value) take the value from the calling process environment for `run`/`create`, so
   that secret values never appear in argv? (Milestone 4)
2. With `[dns] domain` set: do `<id>.<domain>` and FQDN aliases resolve between containers on a custom
   network, and does `--dns-search <project>.<domain>` make bare service names work? (Milestone 4)
3. Does `container start -a` of a created container return the exit code reliably for one-shot
   services, and does detaching (closing our side) leave the container running? (Milestone 3/4)
4. Can a container reach a service on the host through its network gateway IP? (Milestone 4)
5. Behaviour of `stop -t` when the process ignores SIGTERM (is it killed after the timeout?). (Milestone 2)
6. Does `container build` accept a build context outside the current directory and `--build-arg`
   values containing `=`? (Milestone 5)
