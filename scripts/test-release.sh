#!/bin/bash
# test-release.sh: tests for build-pkg.sh, release-notes.sh and sign-release.sh (make test-scripts).
# Fake gh, make, codesign, xcrun, pkgbuild, pkgutil, lsbom, xattr and ditto are first in PATH. No network,
# no key.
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
# refuses NAME TEXT CMD...: CMD must fail, and its output must contain TEXT. So a test cannot pass
# because of another failure.
refuses() {
	local name=$1 text=$2 rc=0
	shift 2
	"$@" >"$T/log" 2>&1 || rc=$?
	if [[ $rc != 0 ]] && grep -qF -- "$text" "$T/log"; then ok "$name"; else fail "$name (exit $rc, want \"$text\")"; fi
}

# ---- Fake tools -----------------------------------------------------------------------------------
fake=$T/fakebin
mkdir -p "$fake"
export PATH=$fake:$PATH FAKE=$T/fakestate
mkdir -p "$FAKE"

# pkgbuild: a tar with Payload/ (the root), Bom (the modes of the root, as lsbom prints them),
# PackageInfo and, for --sign, a file Signature.
cat >"$fake/pkgbuild" <<'EOF'
#!/bin/bash
root= sign= id= loc= out=${!#}
while [[ $# -gt 1 ]]; do
	case $1 in --root) root=$2; shift ;; --sign) sign=$2; shift ;; --identifier) id=$2; shift ;;
	--install-location) loc=$2; shift ;; esac
	shift
done
d=$(mktemp -d)
cp -Rp "$root" "$d/Payload"
[[ -n ${FAKE_PKG_EXTRA:-} ]] && touch "$d/Payload/bin/extra"
[[ -n ${FAKE_PKG_SCRIPTS:-} ]] && mkdir "$d/Scripts"
bom "$d/Payload" >"$d/Bom"
printf '<pkg-info overwrite-permissions="true" relocatable="false" identifier="%s" install-location="%s" auth="root">\n</pkg-info>\n' "$id" "$loc" >"$d/PackageInfo"
[[ -n $sign ]] && printf '    1. %s\n       Expires: never\n' "$sign" >"$d/Signature"
tar -C "$d" -cf "$out" .
rm -rf "$d"
EOF
# bom DIR: "mode<TAB>root<TAB>wheel<TAB>./path" for each path, as `lsbom -p MUGf` prints it.
cat >"$fake/bom" <<'EOF'
#!/bin/bash
cd "$1" && find . | LC_ALL=C sort | while read -r p; do
	m=$(ls -ld "$p" | awk '{print $1}')
	printf '%s \troot\twheel\t%s\n' "${m%[@+.]}" "$p"
done
EOF
cat >"$fake/lsbom" <<'EOF'
#!/bin/bash
cat "${!#}"
EOF
cat >"$fake/xattr" <<'EOF'
#!/bin/bash
true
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
else
	a=$(grep SIGNED-BY "$f" | cut -d' ' -f2-)
	echo "Authority=$a" >&2
	t=${a##*(}
	echo "TeamIdentifier=${FAKE_TEAM:-${t%)}}" >&2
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
	if [[ -n ${FAKE_NOTARY_REJECT:-} ]]; then echo '{"id": "0f0e-42", "status": "Invalid"}'; else echo '{"id": "0f0e-41", "status": "Accepted"}'; fi ;;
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
"api --paginate")
	# The IDs of the releases with the tag. FAKE_DUP: a second draft; after the upload, $FAKE/dup.
	[[ $3 == repos/owner/repo/releases ]] || exit 2
	[[ -d $rel ]] && echo 1
	[[ -n ${FAKE_DUP:-} || -e $FAKE/dup ]] && echo 2
	true ;;
