#!/bin/bash
# sign-release.sh: sign and notarize the binary of a draft release on the maintainer's Mac (RELEASE.md).
# The private key and the notary credentials stay in the keychain. GitHub gets only the signed file.
#
# Usage: scripts/sign-release.sh vX.Y.Z        (or: make sign-release TAG=vX.Y.Z)
#        SIGN_DRY_RUN=1 scripts/sign-release.sh vX.Y.Z   (all checks, but no signature and no upload)
#
# Settings, from the environment or from ./release.env (git ignores it; KEY=VALUE lines only):
#   SIGN_IDENTITY   the certificate name, for example "Developer ID Application: Name (TEAMID)"
#   NOTARY_PROFILE  a keychain profile from `xcrun notarytool store-credentials`
set -euo pipefail

die() { echo "error: $*" >&2; exit 1; }

TAG=${1:-}
[[ $TAG =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "give a tag such as v1.2.3"
DRY=${SIGN_DRY_RUN:-0}
BIN=container-compose
IDENTIFIER=io.github.danieldonoghue.container-compose

# release.env is read as data, not run as a script.
if [[ -f release.env ]]; then
	while IFS='=' read -r key value; do
		value=${value%\"}
		value=${value#\"}
		case $key in
		SIGN_IDENTITY) SIGN_IDENTITY=${SIGN_IDENTITY:-$value} ;;
		NOTARY_PROFILE) NOTARY_PROFILE=${NOTARY_PROFILE:-$value} ;;
		esac
	done < <(grep -E '^(SIGN_IDENTITY|NOTARY_PROFILE)=' release.env)
fi
if [[ $DRY != 1 ]]; then
	[[ -n ${SIGN_IDENTITY:-} ]] || die "set SIGN_IDENTITY (RELEASE.md)"
	[[ -n ${NOTARY_PROFILE:-} ]] || die "set NOTARY_PROFILE (RELEASE.md)"
fi

for tool in gh git make shasum codesign ditto xcrun; do
	command -v "$tool" >/dev/null || die "$tool is not installed"
done

REPO=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
draft=$(gh release view "$TAG" --repo "$REPO" --json isDraft --jq .isDraft) || die "no release $TAG"
if [[ $draft != true && $DRY != 1 ]]; then
	die "release $TAG is published; sign only a draft"
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "== Build $TAG from a fresh clone"
git clone --quiet "$(git remote get-url origin)" "$work/src"
git -C "$work/src" -c advice.detachedHead=false checkout --quiet "refs/tags/$TAG"
make -C "$work/src" build >/dev/null
local_hash=$(shasum -a 256 "$work/src/dist/$BIN" | awk '{print $1}')

echo "== Download the draft files"
mkdir "$work/rel"
gh release download "$TAG" --repo "$REPO" --pattern "$BIN" --pattern SHA256SUMS --dir "$work/rel"
draft_hash=$(shasum -a 256 "$work/rel/$BIN" | awk '{print $1}')
sums_hash=$(awk -v f="$BIN" '$2 == f {print $1}' "$work/rel/SHA256SUMS")

echo "   local build:  $local_hash"
echo "   draft binary: $draft_hash"
echo "   SHA256SUMS:   $sums_hash"
[[ $local_hash == "$draft_hash" && $draft_hash == "$sums_hash" ]] ||
	die "the hashes are different; do not sign (if the draft is signed already, start from a new CI draft)"

if [[ $DRY == 1 ]]; then
	echo "== Dry run: the hashes agree. No signature, no notarization, no upload."
	exit 0
fi

echo "== Sign"
cp "$work/rel/$BIN" "$work/$BIN"
codesign --force --sign "$SIGN_IDENTITY" --options runtime --timestamp --identifier "$IDENTIFIER" "$work/$BIN"
codesign --verify --strict --verbose=2 "$work/$BIN"
codesign --display --verbose=2 "$work/$BIN" 2>&1 | grep -E '^(Identifier|Authority|TeamIdentifier|Timestamp)='

echo "== Notarize (this can take some minutes)"
# Apple takes only a zip, dmg or pkg. A bare binary cannot get a stapled ticket; macOS checks online.
ditto -c -k --keepParent "$work/$BIN" "$work/$BIN.zip"
xcrun notarytool submit "$work/$BIN.zip" --keychain-profile "$NOTARY_PROFILE" --wait --output-format json |
	tee "$work/notary.json"
grep -q '"status" *: *"Accepted"' "$work/notary.json" || die "notarization was not accepted"

echo "== Upload the signed files to the draft"
signed_hash=$(shasum -a 256 "$work/$BIN" | awk '{print $1}')
printf '%s  %s\n' "$signed_hash" "$BIN" >"$work/SHA256SUMS"
printf '%s  %s\n' "$local_hash" "$BIN" >"$work/SHA256SUMS-unsigned"
gh release upload "$TAG" --repo "$REPO" --clobber "$work/$BIN" "$work/SHA256SUMS" "$work/SHA256SUMS-unsigned"

echo "== Done. The draft has the signed binary (sha256 $signed_hash)."
echo "   Write the notes, then publish:"
echo "   gh release edit $TAG --notes-file dist/release-notes-$TAG.md --draft=false"
