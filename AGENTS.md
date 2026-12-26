# Remark42 Development Guidelines

## Issues, Discussions and Pull Requests

The same rules as `CONTRIBUTING.md`, for an agent working on behalf of someone who is not a maintainer.

- **Bug, documentation and translation fixes go straight to a PR.**
- **Other changes need a maintainer's agreement before a PR.** This includes features, new options or providers, dependency or tooling changes and refactoring. A maintainer's instruction to make the change counts as agreement. Without agreement, open or find an issue describing what should change and why, say there that you can make the PR, and stop until a maintainer agrees to the change.
- **Issues are for bugs and concrete changes.** A question, a setup or configuration problem, or an idea that still needs discussion belongs in Discussions (Q&A or Ideas).

## Build/Test/Lint Commands

- **Backend**:
  - Run server: `cp compose-dev-backend.yml compose-private.yml` once (`compose-private.yml` is gitignored), then `make rundev`
  - Build: `make backend` builds the development Docker image from `compose-dev-backend.yml`
  - Race test: `make race_test`
- **Backend Testing**:
  - Run all tests: `cd backend/app && go test -timeout=300s -count 1 ./...`
  - Run single test: `cd backend/app && go test -run TestName ./path/to/package`
  - Example tests: `cd backend/_example/memory_store && go test -race ./... && go build -race ./...`
- **Frontend**: the widget has no `package.json` and installs no packages, on the host or in an image.
  Go builds it; one deno binary does the rest, as the tasks in `frontend/deno.json`. Node is not used.
  - Development: `cd frontend && go -C build run . -serve`
  - Build: `cd frontend && go -C build run .`, the go program in `frontend/build`
    (esbuild through its go API). Its own tests: `cd frontend/build && go test ./...`
  - Checks: `make frontend-checks` runs the type check, the linter, the format check, the translation
    check, the unit tests and the snippet check, in an image built on the spot from
    `frontend/Dockerfile.checks`, which holds the deno binary. `CHECKS="types lint"` picks some,
    or any other task; `make frontend-format` applies what the formatter and the linter can fix.
  - Formatting covers the whole repository, not only the widget: Markdown, YAML, JSON, HTML, CSS and XML,
    set up in the root `deno.json` with 120 columns and double quotes; the widget's own `deno.json` keeps
    single quotes for its sources. `fmt.exclude` there lists what it leaves
    out and why, such as `site/layouts/` (Hugo templates, which the formatter breaks); Go templates (`.tmpl`)
    are not formatted. Run `make frontend-format` after editing any of those files. The server replaces `site_id:"remark"` in the demo pages as written, so the
    `// deno-fmt-ignore` line above it stays. A Markdown table wider than 120 columns once padded
    has a `<!-- deno-fmt-ignore -->` line directly above it and is kept as written; a narrower one is formatted.
  - Tests alone: `make frontend-checks CHECKS=test`, or `deno task test` in `frontend` with deno
    installed. The widget's tests are these and the e2e suite. `*.unit.test.ts` files use `node:test`,
    which deno provides, and run straight from source; the task refuses any import that would have
    to be fetched, so a test that needs a package goes red. A test of a module that reads the
    browser as it loads imports `app/tests/browser-globals.ts` first.
  - Translations: `make frontend-translations` writes the catalogues from the sources;
    `make frontend-checks CHECKS=translation:check` checks them.
  - Imports are relative and name the extension, `./types.ts`, in every file. See `frontend/AGENTS.md`.
- **End-to-end**: `make e2e` drives the widget in a real browser; see `e2e/README.md`. Build-tagged, so `go test ./...` never runs it.
- **Lint**:
  - Backend: `cd backend && golangci-lint run`
  - Example lint: `cd backend/_example/memory_store && golangci-lint run --config ../../.golangci.yml`
  - Frontend: `make frontend-checks`
  - **Before committing**: run the tests and the linter on both the backend and `backend/_example/memory_store`.
    The example builds against the backend through a `replace` directive, so a backend change can break it,
    and CI checks it in a step of its own.
