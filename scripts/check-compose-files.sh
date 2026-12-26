#!/usr/bin/env bash
# parses every compose file of the repository, so a mistake in one nobody starts in CI is found
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

files=()
while IFS= read -r -d '' file; do
  files+=("$file")
done < <(git ls-files -z '*compose*.yml' '*compose*.yaml' ':!:*/vendor/*')
if [[ "${#files[@]}" -eq 0 ]]; then
  echo "error: no compose file found" >&2
  exit 1
fi

for file in "${files[@]}"; do
  docker compose -f "$file" config --quiet
done
echo "${#files[@]} compose files parse"
