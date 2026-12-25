#!/usr/bin/env bash
# parses every compose file of the repository, so a mistake in one nobody starts in CI is found.
# compose-e2e-coverage.yml is an overlay with no image of its own and parses only on top of its base
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

files=()
while IFS= read -r -d '' file; do
  files+=("$file")
done < <(git ls-files -z '*compose*.yml' '*compose*.yaml' ':!:*/vendor/*' ':!:compose-e2e-coverage.yml')
if [[ "${#files[@]}" -eq 0 ]]; then
  echo "error: no compose file found" >&2
  exit 1
fi

for file in "${files[@]}"; do
  docker compose -f "$file" config --quiet
done
docker compose -f compose-e2e-test.yml -f compose-e2e-coverage.yml config --quiet
echo "${#files[@]} compose files parse, and the coverage overlay on its base"
