# container-compose

`container-compose` starts local development stacks from a Compose file on the Apple
[`container`](https://github.com/apple/container) runtime. You do not need Docker Desktop.

```bash
container compose up -d      # as a plugin of the Apple CLI
container-compose up -d      # standalone
```

> **Status: usable for local development.** Milestones 1 to 6 are complete, and the latest release is
> `v0.2.0`. The tool is tested with `container` 1.7.1 on real projects.
>
> - Commands: `up` (with or without `-d`, `--build`, `--dry-run`), `down`, `start`, `stop`,
>   `restart`, `ps`, `logs`, `exec`, `build`, `pull`, `config`, `secret`, `version` and `completion`.
> - Services can use images or builds, `environment` and `env_file`, ports (127.0.0.1 by default),
>   volumes, bind mounts, networks, health checks (also from the image) and `depends_on`.
> - Services can also use secrets and configs (external secrets come from the macOS keychain),
>   resource limits, `hostname`, `user` and more.
> - Services find each other through generated hosts files, with `host.docker.internal`.
> - Each other Compose setting gives a finding ([docs/SETTINGS.md](docs/SETTINGS.md)).
> - New in `v0.2.0`: an optional DNS container for each project
>   (`x-container-compose: {discovery: dns}`, [docs/NAME_RESOLUTION.md](docs/NAME_RESOLUTION.md)),
>   `dns`, `dns_search`, `dns_opt`, `mac_address`, `build.labels`, `build.tags`, `build.ssh` (with
>   `--allow-ssh-agent`), and `linux/amd64` builds.
>
> See [ROADMAP.md](ROADMAP.md).

The tool reads the Compose file format with the reference parser (`compose-go`). It does **not** replace
Docker Compose. The runtime is different: each container is a VM, and the runtime has no DNS for
services, no restart policies and no health checks. If the tool cannot change a setting into a runtime
option, it tells you. It never ignores a setting silently.

> **Made with AI assistance.** This project was developed with the assistance of
> [Claude](https://www.anthropic.com/claude) (Anthropic), through Claude Code. The maintainer directs
> the work and examines each change before it is pushed. The commits that Claude helped to write have a
> `Co-Authored-By: Claude` line.

## Requirements

- A Mac with Apple silicon and macOS 26 or later
- Apple `container` 1.7.1 (the tested version). Do `container system start` one time
- Homebrew, or Go 1.26 or later to build from source

## Installation

Both methods build the tool from source on your Mac. The release binaries do not have a Developer ID
signature yet.

Only the registration as `container compose` needs `sudo`. `sudo` asks for the password of your macOS
user account. Your account must be an administrator account.

### A. With Homebrew

1. Trust the formula. Homebrew loads a formula from a tap that is not official only if you trust it.
   This command trusts only this formula, not the full tap:

   ```bash
   brew trust --formula danieldonoghue/tap/container-compose
   ```

2. Install the tool. Homebrew also installs Go for the build:

   ```bash
   brew install danieldonoghue/tap/container-compose
   ```

   Homebrew shows the warning `building from source is not supported!`. This is usual for a formula
   that has no prebuilt package (bottle). The build is correct.

3. Optional: register the tool as `container compose`. Do this one time. It needs an administrator,
   because root owns the Apple plugin directory `/usr/local/libexec/container-plugins`. The first
   command can ask for your password. `brew info container-compose` also shows these commands:

   ```bash
   sudo install -d -o root -g wheel -m 0755 /usr/local/libexec/container-plugins/compose/bin
   ```

   ```bash
   sudo install -o root -g wheel -m 0644 "$(brew --prefix)/opt/container-compose/share/container-compose/config.toml" /usr/local/libexec/container-plugins/compose/config.toml
   ```

   ```bash
   sudo install -o root -g wheel -m 0755 "$(brew --prefix)/opt/container-compose/bin/container-compose" /usr/local/libexec/container-plugins/compose/bin/compose
   ```

### B. From source

1. Get the source of a release, and go into its directory:

   ```bash
   git clone https://github.com/danieldonoghue/container-compose.git
   ```

   ```bash
   cd container-compose && git checkout v0.2.0
   ```

2. Install the standalone tool. You do not need administrator rights:

   ```bash
   make install
   ```

   This command installs `~/.local/bin/container-compose`. If `~/.local/bin` is not in your `PATH`,
   add it.

3. Optional: register the tool as `container compose`. Do this one time. It needs an administrator,
   so `sudo` can ask for your password:

   ```bash
   make install-plugin
   ```

The source build is reproducible. To make sure that a binary from a release comes from its tag,
compare the hash of your build with the `SHA256SUMS` of the release ([RELEASE.md](RELEASE.md)).
Homebrew uses its own Go version, so its binary has a different hash.

Use only one of the two methods. If you use both, the first `container-compose` in your `PATH` runs.

### Upgrade

- **Homebrew:** do `brew upgrade container-compose`. If you use the plugin, do the last `sudo install`
  command of step A.3 again.
- **From source:** get the new release (`git fetch --tags` and `git checkout` of the new tag). Then do
  `make install` again, and `make install-plugin` again if you use the plugin.

Running stacks continue to operate. The next `up` makes containers again if their configuration
changed.

### Removal

1. Stop your stacks: do `container-compose down` in each project (add `-v` to remove their volumes).
2. Optional: remove external secrets. In each project, do `container-compose secret rm NAME`. Or, in
   Keychain Access, find the items whose name starts with `container-compose`.
3. Remove the tool. With Homebrew:

   ```bash
   brew uninstall container-compose
   ```

   ```bash
   sudo rm -r /usr/local/libexec/container-plugins/compose
   ```

   From source, in the source directory:

   ```bash
   make uninstall
   ```

   ```bash
   make uninstall-plugin
   ```

4. Optional: remove the state of the tool (hosts files, secret files, the image check cache, the
   HMAC key, and the `dns/` directory and `resolv-…` files of each project):

   ```bash
   rm -r ~/Library/Application\ Support/container-compose
   ```

## Documents

| Document | Contents |
|---|---|
| [docs/SETTINGS.md](docs/SETTINGS.md) | What the tool does with each Compose setting (generated from the code) |
| [docs/DIFFERENCES.md](docs/DIFFERENCES.md) | Differences from Docker Compose |
| [docs/NAME_RESOLUTION.md](docs/NAME_RESOLUTION.md) | How services find each other: `hosts` mode and the optional `dns` mode |
| [docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md) | Known problems and their repairs |
| [APPLE_CONTAINER.md](APPLE_CONTAINER.md) | The functions that the runtime has and does not have (findings, with sources) |
| [DESIGN.md](DESIGN.md) | Architecture and decisions |
| [SECURITY.md](SECURITY.md) | Threat model and rules |
| [ROADMAP.md](ROADMAP.md) | Milestones and known limits |
| [RELEASE.md](RELEASE.md) | How to make a release, and how to rebuild one |

## Development

```bash
make check         # gofmt, go vet, unit tests and fuzz seeds (you do not need the runtime)
make lint          # staticcheck
make vuln          # scan for known vulnerabilities (govulncheck; it needs the network)
make integration   # tests with the container system (it must operate)
make fuzz          # run each fuzz test for FUZZTIME (default 30s)
make docs          # generate docs/SETTINGS.md from the field tables
```

CI runs `check`, `lint` and `vuln` on Linux, and the release build on macOS. The integration tests
need Apple `container`, so they run only on a Mac.

## License

MIT. Refer to [LICENSE](LICENSE).
