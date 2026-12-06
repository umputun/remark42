# everything run over the widget's sources ahead of the build: the type check, the linter, the
# format check, the translation check and the unit tests. All of it is deno, set up as tasks in
# deno.json; the image holds that one binary, and no packages are installed
FROM --platform=$BUILDPLATFORM denoland/deno:alpine-2.9.8 AS test-frontend

ARG SKIP_FRONTEND_TEST
ENV DENO_NO_PROMPT=1 NO_COLOR=1

WORKDIR /srv/frontend/apps/remark42/

COPY ./frontend/apps/remark42/ /srv/frontend/apps/remark42/
# the type check and lint settings, and the format settings outside the widget, which the widget's
# deno.json takes as a workspace member
COPY ./deno.json /srv/deno.json
# what the checks read of the assets embedded in the backend: the message catalogs, for the
# translation check and the unit tests, and counter.mjs, which is type checked and linted with
# the widget's sources. The format check covers what is copied here, not the whole repository
COPY ./backend/app/webassets/assets/*.json ./backend/app/webassets/assets/counter.mjs /srv/backend/app/webassets/assets/

RUN \
  if [ -z "$SKIP_FRONTEND_TEST" ]; then \
    deno task check && deno task translation:check && deno task test; \
  else \
    echo 'Skip frontend test'; \
  fi

# the widget is compiled by a go program, so this stage has go and nothing else. It takes the sources
# from the stage that tested them, which also puts the tests ahead of the build. No entry imports a
# package, and the build fails if one does
FROM --platform=$BUILDPLATFORM umputun/baseimage:buildgo-v1.21.1 AS build-frontend

ARG SKIP_FRONTEND_BUILD

COPY --from=test-frontend /srv/frontend/apps/remark42/ /srv/frontend/apps/remark42/
COPY ./frontend/build/ /srv/frontend/build/

WORKDIR /srv/frontend/build/

RUN --mount=type=cache,id=gomod,target=/go/pkg/mod \
  if [ -z "$SKIP_FRONTEND_BUILD" ]; then \
    go run .; \
  else \
    mkdir -p /srv/frontend/apps/remark42/public; \
    echo 'Skip frontend build'; \
  fi

FROM umputun/baseimage:buildgo-v1.21.1 AS build-backend

ARG CI
ARG GITHUB_REF
ARG GITHUB_SHA
ARG GIT_BRANCH
ARG SKIP_BACKEND_TEST
ARG BACKEND_TEST_TIMEOUT

# install gcc in order to be able to go test package with -race
RUN apk --no-cache add gcc libc-dev

ADD backend /build/backend
# to embed the frontend files statically into Remark42 binary
COPY --from=build-frontend /srv/frontend/apps/remark42/public/ /build/backend/app/cmd/web/
WORKDIR /build/backend

RUN echo go version: `go version`

# run tests
RUN \
    cd app && \
    if [ -z "$SKIP_BACKEND_TEST" ] ; then \
        CGO_ENABLED=1 go test -race -p 1 -timeout="${BACKEND_TEST_TIMEOUT:-300s}" -covermode=atomic -coverprofile=/profile.cov_tmp ./... && \
        cat /profile.cov_tmp | grep -v "_mock.go" > /profile.cov && \
        golangci-lint run --config ../.golangci.yml ./... ; \
    else \
      echo "skip backend tests and linter" \
    ; fi

# COVERAGE builds an instrumented binary that writes a profile to GOCOVERDIR as it exits, which
# is what lets the e2e suite report what it reached. It is an argument and not an environment
# variable because the instrumented binary is a different build, and it must not be what a
# published image ships.
ARG COVERAGE

RUN \
    version="$(/script/version.sh)" && \
    echo "version=$version" && \
    if [ "$COVERAGE" = "1" ] ; then \
        go build -cover -covermode=atomic -coverpkg=./... -o remark42 -ldflags "-X main.revision=${version}" ./app ; \
    else \
        go build -o remark42 -ldflags "-X main.revision=${version} -s -w" ./app ; \
    fi

FROM umputun/baseimage:app-v1.21.1

ARG GITHUB_SHA

LABEL org.opencontainers.image.authors="Umputun <umputun@gmail.com>" \
      org.opencontainers.image.description="Remark42 comment engine" \
      org.opencontainers.image.documentation="https://remark42.com/docs/getting-started/" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.source="https://github.com/umputun/remark42" \
      org.opencontainers.image.title="Remark42" \
      org.opencontainers.image.url="https://remark42.com/" \
      org.opencontainers.image.revision="${GITHUB_SHA}"

WORKDIR /srv

COPY docker-init.sh /srv/init.sh
ADD backend/scripts/backup.sh /usr/local/bin/backup
ADD backend/scripts/restore.sh /usr/local/bin/restore
ADD backend/scripts/import.sh /usr/local/bin/import
ADD backend/scripts/healthcheck.sh /usr/local/bin/healthcheck
RUN chmod +x /srv/init.sh /usr/local/bin/backup /usr/local/bin/restore /usr/local/bin/import /usr/local/bin/healthcheck

COPY --from=build-backend /build/backend/remark42 /srv/remark42
COPY --from=build-frontend /srv/frontend/apps/remark42/public/ /srv/web/
RUN chown -R app:app /srv
RUN ln -s /srv/remark42 /usr/bin/remark42

EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s CMD ["/usr/local/bin/healthcheck"]

CMD ["/srv/remark42", "server"]