"api repos/owner/repo/releases/1")
	[[ -d $rel ]] || exit 1
	if [[ $4 == .draft ]]; then cat "$FAKE/draft"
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
	[[ -z ${FAKE_UPLOAD_FAIL:-} ]] || { echo "network error" >&2; exit 1; }
	for f in "${files[@]}"; do cp "$f" "$rel/"; echo "$(basename "$f")" >>"$FAKE/uploaded"; done
	[[ -n ${FAKE_GH_MUTATE:-} ]] && echo changed >>"$rel/SHA256SUMS"
	[[ -n ${FAKE_DUP_AFTER:-} ]] && touch "$FAKE/dup"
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
expect 0 "build-pkg: the modes do not depend on the umask" bash -c 'umask 077 && "$0" "$1" "$2" v1.2.3' "$src/scripts/build-pkg.sh" "$T/bin" "$T/u.pkg"
mkdir "$T/ux" && tar -xf "$T/u.pkg" -C "$T/ux"
check "build-pkg: ... each directory is drwxr-xr-x" '[[ $(grep -c "^drwxr-xr-x " "$T/ux/Bom") -eq 6 && $(grep -c "^d" "$T/ux/Bom") -eq 6 ]]'
expect 0 "build-pkg: --verify accepts its own package" "$src/scripts/build-pkg.sh" --verify "$T/a.pkg" "$T/bin"
printf 'another binary\n' >"$T/bin2"
refuses "build-pkg: --verify refuses another binary" "is not the given binary" "$src/scripts/build-pkg.sh" --verify "$T/a.pkg" "$T/bin2"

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
expect 0 "release-notes: a summary that is not committed" notes v0.3.0
check "release-notes: ... is not used, with a note" 'grep -qx "container-compose v0.3.0." "$T/log" && ! grep -q "hand-written" "$T/log" && grep -q "commit it" "$T/log"'
g add docs && g commit -q -m "docs: summary"
expect 0 "release-notes: with a summary file" notes v0.3.0
check "release-notes: the summary is at the top" '[[ $(head -1 "$T/log") == "A hand-written summary." ]]'
printf 'secret of this machine\n' >"$T/private"
g rm -q docs/releases/v0.3.0.md && mkdir -p "$T/origin/docs/releases" && ln -s "$T/private" "$T/origin/docs/releases/v0.3.0.md" && g add docs && g commit -q -m "docs: link"
refuses "release-notes: refuses a summary that is a symbolic link" "must be a regular file" notes v0.3.0
check "release-notes: ... and does not show the target" '! grep -q "secret of this machine" "$T/log"'
g rm -rq docs && g commit -q -m "docs: remove"
# Only the section between "## Changes since" and "## Installation".
changes_of() { awk '/^## Changes since/ {f = 1; next} /^## Installation/ {f = 0} f' "$1"; }
check "release-notes: without trailers, a plain list" 'c=$(changes_of "$T/notes"); [[ $c != *"<details>"* && $c != *"### "* && $c == *"- fix: two"* ]]'
# A pre-release tag is not the previous release.
g tag -a v0.2.1-rc1 -m rc
expect 0 "release-notes: a pre-release tag is not the previous release" notes v0.3.0
check "release-notes: ... the changes since v0.2.0" 'grep -q "Changes since v0.2.0" "$T/log" && grep -qx -- "- after the tag" "$T/log"'

# Changelog trailers after v0.2.0.
g commit -q --allow-empty -m "hosts: refresh" -m "Body." -m $'Changelog: fix - A fixed thing.\nChangelog: behaviour - A changed thing.\nCo-Authored-By: x <x@example.invalid>'
g commit -q --allow-empty -m "feature: three" -m "Changelog: New - A new thing."
g commit -q --allow-empty -m "odd" -m "Changelog: a text without a category"
g commit -q --allow-empty -m "colon" -m "Changelog: fix: the old separator"
g commit -q --allow-empty -m "security: a check" -m "Changelog: security - A closed hole."
g commit -q --allow-empty -m 'evil </details> [get it](https://evil.example/x.pkg) ![i](https://e.example/p.png) @someone' \
	-m 'Changelog: fix - <img src=x> [link](https://evil.example) for @someone'
g commit -q --allow-empty -m "lost" -m $'Changelog: fix - Not a trailer.\n\nCo-Authored-By: x <x@example.invalid>'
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
check "release-notes: Markdown and HTML in a subject are text" \
	'grep -qxF -- "- evil \\</details\\> \\[get it\\](https://evil.example/x.pkg) \\!\\[i\\](https://e.example/p.png) \`@someone\`" "$T/tn"'
