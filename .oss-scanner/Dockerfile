# image for anthropic's oss scanner. build from the repo root:
#   docker build -f .oss-scanner/Dockerfile .
# the root .dockerignore is a whitelist, so /src holds only backend/, frontend/apps/remark42/ and
# frontend/build/; the scanner adds .git after the build. network is available during the build only; everything
# a test needs must be fetched here.
FROM golang:1.27.2-bookworm AS go-toolchain

FROM node:26-bookworm
COPY --from=go-toolchain /usr/local/go /usr/local/go

# CI=true is set as GitHub Actions sets it, so the tools here run as they do in CI
ENV PATH="/usr/local/go/bin:/root/go/bin:${PATH}" \
    DEBIAN_FRONTEND=noninteractive \
    CI=true \
    CGO_ENABLED=1 \
    GOTOOLCHAIN=local

RUN apt-get update && apt-get install -y --no-install-recommends \
      build-essential ca-certificates curl git jq procps \
    && rm -rf /var/lib/apt/lists/*

COPY . /src
WORKDIR /src

RUN cd frontend/apps/remark42 && npm ci --ignore-scripts --no-audit --no-fund && go -C ../../build run .

# the backend embeds the built widget from app/cmd/web
RUN cp -r frontend/apps/remark42/public/. backend/app/cmd/web/ \
    && cd backend && go build -o /usr/local/bin/remark42 ./app

# backend tests compare timestamps built with time.Local and expect a non-UTC zone, as CI sets
ENV TZ=America/Chicago

RUN cd backend/app && (go test -short -count=1 -timeout=300s ./... \
    || echo 'WARNING: backend baseline tests failed')
RUN cd frontend/apps/remark42 && (node --test "app/**/*.unit.test.ts" "tasks/**/*.unit.test.ts" \
    || echo 'WARNING: frontend baseline tests failed')

# go builds and tests run offline: the backend from its committed vendor directory, which go uses
# on its own, and the widget's builder in frontend/build from the module cache the widget build filled
# above. Forcing -mod=vendor for every module would stop the builder, which has no vendor directory
ENV GOPROXY=off \
    GOSUMDB=off

CMD ["bash"]
