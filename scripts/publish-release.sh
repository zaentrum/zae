#!/bin/sh
# Publishes the files a release run built and attested as the GitHub release of
# a tag. release.yml runs it after the attestations, on those very files.
#
#   sh scripts/publish-release.sh <tag> <dir>
#
# <dir> holds GoReleaser's archives, checksums.txt and CHANGELOG.md. gh needs
# GH_TOKEN and, outside a clone, GH_REPO.
#
# The release is a draft until every file is on it and reads back byte for byte.
# A release that is public already is compared and never changed. A tag with a
# pre-release part (vX.Y.Z-rc.N) is published as a pre-release, never as latest.
set -eu

fail() {
  echo "::error::$*" >&2
  exit 1
}

[ $# -eq 2 ] || fail "usage: publish-release.sh <tag> <dir>"
tag=$1
dir=$2
case $tag in
  *[!0-9A-Za-z.+-]*) fail "not a release tag: $tag" ;;
  v[0-9]*) ;;
  *) fail "not a release tag: $tag" ;;
esac
case $tag in
  *-*) prerelease=true ;;
  *) prerelease=false ;;
esac

# The files of the release: what checksums.txt lists, and checksums.txt.
for name in checksums.txt CHANGELOG.md; do
  [ -f "$dir/$name" ] || fail "$dir has no $name"
done
if command -v sha256sum >/dev/null 2>&1; then sum="sha256sum"; else sum="shasum -a 256"; fi
(cd "$dir" && $sum -c checksums.txt >/dev/null) ||
  fail "the files in $dir are not the ones checksums.txt lists"
files=$(awk '{ print $2 }' "$dir/checksums.txt")
files=$(echo $files checksums.txt)

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# The names of the files the release holds.
held() {
  gh release view "$tag" --json assets --jq '.assets[].name'
}

# The names in $1 that this run did not build.
unbuilt() {
  for name in $1; do
    case " $files " in
      *" $name "*) ;;
      *) echo "$name: not built by this run" ;;
    esac
  done
}

# How the release's files differ from the built ones, a line each. It returns 1
# where the release cannot be read, which is not the same as no difference.
differences() {
  names=$(held) || return 1
  unbuilt "$names"
  rm -rf "$tmp/held"
  mkdir "$tmp/held" || return 1
  if [ -n "$names" ]; then
    gh release download "$tag" --dir "$tmp/held" || return 1
  fi
  for name in $files; do
    if [ ! -f "$tmp/held/$name" ]; then
      echo "$name: not on the release"
    elif ! cmp -s "$dir/$name" "$tmp/held/$name"; then
      echo "$name: differs"
    fi
  done
}

# Every release, drafts too: tag, draft, pre-release.
releases() {
  gh release list --limit 1000 --json tagName,isDraft,isPrerelease \
    --jq '.[] | "\(.tagName) \(.isDraft) \(.isPrerelease)"'
}

# A list that cannot be read ends the run here, rather than passing for "no
# release yet".
all=$(releases)
mine=$(printf '%s\n' "$all" | awk -v tag="$tag" '$1 == tag')
[ "$(printf '%s\n' "$mine" | grep -c .)" -le 1 ] ||
  fail "more than one release for $tag: delete all but one, then run again"

if [ -z "$mine" ]; then
  gh release create "$tag" --draft --verify-tag --title "$tag" \
    --notes-file "$dir/CHANGELOG.md" --prerelease="$prerelease"
  draft=true
else
  draft=$(echo "$mine" | awk '{ print $2 }')
  marked=$(echo "$mine" | awk '{ print $3 }')
fi

if [ "$draft" != true ]; then
  found=$(differences) || fail "could not read the release $tag: nothing changed"
  if [ -n "$found" ]; then
    printf '%s\n' "$found" >&2
    fail "release $tag is public already and its files are not the ones this run built and attested" \
      "($(printf '%s\n' "$found" | paste -s -d ';' -)). The public release stands and this run changed nothing:" \
      "finish the release with scripts/release.py finish $tag --no-wait of zaentrum/zaentrum."
  fi
  if [ "$prerelease" = true ] && [ "$marked" != true ]; then
    fail "release $tag holds these files but is not marked as a pre-release: gh release edit $tag --prerelease"
  fi
  echo "release $tag holds these files already: nothing published"
  exit 0
fi

# A draft: a run that stopped here left it, or the line above made it.
names=$(held) || fail "could not read the release $tag"
extra=$(unbuilt "$names")
[ -z "$extra" ] ||
  fail "release $tag is a draft that holds other files ($(printf '%s\n' "$extra" | paste -s -d ';' -))." \
    "Delete them or the draft, then run again."

set --
for name in $files; do
  set -- "$@" "$dir/$name"
done
gh release upload "$tag" "$@" --clobber

found=$(differences) || fail "could not read the release $tag: it stays a draft"
[ -z "$found" ] ||
  fail "release $tag stays a draft, it does not hold what was uploaded" \
    "($(printf '%s\n' "$found" | paste -s -d ';' -))"

# Latest is the highest full release: a tag that is run again after a newer
# release does not take latest back. The releases are listed again, as a newer
# one may have been published meanwhile.
latest=false
if [ "$prerelease" = false ]; then
  all=$(releases) || fail "could not list the releases: $tag stays a draft"
  newest=$({
    printf '%s\n' "$all" | awk '$2 == "false" && $3 == "false" && $1 !~ /-/ { print $1 }'
    echo "$tag"
  } | sort -V | tail -n 1)
  [ "$newest" != "$tag" ] || latest=true
fi
gh release edit "$tag" --draft=false --prerelease="$prerelease" --latest="$latest"
echo "release $tag published (pre-release $prerelease, latest $latest): $files"
