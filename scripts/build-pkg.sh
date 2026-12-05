#!/bin/bash
# build-pkg.sh: make the installer package from a built binary (DESIGN.md D24, SECURITY.md §6).
# The package installs the binary and registers the plugin. It has no install scripts.
#
# Usage: scripts/build-pkg.sh BINARY OUTPUT.pkg VERSION [INSTALLER_IDENTITY]
#   With INSTALLER_IDENTITY ("Developer ID Installer: Name (TEAMID)"), pkgbuild signs the package.
#   Only scripts/sign-release.sh gives it, on the maintainer's Mac.
set -euo pipefail

die() { echo "build-pkg: $*" >&2; exit 1; }

[[ $# -eq 3 || $# -eq 4 ]] || die "usage: build-pkg.sh BINARY OUTPUT.pkg VERSION [INSTALLER_IDENTITY]"
bin=$1 out=$2 version=${3#v} identity=${4:-}
[[ -f $bin ]] || die "no binary at $bin"
[[ $out == *.pkg ]] || die "the output must end in .pkg"
# The version goes into the package metadata. Only the characters of `git describe`.
[[ $version =~ ^[0-9A-Za-z][0-9A-Za-z.+-]*$ ]] || die "bad version $(printf %q "$version")"

here=$(cd "$(dirname "$0")" && pwd)
manifest=$here/../internal/plugin/config.toml
[[ -f $manifest ]] || die "no plugin manifest at $manifest"

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

# The payload root is /usr/local: the same paths as `plugin install` (internal/plugin).
root=$stage/root
install -d -m 0755 "$root/bin" "$root/libexec/container-plugins/compose/bin"
install -m 0755 "$bin" "$root/bin/container-compose"
install -m 0755 "$bin" "$root/libexec/container-plugins/compose/bin/compose"
install -m 0644 "$manifest" "$root/libexec/container-plugins/compose/config.toml"

args=(--root "$root" --identifier io.github.danieldonoghue.container-compose --version "$version"
	--install-location /usr/local --ownership recommended)
if [[ -n $identity ]]; then
	args+=(--sign "$identity" --timestamp)
fi
pkgbuild --quiet "${args[@]}" "$out"

# Make sure that the package installs only the expected files, with the expected modes.
pkgutil --expand-full "$out" "$stage/x" >/dev/null
got=$(cd "$stage/x/Payload" && find . -print | LC_ALL=C sort)
want=$'.\n./bin\n./bin/container-compose\n./libexec\n./libexec/container-plugins\n./libexec/container-plugins/compose\n./libexec/container-plugins/compose/bin\n./libexec/container-plugins/compose/bin/compose\n./libexec/container-plugins/compose/config.toml'
[[ $got == "$want" ]] || die "unexpected payload:"$'\n'"$got"
[[ ! -e $stage/x/Scripts ]] || die "the package has install scripts"
for f in bin/container-compose libexec/container-plugins/compose/bin/compose; do
	cmp -s "$bin" "$stage/x/Payload/$f" || die "$f in the package is not the given binary"
done
cmp -s "$manifest" "$stage/x/Payload/libexec/container-plugins/compose/config.toml" ||
	die "config.toml in the package is not the manifest"
