# Apple Container: capabilities and limits

This document gives the facts about the Apple `container` runtime that the design of `container-compose`
uses.

| | |
|---|---|
| Runtime | `container` CLI **1.7.1**, commit `a15b460` (release build) |
| Host | macOS 27.2.1 (26B131), arm64 |
| Source | <https://github.com/apple/container> at `a15b460`. The paths in this document are relative to that tree |
| Date | 2026-11-29, with tests added on 2026-11-30 |

Each finding has one of these marks:

- **[src]**: we read it in the source code or in `docs/`.
- **[run]**: we saw it on the running system.
- **[both]**: we read it and saw it.

The section [Open questions](#open-questions) lists the items that we did not confirm. When the supported
`container` version changes, examine this document again.

---

## 1. CLI plugins

### Discovery [src]

The command `container <word>` can be a built-in command or a plugin. If `<word>` is not a built-in
command, the hidden `DefaultCommand` asks the plugin loader for a plugin with the name `<word>`
(`Sources/ContainerCommands/DefaultCommand.swift:36-101`).

The loader (`Sources/Services/ContainerAPIService/Client/Utility+PluginLoader.swift`) searches these
directories in this sequence:

1. **User plugins:** `<install-root>/libexec/container-plugins`. The loader uses this directory only if it
   exists (`PluginLoader.userPluginsDir`, `Sources/ContainerPlugin/PluginLoader.swift:62-67`).
2. Plugins in an app bundle: `Bundle.main.resourceURL/plugins`.
3. **Built-in plugins:** `<install-root>/libexec/container/plugins`.

The **API server** supplies the install root (`ClientHealthCheck.ping` → `health.installRoot`). The client
environment does not change it. The standard installer uses `/usr/local`. Thus:

| Directory | Owner on this Mac | Exists after installation |
|---|---|---|
| `/usr/local/libexec/container-plugins` | `/usr/local/libexec` is `root:wheel 755` | **No** |
| `/usr/local/libexec/container/plugins` | `root:wheel` | Yes (Apple plugins) |

**Result:** The name is "user plugins", but there is **no plugin directory for each user**. To register a
plugin, an administrator must do one step: make the directory and copy two files into it. You cannot
move the plugin directory into `$HOME`. The variable `CONTAINER_INSTALL_ROOT` changes the install root of
the client only. The loader uses the install root from the API server.

The loader finds plugins only when the system services operate. If they are stopped, the CLI shows
`Plugins are unavailable. Start the container system services` (`DefaultCommand.swift:69-81`).

### Layout and manifest [both]

```
/usr/local/libexec/container-plugins/
└── compose/
    ├── config.toml          # manifest (the loader also reads the old config.json, with a warning)
    └── bin/
        └── compose          # executable; its name MUST be the same as the directory name
```

- The **name of the directory is the name of the plugin** (`PluginFactory.swift:79`). The name must be one
  regular path component (`validatePluginName`, `PluginFactory.swift:33-37`).
- These are the fields of `config.toml` (`Sources/ContainerPlugin/PluginConfig.swift`):

  | Field | Necessary | Function |
  |---|---|---|
  | `abstract` | Yes | One line of help text in `container --help` |
  | `author` | No | Metadata only |
  | `version` | No | Apple manifests have it, but `PluginConfig` does not read it |
  | `servicesConfig` | No | **Do not use it for a CLI plugin.** If it is present, the plugin is a launchd/XPC service plugin and the CLI does not start it as a command (`isCLI == servicesConfig == nil`) |

- An optional `resources/` directory next to `bin/` becomes `Plugin.resourceURL`.
- The loader does not examine the signature, the owner or the permissions of the binary.

This is the smallest manifest for this project:

```toml
abstract = "Run multi-container development stacks from a Compose file"
author = "container-compose"
```

### Start of a plugin [src]

`Plugin.exec` (`Sources/ContainerPlugin/Plugin.swift:102-111`) operates as follows:

- It uses **`execvp` without `fork`**. The plugin **replaces** the `container` process. Thus the exit
  status, stdin, stdout, stderr and the TTY are those of the plugin.
- **argv:** `argv[0]` is the **absolute path of the plugin binary**. `argv[1:]` contains the words after
  the plugin name, without changes. For example, `container compose up -d` gives
  `["/usr/local/libexec/container-plugins/compose/bin/compose", "up", "-d"]`.
- **Environment:** the plugin gets the environment of the user's shell without changes. The CLI adds no
  `CONTAINER_*` variables for a CLI plugin. The CLI sets `CONTAINER_APP_ROOT`, `CONTAINER_INSTALL_ROOT` and
  `CONTAINER_LOG_ROOT` only for service plugins that launchd starts (`PluginLoader.swift:270-290`).
- Before `exec`, the CLI sets SIGINT and SIGTERM back to their default actions
  (`DefaultCommand.swift:97-107`). Thus the plugin can process signals normally.
- `container` uses the hidden option `--debug` itself. The plugin sees `CONTAINER_DEBUG` only if the user
  set it in the environment.
- A plugin cannot replace a built-in command such as `run` or `build`. The commands `build`, `builder` and
  `cluster` are plugins in the built-in directory. The loader searches that directory *after* the user
  directory. Do not use these names.
- `container --help` shows CLI plugins below `OTHER SUBCOMMANDS:` (`PluginLoader.alterCLIHelpText`).

**Result:** One Go binary can operate as `container compose …` and as `container-compose …`. The binary
must know how the user started it only to show the correct name in the help text.

---

## 2. Lifecycle commands [both]

| Command | Notes |
|---|---|
| `run` / `create` | `create` makes a stopped container. `run -d` shows the ID |
| `start` | Detached by default. With `-a` or `-i`, it attaches and **gives the exit code of the process**. It fails if the source of a bind mount is not there |
| `stop` | `-s` signal (default SIGTERM), `-t` seconds (default 5), `--all`. If the process ignores the signal, the runtime kills it after `-t` seconds (see below) |
| `kill` | `-s` (default KILL) |
| `delete` / `rm` | `-f/--force`, `--all` |
| `exec` | `-i -t -d -e -u -w`. **It gives the exit code of the process** [run]. If the executable does not exist, it gives exit code **1** and `failed to find target executable` [run; an earlier note said 127, which is not correct] |
| `logs` | `-f`, `-n N`, `--boot` (boot log of the VM). [run, 2026-11-30] No timestamps. The runtime reads stdout and stderr separately, so the sequence of fast output is lost: lines written at the same time came as all stdout lines, then all stderr lines. With 10 ms between lines the sequence was almost correct, and with 1 s it was correct, also with `-f`. The tool cannot correct it later (apple/container#1592 and #1752 ask for timestamps). [run] `logs -f` does **not** end when the container exits: it still waited 20 s after the exit |
| `list` / `ls` | `-a`, `-q`, `--format json\|yaml\|toml\|table`. **No filters** |
| `inspect` | A JSON array. Each object is the same as in `list --format json` |
| `stats`, `export`, `commit`, `cp`, `prune` | This project does not use them now |

**These functions are not available:** `wait`, restart policies (`--restart`), health checks,
`--add-host`, `--hostname`, label filters on `list` commands, and a project concept.

Each container is a small VM. By default, a container gets 4 CPUs and 1 GiB of memory (see
`container system property list`, section `[container]`). The first start of an image can take tens of
seconds. We saw 35 s for the first start of `alpine`. After that, a start took approximately 1 s.

### `stop -t` when the process ignores SIGTERM [run]

Test: two `ccprobe-` containers from `alpine:3.20` on a custom network. One ran `trap "" TERM` and a
loop. The other ran `trap "exit 0" TERM` and a loop. We did `container stop -t 3` on each.

| Process | `stop` exit code | Duration | Exit code of the process (`container system logs`) |
|---|---|---|---|
| Ignores SIGTERM | 0 | 3.4 s | **137** (SIGKILL) |
| Obeys SIGTERM | 0 | 0.7 s | 0 |

Thus the runtime sends SIGKILL after the `-t` time limit, and `stop` completes successfully. The
orchestrator does not need its own kill step. `down` uses `-t 10`, the Compose default.

### `start -a` for one-shot services [run]

Test: a `ccprobe-` container from `alpine:3.20` that runs `echo out-line; echo err-line >&2; exit 3`.

- `container start -a` gives the exit code of the process (3). The output of the process goes to the
  stdout and stderr of the client, separately. A second `start -a` on the same stopped container runs
  the process again and gives the same result.
- The client sends signals to the process. SIGTERM to the client went to the process (its `TERM` trap
  ran), and the client exit code was the exit code of the process (0). SIGINT to the client gave exit
  code 130. **In both cases the container stopped.** Thus an attached run does not continue after its
  client stops. If the user pushes Ctrl-C during `up`, a one-shot service stops too.

### `--entrypoint` [run]

`--entrypoint <executable>` replaces the entrypoint of the image and **also removes its CMD**.
`--entrypoint echo alpine:3.20` printed an empty line, and `--entrypoint echo alpine:3.20 a b` printed
`a b`. Thus the runtime does the same as the Compose specification: the init process gets the words
after the image as arguments. The option takes one executable. Further words of a Compose `entrypoint`
list go before the `command` words.

### A fault of the API server [run, seen one time, 2026-12-01]

During an attached `up` (one `logs -f` stream for each of two containers, and `list` each few seconds):

1. The runtime helper of one container logged `failed to close stdin: … CancellationError()`.
2. 3 s later, the API server logged `route handler threw an error [error=internalError: "failed to
   create xpc fd for 17"] [route=containerLogs]`.
3. 2 s later, `container-apiserver` stopped with `EXC_BREAKPOINT` (`SIGTRAP`) in a Swift task: a trap in
   the code of Apple. The open log streams gave `XPC connection error: Connection interrupted`.
4. launchd started the API server again. All containers had stopped.
5. The next `start` of the DNS container failed: `container expected to be in created state, got:
   running`. `down` (a forced delete) and `up` repaired it.

We did not repeat it. No issue in apple/container has these messages.

### Errors for resources that do not exist [run]

`inspect`, `start`, `stop` and `delete` give exit code 1 and a message that contains `not found`, for
example `notFound: "container with ID x not found"`. The adapter changes these errors into
`runtime.ErrNotFound`.

### Container JSON (`list --format json`, `inspect`) [both]

We use these fields (`ContainerConfiguration.swift`, `RuntimeStatus.swift`, `Attachment.swift`):

```jsonc
{
  "id": "proj-db-1",
  "configuration": {
    "labels": { "k": "v" },
    "image": { "reference": "docker.io/library/postgres:17" },
    "publishedPorts": [{ "hostAddress": "127.0.0.1", "hostPort": 5432, "containerPort": 5432, "proto": "tcp", "count": 1 }],
    "mounts": [{ "source": "/path/on/host", "destination": "/run/secrets/x", "options": ["ro"], "type": { "virtiofs": {} } }],
    "networks": [{ "network": "proj_default", "options": { "hostname": "proj-db-1" } }]
  },
  "status": {
    "state": "running",          // unknown | stopped | running | stopping
    "networks": [{ "network": "proj_default", "ipv4Address": "192.168.65.3/24", "ipv4Gateway": "192.168.65.1" }],
    "startedDate": "2026-11-29T16:46:08Z"
  }
}
```

For a one-file mount (`-v <file>:<path>`), `source` is the path of the file [run].

The status does **not** contain an exit code. To find if a one-shot service completed successfully, we
start it attached (`start -a`, or `run` without `-d`). Then we read the exit status of the process.

---

## 3. Names, IDs and labels [src]

| Item | Rule | Source |
|---|---|---|
| Container name (= ID) | `^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`, 2 to 63 characters, unique. Without `--name`, the ID is a lowercase UUID | `ManagedContainer.swift:45-52` |
| Network name | `^[a-z0-9](?:[a-z0-9._-]{0,61}[a-z0-9])?$` (lowercase) | `NetworkResource.swift:57-60` |
| Volume name | `^[A-Za-z0-9][A-Za-z0-9_.-]*$` | `VolumeConfiguration.swift:138` |
| Network label key | Lowercase letters, digits, `-` and `.` (also `/` in the OCI form). Maximum 128 characters for the key and 4096 for the label | `ResourceLabels.swift:21-60` |
| Container label | `k=v`. The parser splits with `maxSplits: 2`. Thus **it rejects a value that contains `=`** | `Parser.swift:311-328` |

If a container name contains a dot, the runtime uses the full name as its DNS name
(`Utility.swift:285-294`). The hostname of a container is the first DNS label of its ID. Thus the tool
puts a dot in a container name only for `hostname:` (`<hostname>.<project>-<service>-1`, DESIGN.md §6).

**Projects:** The runtime has no project concept. We put labels on resources and filter the JSON output
of `list` ourselves. Our label keys must obey the stricter rule for network labels. Our label values must
not contain `=`.

---

## 4. Networking

### Networks [both]

- `container network create [--internal] [--label] [--option] [--plugin] [--subnet] [--subnet-v6] <name>`.
  User networks are available on macOS 26 or later only.
- `--internal` makes a network for the host only. Containers on it cannot connect to external networks.
  [run: the network has mode `hostOnly`. A `wget` to 1.1.1.1 timed out on it, and operated on a
  normal network. A container on a normal and an internal network got an address on each.]
- Containers on the same network can connect to each other **by IP address**. [run: we sent a ping
  between two containers on a new network.] Different networks are isolated from each other.
- You cannot delete a network while a container uses it, also if the container is stopped. [run: the
  error was `cannot delete subnet … with referring containers`.]
- `--network <name>[,mac=…][,mtu=…][,alias=NAME]…` attaches a container to a network. Published ports go
  to the interface on the **first** network.
- `network delete` of a network that does not exist gives only
  `failed to delete one or more networks: ["<name>"]`. The message does not tell why. Thus the tool
  reads `network list` first. [run]
- Note [run]: on 2026-11-29, `network create` did not complete, and `container stop` failed with
  `VZErrorDomain Code=1 "The virtual machine stopped unexpectedly"`. The cause was the macOS daemon
  `InternetSharing` (launchd `system/com.apple.NetworkSharing`). The vmnet helper asks this daemon for
  each network. The daemon stopped to answer after the log line `VM interface create submitted, waiting
  for mis_vmnet_interface_attached_callback`, while probe containers were deleted. Networks that ran
  before continued to operate. A restart of the container services did not help: then the `default`
  network also did not start. SIP blocks `launchctl kickstart` for this daemon. `sudo killall -9
  InternetSharing` (launchd starts it again on demand), then `container system stop` and `container
  system start`, repaired it. A network that did not complete stays as a record that `network list`
  does not show and `network delete` cannot delete. To remove it, create the network again with the
  same name, then delete it. Each short runtime call of the tool has a time limit for this reason
  (SECURITY.md T12).
- **The trigger of this failure** [run, 2026-11-30, reproduced seven times]: a running container on
  two networks is restarted (`stop`, then `start`), then other containers send traffic to it (in the
  tests, DNS queries to CoreDNS), and at last it is stopped after all other containers on its networks
  have **stopped** (they need not be deleted). Its `stop` fails after 8 to 11 s with
  `VZErrorDomain Code=1 "The virtual machine stopped unexpectedly"`, and the next `network create` does
  not complete. It occurred in the dns mode and in hosts mode (a CoreDNS service with clients). Without
  the restart, or without the traffic after it, or when the other containers still run, nothing failed
  (12 variants). A probable cause is apple/container#2051: the NAT bridge of a network goes away with
  its last attachment, and two networks can share one bridge.
- **What the tool does:** `down`, `stop`, Ctrl-C after an attached `up`, and the rollback start all
  stops at the same time, so each stop begins while the other containers still run. `down` and the
  rollback delete only after all stops. The rollback stops each running container that it started or
  made. With this, the failing scenario (four containers, all on two networks) passed
  two times with `down` and one time with `stop`. A sort cannot help: when all containers are on the
  same two networks, one of them always stops last. An earlier fix that only stopped the DNS container
  first was not sufficient for that case.
- **A late kill does not cause it** [run, two times]: the same four containers, but the restarted CoreDNS
  container has `stop_signal: SIGUSR1` (a reload for CoreDNS), so the runtime kills it after 10 s, 7 to
  14 s after the other three stopped. Nothing failed. In each failure, the restarted container ended by
  itself on SIGTERM.
- **Fix in macOS** [src]: on 2026-11-16 a maintainer wrote in apple/container#2051 that the macOS 27.3
  beta fixes the shared-bridge failure. Not tested here (this Mac has 27.2.1). The open pull request
  apple/container#2357 fixes it in the vmnet helper. On macOS 27.3, test the trigger above again with
  one-after-the-other stops.

### IP addresses [run]

- The runtime gives the address **when the container starts**. A created container has no address.
- **The address changes at each restart.** We saw `.3` change to `.4` after `stop` and `start`.
- You cannot request a fixed address. `--network <name>,mac=<mac>` gives a fixed MAC address, but the
  IP address still changes at a restart.
- A request for a fixed address is open (apple/container#282). The open pull request
  apple/container#751 adds `--network <name>,ip=<address>`. The maintainers name two problems: another
  container can have the address, and the subnet of the network can change after `system start`. 1.7.1
  does not have this option [src].
- The runtime does not use a free address again soon. On a new network, `.2` and `.3` became `.5` and
  `.6` after `stop` and `start`.

### Name resolution between containers [both]

**By default, there is no name resolution between containers.** On a new installation, `[dns]` is empty
and `container system dns list` is empty. In this condition, `nslookup <other-container>` in a container
gives `NXDOMAIN` [run].

- `/etc/resolv.conf` contains the gateway of the network (`nameserver 192.168.65.1`) [run].
- The runtime makes `/etc/hosts` with only `localhost` and the hostname and IP address of the container
  itself. The source says that the runtime does not support user entries yet. There is no `--add-host`
  (`RuntimeService.swift:279-290`).
- The root user in the container can write to `/etc/hosts` [run].

**Built-in DNS (optional)** [src, run]:

- The API server has a DNS server. On the host, it listens on 127.0.0.1:2053. Containers send their
  queries through the gateway. It resolves `<container-id>.<domain>` **only if** a default domain is set.
  To set it, write `[dns] domain = "test"` in `~/.config/container/config.toml`. Then do
  `container system stop` and `container system start` (`docs/networking.md:11-49`,
  `Utility.swift:283-324`). This is a **user** setting. But the domain alone is not sufficient (see
  the test below).
- For the *Mac* to resolve these names too, an administrator must do
  `sudo container system dns create <domain>`. This command writes `/etc/resolver/<domain>`. That is a
  change to macOS networking, and we must not do it.
- The DNS server **does not limit a query to one network**. It searches all networks
  (`NetworksService.swift:302-328`).
- An `alias=` name must be a fully qualified name with a minimum of two labels. [run: the error was
  `alias "svc-a" must be a fully qualified name with at least 2 labels`.] An alias must be unique on all
  containers. You set it when you create the container, and you cannot change it. The maximum is 32 for
  each network.
- The docs say that bare names do not resolve on custom networks (apple/container#1809). Use the name
  with the domain (`docs/networking.md:93-103`).

**Test of the built-in DNS** [run]. `[dns] domain = "test"` in `~/.config/container/config.toml`, then
`container system stop` and `start`, without `sudo container system dns create`:

- Each container got the hostname `<id>.test.` and the line `domain test` in `/etc/resolv.conf`.
- The DNS server answered **NXDOMAIN** for `<id>.test`, for a fully qualified alias
  (`--network n,alias=svc-a.proj.test`), and for a bare name with `--dns-search proj.test`. This was the
  same on the default network and on a custom network. External names resolved normally.
- The API server watches `/etc/resolver` at its start, and `container system dns list` was empty. Thus
  the server answers only for a domain that `sudo container system dns create <domain>` made. That
  command writes `/etc/resolver/<domain>`, which is a change to macOS networking (CLAUDE.md rule 8).
- **Conclusion:** without an administrator step, the built-in DNS does not resolve container names.
- The configuration persists. The service reads the user file at its start and keeps the values. When
  we deleted the file and restarted, the domain `test` stayed active. A file with an empty `[dns]`
  section, then a restart, removed the domain. After that, we deleted the file again and the value
  stayed empty.
- The old releases (0.1.0 to 0.4.1) had `container system dns default set <domain>`. 1.7.1 does not
  have this command. The old `com.apple.container.defaults` domain can still exist on a Mac; on this
  Mac it had only `network.subnet`.

**Conclusion:** By default, the runtime does **not** resolve Compose service names. `container-compose`
must supply this function (see DESIGN.md §8). The built-in DNS needs an administrator step, so it is
not an option for the tool (the test above). The tool uses a DNS container instead (D8).

### Mount of a generated `/etc/hosts` [run]

| Test | Result |
|---|---|
| `-v <file>:/etc/hosts:ro` (one file) | It operates. The container resolves names from the file (`getent hosts`) |
| Change the file on the host after the start, in the same file | The container **sees** the change within 1 s, also with another size (`getent hosts`). The change is not atomic. (An earlier test said "not seen"; the test on 2026-11-30 with 1.7.1 did not confirm it) |
| Replace the file on the host with an atomic rename | The mount **breaks** (`/etc/hosts: No such file or directory`) |
| `-v <file>:/etc/resolv.conf:ro`, also without `--no-dns` | The mounted file replaces the file of the runtime |
| Change or rename the file while the container is stopped, then `start` | The container sees the new content |
| `--mount type=bind,source=<dir>,…,readonly`, then an atomic rename of a file in the directory | The container **sees** the new content |
| The same directory mount, then a change of the file in the same file | The container sees the new content |
| `inotifyd` on the mounted directory in the container, during the two changes above | It gets **no** events. The inode number, the size and the mtime change, so a program must poll |

Note: the source says that `--mount type=bind` must have a directory as its source
(`Parser.swift:454-583`). One file operates with `-v`. Our integration tests must examine this
behavior, because an update of the runtime can change it.

### A DNS server in a container [run]

We tested a DNS server for each project on a custom network, for the `dns` mode (DESIGN.md §8).

| Test | Result |
|---|---|
| `create --dns <ip> --dns-search <domain>` | `/etc/resolv.conf` has only `nameserver <ip>` and `search <domain>` |
| CoreDNS 1.12.1 with the `hosts` plugin (`reload 2s`, a file in a mounted directory) | Other containers resolve `name` and `name.<domain>`. External names go through `forward . /etc/resolv.conf` |
| A change of the hosts file on the host (atomic rename) | The containers resolve the new address after the reload, with no restart |
| `--memory 64M` | Refused: `minimum memory amount allowed is 200 MiB` |
| Cost of CoreDNS with `--cpus 1 --memory 200M` | Start in 0.9 s. In the VM: 57 MiB and 0.1 % CPU when idle. On the host: 197 MB footprint of the VM process. An idle Alpine VM with 1 GiB used 166 MB |
| CoreDNS 1.15.0 by digest (`coredns/coredns:1.15.0@sha256:…`) | It operates. `list` shows the reference without the tag |
| One `view` with `incidr(client_ip(), '<subnet>')` for each network, the DNS container on two networks | A client on each network gets the address of its own network for the same name. An unknown name gives NXDOMAIN. External names resolve |
| A hosts file with the same size, changed with an atomic rename, `reload 500ms` | The new address after 0.3 s |
| A restart of the DNS container, then an in-place change of the mounted `/etc/resolv.conf` of a running client | The client uses the new address at once. Before the change, its queries failed |

The `--dns` address is fixed when the container is made. The DNS container gets a new address at each
restart (above). A mounted `/etc/resolv.conf` that the tool changes in place avoids this (see "Mount of a
generated `/etc/hosts`").

### DNS options and MAC addresses [run, 2026-11-30]

| Test | Result |
|---|---|
| `--dns a --dns b --dns-search x --dns-search y --dns-option ndots:2 --dns-option timeout:3` | `/etc/resolv.conf` has the two `nameserver` lines, `search x y` and `options ndots:2 timeout:3` |
| `--network default,mac=02:11:22:33:44:55` | The container has this address on `eth0` |
| `mac=zz:11` | Refused: `invalid MAC address format` |
| `mac=01:00:5e:00:00:01` (a multicast address) | Accepted by `create`, but the start fails (`ipLinkSet`). The tool must refuse it |
| Two containers on one network with the same MAC address (`mac=02:42:ac:11:00:77`) | Both start. A `ping` from one to the other gives 100 % packet loss. The tool refuses the same address twice |

### Port publishing [src]

- `-p [host-ip:]host-port:container-port[/tcp|udp]`. Put an IPv6 host address in brackets. A range
  `a-b:c-d` must have the same length on the two sides. **The default host IP is 0.0.0.0** (all
  interfaces).
- `--publish-socket host-path:container-path` publishes a Unix socket.
- [run] The runtime cannot choose a host port. `-p 3000` gives `invalid publish value: 3000`, and host
  port `0` gives `invalid publish host port range: 0`.
- [run] With `-p 127.0.0.1:18081:80`, `lsof` showed the listener of the `container` process only on
  `127.0.0.1:18081`. A connection to the LAN address of the Mac failed. A connection to 127.0.0.1
  reached the process in the container.
- [run] **A container can have a maximum of 64 `--publish` values.** More gives
  `cannot exceed more than 64 port publish descriptors` at `create`. A range is **one** value:
  `-p 127.0.0.1:10000-10099:10000-10099/udp` gave one entry with `"count": 100` in `inspect`. An offset
  is permitted (`10000-10099:20000-20099`). Ranges of different lengths give
  `publish host and container port counts are not equal`. compose-go gives each port of a range
  separately, so the tool combines them into ranges again.
- [run] **Address families:** `0.0.0.0:47001` and `[::1]:47001` in two containers both started, and
  `[::]:47002` and `127.0.0.1:47002` both started too. `lsof` showed `IPv4 *:47001`, `IPv6 [::1]:47001`,
  `IPv6 *:47002` and `IPv4 127.0.0.1:47002`. Thus `0.0.0.0` binds only IPv4 addresses, and `::` binds
  only IPv6 addresses. The port conflict check of the tool uses this rule.

### Connection from a container to the host [src, run]

The docs give only one procedure: `sudo container system dns create host.container.internal --localhost <ip>`
(`docs/host-integration.md:52-88`). This procedure adds packet-filter rules. It is a change to the host
that needs an administrator, so it is out of scope.

Test [run]: a small HTTP server on the Mac, bound to one address at a time, and `wget` in a container.

| Server on the Mac listens on | Container on | Result |
|---|---|---|
| `192.168.64.1` (gateway of `default`) | `default` | Connects |
| the gateway of a custom network | that network | Connects |
| the gateway of an `--internal` network | that network | Connects |
| `192.168.64.1` | a custom network | Time-out (networks are isolated) |
| `127.0.0.1` | `default`, to `192.168.64.1` | Time-out |

- **A container can reach a service on the Mac at the gateway address of its own network**, if the
  service listens on that address (or on all addresses). A service that listens only on 127.0.0.1 is
  not reachable.
- The Mac has an interface with the gateway address (for example `bridge100`). The interface of a new
  network exists only while a container uses the network.
- The gateway address of a network can change when the network is made again. The tool writes
  `host.docker.internal` with the gateway address of the first network of the container into each
  hosts file (DESIGN.md §8).

---

## 5. Volumes and mounts [both]

- `container volume create [--label] [--opt size=…|journal=…] [-s size] <name>` makes a sparse ext4
  image. The default maximum size is 512 GiB. A volume stays until you do `volume delete`.
- `-v src:dst[:opts]`: if the source contains `/` (or is `.` or `..`), it is a **bind mount**. If not, it
  is a **named volume**. `-v /path` without a source makes an anonymous volume with a UUID name. The host
  path must exist.
- `--mount type=bind|virtiofs|volume|tmpfs,source=…,target=…[,readonly]`. `size` and `mode` are for
  tmpfs only.
- If a named volume does not exist, the runtime **makes it automatically**. Thus we always make volumes
  ourselves first, with our labels, and we use only names that we validated.
- `volume delete` does not delete a volume that a container uses, also if the container is stopped.
- `--rm` does not delete anonymous volumes.
- `volume list --format json` operates. The labels are in `.configuration.labels`.
- [run] A read-only bind mount of a single file does not keep the host permissions: the user `nobody`
  in the container read a file with mode 0600 that belongs to the user on the Mac. In the container,
  `ls -l` shows mode 0600 and the owner root, but the read succeeds (tested again in Milestone 6). Thus
  the secret files of the tool have mode 0600.
- [run] **The root of a new volume is not empty:** it has `lost+found` (the volume is an ext4 image).
  A Docker volume starts empty. Programs that need an empty directory fail. Example: PostgreSQL gives
  `initdb: error: directory "/var/lib/postgresql/data" exists but is not empty`. Mount the volume one
  level higher, or use a subdirectory, for example `PGDATA=/var/lib/postgresql/data/pgdata`.
- [run] `-v <dir>:<target>:ro`, `-v <file>:<target>:ro` and `-v <volume>:<target>` operate. A write to a
  read-only bind mount gives `Read-only file system`. Data in a named volume stays after the container
  is deleted.

---

## 6. Images and build [src]

- `container image pull [--platform|--arch|--os] [--scheme] <ref>`. `image list --format json`.
- `container build -t <tag> [-t <tag>…] [-f file] [--build-arg k=v] [--target] [--no-cache] [--pull] [--platform] [-l k=v] [--ssh default] [--secret …] <context>`.
  It uses `Dockerfile`. If there is no `Dockerfile`, it uses `Containerfile`. `build` starts the builder
  VM itself. By default, the builder VM gets 2 CPUs and 2 GiB of memory.
- The default registry domain is `docker.io` (`[registry] domain`). Thus short names such as
  `postgres:17` operate.

### Platforms, labels, tags and SSH in a build [run, 2026-11-30]

| Test | Result |
|---|---|
| `build --platform linux/amd64`, then `run --platform linux/amd64` | The build used Rosetta in the builder (7 s). `uname -m` gave `x86_64` |
| `build -t a -t b` | Two tags on the same image |
| `build -l key=value` | The label is in the image |
| `build --ssh default`, `RUN --mount=type=ssh` | The agent socket is at `/run/buildkit/ssh_agent.0` |
| `build --ssh <other value>` | Refused: `only --ssh default is currently supported` |
| `image save --platform linux/arm64` of an image with only amd64 | Refused: `has no content for platform linux/arm64`. With `--platform linux/amd64` it operates |
| `image save --platform linux/amd64` of `alpine:3.20` from a registry, local only for arm64 | It operates: the runtime gets the amd64 content itself. Only an image that was built here has no other platform |
| `image save` and `image pull` with `--platform linux/arm64/v8` | They operate. The tool gives `linux/arm64` |

---

### Build: context, Dockerfile and arguments [run]

Test: `container build` with the working directory in another place, an absolute context directory, a
Dockerfile outside the context (`-f`), `--build-arg 'WITH_EQ=a=b=c'` and `--build-arg FROM_ENV` (with
`FROM_ENV` set in the environment).

- A context outside the working directory operates. A Dockerfile outside the context operates.
- A `--build-arg` value can contain `=`: the value was `a=b=c`.
- `--build-arg KEY` without a value does **not** take the value from the environment: the value was
  empty. Thus each build argument value is in argv. For secrets, `--secret id=<id>,env=<VAR>` or
  `src=<path>` exists (see the next section).

### Build secrets (`--secret`) [run, 2026-12-05]

Test: `container build --secret id=tok,src=<file>` with a Dockerfile step
`RUN --mount=type=secret,id=tok …`. The step compared the SHA-256 hash of `/run/secrets/tok`, so the
value was only in the file.

- The step reads the value at `/run/secrets/tok`. The next step has no `/run/secrets`.
- `container image save` of the result, all layers unpacked: no file contains the value. The history
  of the image contains each `RUN` line. Thus a value that a Dockerfile writes in a `RUN` line is in the
  image, but a mounted secret is not.
- Without `--secret`, the step fails: `cat: can't open '/run/secrets/tok'`.
- `src=` operates with a path that contains a space. A path with a comma also operated, but the format
  (`id=<key>[,env=<VAR>|,src=<path>]`) does not define it, so the tool refuses a comma.
- `env=<VAR>` takes the value from the environment of the `container` process. The tool does not use
  it (rule 6); it writes a value to a file and gives `src=`.
- **The CLI reads the `src=` file when the build starts**, not at the `RUN` step. Test: a step
  `sleep 15` before the secret step, and the file deleted after about 6 s. The secret step after the
  sleep still got the correct value.

## 7. Health checks [src, run]

The runtime has **no health checks**. The JSON output has no health status. `exec` gives the exit code of
the command. Thus the orchestrator can do a Compose `healthcheck` itself. It runs the test command with
`container exec` at the configured interval, with a time limit for each attempt.

**A `HEALTHCHECK` in the image** [run]. Test: a `ccprobe-` image built with `container build` from
`FROM alpine:3.20` and `HEALTHCHECK --interval=3s … CMD test -f /tmp/ready`.

- `container image inspect` shows the image config (`variants[].config.config`) with `Cmd`, `Env` and
  `WorkingDir`, but **without `Healthcheck`**. The runtime drops this Docker extension of the OCI
  config.
- `container image save -o <file>` writes an OCI tar. Its config blob **has** `config.Healthcheck`
  (`Test: ["CMD-SHELL", "test -f /tmp/ready"]`, the durations in nanoseconds, `Retries`).
- `save -o /dev/stdout` is not usable: the command also writes the image name to stdout, so the output
  is not a valid tar.
- `container build` starts the builder VM (`buildkit`). It continues to run after the build.
- The same test with an image that **Docker** built (Docker 29.9.3, `docker save`, then
  `container image load -i`) gave the same results. Docker showed `Config.Healthcheck`. `container image
  inspect` dropped it. The config blob from `container image save` had it.
- A container from such an image ran normally, but the runtime **did not run the check** and showed no
  health status: `status` had only `networks`, `startedDate` and `state`, and no key with "health".

---

## 8. Process options for Compose services [src]

[run] `--user`, `--cap-drop ALL`, `--init` (PID 1 is `.cz-init`), `--read-only`, `--ulimit
nofile=1024:2048`, `--shm-size 128M` and a label key with capital letters operate.
`--platform linux/amd64` runs an amd64 image through Rosetta (`uname -m` gave `x86_64`).

[run] `--cpus` takes only a whole number (`0.5` is refused). `--memory` needs at least 200 MiB
(`minimum memory amount allowed is 200 MiB`). With `--cpus 2 --memory 512M`, `container list` showed
2 CPUs and 512 MB, but in the VM `nproc` gave 3 and `MemTotal` was about 614 MB: the container JSON has
`resources.cpuOverhead: 1`, so the runtime adds a CPU and some memory for itself.

These options are available: `--entrypoint` (one string), `-w`, `-e KEY=VALUE`, **`-e KEY` (the value
comes from the environment of the process that calls `container`)**, `--env-file`, `-u name|uid[:gid]`,
`--uid`, `--gid`, `-c/--cpus`, `-m/--memory`, `--platform`, `--read-only`, `--tmpfs`, `--cap-add`,
`--cap-drop`, `--ulimit`, `--shm-size`, `--init`, `-i`, `-t`, `--rm`, `--cidfile`, `--dns`, `--dns-search`,
`--dns-option`, `--no-dns`, and `mac=` in `--network` (see §4).

---

### `-e KEY` without a value [run]

Test: `CCPROBE_SECRET='s3cr3t value=with=equals'` in the environment of the calling shell, then
`container run -e CCPROBE_SECRET` and `container create -e CCPROBE_SECRET` with `alpine:3.20`.

- The container gets the value from the environment of the process that calls `container`, also a
  value with spaces and `=`. The value does not appear in argv.
- `create` stores the value. A later `start` gives the same value, also after the variable is removed
  from the calling environment.
- If the variable is not set in the calling environment, it is not set in the container (it is not
  empty).
- **`container inspect` and `list --format json` show the value in clear text**
  (`configuration.initProcess.environment`). Each process of the same user can read it. Thus `-e KEY`
  keeps secrets out of argv and out of `ps` output, but not out of the state of the runtime.

### `--env-file` [run]

Test: an env file with difficult lines, given to `container run --env-file` with `alpine:3.20`.

| Line in the file | Value in the container |
|---|---|
| `B=with spaces  ` | `with spaces  ` (trailing spaces stay) |
| `C=a=b=c` | `a=b=c` (the first `=` separates the key) |
| `D="quoted"` | `"quoted"` (quotes stay) |
| `F=x # not a comment?` | `x # not a comment?` |
| `  G=leading` | `leading` (spaces before the key are removed) |
| `H=` | empty |
| `J=$HOME` | `$HOME` (no expansion) |
| `export I=exp` | Error: `variable 'export I' contains whitespaces` |

Thus the runtime reads each line raw: everything after the first `=` is the value. This is different from
the `.env` format of Compose. A value cannot contain a line break. `create` reads the file and stores the
values: a container started correctly after the tool deleted the file.

### `--tty` and `--interactive` with a detached start [run, 2026-12-05]

Test: `container create` with `python:3.12-alpine` and the command `sh`, then `container start`
(detached, as `up -d` does). Four containers: no option, `--tty`, `--interactive`, and both.

| Options | State after 4 s |
|---|---|
| None | `stopped`: `sh` reads the end of the input and ends |
| `--tty` | `running` |
| `--interactive` | `stopped`. The runtime does not keep the input open after a detached start |
| `--tty --interactive` | `running` |

- `inspect` shows `configuration.initProcess.terminal: true` for a container with `--tty`.
- `logs` operates. With a TTY, a line can end in `\r\n` (the terminal adds `\r`).
- `exec` without `-t` gets no terminal (`tty` gave `not a tty`), also in a container with `--tty`.
- `stop` of a `sh` container with `--tty` took 5 s: `sh` as PID 1 ignores SIGTERM (see §2).
- `start --attach` of a container with `--tty`, with the input `/dev/null` and the output a pipe,
  operated: the output came through, and the container stopped normally.

Thus the tool gives `tty` as `--tty` and `stdin_open` as `--interactive`. `stdin_open` without `tty`
gives a warning, because it does not keep a process such as `sh` running.

## 9. Comparison with the functions that Docker Compose uses

| Docker function | Apple Container 1.7.1 | Effect on container-compose |
|---|---|---|
| Embedded DNS for service names | Not by default. Optional global domain, which needs an administrator step | We supply name resolution: generated hosts files (default), or a CoreDNS container with `discovery: dns` (DESIGN.md §8) |
| Stable IP addresses after a restart | No | Hosts mode: hosts files become stale, and we make the dependent containers again. Dns mode: the names change in the DNS container, with no new container (DESIGN.md §8) |
| `--add-host`, `--hostname` | No | `extra_hosts` goes into the generated hosts file. `hostname` goes into the container name |
| Network aliases | Fully qualified names only, with a domain | `aliases` go into the generated hosts files or the DNS answers |
| Health checks | No | The orchestrator does them with `exec` |
| Restart policies | No | We report each `restart` value other than `no` as not supported |
| Label filters | No | We filter the output of `list --format json` ourselves |
| Exit code in `inspect` | No | We start one-shot services attached |
| `wait` | No | Same as the row above |
| Default port binding | 0.0.0.0 | We use 127.0.0.1 if the file does not give a host IP |
| Shared kernel | No (one VM for each container) | More memory. The first start is slower |
| `network_mode`, `ipc`, `pid`, `devices`, `privileged` | No equivalent | We report them as not supported |
| `secrets`, `configs`, `deploy` resources | No equivalent | Secrets and configs are read-only file mounts. `deploy.resources.limits` becomes `--cpus` and `--memory` |
| Connection to the host (`host.docker.internal`) | Only with a DNS setup that needs an administrator | The hosts file gives the gateway address of the network |

---

## Open questions

No open questions remain. Each answer is in the section of its topic, with the mark [run] or [src].
