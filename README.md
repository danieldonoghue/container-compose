# container-compose

`container-compose` starts local development stacks from a Compose file on the Apple
[`container`](https://github.com/apple/container) runtime. You do not need Docker Desktop.

```bash
container compose up -d      # as a plugin of the Apple CLI
container-compose up -d      # standalone
```

> **Status: early development (Milestones 1 to 5 are complete).** All commands operate: `up` (with
> or without `-d`, `--build`, `--dry-run`), `down`, `start`, `stop`, `restart`, `ps`, `logs`, `exec`,
> `build`, `pull`, `config` and `version`. Services can use images or builds, environment and
> `env_file`, ports (127.0.0.1 by default), volumes, bind mounts, networks, health checks (also from
> the image), `depends_on`, secrets (also external ones in the macOS keychain) and configs, resource limits, `hostname`, `user` and more, and
> name resolution through generated hosts files (with `host.docker.internal`). Each other Compose
> setting gives a finding. Milestone 6 is the security review and the release. See
> [ROADMAP.md](ROADMAP.md).

The tool reads the Compose file format with the reference parser (`compose-go`). It does **not** replace
Docker Compose. The runtime is different: each container is a VM, and the runtime has no DNS for
services, no restart policies and no health checks. If the tool cannot change a setting into a runtime
option, it tells you. It never ignores a setting silently.

## Requirements

- A Mac with Apple silicon and macOS 26 or later
- Apple `container` 1.7.1 (the tested version). Do `container system start` one time
- Go 1.26, to build the tool

## Installation

To install the standalone tool (you do not need administrator rights):

```bash
make install
```

This command installs `~/.local/bin/container-compose`. If `~/.local/bin` is not in your `PATH`, add it.

To register the tool as `container compose`, do the command below one time. It needs an administrator,
because root owns the Apple plugin directory `/usr/local/libexec/container-plugins`.

```bash
make install-plugin
```

To upgrade, do the same command again. To remove the tool, do `make uninstall` and
`make uninstall-plugin`.

## Documents

| Document | Contents |
|---|---|
| [APPLE_CONTAINER.md](APPLE_CONTAINER.md) | The functions that the runtime has and does not have (findings, with sources) |
| [DESIGN.md](DESIGN.md) | Architecture and decisions |
| [SECURITY.md](SECURITY.md) | Threat model and rules |
| [ROADMAP.md](ROADMAP.md) | Milestones and known limits |

## Development

```bash
make check         # gofmt, go vet, unit tests (you do not need the runtime)
make integration   # tests with the container system (it must operate)
make vuln          # scan for known vulnerabilities (govulncheck; it needs the network)
make fuzz          # run each fuzz test for FUZZTIME (default 30s); check runs only the seeds
```

## License

MIT. Refer to [LICENSE](LICENSE).
