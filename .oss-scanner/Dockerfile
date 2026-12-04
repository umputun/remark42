# image for anthropic's oss scanner. build from the repo root:
#   docker build -f .oss-scanner/Dockerfile .
# the root .dockerignore is a whitelist, so /src holds only backend/, frontend/apps/remark42/ and
# frontend/build/; the scanner adds .git after the build. network is available during the build only; everything
# a test needs must be fetched here.
FROM denoland/deno:bin-2.9.8 AS deno

# go builds the backend and the widget; deno, one binary, runs the widget's unit tests
FROM golang:1.27.2-bookworm
COPY --from=deno /deno /usr/local/bin/deno

# CI=true is set as GitHub Actions sets it, so the tools here run as they do in CI. deno asks
# nothing and looks for no newer release, as the scanner runs with no terminal and no network
ENV DEBIAN_FRONTEND=noninteractive \
    CI=true \
    CGO_ENABLED=1 \
    GOTOOLCHAIN=local \
    DENO_NO_PROMPT=1 \
    DENO_NO_UPDATE_CHECK=1 \
    NO_COLOR=1

RUN apt-get update && apt-get install -y --no-install-recommends \
      build-essential ca-certificates curl git jq procps \
    && rm -rf /var/lib/apt/lists/*

COPY . /src
WORKDIR /src

RUN cd frontend/apps/remark42 && go -C ../../build run .

# the backend embeds the built widget from app/cmd/web
RUN cp -r frontend/apps/remark42/public/. backend/app/cmd/web/ \
    && cd backend && go build -o /usr/local/bin/remark42 ./app

# backend tests compare timestamps built with time.Local and expect a non-UTC zone, as CI sets
ENV TZ=America/Chicago

RUN cd backend/app && (go test -short -count=1 -timeout=300s ./... \
    || echo 'WARNING: backend baseline tests failed')
RUN cd frontend/apps/remark42 && (deno task test \
    || echo 'WARNING: frontend baseline tests failed')

# go builds and tests run offline: the backend from its committed vendor directory, which go uses
# on its own, and the widget's builder in frontend/build from the module cache the widget build filled
# above. Forcing -mod=vendor for every module would stop the builder, which has no vendor directory
ENV GOPROXY=off \
    GOSUMDB=off

CMD ["bash"]