- **Go module changes**:
  - **Any** change to `backend/go.mod` or `backend/go.sum` requires `go mod tidy` in `backend/_example/memory_store` in the same commit. That covers dependency bumps, adding or removing a dependency, and changing the `go` directive, not only version updates.
  - Only `go mod tidy` there, not `go mod vendor`: the example's vendor directory is gitignored (`.gitignore:26`), so its output is never committed, while a stale local copy silently becomes what the example resolves against.
  - The example module replaces `github.com/umputun/remark42/backend` with `../../`, so it carries the backend's dependencies as indirect entries. Leaving them stale fails the `test examples` CI step with `go: updates to go.mod needed; to update it: go mod tidy`.
  - This applies to Dependabot pull requests too: the bot updates `backend/` only, so its Go module PRs need the example tidied before they can go green.

## Backend Test Determinism

Backend tests must never depend on how fast the machine is. CI runs them under `-race` with coverage on a shared runner, so any test that assumes an operation finishes within some duration eventually fails on a rerun-and-it-passes basis.

- **Wait on a condition, never on a duration.** Use `require.Eventually` / `require.EventuallyWithT` to poll for the state the assertion needs, and `require.Never` when the point is that something did _not_ happen. A bare `time.Sleep` before an assertion is a defect; sleeping until a deadline you computed, as `waitPastMillisecond` does, is not.
- **Polling closures must not touch `*testing.T`.** testify runs them on a separate goroutine, where `t.FailNow` is undefined behaviour. Assert on the `*assert.CollectT` that `EventuallyWithT` hands the closure, so the real error also lands in the failure message.
- **Mind the rate limiter when polling over HTTP.** Route groups are capped independently and most of the caps are hard-coded in `rest.go`, out of reach of a test: `/auth/` at 2 req/s and the admin, protected and image routes at 10 req/s, with the routes every widget calls as it loads raised through `widgetLoadLimiter`: `GET /auth/status` and, for a signed-in reader, `/user` at 20, and `GET /config` and `/find` at the open-route limit or 20, whichever is higher (100 under `startupT`). Two are settable: the open-route group via `openRouteLimiter` (100 in `startupT`), and the comment, vote, subscription and picture upload routes via the exported `UpdateLimiter` (10 when unset). Poll with the existing constants rather than a new number, `httpPoll` for anything issuing an HTTP request and `pollInterval` only for in-process or filesystem checks, or the poll manufactures the 429s it then has to interpret.
- **When a test needs time to have passed, pin the clock input rather than waiting for it:** `os.Chtimes` for file ages, an explicit `store.Comment.Timestamp` for anything that formats a timestamp.
- **Prefer a `testing/synctest` bubble** where the code under test has no real I/O. Inside one the clock is fake, so `time.Sleep` is instant and deterministic. `app/notify`, `app/store/service`, `app/store/image`, `app/store/engine`, `app/providers`, `app/migrator`, `app/rest/api`, `app/rest/proxy`, `app/cmd` and `_example/memory_store/accessor` already use it, and most surviving `time.Sleep` calls live in them.
- **Helpers fail loudly.** A wait that gives up must call `t.Fatal`/`require` naming what it was waiting for, never return silently and leave the next assertion to fail with something unrelated. Because these packages run `goleak.VerifyTestMain`, a failing helper also exits the test goroutine, so anything that started a server in a goroutine must `defer cancel()` or `defer srv.Shutdown()` right after launching it; otherwise a failed readiness wait is reported as a goroutine leak rather than the failure that caused it.
- **Take ports and paths from outside the test.** Ports come from the kernel with `net.Listen("tcp", "127.0.0.1:0")`, files from `t.TempDir()`. `go test ./...` runs package binaries concurrently, so a number out of a fixed range or a fixed name under `/tmp` lets two of them collide. Probe on 127.0.0.1, not `:0`: on macOS a wildcard bind succeeds on a port another process holds on 127.0.0.1 only, and the test's requests then reach that process. Then probe the same port on all addresses: on macOS, an outgoing connection from another local address can prevent a wildcard bind even when the port is free on 127.0.0.1.
- **Close idle connections before shutting a test server down.** Clients built as `http.Client{Timeout: x}` share `http.DefaultTransport`, and `Shutdown` waits on their keep-alive connections until its own deadline expires.
- **Keep the test timeout budgets aligned.** `Makefile`, `ci-backend.yml`, `release.yml` and the command above all use `-timeout=300s`; the wait helpers allow 30s per condition, so a shorter per-package budget turns a slow runner into a timeout panic instead of a readable failure.

