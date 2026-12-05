#!/bin/bash
# sign-release.sh: sign and notarize the files of a draft release on the maintainer's Mac (RELEASE.md).
# The private keys and the notary credentials stay in the keychain. Never run this in CI (SECURITY.md §7).
# It only adds files. The unsigned files of CI and SHA256SUMS do not change.
#
# Usage: scripts/sign-release.sh vX.Y.Z        (or: make sign-release TAG=vX.Y.Z)
#        SIGN_DRY_RUN=1 scripts/sign-release.sh vX.Y.Z   (all checks, but no signature and no upload)
#
# Settings, from the environment or from ./release.env (git ignores it; KEY=VALUE lines only):
#   SIGN_IDENTITY       "Developer ID Application: Name (TEAMID)", signs the binary
#   INSTALLER_IDENTITY  "Developer ID Installer: Name (TEAMID)", signs the package
#   NOTARY_PROFILE      a keychain profile from `xcrun notarytool store-credentials`
set -euo pipefail

die() { echo "error: $*" >&2; exit 1; }

TAG=${1:-}
[[ $TAG =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "give a tag such as v1.2.3"
DRY=${SIGN_DRY_RUN:-0}
BIN=container-compose
IDENTIFIER=io.github.danieldonoghue.container-compose
UNSIGNED=("$BIN" "$BIN-unsigned.pkg" SHA256SUMS)
SIGNED=("$BIN-signed" "$BIN-signed.pkg" SHA256SUMS-signed)

# release.env is read as data, not run as a script.
if [[ -f release.env ]]; then
	while IFS='=' read -r key value; do
		value=${value%\"}
		value=${value#\"}
		case $key in
		SIGN_IDENTITY) SIGN_IDENTITY=${SIGN_IDENTITY:-$value} ;;
		INSTALLER_IDENTITY) INSTALLER_IDENTITY=${INSTALLER_IDENTITY:-$value} ;;
		NOTARY_PROFILE) NOTARY_PROFILE=${NOTARY_PROFILE:-$value} ;;
		esac
	done < <(grep -E '^(SIGN_IDENTITY|INSTALLER_IDENTITY|NOTARY_PROFILE)=' release.env)
fi
if [[ $DRY != 1 ]]; then
	[[ -n ${SIGN_IDENTITY:-} ]] || die "set SIGN_IDENTITY (RELEASE.md)"
	[[ -n ${INSTALLER_IDENTITY:-} ]] || die "set INSTALLER_IDENTITY (RELEASE.md)"
	[[ -n ${NOTARY_PROFILE:-} ]] || die "set NOTARY_PROFILE (RELEASE.md)"
fi

for tool in gh git make shasum codesign ditto xcrun pkgbuild pkgutil; do
	command -v "$tool" >/dev/null || die "$tool is not installed"
done

sha() { shasum -a 256 "$1" | awk '{print $1}'; }
# Prints "name sha256:hex" for each file of the release.
assets() { gh release view "$TAG" --repo "$REPO" --json assets --jq '.assets[] | "\(.name) \(.digest)"'; }
digest_of() { awk -v n="$1" '$1 == n {print $2}' "$2"; }

REPO=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
draft=$(gh release view "$TAG" --repo "$REPO" --json isDraft --jq .isDraft) || die "no release $TAG"
if [[ $draft != true && $DRY != 1 ]]; then
	die "release $TAG is published; sign only a draft"
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

assets >"$work/before"
for f in "${UNSIGNED[@]}"; do
	[[ $(digest_of "$f" "$work/before") == sha256:* ]] || die "the release has no $f with a digest"
done
for f in "${SIGNED[@]}"; do
	[[ -z $(digest_of "$f" "$work/before") ]] || die "the release has $f already; this script never replaces a file"
done

echo "== Build $TAG from a fresh clone"
git clone --quiet "$(git remote get-url origin)" "$work/src"
git -C "$work/src" -c advice.detachedHead=false checkout --quiet "refs/tags/$TAG"
make -C "$work/src" build >/dev/null
local_hash=$(sha "$work/src/dist/$BIN")

echo "== Download the files of CI"
mkdir "$work/rel"
gh release download "$TAG" --repo "$REPO" --pattern "$BIN" --pattern "$BIN-unsigned.pkg" --pattern SHA256SUMS --dir "$work/rel"
for f in "${UNSIGNED[@]}"; do
	[[ sha256:$(sha "$work/rel/$f") == "$(digest_of "$f" "$work/before")" ]] || die "the download of $f is not the file in the release"
done
draft_hash=$(sha "$work/rel/$BIN")
sums_hash=$(awk -v f="$BIN" '$2 == f {print $1}' "$work/rel/SHA256SUMS")
pkg_hash=$(sha "$work/rel/$BIN-unsigned.pkg")
pkg_sums=$(awk -v f="$BIN-unsigned.pkg" '$2 == f {print $1}' "$work/rel/SHA256SUMS")

echo "   local build:     $local_hash"
echo "   release binary:  $draft_hash"
echo "   SHA256SUMS:      $sums_hash"
[[ $local_hash == "$draft_hash" && $draft_hash == "$sums_hash" ]] ||
	die "the hashes of the binary are different; do not sign"
[[ $pkg_hash == "$pkg_sums" ]] || die "the package is not the file in SHA256SUMS; do not sign"
pkgutil --expand-full "$work/rel/$BIN-unsigned.pkg" "$work/pkgx" >/dev/null
cmp -s "$work/src/dist/$BIN" "$work/pkgx/Payload/bin/$BIN" ||
	die "the binary in $BIN-unsigned.pkg is not the local build; do not sign"
echo "   The unsigned package contains the same binary."

if [[ $DRY == 1 ]]; then
	echo "== Dry run: the hashes agree. No signature, no notarization, no upload."
	exit 0
fi

mkdir "$work/out"
echo "== Sign the binary"
cp "$work/rel/$BIN" "$work/out/$BIN-signed"
codesign --force --sign "$SIGN_IDENTITY" --options runtime --timestamp --identifier "$IDENTIFIER" "$work/out/$BIN-signed"
codesign --verify --strict --verbose=2 "$work/out/$BIN-signed"
codesign --display --verbose=2 "$work/out/$BIN-signed" 2>&1 | grep -E '^(Identifier|Authority|TeamIdentifier|Timestamp)='

echo "== Make and sign the package"
# The script of the tag, so the package has the same layout as the unsigned one.
"$work/src/scripts/build-pkg.sh" "$work/out/$BIN-signed" "$work/out/$BIN-signed.pkg" "$TAG" "$INSTALLER_IDENTITY"
pkgutil --check-signature "$work/out/$BIN-signed.pkg" | tee "$work/pkgsig"
grep -q 'Developer ID Installer' "$work/pkgsig" || die "the package has no Developer ID Installer signature"

notarize() {
	local file=$1 name
	name=$(basename "$file")
	xcrun notarytool submit "$file" --keychain-profile "$NOTARY_PROFILE" --wait --output-format json |
		tee "$work/notary-$name.json"
	echo
	grep -q '"status" *: *"Accepted"' "$work/notary-$name.json" || die "Apple did not accept $name"
}
echo "== Notarize (this can take some minutes)"
# Apple takes only a zip, dmg or pkg. A bare binary cannot get a stapled ticket; macOS checks online.
ditto -c -k --keepParent "$work/out/$BIN-signed" "$work/$BIN-signed.zip"
notarize "$work/$BIN-signed.zip"
notarize "$work/out/$BIN-signed.pkg"
xcrun stapler staple "$work/out/$BIN-signed.pkg"
xcrun stapler validate "$work/out/$BIN-signed.pkg"

echo "== Add the signed files to the draft"
(cd "$work/out" && shasum -a 256 "$BIN-signed" "$BIN-signed.pkg" >SHA256SUMS-signed)
cat "$work/out/SHA256SUMS-signed"
# No --clobber: gh refuses to replace a file that is in the release already.
gh release upload "$TAG" --repo "$REPO" "$work/out/$BIN-signed" "$work/out/$BIN-signed.pkg" "$work/out/SHA256SUMS-signed"

assets >"$work/after"
for f in "${UNSIGNED[@]}"; do
	[[ $(digest_of "$f" "$work/after") == "$(digest_of "$f" "$work/before")" ]] || die "$f changed in the release"
done
for f in "${SIGNED[@]}"; do
	[[ $(digest_of "$f" "$work/after") == "sha256:$(sha "$work/out/$f")" ]] || die "$f in the release is not the uploaded file"
done

echo "== Done. The draft has the signed files. The unsigned files did not change."
echo "   Read the notes of the draft, then publish:"
echo "   gh release edit $TAG --draft=false"
