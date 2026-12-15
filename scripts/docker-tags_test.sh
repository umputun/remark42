#!/usr/bin/env bash
# runs docker-tags.sh against a fake gh, which answers from the variables each case sets; FAKE_COMPARE lists the
# answers of the compare endpoint as base...head=status, separated by ;
set -euo pipefail

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/docker-tags.sh
work=$(mktemp -d "${TMPDIR:-/tmp}/remark42-docker-tags.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

# the fake gh answers the calls docker-tags.sh makes, after the --jq filter; an empty answer is a 404
cat >"$work/gh" <<'GH'
#!/usr/bin/env bash
answer() {
  if [[ "${FAKE_ERROR:-}" == "$1" || "${FAKE_ERROR:-}" == "$1:${pair:-}" ]]; then
    echo "gh: Server Error (HTTP 502)" >&2
    exit 1
  fi
  if [[ -z "$2" ]]; then
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1
  fi
  echo "$2"
}
# each endpoint is answered only for the field the script reads from it, as GitHub would answer another field with
# another value
filter=""
[[ "${3:-}" == --jq ]] && filter=${4:-}
want_filter() {
  if [[ "$filter" != "$1" ]]; then
    echo "unexpected filter for $2: $filter" >&2
    exit 1
  fi
}
case "$2" in
  */compare/*)
    want_filter .status "$2"
    pair=${2##*/compare/}
    status=""
    IFS=';' read -ra known <<<"${FAKE_COMPARE:-}"
    for entry in "${known[@]}"; do
      [[ "${entry%%=*}" == "$pair" ]] && status=${entry#*=}
    done
    answer compare "$status"
    ;;
  */git/ref/tags/"$HEAD_BRANCH") # the tag of the name built, no other
    want_filter '"\(.object.type) \(.object.sha)"' "$2"
    answer ref "${FAKE_REF:-}"
    ;;
  */git/tags/"${FAKE_REF#* }") # the tag object that ref names
    want_filter .object.sha "$2"
    answer tag "${FAKE_TAG_TARGET:-}"
    ;;
  */git/ref/* | */git/tags/*) echo "unexpected lookup: $*" >&2 && exit 1 ;;
  */releases/latest)
    want_filter .tag_name "$2"
    answer latest "${FAKE_LATEST:-}"
    ;;
  *) echo "unexpected call: $*" >&2; exit 1 ;;
esac
GH
chmod +x "$work/gh"

failed=0
# check runs the script with the variables given as name=value arguments and compares its tags and exit status
check() {
  local name="$1" want="$2" want_status="$3"
  shift 3
  local got status=0
  got=$(env PATH="$work:$PATH" REPO=umputun/remark42 HEAD_SHA=aaa "$@" bash "$script" 2>/dev/null | paste -sd, -) || status=$?
  if [[ "$got" != "$want" || "$status" != "$want_status" ]]; then
    printf 'FAIL: %s: got "%s" exit %s, want "%s" exit %s\n' "$name" "$got" "$status" "$want" "$want_status" >&2
    failed=1
    return
  fi
  printf 'PASS: %s\n' "$name"
}

# aaa is the built commit; ppp the commit of the image master points at now
check "master, newer than the image published" master 0 HEAD_BRANCH=master PUBLISHED_SHA=ppp \
  FAKE_COMPARE="aaa...master=identical;ppp...aaa=ahead"
check "master, a docs commit pushed after it" master 0 HEAD_BRANCH=master PUBLISHED_SHA=ppp \
  FAKE_COMPARE="aaa...master=ahead;ppp...aaa=ahead"
check "master, older than the image published, finished late" "" 0 HEAD_BRANCH=master PUBLISHED_SHA=ppp \
  FAKE_COMPARE="aaa...master=ahead;ppp...aaa=behind"
check "master, the same commit again" master 0 HEAD_BRANCH=master PUBLISHED_SHA=aaa \
  FAKE_COMPARE="aaa...master=identical;aaa...aaa=identical"
