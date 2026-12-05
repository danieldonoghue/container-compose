#!/bin/bash
# test-release.sh: tests for build-pkg.sh, release-notes.sh and sign-release.sh (make test-scripts).
# Fake gh, make, codesign, xcrun, pkgbuild, pkgutil and ditto are first in PATH. No network, no key.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
src=$(cd "$here/.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0 count=0

ok() { count=$((count + 1)); echo "ok   $1"; }
fail() { count=$((count + 1)); fails=$((fails + 1)); echo "FAIL $1" >&2; [[ -f $T/log ]] && sed 's/^/     /' "$T/log" >&2; return 0; }
# expect 0|1 NAME CMD...: runs CMD with its output in $T/log, and checks the exit status.
expect() {
	local want=$1 name=$2 rc=0
	shift 2
	"$@" >"$T/log" 2>&1 || rc=$?
	if [[ $want == 0 && $rc == 0 ]] || [[ $want == 1 && $rc != 0 ]]; then ok "$name"; else fail "$name (exit $rc)"; fi
}
check() { if eval "$2"; then ok "$1"; else fail "$1"; fi; }

# ---- Fake tools -----------------------------------------------------------------------------------
fake=$T/fakebin
mkdir -p "$fake"
export PATH=$fake:$PATH FAKE=$T/fakestate
mkdir -p "$FAKE"

# pkgbuild: a tar with Payload/ (the root) and, for --sign, a file Signature.
cat >"$fake/pkgbuild" <<'EOF'
#!/bin/bash
root= sign= out=${!#}
while [[ $# -gt 1 ]]; do
	case $1 in --root) root=$2; shift ;; --sign) sign=$2; shift ;; esac
	shift
done
d=$(mktemp -d)
cp -R "$root" "$d/Payload"
[[ -n ${FAKE_PKG_EXTRA:-} ]] && touch "$d/Payload/bin/extra"
[[ -n ${FAKE_PKG_SCRIPTS:-} ]] && mkdir "$d/Scripts"
[[ -n $sign ]] && printf '1. %s\n' "$sign" >"$d/Signature"
tar -C "$d" -cf "$out" .
rm -rf "$d"
EOF
cat >"$fake/pkgutil" <<'EOF'
#!/bin/bash
case $1 in
--expand-full) mkdir -p "$3" && tar -xf "$2" -C "$3" ;;
--check-signature)
	if tar -xOf "$2" ./Signature 2>/dev/null; then echo "Status: signed"; else echo "Status: no signature"; exit 1; fi ;;