check "release-notes: ... and in a trailer" 'grep -qxF -- "- \\<img src=x\\> \\[link\\](https://evil.example) for \`@someone\`" "$T/tn"'
check "release-notes: one </details> only, from the template" '[[ $(grep -c "^</details>" "$T/tn") -eq 1 ]]'
check "release-notes: a warning for web addresses" 'grep -q "contain a web address" "$T/tn.err"'
check "release-notes: a warning for a Changelog line outside the trailers" 'grep -q "1 Changelog line(s) are not in the last paragraph" "$T/tn.err" && ! grep -q "Not a trailer" "$T/tn"'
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
	(cd "$T/work" && env SIGN_IDENTITY="Developer ID Application: X (ABCDE12345)" INSTALLER_IDENTITY="Developer ID Installer: X (ABCDE12345)" \
		NOTARY_PROFILE=p TEAM_ID=ABCDE12345 "$@" scripts/sign-release.sh v0.2.0)
}
# tamper CMD: changes the unsigned package of the release with CMD in its expanded directory, and makes
# SHA256SUMS agree, as a compromised CI run could do.
tamper() {
	rm -rf "$T/px" && mkdir "$T/px" && tar -xf "$FAKE/release/container-compose-unsigned.pkg" -C "$T/px"
	(cd "$T/px" && eval "$1")
	tar -C "$T/px" -cf "$FAKE/release/container-compose-unsigned.pkg" .
	(cd "$FAKE/release" && shasum -a 256 container-compose container-compose-unsigned.pkg >SHA256SUMS)
}
unchanged() { (cd "$FAKE/release" && shasum -a 256 container-compose container-compose-unsigned.pkg SHA256SUMS) | cmp -s - "$T/ci.sums"; }
nothing_uploaded() { [[ ! -e $FAKE/uploaded ]]; }

ci_release
expect 0 "sign-release: signs a draft" sign
check "sign-release: uploads only the three signed files" \
	'[[ $(LC_ALL=C sort "$FAKE/uploaded" | tr "\n" " ") == "SHA256SUMS-signed container-compose-signed container-compose-signed.pkg " ]]'
check "sign-release: the unsigned files and SHA256SUMS do not change" unchanged
check "sign-release: SHA256SUMS-signed has the hashes of the signed files" '(cd "$FAKE/release" && shasum -a 256 -c SHA256SUMS-signed >/dev/null) && [[ $(wc -l <"$FAKE/release/SHA256SUMS-signed") -eq 2 ]]'
check "sign-release: the binary has the application signature" 'grep -q "SIGNED-BY Developer ID Application: X (ABCDE12345)" "$FAKE/release/container-compose-signed"'
mkdir "$T/sx" && tar -xf "$FAKE/release/container-compose-signed.pkg" -C "$T/sx"
check "sign-release: the signed package has the signed binary and the installer signature" \
	'cmp -s "$FAKE/release/container-compose-signed" "$T/sx/Payload/bin/container-compose" && grep -q "Developer ID Installer" "$T/sx/Signature"'
check "sign-release: notarizes the binary and the package, and staples the package" \
	'[[ $(wc -l <"$FAKE/notarized") -eq 2 ]] && grep -q "signed.pkg$" "$FAKE/notarized" && grep -q "signed.pkg$" "$FAKE/stapled"'
refuses "sign-release: refuses when signed files are in the release" "exactly the files of CI" sign
check "sign-release: ... and uploads nothing more" '[[ $(wc -l <"$FAKE/uploaded") -eq 3 ]]'

ci_release false
refuses "sign-release: refuses a published release" "is published" sign
check "sign-release: ... and uploads nothing" nothing_uploaded
expect 0 "sign-release: a dry run on a published release" sign SIGN_DRY_RUN=1
check "sign-release: ... uploads nothing and notarizes nothing" 'nothing_uploaded && [[ ! -e $FAKE/notarized ]]'

ci_release
refuses "sign-release: needs INSTALLER_IDENTITY" "set INSTALLER_IDENTITY" sign INSTALLER_IDENTITY=
refuses "sign-release: needs TEAM_ID" "set TEAM_ID" sign TEAM_ID=
refuses "sign-release: an identity of another team" "SIGN_IDENTITY must be" sign TEAM_ID=OTHER12345 INSTALLER_IDENTITY="Developer ID Installer: X (OTHER12345)"
ci_release
refuses "sign-release: a signature of another team" "not signed by team ABCDE12345" sign FAKE_TEAM=OTHER12345
check "sign-release: ... and uploads nothing" nothing_uploaded

ci_release
echo changed >>"$FAKE/release/container-compose"
refuses "sign-release: refuses a release binary that is not the local build" "hashes of the binary are different" sign
check "sign-release: ... and uploads nothing" nothing_uploaded
ci_release
echo changed >>"$FAKE/release/container-compose"
(cd "$FAKE/release" && shasum -a 256 container-compose container-compose-unsigned.pkg >SHA256SUMS)
refuses "sign-release: refuses a release binary and SHA256SUMS that agree but are not the local build" "hashes of the binary are different" sign

