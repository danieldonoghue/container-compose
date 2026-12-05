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
#   TEAM_ID             the team ID of the two certificates (10 characters); the signatures must have it
set -euo pipefail
# release.env and the remote are those of this repository, also if make runs from another directory.
cd "$(dirname "$0")/.."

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
		TEAM_ID) TEAM_ID=${TEAM_ID:-$value} ;;
		esac
	done < <(grep -E '^(SIGN_IDENTITY|INSTALLER_IDENTITY|NOTARY_PROFILE|TEAM_ID)=' release.env)
fi
if [[ $DRY != 1 ]]; then
	[[ -n ${SIGN_IDENTITY:-} ]] || die "set SIGN_IDENTITY (RELEASE.md)"
	[[ -n ${INSTALLER_IDENTITY:-} ]] || die "set INSTALLER_IDENTITY (RELEASE.md)"
	[[ -n ${NOTARY_PROFILE:-} ]] || die "set NOTARY_PROFILE (RELEASE.md)"
	[[ ${TEAM_ID:-} =~ ^[A-Z0-9]{10}$ ]] || die "set TEAM_ID to the 10-character team ID (RELEASE.md)"
	# codesign finds an identity by a part of its name. A full name with the team prevents a wrong match.
	[[ $SIGN_IDENTITY == "Developer ID Application: "*" ($TEAM_ID)" ]] ||
		die "SIGN_IDENTITY must be \"Developer ID Application: <name> ($TEAM_ID)\""
	[[ $INSTALLER_IDENTITY == "Developer ID Installer: "*" ($TEAM_ID)" ]] ||
		die "INSTALLER_IDENTITY must be \"Developer ID Installer: <name> ($TEAM_ID)\""
fi

for tool in gh git make shasum codesign ditto xcrun pkgbuild pkgutil; do
	command -v "$tool" >/dev/null || die "$tool is not installed"
done

sha() { shasum -a 256 "$1" | awk '{print $1}'; }
REPO=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
# GitHub permits more than one release (draft) with the same tag. The script operates only if there
# is exactly one, and it identifies that release by its ID before and after the upload.
release_id() {
	local ids
	ids=$(gh api --paginate "repos/$REPO/releases" --jq ".[] | select(.tag_name == \"$TAG\") | .id") || die "cannot list the releases"
	[[ -n $ids ]] || die "no release $TAG"
	[[ $(wc -l <<<"$ids") -eq 1 && $ids =~ ^[0-9]+$ ]] || die "more than one release has the tag $TAG; delete the extra drafts"
	echo "$ids"
}
# Prints "name sha256:hex" for each file of the release.
assets() { gh api "repos/$REPO/releases/$ID" --jq '.assets[] | "\(.name) \(.digest)"'; }
digest_of() { awk -v n="$1" '$1 == n {print $2}' "$2"; }

ID=$(release_id)
draft=$(gh api "repos/$REPO/releases/$ID" --jq .draft) || die "cannot read release $TAG"
if [[ $draft != true && $DRY != 1 ]]; then
	die "release $TAG is published; sign only a draft"
fi

work=$(mktemp -d)
keep=
# After the notarization, a failure keeps the signed files, so a new run of the upload is possible.
trap 'if [[ -n $keep ]]; then echo "The signed files stay in $work/out (RELEASE.md, \"Recovery\")." >&2; else rm -rf "$work"; fi' EXIT

