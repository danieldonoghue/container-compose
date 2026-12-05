#!/bin/bash
# build-pkg.sh: make the installer package from a built binary (DESIGN.md D24, SECURITY.md §6).
# The package installs the binary and registers the plugin. It has no install scripts.
#
# Usage: scripts/build-pkg.sh BINARY OUTPUT.pkg VERSION [INSTALLER_IDENTITY]
#   With INSTALLER_IDENTITY ("Developer ID Installer: Name (TEAMID)"), pkgbuild signs the package.
#   Only scripts/sign-release.sh gives it, on the maintainer's Mac.
# Usage: scripts/build-pkg.sh --verify PACKAGE BINARY
#   Checks a package that this script made: files, types, modes, owners, metadata and contents.
#   sign-release.sh uses it on the unsigned package of CI.
set -euo pipefail
# The modes of the payload must not depend on the umask of the caller (SECURITY.md §6).
umask 022

die() { echo "build-pkg: $*" >&2; exit 1; }

IDENTIFIER=io.github.danieldonoghue.container-compose
here=$(cd "$(dirname "$0")" && pwd)
manifest=$here/../internal/plugin/config.toml
[[ -f $manifest ]] || die "no plugin manifest at $manifest"

# The exact payload: mode, owner, group and path, as `lsbom -p MUGf` shows them.
WANT_BOM='drwxr-xr-x root wheel .
drwxr-xr-x root wheel ./bin
-rwxr-xr-x root wheel ./bin/container-compose
drwxr-xr-x root wheel ./libexec
drwxr-xr-x root wheel ./libexec/container-plugins
drwxr-xr-x root wheel ./libexec/container-plugins/compose
drwxr-xr-x root wheel ./libexec/container-plugins/compose/bin
-rwxr-xr-x root wheel ./libexec/container-plugins/compose/bin/compose
-rw-r--r-- root wheel ./libexec/container-plugins/compose/config.toml'

# verify PACKAGE BINARY WORKDIR: stops if the package is not exactly the expected package.
verify() {
	local pkg=$1 bin=$2 x=$3/x got paths entry f
	pkgutil --expand-full "$pkg" "$x" >/dev/null || die "cannot expand $pkg"
	[[ ! -e $x/Scripts ]] || die "the package has install scripts"
	[[ -f $x/PackageInfo && -f $x/Bom ]] || die "the package is not a component package"
	grep -q "identifier=\"$IDENTIFIER\"" "$x/PackageInfo" || die "the package has another identifier"
	grep -q 'install-location="/usr/local"' "$x/PackageInfo" || die "the package has another install location"
	grep -q 'relocatable="false"' "$x/PackageInfo" || die "the package is relocatable"
	! grep -q -e '<scripts' -e 'preinstall' -e 'postinstall=' "$x/PackageInfo" || die "PackageInfo names install scripts"

	# The bill of materials is what the installer writes. A "._name" entry carries the extended
	# attributes of "name" (com.apple.provenance cannot be removed); it is permitted only for an
	# expected path.
	paths=$(printf '%s\n' "$WANT_BOM" | awk '{print $4}')
	got=$(lsbom -p MUGf "$x/Bom" | awk '{sub(/[@+.]$/, "", $1); print $1, $2, $3, $4}' | LC_ALL=C sort)
	while read -r entry; do
		f=${entry##* }
		[[ $(basename "$f") == ._* ]] || continue
		grep -qxF -- "$(dirname "$f")/$(basename "$f" | cut -c3-)" <<<"$paths" || die "unexpected entry $f in the package"
	done <<<"$got"
	got=$(grep -v -E '/\._[^/]*$' <<<"$got" || true)
	[[ $got == "$(printf '%s\n' "$WANT_BOM" | LC_ALL=C sort)" ]] ||
		die "the bill of materials is not the expected payload:"$'\n'"$got"

	got=$(cd "$x/Payload" && find . ! -name '._*' -print | LC_ALL=C sort)
	[[ $got == "$(printf '%s\n' "$paths" | LC_ALL=C sort)" ]] || die "unexpected payload:"$'\n'"$got"
	[[ -z $(cd "$x/Payload" && find . -type l) ]] || die "the payload has a symbolic link"
	for f in bin/container-compose libexec/container-plugins/compose/bin/compose; do
		[[ -f $x/Payload/$f ]] && cmp -s "$bin" "$x/Payload/$f" || die "$f in the package is not the given binary"
	done
	f=libexec/container-plugins/compose/config.toml
	[[ -f $x/Payload/$f ]] && cmp -s "$manifest" "$x/Payload/$f" || die "config.toml in the package is not the manifest"
}

if [[ ${1:-} == --verify ]]; then
	[[ $# -eq 3 ]] || die "usage: build-pkg.sh --verify PACKAGE BINARY"
	[[ -f $2 && -f $3 ]] || die "no package at $2 or no binary at $3"
	stage=$(mktemp -d)
	trap 'rm -rf "$stage"' EXIT
	verify "$2" "$3" "$stage"
	exit 0
fi

[[ $# -eq 3 || $# -eq 4 ]] || die "usage: build-pkg.sh BINARY OUTPUT.pkg VERSION [INSTALLER_IDENTITY]"
bin=$1 out=$2 version=${3#v} identity=${4:-}
[[ -f $bin ]] || die "no binary at $bin"
[[ $out == *.pkg ]] || die "the output must end in .pkg"
# The version goes into the package metadata. Only the characters of `git describe`.
[[ $version =~ ^[0-9A-Za-z][0-9A-Za-z.+-]*$ ]] || die "bad version $(printf %q "$version")"

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

# The payload root is /usr/local: the same paths as `plugin install` (internal/plugin). install -d
# sets the mode only on the last directory of a path, so each directory is named.
root=$stage/root
install -d -m 0755 "$root" "$root/bin" "$root/libexec" "$root/libexec/container-plugins" \
	"$root/libexec/container-plugins/compose" "$root/libexec/container-plugins/compose/bin"
install -m 0755 "$bin" "$root/bin/container-compose"
install -m 0755 "$bin" "$root/libexec/container-plugins/compose/bin/compose"
install -m 0644 "$manifest" "$root/libexec/container-plugins/compose/config.toml"
# Remove the extended attributes that can be removed. A quarantine attribute must not go to users.
xattr -cr "$root" 2>/dev/null || true
! xattr -lr "$root" 2>/dev/null | grep -q com.apple.quarantine || die "the payload has a quarantine attribute"

args=(--root "$root" --identifier "$IDENTIFIER" --version "$version"
	--install-location /usr/local --ownership recommended)
if [[ -n $identity ]]; then
	args+=(--sign "$identity" --timestamp)
fi
pkgbuild --quiet "${args[@]}" "$out"

verify "$out" "$bin" "$stage"
