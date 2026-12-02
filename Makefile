OS=linux
ARCH=amd64
GITHUB_REF=$(shell git rev-parse --symbolic-full-name HEAD)
GITHUB_SHA=$(shell git rev-parse --short HEAD)
CLEANUP_RELEASE_ASSETS=$(CURDIR)/scripts/cleanup-release-assets.sh

bin:
	@set -e; \
		./scripts/prepare-release-assets.sh; \
		trap '$(CLEANUP_RELEASE_ASSETS)' EXIT; \
		cd backend && CGO_ENABLED=0 GOOS=$(OS) GOARCH=$(ARCH) go build -o ../remark42 -ldflags "-X main.revision=$(GITHUB_REF)-$(GITHUB_SHA) -s -w" ./app

docker:
	DOCKER_BUILDKIT=1 docker build -t umputun/remark42 -t ghcr.io/umputun/remark42 --build-arg GITHUB_REF=$(GITHUB_REF) --build-arg GITHUB_SHA=$(GITHUB_SHA) \
		--build-arg CI=true --build-arg SKIP_FRONTEND_TEST=true --build-arg SKIP_BACKEND_TEST=true .

release:
	@set -e; \
		trap '$(CLEANUP_RELEASE_ASSETS)' EXIT; \
		goreleaser release --snapshot --clean --skip=publish

race_test:
	cd backend/app && go test -race -timeout=300s -count 1 ./...

backend:
	docker compose -f compose-dev-backend.yml build

rundev:
	SKIP_BACKEND_TEST=true SKIP_FRONTEND_TEST=true GITHUB_REF=$(GITHUB_REF) GITHUB_SHA=$(GITHUB_SHA) CI=true \
		docker compose -f compose-private.yml build
	docker compose -f compose-private.yml up

# stamped the same way the suite stamps a stack it starts itself, so one brought up here is
# accepted instead of rejected as belonging to another checkout
e2e-up:
	./e2e/tls/generate.sh
	E2E_STAMP=$$(./e2e/stamp.sh) docker compose -f compose-e2e-test.yml up -d --build --quiet-pull --wait

e2e-down:
	docker compose -f compose-e2e-test.yml down -v

# the suite brings the stack up itself when it finds none, so e2e-up is only worth running
# to keep the containers between invocations
e2e:
	cd e2e && go test -tags=e2e -count 1 -parallel 4 -timeout 20m ./...

e2e-ui:
	cd e2e && E2E_HEADLESS=false E2E_KEEP=1 go test -tags=e2e -count 1 -parallel 4 -v -timeout 20m ./...

# what the browser suite reaches in the backend, which the profile from `go test` cannot show: the
# binary is instrumented at build time instead. compose-e2e-coverage.yml is the overlay that does
# it, and it names the instrumented instances.
e2e-cover:
	./e2e/coverage.sh

# everything deno checks without a build: the widget's type check and linter, the format check of
# the whole repository, the translation check, the unit tests and the remark_config snippets of
# the docs and the example pages, all run by deno in an image built on the spot from
# frontend/apps/remark42/Dockerfile.checks. Nothing is installed on the host.
# CHECKS picks any of the tasks in frontend/apps/remark42/deno.json, for example
# `make frontend-checks CHECKS="types lint"`, or `CHECKS=size` after a build
CHECKS ?= check translation:check test snippets:check
frontend-checks:
	@[ -n "$(strip $(CHECKS))" ] || { echo "CHECKS names no task" >&2; exit 2; }
	@id=$$(docker build -q -f frontend/apps/remark42/Dockerfile.checks frontend/apps/remark42) && \
		for check in $(CHECKS); do \
			docker run --rm -v "$(CURDIR):/repo:ro" "$$id" "$$check" || exit 1; \
		done

# the two targets below write into the checkout, as the user who runs make: the image's own user
# is root, and a file it created would belong to root on Linux. Rootless Docker maps the root of
# a container to that user already, and any other user to an id that cannot write to the checkout
FRONTEND_WRITE = docker run --rm \
	$$(docker info -f '{{.SecurityOptions}}' 2>/dev/null | grep -q rootless || echo --user "$$(id -u):$$(id -g)") \
	-v "$(CURDIR):/repo"

# applies what the formatter can fix anywhere in the repository and the linter in the widget, in
# the same image, and writes the changed files back into the checkout
frontend-format:
	@id=$$(docker build -q -f frontend/apps/remark42/Dockerfile.checks frontend/apps/remark42) && \
		$(FRONTEND_WRITE) "$$id" fix

# reads the messages out of the widget's sources and writes them into every catalogue in
# backend/app/webassets/assets, in the same image. It stops when a message of en.json is no
# longer in the sources; ARGS=--allow-removal confirms the removal
frontend-translations:
	@id=$$(docker build -q -f frontend/apps/remark42/Dockerfile.checks frontend/apps/remark42) && \
		$(FRONTEND_WRITE) "$$id" translation:extract $(ARGS) && \
		$(FRONTEND_WRITE) "$$id" translation:generate

.PHONY: bin docker release race_test backend rundev e2e e2e-up e2e-down e2e-ui e2e-cover frontend-checks frontend-format frontend-translations