check "master, the published image's commit is gone from the history" master 0 HEAD_BRANCH=master PUBLISHED_SHA=ppp \
  FAKE_COMPARE="aaa...master=identical"
check "master, the published image's commit is off the rewritten history" master 0 HEAD_BRANCH=master PUBLISHED_SHA=ppp \
  FAKE_COMPARE="aaa...master=identical;ppp...aaa=diverged"
check "master, no published image to compare with" master 0 HEAD_BRANCH=master PUBLISHED_SHA= \
  FAKE_COMPARE="aaa...master=identical" FAKE_ERROR=compare:...aaa
check "master, a commit no longer on master" "" 0 HEAD_BRANCH=master PUBLISHED_SHA=ppp \
  FAKE_COMPARE="aaa...master=diverged;ppp...aaa=ahead"
check "master, reset to an older commit after the build" "" 0 HEAD_BRANCH=master PUBLISHED_SHA=ppp \
  FAKE_COMPARE="aaa...master=behind;ppp...aaa=ahead"
check "master, a commit GitHub doesn't know" "" 0 HEAD_BRANCH=master PUBLISHED_SHA=ppp FAKE_COMPARE="ppp...aaa=ahead"
check "master can't be read" "" 1 HEAD_BRANCH=master PUBLISHED_SHA=ppp FAKE_COMPARE="aaa...master=identical" FAKE_ERROR=compare
check "the published commit can't be compared" "" 1 HEAD_BRANCH=master PUBLISHED_SHA=ppp \
  FAKE_COMPARE="aaa...master=ahead;ppp...aaa=behind" FAKE_ERROR=compare:ppp...aaa
check "latest release" "v12.19.10,latest" 0 HEAD_BRANCH=v12.19.10 FAKE_REF="commit aaa" FAKE_LATEST=v12.19.10
check "annotated tag of the latest release" "v12.19.10,latest" 0 \
  HEAD_BRANCH=v12.19.10 FAKE_REF="tag ttt" FAKE_TAG_TARGET=aaa FAKE_LATEST=v12.19.10
check "annotated tag on another commit" "" 0 HEAD_BRANCH=v12.19.10 FAKE_REF="tag ttt" FAKE_TAG_TARGET=bbb FAKE_LATEST=v12.19.10
check "annotated tag can't be read" "" 1 HEAD_BRANCH=v12.19.10 FAKE_REF="tag ttt" FAKE_TAG_TARGET=aaa FAKE_ERROR=tag \
  FAKE_LATEST=v12.19.10
check "earlier release rebuilt" v12.19.9 0 HEAD_BRANCH=v12.19.9 FAKE_REF="commit aaa" FAKE_LATEST=v12.19.10
check "fix for an older line" v12.18.20 0 HEAD_BRANCH=v12.18.20 FAKE_REF="commit aaa" FAKE_LATEST=v12.19.10
check "release tag not published as a release yet" v12.19.11 0 HEAD_BRANCH=v12.19.11 FAKE_REF="commit aaa" FAKE_LATEST=v12.19.10
check "branch named like a release, no such tag" "" 0 HEAD_BRANCH=v12.19.10 FAKE_LATEST=v12.19.10
check "branch named like a release, the tag is elsewhere" "" 0 HEAD_BRANCH=v12.19.10 FAKE_REF="commit bbb" FAKE_LATEST=v12.19.10
check "tag can't be read" "" 1 HEAD_BRANCH=v12.19.10 FAKE_REF="commit aaa" FAKE_ERROR=ref
check "latest release can't be read" v12.19.10 1 HEAD_BRANCH=v12.19.10 FAKE_REF="commit aaa" FAKE_ERROR=latest
check "other branch" "" 0 HEAD_BRANCH=feature
check "pre-release name" "" 0 HEAD_BRANCH=v12.19.10-rc1 FAKE_REF="commit aaa" FAKE_LATEST=v12.19.10-rc1

exit "$failed"