*) exit 2 ;;
esac
EOF
# codesign: --sign appends a marker to the file.
cat >"$fake/codesign" <<'EOF'
#!/bin/bash
f=${!#} id=
for ((i = 1; i < $#; i++)); do [[ ${!i} == --sign ]] && { j=$((i + 1)); id=${!j}; }; done
if [[ -n $id ]]; then printf '\nSIGNED-BY %s\n' "$id" >>"$f"
elif [[ $* == *--verify* ]]; then grep -q SIGNED-BY "$f"
else echo "Authority=$(grep SIGNED-BY "$f" | cut -d' ' -f2-)" >&2
fi
EOF
cat >"$fake/ditto" <<'EOF'
#!/bin/bash
cp "${@: -2:1}" "${!#}"
EOF
cat >"$fake/xcrun" <<'EOF'
#!/bin/bash
case "$1 $2" in
"notarytool submit")
	echo "$3" >>"$FAKE/notarized"
	if [[ -n ${FAKE_NOTARY_REJECT:-} ]]; then echo '{"status": "Invalid"}'; else echo '{"status": "Accepted"}'; fi ;;
"stapler staple") echo "$3" >>"$FAKE/stapled" ;;
"stapler validate") ;;
*) exit 2 ;;
esac
EOF
# make -C DIR build: a "binary" that depends only on the commit.
cat >"$fake/make" <<'EOF'
#!/bin/bash
[[ $1 == -C && $3 == build ]] || exit 2
mkdir -p "$2/dist"
printf 'binary of %s\n' "$(git -C "$2" rev-parse HEAD)" >"$2/dist/container-compose"
EOF
# gh: a release in $FAKE/release (files) and $FAKE/draft (true or false).
cat >"$fake/gh" <<'EOF'
#!/bin/bash
rel=$FAKE/release
case "$1 $2" in
"repo view") echo owner/repo ;;
"release view")
	[[ -d $rel ]] || exit 1
	if [[ $* == *isDraft* ]]; then cat "$FAKE/draft"
	else for f in "$rel"/*; do [[ -e $f ]] && echo "$(basename "$f") sha256:$(shasum -a 256 "$f" | cut -d' ' -f1)"; done
	fi ;;
"release download")
	shift 2; dir= pats=()
	while [[ $# -gt 0 ]]; do
		case $1 in --pattern) pats+=("$2"); shift ;; --dir) dir=$2; shift ;; esac
		shift
	done
	for p in "${pats[@]}"; do cp "$rel/$p" "$dir/"; done ;;
"release upload")
	shift 3
	files=()
	while [[ $# -gt 0 ]]; do
		case $1 in --repo) shift ;; --clobber) echo "clobber is not permitted in this test" >&2; exit 1 ;; *) files+=("$1") ;; esac
		shift
	done
	for f in "${files[@]}"; do [[ ! -e $rel/$(basename "$f") ]] || { echo "asset exists" >&2; exit 1; }; done
	for f in "${files[@]}"; do cp "$f" "$rel/"; echo "$(basename "$f")" >>"$FAKE/uploaded"; done
	[[ -n ${FAKE_GH_MUTATE:-} ]] && echo changed >>"$rel/SHA256SUMS"
	true ;;
*) exit 2 ;;
esac
EOF
chmod +x "$fake"/*

# ---- build-pkg.sh ---------------------------------------------------------------------------------
printf 'a binary\n' >"$T/bin"
expect 0 "build-pkg: makes a package" "$src/scripts/build-pkg.sh" "$T/bin" "$T/a.pkg" v1.2.3
mkdir "$T/ax" && tar -xf "$T/a.pkg" -C "$T/ax"
check "build-pkg: binary and plugin copy are the binary" \
	'cmp -s "$T/bin" "$T/ax/Payload/bin/container-compose" && cmp -s "$T/bin" "$T/ax/Payload/libexec/container-plugins/compose/bin/compose"'
check "build-pkg: the manifest is internal/plugin/config.toml" \
	'cmp -s "$src/internal/plugin/config.toml" "$T/ax/Payload/libexec/container-plugins/compose/config.toml"'
check "build-pkg: no signature without an identity" '[[ ! -e $T/ax/Signature ]]'
expect 1 "build-pkg: refuses an extra file in the payload" env FAKE_PKG_EXTRA=1 "$src/scripts/build-pkg.sh" "$T/bin" "$T/b.pkg" v1.2.3
expect 1 "build-pkg: refuses install scripts" env FAKE_PKG_SCRIPTS=1 "$src/scripts/build-pkg.sh" "$T/bin" "$T/b.pkg" v1.2.3
expect 1 "build-pkg: refuses a bad version" "$src/scripts/build-pkg.sh" "$T/bin" "$T/b.pkg" '1;rm'
expect 0 "build-pkg: signs with an identity" "$src/scripts/build-pkg.sh" "$T/bin" "$T/s.pkg" v1.2.3 "Developer ID Installer: X (T)"
check "build-pkg: the signature has the identity" '[[ $(pkgutil --check-signature "$T/s.pkg") == *"Developer ID Installer: X (T)"* ]]'

# ---- A repository with tags ------------------------------------------------------------------------
g() { git -C "$T/origin" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false -c tag.gpgsign=false "$@"; }
git init -q "$T/origin"
mkdir -p "$T/origin/scripts" "$T/origin/internal/plugin"
cp "$src/scripts/build-pkg.sh" "$src/scripts/release-notes.sh" "$src/scripts/release-notes.md" "$T/origin/scripts/"
cp "$src/internal/plugin/config.toml" "$T/origin/internal/plugin/"
g add -A && g commit -q -m "first"
g tag -a v0.1.0 -m v0.1.0
echo 1 >"$T/origin/a" && g add a && g commit -q -m "feature: one"
echo 2 >"$T/origin/a" && g commit -q -am "fix: two"
g commit -q --allow-empty -m "Release v0.2.0: status"
g tag -a v0.2.0 -m v0.2.0
echo 3 >"$T/origin/a" && g commit -q -am "after the tag"

# ---- release-notes.sh -----------------------------------------------------------------------------
notes() { (cd "$T/origin" && scripts/release-notes.sh "$@"); }
expect 0 "release-notes: a tag" notes v0.2.0
cp "$T/log" "$T/notes"
check "release-notes: the changes since the previous tag" 'grep -qx -- "- fix: two" "$T/notes" && grep -qx -- "- feature: one" "$T/notes"'
check "release-notes: newest first" '[[ $(grep -n -- "- fix: two" "$T/notes" | cut -d: -f1) -lt $(grep -n -- "- feature: one" "$T/notes" | cut -d: -f1) ]]'
check "release-notes: no release commit, no older commit, no later commit" '! grep -q -e "Release v0.2.0" -e "- first" -e "after the tag" "$T/notes"'
check "release-notes: the tags are filled in" 'grep -q "Changes since v0.1.0" "$T/notes" && grep -q "at the tag \`v0.2.0\`" "$T/notes" && ! grep -q "{{" "$T/notes"'
check "release-notes: a default summary" '[[ $(head -1 "$T/notes") == "container-compose v0.2.0." ]]'
expect 0 "release-notes: a tag that does not exist yet uses HEAD" notes v0.3.0
check "release-notes: HEAD changes" 'grep -qx -- "- after the tag" "$T/log" && grep -q "Changes since v0.2.0" "$T/log"'
mkdir -p "$T/origin/docs/releases" && printf 'A hand-written summary.\n\nTwo lines.\n' >"$T/origin/docs/releases/v0.3.0.md"
expect 0 "release-notes: with a summary file" notes v0.3.0
check "release-notes: the summary is at the top" '[[ $(head -1 "$T/log") == "A hand-written summary." ]]'
rm -r "$T/origin/docs"
# Only the section between "## Changes since" and "## Installation".
changes_of() { awk '/^## Changes since/ {f = 1; next} /^## Installation/ {f = 0} f' "$1"; }
check "release-notes: without trailers, a plain list" 'c=$(changes_of "$T/notes"); [[ $c != *"<details>"* && $c != *"### "* && $c == *"- fix: two"* ]]'

# Changelog trailers after v0.2.0.
g commit -q --allow-empty -m "hosts: refresh" -m "Body." -m $'Changelog: fix - A fixed thing.\nChangelog: behaviour - A changed thing.\nCo-Authored-By: x <x@example.invalid>'
g commit -q --allow-empty -m "feature: three" -m "Changelog: New - A new thing."
g commit -q --allow-empty -m "odd" -m "Changelog: a text without a category"
g commit -q --allow-empty -m "colon" -m "Changelog: fix: the old separator"
g commit -q --allow-empty -m "security: a check" -m "Changelog: security - A closed hole."
(cd "$T/origin" && scripts/release-notes.sh v0.3.0) >"$T/tn" 2>"$T/tn.err"
check "release-notes: sections in a fixed order" \
	'[[ $(changes_of "$T/tn" | grep "^### " | tr "\n" "|") == "### Security fixes|### New|### Fixes|### Changes in behaviour|### Other changes|" ]]'
check "release-notes: the text of each trailer, without its category" \
	'grep -qx -- "- A fixed thing." "$T/tn" && grep -qx -- "- A changed thing." "$T/tn" && grep -qx -- "- A new thing." "$T/tn" && grep -qx -- "- A closed hole." "$T/tn"'
check "release-notes: an unknown category goes to other changes, with a warning" \
	'grep -qx -- "- a text without a category" "$T/tn" && grep -qx -- "- fix: the old separator" "$T/tn" && grep -q "without a known category" "$T/tn.err"'
check "release-notes: other trailers do not go in" '! grep -q "x@example.invalid" "$T/tn"'
check "release-notes: all commits, folded" \
	'grep -q "<details><summary>All commits</summary>" "$T/tn" && grep -qx -- "- after the tag" "$T/tn" && grep -qx -- "- hosts: refresh" "$T/tn"'
expect 1 "release-notes: refuses a bad tag" notes 'v1;x'

# ---- sign-release.sh ------------------------------------------------------------------------------
# The release of v0.2.0 as CI makes it: the binary of the tag, the unsigned package, SHA256SUMS.
git clone -q "$T/origin" "$T/work"
cp "$src/scripts/sign-release.sh" "$T/work/scripts/"
ci_release() {
	rm -rf "$FAKE" && mkdir -p "$FAKE/release" && echo "${1:-true}" >"$FAKE/draft"
	rm -rf "$T/ci" && git clone -q "$T/origin" "$T/ci" && git -C "$T/ci" checkout -q v0.2.0
	make -C "$T/ci" build
	cp "$T/ci/dist/container-compose" "$FAKE/release/"
	"$T/ci/scripts/build-pkg.sh" "$FAKE/release/container-compose" "$FAKE/release/container-compose-unsigned.pkg" v0.2.0
	(cd "$FAKE/release" && shasum -a 256 container-compose container-compose-unsigned.pkg >SHA256SUMS)
	(cd "$FAKE/release" && shasum -a 256 container-compose container-compose-unsigned.pkg SHA256SUMS) >"$T/ci.sums"
}
sign() {
	(cd "$T/work" && env SIGN_IDENTITY="Developer ID Application: X (T)" INSTALLER_IDENTITY="Developer ID Installer: X (T)" \
		NOTARY_PROFILE=p "$@" scripts/sign-release.sh v0.2.0)
}
unchanged() { (cd "$FAKE/release" && shasum -a 256 container-compose container-compose-unsigned.pkg SHA256SUMS) | cmp -s - "$T/ci.sums"; }
nothing_uploaded() { [[ ! -e $FAKE/uploaded ]]; }

ci_release
expect 0 "sign-release: signs a draft" sign
check "sign-release: uploads only the three signed files" \
	'[[ $(LC_ALL=C sort "$FAKE/uploaded" | tr "\n" " ") == "SHA256SUMS-signed container-compose-signed container-compose-signed.pkg " ]]'
check "sign-release: the unsigned files and SHA256SUMS do not change" unchanged
check "sign-release: SHA256SUMS-signed has the hashes of the signed files" '(cd "$FAKE/release" && shasum -a 256 -c SHA256SUMS-signed >/dev/null) && [[ $(wc -l <"$FAKE/release/SHA256SUMS-signed") -eq 2 ]]'
check "sign-release: the binary has the application signature" 'grep -q "SIGNED-BY Developer ID Application: X (T)" "$FAKE/release/container-compose-signed"'
mkdir "$T/sx" && tar -xf "$FAKE/release/container-compose-signed.pkg" -C "$T/sx"
check "sign-release: the signed package has the signed binary and the installer signature" \
	'cmp -s "$FAKE/release/container-compose-signed" "$T/sx/Payload/bin/container-compose" && grep -q "Developer ID Installer" "$T/sx/Signature"'
check "sign-release: notarizes the binary and the package, and staples the package" \
	'[[ $(wc -l <"$FAKE/notarized") -eq 2 ]] && grep -q "signed.pkg$" "$FAKE/notarized" && grep -q "signed.pkg$" "$FAKE/stapled"'
expect 1 "sign-release: refuses when signed files are in the release" sign
check "sign-release: ... and uploads nothing more" '[[ $(wc -l <"$FAKE/uploaded") -eq 3 ]]'

ci_release false
expect 1 "sign-release: refuses a published release" sign
check "sign-release: ... and uploads nothing" nothing_uploaded
expect 0 "sign-release: a dry run on a published release" sign SIGN_DRY_RUN=1
check "sign-release: ... uploads nothing and notarizes nothing" 'nothing_uploaded && [[ ! -e $FAKE/notarized ]]'

ci_release
expect 1 "sign-release: needs INSTALLER_IDENTITY" sign INSTALLER_IDENTITY=
ci_release
echo changed >>"$FAKE/release/container-compose"
expect 1 "sign-release: refuses a release binary that is not the local build" sign
check "sign-release: ... and uploads nothing" nothing_uploaded

ci_release
mkdir "$T/px" && tar -xf "$FAKE/release/container-compose-unsigned.pkg" -C "$T/px"
echo changed >>"$T/px/Payload/bin/container-compose"
tar -C "$T/px" -cf "$FAKE/release/container-compose-unsigned.pkg" .
(cd "$FAKE/release" && shasum -a 256 container-compose container-compose-unsigned.pkg >SHA256SUMS)
expect 1 "sign-release: refuses a package with another binary" sign
check "sign-release: ... and uploads nothing" nothing_uploaded

ci_release
expect 1 "sign-release: stops when Apple does not accept" sign FAKE_NOTARY_REJECT=1
check "sign-release: ... and uploads nothing" nothing_uploaded

ci_release
expect 1 "sign-release: finds a changed SHA256SUMS after the upload" sign FAKE_GH_MUTATE=1

echo "$((count - fails)) of $count release script tests passed."
[[ $fails -eq 0 ]]
