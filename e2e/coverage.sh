#!/bin/sh
# What the browser suite reaches in the backend.
#
# The backend runs in a container instead of in the test process, so `go test -cover` sees
# nothing. It is therefore instrumented at build time with `go build -cover`, which writes a
# profile as each instance exits.
#
# What makes a run an instrumented one is an overlay written here for every remark42 service of
# compose-e2e-test.yml, so an instance added there is measured. It is not part of that file because
# a bind mount in the short form creates its host path when it is missing, and a plain run must
# leave no trace of coverage.
set -eu

cd "$(dirname "$0")/.."

overlay=e2e/coverage/compose.yml
compose="-f compose-e2e-test.yml -f $overlay"
instances=$(docker compose -f compose-e2e-test.yml config --services | grep '^remark42')

./e2e/tls/generate.sh

# an interrupted run leaves the stack up, and `up` below would not recreate a container whose
# configuration has not changed: it would keep the mount it already holds, which the wipe just
# unlinked, and write its profile into a directory nothing can read. Start from no stack at all.
docker compose -f compose-e2e-test.yml down -v >/dev/null 2>&1 || true

rm -rf e2e/coverage
# the container writes as its own user, and this directory is generated, gitignored, and holds
# nothing but profiles
for i in $instances; do
	install -d -m 0777 "e2e/coverage/$i"
done

# the build argument goes to the one service that builds the image the others run
{
	printf 'services:\n'
	for i in $instances; do
		printf '  %s:\n    environment: [GOCOVERDIR=/coverage]\n    volumes: ["./e2e/coverage/%s:/coverage"]\n' "$i" "$i"
		if [ "$i" = remark42 ]; then
			printf '    build: {args: [COVERAGE=1]}\n'
		fi
	done
} >"$overlay"

# the stack comes down however this ends. Everything below can exit under `set -e`, and a running
# or half-stopped stack is what the next plain run would then find
# shellcheck disable=SC2064 # $compose is meant to expand now, while it is still in scope
trap "docker compose $compose down -v >/dev/null 2>&1 || true" EXIT

# shellcheck disable=SC2086 # the compose file list is deliberately split into arguments
E2E_COVERAGE=1 E2E_STAMP=$(E2E_COVERAGE=1 ./e2e/stamp.sh) \
	docker compose $compose up -d --build --quiet-pull --wait

# the suite's exit status is kept, but the instances are stopped either way. A profile is written
# as the process exits, so returning early on a failing run would discard the coverage of the run
# that most needed explaining, and leave the stack up as well.
status=0
E2E_COVERAGE=1 make e2e || status=$?

# shellcheck disable=SC2086
docker compose $compose stop -t 30 $instances

# every instance is checked, not the total: one killed while the others exited cleanly would
# otherwise merge into a plausible report with its own code reading as unreached
missing=""
for i in $instances; do
	if [ -z "$(find "e2e/coverage/$i" -name 'covcounters.*' 2>/dev/null)" ]; then
		missing="$missing $i"
	fi
done

if [ -n "$missing" ]; then
	echo "no coverage profile from:$missing"
	echo "those instances did not shut down cleanly; the report would understate them silently"
	status=1
else
	dirs=""
	for i in $instances; do
		dirs="${dirs:+$dirs,}e2e/coverage/$i"
	done
	go tool covdata textfmt -i="$dirs" -o e2e/coverage/e2e.cov_tmp
	# the same exclusion the unit profile applies, so the two can be added together
	grep -v "_mock.go" e2e/coverage/e2e.cov_tmp >e2e/coverage/e2e.cov
	rm e2e/coverage/e2e.cov_tmp
	(cd backend && go tool cover -func=../e2e/coverage/e2e.cov | tail -1)
fi

exit $status