Backend tests share `UnusedPort` and `WaitHTTP` in `app/internal/testserver`. Keep them in step with `chooseUnusedPort` and `waitForHTTPServerStart` in `_example/memory_store/server/rpc_test.go`, which belongs to a separate module. The TCP-only waits stay local to `app/cmd` and `app/rest/api`.

## Release Procedure

Remark42 uses two tags for each release:

- `vX.Y.Z` - product release tag used by GitHub releases, GoReleaser binary artifacts, and Docker image publishing.
- `backend/vX.Y.Z` - nested Go module tag for `github.com/umputun/remark42/backend`.

Release flow:

1. Create the GitHub release for `vX.Y.Z` with title `Version X.Y.Z`. The GitHub release must exist before the `vX.Y.Z` tag reaches the remote; `gh release create vX.Y.Z` satisfies this because it creates and pushes the tag.
2. The `vX.Y.Z` tag triggers GoReleaser, which builds and uploads binary artifacts to the existing release.
3. Create and push the matching backend module tag pointing at the same commit:

```bash
git fetch origin --tags
git tag backend/vX.Y.Z vX.Y.Z
git push origin backend/vX.Y.Z
```

GoReleaser must ignore `backend/*` tags in `.goreleaser.yml` so release notes and current-tag detection use only product tags. Docker image publishing stays separate and is handled by the existing Docker workflow.

For local artifact runs, install GoReleaser and the Go version `backend/go.mod` names, then use `make release`; the release assets are compiled by the Go program in `frontend/build` and need no package install. The target runs a snapshot/no-publish GoReleaser build, leaves local artifacts and metadata in `dist/`, and cleans generated frontend embed files after GoReleaser exits. Do not run raw `goreleaser release` for local artifacts unless you also run `./scripts/cleanup-release-assets.sh` afterward.

## Milestones and Issue Labels

**Milestones** — one `vX.Y.Z` milestone per release. Assign every merged PR, and every issue closed by a code change, to the milestone of the release it shipped in.

- Decide which release a PR belongs to by whether its merge commit is **contained in a release tag** — not by comparing dates (a tag can be cut from an earlier commit, or moved). `git fetch --tags`, then `git tag --contains <merge_sha> | grep '^v' | sort -V | head -1` is its release. If no release tag contains it yet, it belongs to the next (unreleased) version's milestone — create it if missing (`gh api repos/umputun/remark42/milestones -f title="vX.Y.Z"`).
- An **issue gets a milestone only when it was closed by a code change** (a linked closing PR/commit); take the milestone from that PR/commit (via the commit-in-tag rule). Issues closed as `duplicate`/`invalid`/`wontfix`/answered get no milestone.
- Find unassigned: `gh pr list --state merged --search "no:milestone"`, `gh issue list --state closed --search "no:milestone"`. Assign with `gh pr edit N --milestone "vX.Y.Z"` / `gh issue edit N --milestone "vX.Y.Z"`.

**Issue labels** — classify each issue with a type and an area (add priority when relevant):