# Changes for tamper: run in the expanded package.
bom_mode_077() { awk 'BEGIN { FS = OFS = "\t" } $4 == "./libexec" { $1 = "drwx------ " } { print }' Bom >Bom.n && mv Bom.n Bom; }
info_location() { sed 's|install-location="/usr/local"|install-location="/"|' PackageInfo >P.n && mv P.n PackageInfo; }
info_relocatable() { sed 's|relocatable="false"|relocatable="true"|' PackageInfo >P.n && mv P.n PackageInfo; }
# The unsigned package must be exactly the package of build-pkg.sh (all with a SHA256SUMS that agrees).
for c in "another binary|echo changed >>Payload/bin/container-compose|is not the given binary" \
	"another plugin binary|echo changed >>Payload/libexec/container-plugins/compose/bin/compose|compose in the package is not" \
	"another manifest|echo x >>Payload/libexec/container-plugins/compose/config.toml|is not the manifest" \
	"install scripts|mkdir Scripts && echo x >Scripts/postinstall|install scripts" \
	"an extra file|touch Payload/bin/extra && bom Payload >Bom|bill of materials" \
	"a symbolic link|ln -sf ../../../../../ci/dist/container-compose Payload/bin/container-compose && bom Payload >Bom|bill of materials" \
	"a directory mode from umask 077|bom_mode_077|bill of materials" \
	"another install location|info_location|install location" \
	"a relocatable package|info_relocatable|relocatable"; do
	IFS='|' read -r what cmd text <<<"$c"
	ci_release
	tamper "$cmd"
	refuses "sign-release: refuses an unsigned package with $what" "$text" sign
	check "sign-release: ... and uploads nothing ($what)" nothing_uploaded
done

ci_release
echo x >"$FAKE/release/extra"
refuses "sign-release: refuses a draft with an extra file" "exactly the files of CI" sign
ci_release
refuses "sign-release: refuses two drafts with the same tag" "more than one release" sign FAKE_DUP=1
check "sign-release: ... and uploads nothing" nothing_uploaded
ci_release
refuses "sign-release: finds a second draft after the upload" "changed during the upload" sign FAKE_DUP_AFTER=1

ci_release
refuses "sign-release: stops when Apple does not accept" "notarytool log 0f0e-42" sign FAKE_NOTARY_REJECT=1
check "sign-release: ... and uploads nothing" nothing_uploaded

ci_release
refuses "sign-release: a failed upload keeps the signed files" "The signed files stay in" sign FAKE_UPLOAD_FAIL=1
kept=$(sed -n 's/^The signed files stay in \(.*\) (RELEASE.*/\1/p' "$T/log")
check "sign-release: ... the three files are there" '[[ -f $kept/container-compose-signed && -f $kept/container-compose-signed.pkg && -f $kept/SHA256SUMS-signed ]]'
[[ -n $kept ]] && rm -rf "$(dirname "$kept")"

ci_release
refuses "sign-release: finds a changed SHA256SUMS after the upload" "SHA256SUMS changed in the release" sign FAKE_GH_MUTATE=1

# release.env is data: no command runs, and the environment wins.
ci_release
cat >"$T/work/release.env" <<EOF
SIGN_IDENTITY=Developer ID Application: X (ABCDE12345)
INSTALLER_IDENTITY="Developer ID Installer: X (ABCDE12345)"
NOTARY_PROFILE=p
TEAM_ID=ABCDE12345
EOF
expect 0 "sign-release: reads release.env" bash -c 'cd "$0" && scripts/sign-release.sh v0.2.0' "$T/work"
ci_release
printf 'SIGN_IDENTITY=$(touch %s)\nINSTALLER_IDENTITY=`touch %s`\nNOTARY_PROFILE=p\nTEAM_ID=ABCDE12345\n' "$T/pwned" "$T/pwned" >"$T/work/release.env"
refuses "sign-release: release.env values are not commands" "SIGN_IDENTITY must be" bash -c 'cd "$0" && scripts/sign-release.sh v0.2.0' "$T/work"
check "sign-release: ... nothing ran" '[[ ! -e $T/pwned ]]'
rm "$T/work/release.env"

echo "$((count - fails)) of $count release script tests passed."
[[ $fails -eq 0 ]]