assets >"$work/before"
[[ $(wc -l <"$work/before") -eq ${#UNSIGNED[@]} ]] || die "the release must have exactly the files of CI:"$'\n'"$(cat "$work/before")"
for f in "${UNSIGNED[@]}"; do
	[[ $(digest_of "$f" "$work/before") == sha256:* ]] || die "the release has no $f with a digest"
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
# The script of the tag checks all of the package: files, modes, owners, metadata and both binaries.
"$work/src/scripts/build-pkg.sh" --verify "$work/rel/$BIN-unsigned.pkg" "$work/src/dist/$BIN" ||
	die "$BIN-unsigned.pkg is not the expected package; do not sign"
echo "   The unsigned package has the expected payload and the same binary."

if [[ $DRY == 1 ]]; then
	echo "== Dry run: the hashes agree. No signature, no notarization, no upload."
	exit 0
fi

mkdir "$work/out"
echo "== Sign the binary"
cp "$work/rel/$BIN" "$work/out/$BIN-signed"
codesign --force --sign "$SIGN_IDENTITY" --options runtime --timestamp --identifier "$IDENTIFIER" "$work/out/$BIN-signed"
codesign --verify --strict --verbose=2 "$work/out/$BIN-signed"
codesign --display --verbose=2 "$work/out/$BIN-signed" 2>&1 | grep -E '^(Identifier|Authority|TeamIdentifier|Timestamp)=' | tee "$work/binsig"
grep -qx "TeamIdentifier=$TEAM_ID" "$work/binsig" || die "the binary is not signed by team $TEAM_ID"

echo "== Make and sign the package"
# The script of the tag, so the package has the same layout as the unsigned one.
"$work/src/scripts/build-pkg.sh" "$work/out/$BIN-signed" "$work/out/$BIN-signed.pkg" "$TAG" "$INSTALLER_IDENTITY"
pkgutil --check-signature "$work/out/$BIN-signed.pkg" | tee "$work/pkgsig"
grep -qE "^ *1\. Developer ID Installer: .* \($TEAM_ID\)$" "$work/pkgsig" ||
	die "the package has no Developer ID Installer signature of team $TEAM_ID"

notarize() {
	local file=$1 name
	name=$(basename "$file")
	xcrun notarytool submit "$file" --keychain-profile "$NOTARY_PROFILE" --wait --output-format json |
		tee "$work/notary-$name.json"
	echo
	if ! grep -q '"status" *: *"Accepted"' "$work/notary-$name.json"; then
		id=$(sed -n 's/.*"id" *: *"\([0-9a-f-]*\)".*/\1/p' "$work/notary-$name.json" | head -1)
		die "Apple did not accept $name; see: xcrun notarytool log ${id:-<id>} --keychain-profile $NOTARY_PROFILE"
	fi
}
echo "== Notarize (this can take some minutes)"
# Apple takes only a zip, dmg or pkg. A bare binary cannot get a stapled ticket; macOS checks online.
ditto -c -k --keepParent "$work/out/$BIN-signed" "$work/$BIN-signed.zip"
notarize "$work/$BIN-signed.zip"
notarize "$work/out/$BIN-signed.pkg"
xcrun stapler staple "$work/out/$BIN-signed.pkg"
xcrun stapler validate "$work/out/$BIN-signed.pkg"
keep=1

echo "== Add the signed files to the draft"
(cd "$work/out" && shasum -a 256 "$BIN-signed" "$BIN-signed.pkg" >SHA256SUMS-signed)
cat "$work/out/SHA256SUMS-signed"
# No --clobber: gh refuses to replace a file that is in the release already.
gh release upload "$TAG" --repo "$REPO" "$work/out/$BIN-signed" "$work/out/$BIN-signed.pkg" "$work/out/SHA256SUMS-signed"

[[ $(release_id) == "$ID" ]] || die "the release of $TAG changed during the upload; do not publish"
assets >"$work/after"
[[ $(wc -l <"$work/after") -eq $((${#UNSIGNED[@]} + ${#SIGNED[@]})) ]] ||
	die "the release does not have exactly the six expected files; do not publish:"$'\n'"$(cat "$work/after")"
for f in "${UNSIGNED[@]}"; do
	[[ $(digest_of "$f" "$work/after") == "$(digest_of "$f" "$work/before")" ]] || die "$f changed in the release"
done
for f in "${SIGNED[@]}"; do
	[[ $(digest_of "$f" "$work/after") == "sha256:$(sha "$work/out/$f")" ]] || die "$f in the release is not the uploaded file; do not publish"
done
keep=

echo "== Done. The draft has the signed files. The unsigned files did not change."
echo "   Read the notes of the draft, then publish:"
echo "   gh release edit $TAG --draft=false"
