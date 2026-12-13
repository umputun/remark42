#!/usr/bin/env bash
# prints the tags the docker image built from HEAD_SHA for HEAD_BRANCH may move, one per line, and nothing when it
# may move none. The docker workflow runs it right before it moves them, as runs can finish out of order, be re-run
# later, or come from a branch named like a release:
#   - master, when HEAD_SHA is on master and not older than PUBLISHED_SHA, the commit of the image master points at
#     now, which may be empty when that can't be read; a newer commit that builds no image, such as a change of the
#     docs, doesn't hold it back
#   - vX.Y.Z, when HEAD_BRANCH is a tag of that name on HEAD_SHA, and latest as well when it is the latest release
# it reads the repository REPO through `gh api` and exits with an error when GitHub can't be asked
set -euo pipefail

: "${REPO:?}" "${HEAD_BRANCH:?}" "${HEAD_SHA:?}"
PUBLISHED_SHA=${PUBLISHED_SHA:-}

# ask prints the answer of `gh api` to its arguments, or nothing for a 404, and fails on any other error
ask() {
  local out
  if out=$(gh api "$@" 2>&1); then
    printf '%s\n' "$out"
    return 0
  fi
  if [[ "$out" == *"HTTP 404"* ]]; then
    return 0
  fi
  echo "error: gh api $*: $out" >&2
  return 1
}

# relation prints how commit $2 stands to commit $1: ahead, behind, identical, diverged, or nothing when one is unknown
relation() {
  ask "repos/$REPO/compare/$1...$2" --jq .status
}

if [[ "$HEAD_BRANCH" == master ]]; then
  # assigned first: set -e does not see a failure inside the word a case statement tests
  on_master=$(relation "$HEAD_SHA" master)
  case "$on_master" in
    ahead | identical) ;;
    *)
      echo "$HEAD_SHA is not on master any more, the image moves no tag" >&2
      exit 0
      ;;
  esac
  if [[ -z "$PUBLISHED_SHA" ]]; then
    echo master
    exit 0
  fi
  against_published=$(relation "$PUBLISHED_SHA" "$HEAD_SHA")
  case "$against_published" in
    behind)
      echo "master points at the image of $PUBLISHED_SHA, newer than $HEAD_SHA, the image moves no tag" >&2
      ;;
    *) echo master ;; # newer, the same, or a commit the history of master no longer has
  esac
  exit 0
fi

if [[ ! "$HEAD_BRANCH" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "$HEAD_BRANCH is neither master nor a release, no tag" >&2
  exit 0
fi

# the ref of an annotated tag points at a tag object, which points at the commit
ref=$(ask "repos/$REPO/git/ref/tags/$HEAD_BRANCH" --jq '"\(.object.type) \(.object.sha)"')
if [[ -z "$ref" ]]; then
  echo "there is no tag $HEAD_BRANCH, a branch of that name moves no tag" >&2
  exit 0
fi
read -r kind sha <<<"$ref"
if [[ "$kind" == tag ]]; then
  sha=$(ask "repos/$REPO/git/tags/$sha" --jq .object.sha)
fi
if [[ "$sha" != "$HEAD_SHA" ]]; then
  echo "tag $HEAD_BRANCH is on ${sha:-unknown}, the image of $HEAD_SHA moves no tag" >&2
  exit 0
fi
echo "$HEAD_BRANCH"

# a rebuild of an earlier release, or a fix released for an older line, refreshes its own tag only
latest=$(ask "repos/$REPO/releases/latest" --jq .tag_name)
if [[ "$latest" == "$HEAD_BRANCH" ]]; then
  echo latest
else
  echo "the latest release is ${latest:-none}, $HEAD_BRANCH doesn't move latest" >&2
fi
