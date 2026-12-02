---
title: Frontend Development Guidelines
aliases:
  - /docs/contributing/development/frontend/
---

## Prerequisites

Frontend for Remark42 is written in TypeScript with no framework. Most parts of the widget are modules that draw into an element they are given and return `update`, which brings them up to date with new props, and `destroy`, which takes their timers and listeners away; the root draws itself again from the state. The state is one plain object, `app/state/state.ts`, changed by plain functions that draw the widget again, and the i18n helpers are small local modules under `app/` too. No entry imports a package from `node_modules`.

In order to inject Remark42 widgets into websites we use `iframe` and `postMessage` for communication between a site and the widget. Simple widgets like [counter widget](https://remark42.com/docs/configuration/frontend/#counter-widget) can be injected as a script because it doesn't have its own interface.

While developing, we set up environment which imitates real world example. We serve the page which uses Remark42 config and inject all the widgets on it. You can check it on our [demo site](https://demo.remark42.com/web/). After successful installation you should have the same page running locally.

## Installation

You must have at least 2GB RAM or swap enabled for building.

- install [Go](https://go.dev/dl/), the release named in `frontend/build/go.mod` or a newer one: the widget is compiled by a Go program
- install [Docker](https://docs.docker.com/get-docker/) for the checks, the tests and the translation scripts. They run on one [deno](https://deno.com) binary inside an image, so nothing else goes onto your machine. If you have deno installed, `deno task <name>` in `frontend/apps/remark42` runs the same tasks without Docker

No package is installed, on your machine or anywhere else: the widget has no `package.json`, and Node is not used. The checks are described under [Code Style](#code-style).

The repository installs no git hooks. A clone where an earlier `pnpm i` set them up still has `core.hooksPath` pointing at `frontend/.husky`, where nothing runs any more; `git config --unset core.hooksPath` removes the setting, and the leftover `frontend/.husky` directory can be deleted.

> 🚨 Please use `127.0.0.1` and not `localhost` to access the server; otherwise, CORS will prevent your browser from authentication to work correctly. The address dev auth uses is the backend's `REMARK_URL`, set in the compose file you start the backend from.

## Development

### Run frontend with remote backend

You can run frontend against demo instance of Remark42. This method of running Remark42 frontend code is preferred when you make a translation or visual adjustments that are easy to see without extensive testing. For this method we use our demo instance of Remark42 served on https://demo.remark42.com

For local development, run `go -C ../../build run . -serve -api-base=https://demo.remark42.com` from the `frontend/apps/remark42` folder. It builds the widget, builds it again whenever a source file changes, and serves it on `127.0.0.1:9000`. By visiting <http://127.0.0.1:9000/web/>, you will get a page with the main comments' widget communicating with a demo server backend running on `https://demo.remark42.com`. But you will not be able to log in with any OAuth providers due to security reasons. Reload the page to see a change; there is no hot reloading.

`go -C ../../build run . -serve`, run from the `frontend/apps/remark42` folder, attaches the frontend to a backend running locally on `http://127.0.0.1:8080`. To use another backend, pass its address:

```shell
go -C ../../build run . -serve -api-base=http://127.0.0.1:8081
```

The `REMARK_API_BASE_URL` environment variable sets the same address.

> ℹ️ To serve on another port, pass the address, for example `go -C ../../build run . -serve -addr=127.0.0.1:9001`, or set the `PORT` environment variable. A flag takes precedence over its variable.

### Run frontend with backend locally

This option of running Remark42 frontend code is preferred when you need extensive testing of your code changes, as you'll have your backend and configure it as you want, for example, enable any auth and notifications method you need to test. You can use that set up to develop and test both frontend and backend.

To bring the backend up, run:

```shell
cp compose-dev-frontend.yml compose-private.yml
# now, edit / debug `compose-private.yml` to your heart's content

# build and run
docker compose -f compose-private.yml up --build
```

It starts Remark42 backend on `127.0.0.1:8080` and adds local OAuth2 provider "Dev". Sign in with the Dev provider: its form offers `dev_user`, which the compose file makes an admin. You can tweak any of the [supported parameters](https://remark42.com/docs/configuration/parameters/) in the corresponding yml file.

Then in the new terminal tab or window, run the following to start the frontend, which is built again on every change:

```shell
cd frontend/apps/remark42
go -C ../../build run . -serve
```

To access the frontend served this way, go to <http://127.0.0.1:9000/web/>. The widget keeps its state in one plain object, `state` in `app/state/state.ts`, and every change of it goes through `change()` in the same file, so a breakpoint there stops on each one.

### Manual testing after changes

Frontend Docker Compose config (`compose-dev-frontend.yml`) by default skips running backend related tests and the frontend build.

> 🚨 Before submitting your changes as a Pull Request, run the backend using the `docker compose -f compose-private.yml build --build-arg SKIP_FRONTEND_BUILD="" && docker compose -f compose-private.yml up` command and test your changes against <http://127.0.0.1:8080/web/>, frontend, built statically (unlike frontend on port 9000, which runs dynamically). That is how Remark42 authors will test your changes once you submit them.

## Static build

Remark42 frontend can be built statically, and that's how the production version works: frontend is built and then resulting files embedded into the backend, which serves them as-is. Nothing but the backend runs when a user starts Remark42: it is written in Go, and it also serves the pre-built frontend HTML, JS and CSS files.

Run `go -C ../../build run .` inside `./frontend/apps/remark42`, and result files will be saved in `./frontend/apps/remark42/public`. The build is the Go program in `./frontend/build`, which compiles the widget with [esbuild](https://esbuild.github.io/); `go run .` in that directory does the same. The browsers the scripts and styles are written for are listed there, in `build.go`.

`/web` is served from two sources. This build output comes first; anything it does not emit is served from `backend/app/webassets/assets`, embedded in the backend binary, which is where `privacy.html`, `markdown-help.html`, `400x400.jpeg`, the ghost avatar, the sign-in provider icons, the emoji table `emoji.json`, the message catalogues `<locale>.json`, the widget document `iframe.html`, the demo, counter, last-comments, deleteme and comments pages and the `counter.mjs` script live. A plain page or image the bundler does not process belongs there rather than here. Those files are not built. `deno fmt` formats them with the rest of the repository, apart from `emoji.json` and the SVG icons, and most are not checked otherwise. The exceptions: `counter.mjs` is type checked and linted with the widget, the message catalogues are read by the translation check and the unit tests, and `emoji.json` by a unit test.

## Code Style

- The project uses TypeScript to analyze code statically
- The `last-comments` entry, `app/last-comments.ts` with `app/components/list-comments/list-comments.ts`, imports no package and builds its elements with the DOM API
- The type check, the linter and the format check are all run by [deno](https://deno.com). Every command is a task in `frontend/apps/remark42/deno.json`, which also sets the widget's format; the type check and lint settings, and the format settings for the rest of the repository, are in the `deno.json` at the repository root, and the format check covers the whole repository, documentation and configuration included. `make frontend-checks` from the repository root builds an image from `frontend/apps/remark42/Dockerfile.checks`, which holds the deno binary, and runs the three, then the translation check, the unit tests and the snippet check; `make frontend-checks CHECKS="types lint"` runs some of them (`types`, `lint`, `format`, `translation:check`, `test`, `snippets:check`), or any other task. CI runs the same image on every pull request
- The snippet check type-checks every `remark_config` object literal in the documentation, the demo pages and the pages of the e2e suite against the widget's own `RemarkConfig` type, so a misspelled or mistyped option in an example fails it
- A Markdown table that would be wider than 120 columns once the formatter pads it to its widest cell has a `<!-- deno-fmt-ignore -->` line directly above it and is kept as written; a narrower table is formatted
- `make frontend-format` runs `deno fmt` over the repository and `deno lint --fix` over the widget in the same image and writes the changed files back
- If you want IDE integration, install deno and its editor extension and enable it for `frontend/apps/remark42`. Nothing in the project needs it on your machine

## CSS Styles

- Component styles are plain CSS with fixed class names: the build renames nothing, so the name in the stylesheet is the name in the page.
- Keep the stylesheet next to its component, for example `app/components/select/select.css` and `app/components/select/select-element.ts`, and add it to the list in `app/remark.css`. The build joins the files in the order of that list. The last comments widget has a list of its own, `app/last-comments.css`.
- Start every class with the component's name: `select` for the block, `select-arrow` for an element, `select_focused` for a modifier. Class names that are older than this scheme stay as they are.
- In a script a class name is a string, written out whole; combine conditional classes with `classes()` from `app/common/dom.ts`.
- `app/styles/class-names.unit.test.ts` fails when two stylesheets have the same class or the same animation, when a script writes a class no stylesheet has where a class goes (`className`, `class`, `mix`, a variable whose name ends in `Class`, `classes()`, `classList`, the helpers that take a class such as `preloaderElement()`, a component's `KIND`/`SIZE`/`VARIANT` tables, the list `element()` takes in last comments), when no script puts a class of a component stylesheet on an element in one of those places, and when a stylesheet is on neither list.
- Three rules are unit tests in `app/styles/`, so `make frontend-checks` reports a break:
  - a colour is given by value only where a variable is declared, mostly in `app/styles/custom-properties.css`, and read through `var()` everywhere else
  - every variable a stylesheet reads is declared in that stylesheet or in `custom-properties.css`; the exceptions are the ones a script sets, `--width` and `--height` from `app/common/sized-images.ts`, listed in the test
  - a side is named by where the text starts and ends, `margin-inline-start` and `text-align: start`, never `margin-left` or `text-align: left`, so right-to-left languages need no second stylesheet
- The build fails on a property it takes for a misspelled one, such as `colr`

## Imports

- Every import is relative and names the file with its extension: `./types.ts`, `../common/dom.ts`
- An import of types only says so, in a statement of its own: `import type { Comment } from '../common/types.ts'`. The build compiles one file at a time and cannot tell otherwise, so an unmarked one would keep the module in the bundle; the linter reports it

## Testing

The widget's tests come in two layers: the dependency-free tests below, and the end-to-end suite in `e2e/`, which drives the widget in Chromium, Firefox and WebKit against a running server. A behaviour a reader sees belongs in the end-to-end suite; a function over plain values, or a race between requests, belongs in the dependency-free layer. Nothing runs the tests on commit or push; CI runs them on pull requests and on pushes to master that change code under `frontend/`.

### Dependency-free tests, `*.unit.test.ts`

Anything that is a function over plain values -- a parser, a reducer, a decoder -- is tested without a framework, a bundler or a package. These files import nothing but the module under test, its fixtures and `node:test`, which deno provides, and the runtime strips the types itself:

```shell
make frontend-checks CHECKS=test
```

from the repository root, or `deno task test` in `frontend/apps/remark42` if you have deno installed.

The `unit` job in `ci-frontend.yml` runs the same task, and `release.yml` runs it again as a second gate. The task refuses any import that would have to be fetched, which is the point: a test that starts needing a package fails instead of quietly acquiring a dependency. It also fails when it finds no test file, so a renamed suffix cannot pass as a green run.

Where a module mixes the two -- a part that both reads `sessionStorage` and computes something -- split the computation out and test that half here; `app/hooks/session-storage.ts` is kept apart for exactly this reason, and `app/state/loading.ts` takes the request it makes as an argument. A module that only reads the page's address, config or localStorage as it loads can be tested as it is, after importing `app/tests/browser-globals.ts`.

## Notes

Frontend part being bundled on docker env gets placed in `/srv/web` and is available via `http://{host}/web`. For example, `embed.mjs` entry point will be available at `http://{host}/web/embed.mjs`

## Learn More

- [How to Add a New Locale](https://remark42.com/docs/contributing/translations/)
- [Remark42 Instance Parameters](https://remark42.com/docs/configuration/parameters/)