- Type: `bug`, `enhancement`, `question`, `documentation`, `discussion`
- Area: `backend`, `frontend`, `site`, `CI`, `design`, `localization`
- Priority: `important`, `minor`, `some day`
- Contribution: `help wanted`, `good-first-issue`
- Resolution (on close, when applicable): `duplicate`, `invalid`, `wontfix`, `no-action-needed`
- PR auto-labels (applied by Dependabot/Actions, not manual PRs): `dependencies`, `go`, `javascript`, `github_actions`

## Code Style

- **API**: No futureproofing: every endpoint and API field must be in use. Do not add one for a future client.
- **Backend**: Formatting with golangci-lint, strict error handling
- **Frontend**: TypeScript, checked, linted and formatted by deno. The widget uses no framework: its parts are plain modules, most of which draw into an element they are given and return `update` and `destroy`, and no entry imports a package; see `frontend/AGENTS.md`
- **Imports**: Group stdlib, external packages, then internal packages
- **CSS**: Plain stylesheets with fixed class names. Nothing renames a class: the name in a stylesheet is the name a script writes as a string and the name in the page. A component's stylesheet sits beside it (`comment.css`), and its classes start with the component's name: `comment` for the block, `comment-body` for an element, `comment_collapsed` for a modifier. Names older than this scheme stay exactly as they are (`auth-button`, `profile-emptyState`), since sites' own styles and the browser tests find elements by them. No script imports a stylesheet: `app/remark.css` and `app/last-comments.css` list each widget's files with `@import`, and the build joins them in that order, which matters wherever a component is given a class of another's. Write every class name out whole, never put together from pieces, and use `classes()` from `app/common/dom.ts` for conditional ones. `app/styles/class-names.unit.test.ts` fails on a class two stylesheets have (in any case), an animation two stylesheets define, a class no stylesheet has that a script writes where a class goes (`className`, `class`, `mix`, a variable whose name ends in `Class`, `classes()`, `classList`, the helpers that take a class such as `preloaderElement()`, a component's `KIND`/`SIZE`/`VARIANT` tables, the list `element()` takes in last comments) or that extends a name the stylesheets have, a class no script puts on an element in one of those places, a stylesheet on neither list, and a rule or at-rule of last comments that could reach the site's page. The theme is the bare `.dark`/`.light` on the root of the widget's document and on the widget, and a component styles itself under `.dark`. The last comments widget renders into the site's own page, so its palette sits on its node instead of the page's `:root` (`app/styles/last-comments-properties.css`) and every class of its stylesheet starts with `remark42__last-comments`. `app/remark.css` imports every file into the `remark42` cascade layer, so the instance owner's `custom.css`, which `iframe.html` links after it, wins over every built-in rule; no built-in rule may be `!important`, and last comments stays unlayered. Every class and colour variable is listed in `app/styles/public-names.json`, a contract with site owners: `app/styles/public-names.unit.test.ts` fails when one disappears or a new one is not listed, and checks the Custom styles page of the documentation lists the same
- **Docs**: Site docs describe what master does, in the present tense, without release markers.

## Key Backend Packages

- **Web/API**: `github.com/go-pkgz/routegroup`, `github.com/go-pkgz/rest`
- **Auth**: `github.com/go-pkgz/auth/v2`
- **Logging**: `github.com/go-pkgz/lgr`
- **Testing**: `github.com/stretchr/testify`
- **Notifications**: `github.com/go-pkgz/notify`

## Repository Structure

- Backend: Go server using BoltDB for storage
- Frontend: a plain TypeScript UI with its state in one plain object (`app/state/state.ts`) and iframe embedding
- `/web` is served from two sources, in lookup order: the frontend build output
  (`frontend/public`, embedded at `backend/app/cmd/web` or read from `--web-root`),
  then `backend/app/webassets/assets`, embedded in the binary. Every HTML page is a plain file in
  `webassets`, the widget's own document `iframe.html` included, and so is any image the bundler does
  not process, the message catalogues `<locale>.json`, and `counter.mjs`, the comment counter,
  written by hand; the widget's CSS and JS are compiled by the go program in `frontend/build`. A name present in both is served from the frontend build.
