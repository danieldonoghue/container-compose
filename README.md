# container-compose

`container-compose` starts local development stacks from a Compose file on the Apple
[container](https://github.com/apple/container) runtime. You do not need Docker Desktop.

```bash
container compose up -d      # as a plugin of the Apple CLI
container-compose up -d      # standalone
```

**Status:** usable for local development. The latest release is `v0.2.1`, tested with Apple
`container` 1.7.1. See [ROADMAP.md](ROADMAP.md).

> [!NOTE]
> This project was developed with the assistance of [Claude](https://www.anthropic.com/claude)
> (Anthropic), through Claude Code. The maintainer directs the work and examines each change before it
> is pushed. The commits that Claude helped to write have a `Co-Authored-By: Claude` line.

## Features

- **Commands:** up, down, start, stop, restart, ps, logs, exec, build, pull, config, secret, version,
  plugin and completion.
- **Services:** images and builds, environment variables and env files, ports (on 127.0.0.1 if the
  file gives no host IP), volumes and bind mounts, networks, health checks and dependencies.
- **Secrets and configs:** external secrets come from the macOS keychain. Build secrets
  (`build.secrets`) reach the build as files, never in argv.
- **Service discovery:** generated hosts files, or an optional DNS container for each project
  ([docs/NAME_RESOLUTION.md](docs/NAME_RESOLUTION.md)).
- **No silent changes:** if the tool cannot do a Compose setting, it tells you
  ([docs/SETTINGS.md](docs/SETTINGS.md)).

The tool reads Compose files with the reference parser (`compose-go`), but it does **not** replace
Docker Compose. Each container is a VM, and the runtime has no DNS for services, no restart policies
and no health checks. See [docs/DIFFERENCES.md](docs/DIFFERENCES.md).

## Requirements

- A Mac with Apple silicon and macOS 26 or later
- Apple `container` 1.7.1 (the tested version). Do `container system start` one time
- Homebrew, or Go 1.26 or later to build from source

## Installation

### With Homebrew

Trust the formula, then install it. Homebrew loads a formula from a tap that is not official only if
you trust it. The first command trusts only this formula, not the full tap:

```bash
brew trust --formula danieldonoghue/tap/container-compose
```

```bash
brew install danieldonoghue/tap/container-compose
```

Homebrew downloads the release binary and checks its SHA-256 hash. Always use the full name
`danieldonoghue/tap/container-compose`: the official Homebrew tap has a different tool with the name
`container-compose`.

### With the installer package

From `v0.2.2`, each release has `container-compose-signed.pkg`. Download it and open it. It installs
`/usr/local/bin/container-compose` and registers the plugin `container compose` in one step. The
Installer asks for the password of an administrator. The package has no install scripts.

Use Homebrew or the package, not both. Each installs its own copy of the tool.

### From source

```bash
git clone https://github.com/danieldonoghue/container-compose.git
```

```bash
cd container-compose && git checkout v0.2.1
```

```bash
make install
```

`make install` installs `~/.local/bin/container-compose`. You do not need administrator rights. If
`~/.local/bin` is not in your `PATH`, add it. The build is reproducible: your binary has the same hash
as the release binary ([RELEASE.md](RELEASE.md)).

### Use the tool as `container compose` (optional)

Register the tool as a plugin of the Apple CLI. Do this one time:

```bash
sudo "$(command -v container-compose)" plugin install
```

Root owns the plugin directory, so this step needs `sudo`. `sudo` asks for the password of your macOS
user account, and your account must be an administrator account. `command -v` gives the full path of
the tool, because `sudo` can use a different `PATH`. The tool copies itself into
`/usr/local/libexec/container-plugins/compose`. It never starts `sudo` itself.

## Upgrade

1. Upgrade the tool:
   - Homebrew: `brew upgrade danieldonoghue/tap/container-compose`
   - From source: `git fetch --tags`, `git checkout` of the new tag, then `make install`
   - Installer package: open the package of the new release. It also updates the plugin
2. If you use the plugin, do the `plugin install` command again. `container-compose version` tells
   you when the plugin is an old binary.

Running stacks continue to operate. The next `up` makes containers again if their configuration
changed.

## Removal

1. Stop your stacks: do `container-compose down` in each project (add `-v` to remove their volumes).
2. Optional: remove external secrets. In each project, do `container-compose secret rm NAME`.
3. If you use the plugin, remove it:

   ```bash
   sudo "$(command -v container-compose)" plugin uninstall
   ```

4. Remove the tool: `brew uninstall danieldonoghue/tap/container-compose`, or `make uninstall` in the
   source directory. If you used the installer package, remove the binary and the record of the
   package:

   ```bash
   sudo rm /usr/local/bin/container-compose && sudo pkgutil --forget io.github.danieldonoghue.container-compose
   ```
5. Optional: remove the state of the tool (hosts files, secret files, the image check cache and the
   files of the DNS mode):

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
| [CONTRIBUTING.md](CONTRIBUTING.md) | How to make a change: checks, commits and the `Changelog:` line |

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

Read [CONTRIBUTING.md](CONTRIBUTING.md) before you make a change. It tells how to write commits and
the `Changelog:` line for the release notes.

## License

MIT. Refer to [LICENSE](LICENSE).
