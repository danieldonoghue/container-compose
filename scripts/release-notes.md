{{SUMMARY}}

## Changes since {{PREVIOUS_TAG}}

{{CHANGES}}

## Installation

Use one method. Each method installs its own copy of the tool.

### Installer package

Download `container-compose-signed.pkg` and open it. It installs these files, and root owns them:

- `/usr/local/bin/container-compose`
- the plugin `container compose` in `/usr/local/libexec/container-plugins/compose`

The package has no install scripts.

### Homebrew

```bash
brew trust --formula danieldonoghue/tap/container-compose
```

```bash
brew install danieldonoghue/tap/container-compose
```

The formula installs `container-compose-signed` and checks its SHA-256 hash. To use the tool as
`container compose`, do `sudo "$(command -v container-compose)" plugin install` (README).

### Binary only

Download `container-compose-signed`, rename it to `container-compose`, make it executable
(`chmod 755`), and put it in a directory in your `PATH`.

## Check the download

Both signed files have a Developer ID signature, and Apple notarized them. `SHA256SUMS-signed` has
their hashes:

```bash
shasum -a 256 -c SHA256SUMS-signed --ignore-missing
```

The files without `-signed` and `SHA256SUMS` are the unsigned output of the build. You do not need
them. They let you check that the release comes from the tag: `make build` at the tag `{{TAG}}` gives
the hash of `container-compose` in `SHA256SUMS` (RELEASE.md).

## Tested with

`container` 1.7.1 on macOS 27.2.1, Apple silicon.

ROADMAP.md has the known limits.
