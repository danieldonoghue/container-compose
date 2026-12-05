#!/bin/bash
# release-notes.sh: write the release notes of a tag to stdout (RELEASE.md). CI uses them for the draft.
# The notes come from scripts/release-notes.md, the "Changelog:" trailers and the subjects of the
# commits since the previous tag, and the optional summary docs/releases/<tag>.md.
#
# Usage: scripts/release-notes.sh vX.Y.Z
#   If the tag does not exist yet, the notes use HEAD. Thus you can see them before you make the tag.
set -euo pipefail

die() { echo "release-notes: $*" >&2; exit 1; }

TAG=${1:-}
[[ $TAG =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "give a tag such as v1.2.3"

top=$(git rev-parse --show-toplevel)
template=$top/scripts/release-notes.md
[[ -f $template ]] || die "no template at $template"

if git rev-parse -q --verify "refs/tags/$TAG" >/dev/null; then
	end=$TAG
else
	end=HEAD
fi
# The previous release tag: the highest vX.Y.Z tag before the end commit. A pre-release tag such as
# v1.0.0-rc1 is not a release. The regular expression also makes prev safe as plain text.
prev=$({ git tag --merged "$end^" --sort=-v:refname 2>/dev/null || true; } |
	{ grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' || true; } | head -n 1)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if [[ -n $prev ]]; then
	range=$prev..$end
else
	range=$end
	prev="the first commit"
fi
# Commit text is data from contributors. Escape the Markdown and HTML characters, so a subject cannot
# close the folded list, add a link or an image, or make a heading. An @name goes into a code span, so
# GitHub does not notify that user.
md_escape() {
	sed -e 's/[][\\`*_{}<>!|#~]/\\&/g' -E -e 's/@([A-Za-z0-9][A-Za-z0-9-]*)/`@\1`/g'
}
warn_links() {
	local n
	n=$(grep -c -i -E 'https?:|www\.' "$1" || true)
	[[ $n == 0 ]] || echo "release-notes: $n line(s) in $2 contain a web address; read the notes before you publish" >&2
}

# Newest first. The release commit only repeats the status, so it is not a change.
git log --no-merges --format='%s' "$range" | { grep -v -E '^Release v[0-9]' || true; } >"$work/subjects"
warn_links "$work/subjects" "the commit subjects"
md_escape <"$work/subjects" | sed 's/^/- /' >"$work/commits"
[[ -s $work/commits ]] || echo "- No changes." >"$work/commits"

# Each "Changelog: <category> - <text>" trailer of a commit is one entry (RELEASE.md).
git log --no-merges --format='%(trailers:key=Changelog,valueonly,unfold)' "$range" |
	{ awk 'NF' || true; } >"$work/raw-trailers"
warn_links "$work/raw-trailers" "the Changelog trailers"
# A Changelog line that is not in the last paragraph of its message is not a trailer, so it is lost.
body=$(git log --no-merges --format='%B' "$range" | grep -c -E '^Changelog:' || true)
[[ $body -le $(wc -l <"$work/raw-trailers") ]] ||
	echo "release-notes: $((body - $(wc -l <"$work/raw-trailers"))) Changelog line(s) are not in the last paragraph of a commit message, so they are not in the notes" >&2
md_escape <"$work/raw-trailers" >"$work/trailers"
awk -v warn=/dev/stderr '
	function trim(s) { sub(/^[ \t]+/, "", s); sub(/[ \t]+$/, "", s); return s }
	{
		cat = "other"; text = $0
		if (match($0, /^[ \t]*[A-Za-z]+[ \t]+-[ \t]/)) {
			c = substr($0, 1, RLENGTH)
			sub(/[ \t]+-[ \t]$/, "", c)
			c = tolower(trim(c))
			if (c == "security" || c == "new" || c == "fix" || c == "behaviour") { cat = c; text = substr($0, RLENGTH + 1) }
		}
		if (cat == "other") print "release-notes: Changelog trailer without a known category: " $0 > warn
		out[cat] = out[cat] "- " trim(text) "\n"
	}
	END {
		n = split("security new fix behaviour other", order, " ")
		title["security"] = "Security fixes"; title["new"] = "New"; title["fix"] = "Fixes"
		title["behaviour"] = "Changes in behaviour"; title["other"] = "Other changes"
		sep = ""
		for (i = 1; i <= n; i++) if (order[i] in out) { printf "%s### %s\n\n%s", sep, title[order[i]], out[order[i]]; sep = "\n" }
	}
' "$work/trailers" >"$work/grouped"

if [[ -s $work/grouped ]]; then
	{
		cat "$work/grouped"
		printf '\n<details><summary>All commits</summary>\n\n'
		cat "$work/commits"
		printf '\n</details>\n'
	} >"$work/changes"
else
	# No trailers (for example before v0.2.2): the plain list of commits.
	cp "$work/commits" "$work/changes"
fi

# The summary comes from the end commit, not from the working tree, and only as a regular file: a
# symbolic link could otherwise copy another file of the machine into the notes.
summary=docs/releases/$TAG.md
mode=$(git ls-tree --format='%(objectmode)' "$end" -- "$summary")
if [[ $mode == 100644 ]]; then
	git show "$end:$summary" >"$work/summary"
elif [[ -n $mode ]]; then
	die "$summary must be a regular file"
else
	[[ ! -e $top/$summary ]] || echo "release-notes: $summary is not in $end; commit it" >&2
	printf 'container-compose %s.\n' "$TAG" >"$work/summary"
fi

# A line that is only {{SUMMARY}} or {{CHANGES}} becomes the file. TAG and prev are plain text: the
# two regular expressions above permit no special characters.
awk -v tag="$TAG" -v prev="$prev" -v summary="$work/summary" -v changes="$work/changes" '
	function cat(f,   line) { while ((getline line < f) > 0) print line; close(f) }
	$0 == "{{SUMMARY}}" { cat(summary); next }
	$0 == "{{CHANGES}}" { cat(changes); next }
	{ gsub(/\{\{TAG\}\}/, tag); gsub(/\{\{PREVIOUS_TAG\}\}/, prev); print }
' "$template"
