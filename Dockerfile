FROM --platform=$BUILDPLATFORM node:24-alpine AS frontend-deps

ARG SKIP_FRONTEND_TEST
# CI=true is set as GitHub Actions sets it, so the tools here run as they do in CI; the test stage
# sets it too
ENV CI=true

WORKDIR /srv/frontend/apps/remark42/

COPY ./frontend/apps/remark42/package.json ./frontend/apps/remark42/package-lock.json /srv/frontend/apps/remark42/

# the packages are for the checks in the next stage only: the widget build needs none of them.
# npm ci installs exactly what the lockfile holds
RUN --mount=type=cache,id=npm,target=/root/.npm \
  if [ -z "$SKIP_FRONTEND_TEST" ]; then \
    npm ci --ignore-scripts --no-audit --no-fund; \
  fi


FROM --platform=$BUILDPLATFORM frontend-deps AS test-frontend

ARG SKIP_FRONTEND_TEST
ENV CI=true

WORKDIR /srv/frontend/apps/remark42/

COPY ./frontend/apps/remark42/ /srv/frontend/apps/remark42/
# the message catalogs live with the assets embedded in the backend; the translation check and the
# unit tests below read them from there
COPY ./backend/app/webassets/assets/*.json /srv/backend/app/webassets/assets/

RUN \
  if [ -z "$SKIP_FRONTEND_TEST" ]; then \
    npm run lint && npm run type-check && npm run translation-check && npm run test:unit; \
  else \
    echo 'Skip frontend test'; \
  fi

# the widget is compiled by a go program, so this stage has go and no node. It takes the sources
# from the stage that tested them, which also puts the tests ahead of the build. No entry imports a
# package, and the build fails if one does, so it reads nothing from node_modules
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
RUN chmod +x /srv/init.sh /usr/local/bin/backup /usr/local/bin/restore /usr/local/bin/import

COPY --from=build-backend /build/backend/remark42 /srv/remark42
COPY --from=build-frontend /srv/frontend/apps/remark42/public/ /srv/web/
RUN chown -R app:app /srv
RUN ln -s /srv/remark42 /usr/bin/remark42

EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s CMD curl --fail "http://localhost:${REMARK_PORT:-8080}/ping" || exit 1

CMD ["/srv/remark42", "server"]
