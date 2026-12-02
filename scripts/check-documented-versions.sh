#!/usr/bin/env bash
# the installation page states the toolchain a source build needs, and three images name the
# deno release that checks the widget. nothing else keeps those numbers in step, and the drift
# is silent: a wrong version in the docs builds and tests exactly as well as a right one, and an
# image left behind checks with another release than the rest.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
DOC="$ROOT/site/content/docs/getting-started/installation/index.md"
GOMOD="$ROOT/backend/go.mod"
# the image the widget's checks run in, which names the deno release, and the other images
# that run deno
DENO_SOURCE="frontend/apps/remark42/Dockerfile.checks"
DENO_USERS=("Dockerfile" ".oss-scanner/Dockerfile")

fail=0

# every extraction is checked rather than allowed to come back empty, since an empty expectation
# compares equal to nothing and the check would pass by doing nothing
need() {
  local what="$1" value="$2" source="$3"
  if [[ -z "$value" ]]; then
    echo "error: could not read $what from $source" >&2
    exit 1
  fi
}

go_want=$(sed -n 's/^go \([0-9]*\.[0-9]*\).*/\1/p' "$GOMOD" | head -1)
need "the go version" "$go_want" "$GOMOD"

deno_version() {
  sed -n 's/^FROM .*denoland\/deno:[a-z]*-\([0-9][0-9.]*\).*/\1/p' "$ROOT/$1" | sort -u
}

deno_want=$(deno_version "$DENO_SOURCE")
need "the deno version" "$deno_want" "$DENO_SOURCE"
for file in "${DENO_USERS[@]}"; do
  found=$(deno_version "$file")
  need "the deno version" "$found" "$file"
  if [[ "$found" != "$deno_want" ]]; then
    echo "error: $file runs deno '$found' where $DENO_SOURCE runs '$deno_want'" >&2
    fail=1
  fi
done

check() {
  local label="$1" pattern="$2" want="$3"
  local found
  found=$(grep -oE "$pattern" "$DOC" | sort -u || true)
  if [[ -z "$found" ]]; then
    echo "error: no $label version stated in ${DOC#"$ROOT"/}, so this check has nothing to compare" >&2
    fail=1
    return
  fi
  local line
  while read -r line; do
    if [[ "$line" != "$want" ]]; then
      echo "error: ${DOC#"$ROOT"/} says '$line' where the repository says '$want'" >&2
      fail=1
    fi
  done <<< "$found"
}

check "Go" "Go [0-9]+\.[0-9]+" "Go $go_want"

if [[ "$fail" -ne 0 ]]; then
  exit 1
fi
echo "documented versions match the repository: Go $go_want; every image runs deno $deno_want"
