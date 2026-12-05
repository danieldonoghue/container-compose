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
# The previous release tag: the last vX.Y.Z tag before the end commit.
prev=$(git describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' "$end^" 2>/dev/null || true)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if [[ -n $prev ]]; then
	range=$prev..$end
else
	range=$end
	prev="the first commit"
fi
# Newest first. The release commit only repeats the status, so it is not a change.
git log --no-merges --format='- %s' "$range" | grep -v -E '^- Release v[0-9]' >"$work/commits" || true
[[ -s $work/commits ]] || echo "- No changes." >"$work/commits"

# Each "Changelog: <category> - <text>" trailer of a commit is one entry (RELEASE.md).
git log --no-merges --format='%(trailers:key=Changelog,valueonly,unfold)' "$range" |
	awk 'NF' >"$work/trailers" || true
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

summary=$top/docs/releases/$TAG.md
if [[ -f $summary ]]; then
	cp "$summary" "$work/summary"
else
	printf 'container-compose %s.\n' "$TAG" >"$work/summary"
fi

# A line that is only {{SUMMARY}} or {{CHANGES}} becomes the file. TAG and prev are plain text: the
# check above and `git describe --match` permit no special characters.
awk -v tag="$TAG" -v prev="$prev" -v summary="$work/summary" -v changes="$work/changes" '
	function cat(f,   line) { while ((getline line < f) > 0) print line; close(f) }
	$0 == "{{SUMMARY}}" { cat(summary); next }
	$0 == "{{CHANGES}}" { cat(changes); next }
	{ gsub(/\{\{TAG\}\}/, tag); gsub(/\{\{PREVIOUS_TAG\}\}/, prev); print }
' "$template"
