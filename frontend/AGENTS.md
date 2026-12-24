# Frontend gotchas

Non-obvious constraints in the frontend toolchain and widget. Read before changing the checks or the deno version, and before changing how the widget renders or how translations are extracted.

## No packages, and two tools: go and deno

The widget has no `package.json` and no lockfile, and nothing installs packages: not a developer's
machine, not a CI runner, not an image. Go builds the widget and serves it in development
(`frontend/build`). Everything else is one deno binary. `frontend/deno.json` holds the
`tasks`, which are the commands, and the widget's format settings; the type check and lint
settings, and the format settings for the rest of the repository, are in the `deno.json` at
the repository root, which makes `frontend` its one workspace member:

<!-- deno-fmt-ignore -->
| task | what it runs |
| --- | --- |
| `check` | `types`, `lint` and `format` below, in that order |
| `types` | `deno check` over `app`, `tasks` and `counter.mjs` |
| `lint` | `deno lint` over the same |
| `format` | `deno fmt --check` over the whole repository |
| `fix` | `deno fmt` over the repository and `deno lint --fix` over the widget, writing the files |
| `test` | `deno test` over the `*.unit.test.ts` files |
| `translation:extract`, `translation:generate`, `translation:check` | the scripts in `tasks/` |
| `snippets:check` | `tasks/check-config-snippets.ts`: every `remark_config` object literal in the docs, the demo pages and `e2e/hostsite` against `RemarkConfig` |
| `size` | `tasks/check-size.ts`, after a build |

Node is not used anywhere in the widget. `make frontend-checks` runs `check`, `translation:check`,
`test` and `snippets:check`, which is everything that needs no build, in the image built from
`frontend/Dockerfile.checks`, which holds the deno binary, with the repository mounted
read-only; `CHECKS="lint size"` picks tasks, `make frontend-format` runs `fix` and
`make frontend-translations` runs the two translation tasks that write, both as the user who
runs make, so that no file in the checkout ends up owned by root. CI runs the same
image, and the production `Dockerfile` runs `check`, `translation:check` and `test` in its
`test-frontend` stage, which copies the root `deno.json` beside the widget, so its format check
covers only what that stage copies. With deno installed, `deno task <name>` in `frontend` does the same
without Docker.

The scripts and the tests keep node's module names (`node:test`, `node:fs`, `node:path`), which
deno provides, so no test had to move to another API. Each task names what it may touch,
and the ones that load code carry `--no-remote --no-npm`: deno would otherwise fetch a package
the moment a file imports one by an `npm:`, `jsr:` or `https:` name, and write a `deno.lock`.
With the flags such an import fails the type check and the tests.

Imports are relative and carry their extension, `./types.ts`, which is the one form deno and the
build both resolve. `tsconfig.json` is read by the build alone; the comment in it says what each
option changes in the bundle. Do not add a `package.json` or a step that runs `npm`: deno reads
a `package.json` it finds, and an import of a package listed there fails the type check and the
tests, which run with `--no-npm`.

## The deno version is named in three images

`frontend/Dockerfile.checks`, the production `Dockerfile` and `.oss-scanner/Dockerfile` each
name the deno release in their `FROM denoland/deno:…` line. `scripts/check-documented-versions.sh`,
run by `ci-docs-versions.yml`, fails when the last two differ from the first. A new release can
change what `deno fmt` writes and what the bundled TypeScript accepts, so move all three in one
change and run `make frontend-format` in it.

## What replaced eslint, prettier and stylelint

- **Lint**: deno's recommended rules plus the ones listed under `lint.rules.include` in the root
  `deno.json`. `no-window` and `no-window-prefix` are off, since they are about code that runs in
  deno; `no-undef` stays off because it does not know the DOM globals, and the type check finds
  an undeclared name anyway. A rule is silenced for one line with
  `// deno-lint-ignore <rule> -- reason`.
- **Format**: `deno fmt` with 120 columns over the whole repository: the widget, with single quotes
  set in its own `deno.json`, and the Markdown, YAML, JSON, HTML, CSS and XML elsewhere, with double
  quotes set in the root one. `fmt.exclude` in the root
  `deno.json` lists what it leaves out and why: `site/layouts/`, for one, since the formatter rewrites
  `{{- end }}` as `{{ -end }}`, which Hugo cannot parse, and `frontend/README.md`, a link the
  image's test stage copies without its target. Go templates are not a type it knows. A `// deno-fmt-ignore` line keeps `site_id:"remark"` in the demo pages as the server's
  substitution needs it, and a `<!-- deno-fmt-ignore -->` line directly above a Markdown table that
  would be wider than 120 columns once padded keeps it as written; a narrower table is formatted. The root `.editorconfig` gives editors the same indentation.
- **Stylesheets**: stylelint's rules that guarded behaviour are unit tests in `app/styles/`:
  `colours.unit.test.ts` (a colour is given through a variable), `declared-properties.unit.test.ts`
  (every `var(--x)` is declared in its own stylesheet or in `custom-properties.css`; the two a
  script sets are listed there with the script) and `logical-properties.unit.test.ts`
  (`margin-inline-start`, not `margin-left`, so right-to-left needs no second stylesheet; it reads
  the property names inside `transition` and `will-change` too). Each
  has the rule as a function with a failing and a passing fixture beside the sweep of the real
  stylesheets. The build fails on a property esbuild takes for a misspelling, `colr` for `color`
  (`refuseMisspelledCSS` in `build.go`). Nothing checks the rest of what
  `stylelint-config-standard` did: an unknown property that resembles no real one, an unknown
  pseudo-class or unit, a duplicate selector, descending specificity.
- **`counter.mjs`** in `backend/app/webassets/assets` is type checked and linted with the widget:
  the `types` and `lint` tasks name it, and its types are JSDoc comments. It lies outside the
  workspace member, so it is checked by the root settings, which is why they live at the root. It
  is formatted with the rest of the repository and not built, since it is served as written.
- **Compiler options** beyond `strict`: `noUnusedLocals`, `noUnusedParameters`,
  `noFallthroughCasesInSwitch`, `noImplicitReturns`, and unreachable code and unused labels as
  errors.

## The bundle is compiled by `frontend/build`

The widget is built by the go program in `frontend/build`, which calls esbuild through its go API.
It is run as `go -C build run .` from `frontend`, with `-serve` for the development
server, which keeps its build in memory; the Dockerfile and `scripts/prepare-release-assets.sh` run
the same program. There is no bundler configuration in JavaScript: the entries,
the browser floor and the CSS handling are all in `build.go`, each with the reason beside it. The
build needs go and no packages: no entry bundles one. `build_test.go` builds a small fixture app,
so the builder's own tests need nothing installed.

Five things about the build are easy to undo by accident:

- `engines` is the browser floor for the scripts and the styles alike. There is no browserslist
  query, so the list does not move when a browser database is updated; raising a version is a
  decision to drop that browser.
- `lowered` keeps nested rules expanded into one selector per parent. Left to itself esbuild writes
  one `:is()` over the parents, which has the specificity of its heaviest argument, so the rule
  starts beating rules it used to lose to.
- nothing adds vendor prefixes or font fallbacks for browsers below the floor. A property that
  needs a prefix in a supported browser has to be written with it.
- class and animation names ship as written. The stylesheets are plain CSS and the build renames
  nothing in them: `MinifyIdentifiers` shortens the scripts' own names only, and a file named
  `.module.css` is still read as plain CSS. A script holds a class name as a string, so a renamed
  class would be a class no element has.
- the order of a stylesheet is the order of the `@import` lines in `app/remark.css` and
  `app/last-comments.css`. No script imports a stylesheet, so nothing else orders them, and a
  stylesheet on neither list is not shipped; `app/styles/class-names.unit.test.ts` fails for one.

The `data-testid` attributes ship in the bundle as written; nothing strips them.

`tsconfig.json` is there for esbuild, which reads three options from it: `verbatimModuleSyntax`,
`strict`, which puts `"use strict"` into every bundle, and from `target` that class fields are
assigned in the constructor. `target` does not choose the output syntax, which is `engines`' job.
The build does not type check: deno does, from the root `deno.json` (`make frontend-checks CHECKS=types`), in
the Dockerfile's test stage and in `release.yml`.

A property esbuild takes for a misspelled one fails the build and a rebuild of the development
server alike (`refuseMisspelledCSS`); esbuild itself only warns.

## No entry imports a package

No entry imports a package: `app/last-comments.ts` with `app/components/list-comments/list-comments.ts`
builds its list with the DOM API, and the widget in `remark.mjs` is made of plain modules with no
framework. Most draw into an element they are given and return `update` and `destroy`; the root
draws itself again from the state and returns nothing, since the widget's document goes with its
frame, and the profile places itself after the node it is given. They make their elements with `element()` from `common/dom.ts`, and their
SVG with `svgElement()` beside it. What holds it there:

- `refusePackages` in `frontend/build/build.go` fails the build when any entry reaches a file in
  `node_modules`, in its script or its stylesheet, so the build and the Docker build go red on a
  package import. The budgets of `remark.mjs` and `embed.mjs` in `tasks/check-size.ts` are set
  close above their sizes, so a package that slips into either shows there too.

The rest of this section is about `last-comments`:

- They import the helpers the rest of the widget uses (`common/constants.config.ts`,
  `common/direction.ts`, `common/fetcher-core.ts`, `utils/getLocale.ts`), by relative path with the
  extension. A helper may be imported there only while it reaches no package itself.
- Whatever a commenter or a page supplied is set with `textContent`. The comment's HTML is parsed
  in a `<template>`, which loads none of its images, and only its text is used.
- `e2e/widgets_test.go` covers the list in a browser: the text of each comment and its direction,
  the stylesheet on a host page, the feed from another origin, and that no catalogue is asked for.

## The state is one plain object

`app/state/state.ts` holds what the widget knows: the reader, the lists of blocked and hidden users,
the theme, the post's info, the folded threads and the comments. There is no store, action, reducer
or subscription. The parts read `state`; the functions in `state/comments.ts`, `state/user.ts` and
`state/thread.ts` talk to the server where they have to and change the state through `change(fn)`,
which runs `fn` on the state and then draws the widget again. A part imports the functions it
calls, from `state/` and `common/api.ts`, and the `intl` it writes its text with; its owner hands
it only what it says of it and the callbacks that tell the owner something. The root says how the widget is drawn
with `setRedraw` when it mounts, and one draw covers the whole widget: the root patches itself in
place and a comment leaves itself alone when nothing it draws has changed (`shallowEqual` in
`components/comment/connect.ts`).

Three rules keep this working, and each is held by something that fails:

- **A change of the state goes through `change()`**, so the widget is drawn after it. `state` is
  typed read-only down to the records: an assignment to a field, an edit of a list or a map, and a
  call of a `*-data.ts` function on `state` all fail the type check outside `change()`;
  `state.unit.test.ts` holds the lines that must not compile. The type goes no further. It stops
  at the records, so `state.info.read_only = true` compiles, and the third rule is what forbids
  it. And TypeScript refuses a read-only list where a function wants one to change, but not a
  read-only field, so a function that changes a part of the state with no list in it would take
  `state`: write such a function to return the new value, as `withCollapse` in `state/thread.ts`
  does. `fn` only changes the state: it is synchronous, it stores nothing in the browser, and no
  function that changes the state is called inside it, since the widget would be drawn half-way
  through. If `fn` throws all the same, what it had changed stays in the state, the error goes to
  the caller and nothing is drawn; `state.unit.test.ts` pins that.
- **A change of the comments counts itself in `comments.revision`.** A load compares the revision
  before and after its request to tell that the comments it asked for are not the ones in the
  state any more, and then asks again. Every function of `state/comments-data.ts` does it, and
  `comments-data.unit.test.ts` has a case per function and fails when one is added without a case.
- **A record is replaced and never edited in place**: a comment, the reader, the post's info, a
  list of ids. The parts tell what to draw again by identity. The map `comments.allComments` is the
  one container edited in place. The same test runs every function over frozen comments and lists,
  and `user-data.unit.test.ts` and `thread.unit.test.ts` check the lists outside the comments.
  Where a change may leave a record as it was, `cmpRef` keeps the object the state had.

The `*-data.ts` modules are plain functions over the state with no API or browser behind them.
Loading the thread (`state/loading.ts`) and the reader across frames (`state/reader-sync.ts`) take
what they need as arguments, so their tests hand them a state of their own from `createState()`.
`state/comments.ts` loads outside a browser as well, after `app/tests/browser-globals.ts` and with `fetch`
stood in for, which is how `comments.unit.test.ts` tests a function that talks to the server.

## Type-only imports have to say so

esbuild compiles one file at a time with no type information, as deno does for the unit tests, so it
cannot tell that an import is types-only. Left unmarked, the module and everything it imports stay in the bundle, and a single
type import of a component that reads the state is enough to pull the state and the API into an
entry that never uses them.

`verbatimModuleSyntax` in `tsconfig.json` makes esbuild keep what is written, and deno lint's
`verbatim-module-syntax` rule is what fails an import that is all types and does not say so. The
fix is a separate `import type { ... }` statement. An inline `import { type X }` with nothing else
in the braces does **not** work: verbatim semantics keep the statement, so the module is still
loaded, and the rule reports it too. A module that gives both values and types is imported in one
statement, `import { a, type B }`.

## Only syntax that erases

esbuild drops the types one file at a time, so the sources use only TypeScript that disappears
with them: no `enum`, no `namespace` that holds values, no parameter
property and no `import x = require()`. `erasableSyntaxOnly` in the root `deno.json` fails the type check
on any of them. A set of named values is a `const`
object with `as const` and a type of its values, as `CommentMode` in `common/types.ts` is.

## `/web` has a second source

`privacy.html`, `markdown-help.html`, `custom.css`, `400x400.jpeg`, the ghost avatar `ghost.svg`, the sign-in
provider icons, the emoji table `emoji.json`, the message catalogues `<locale>.json`, the widget's own document `iframe.html` and the pages
that host the widget (`index.html`, `counter.html`, `last-comments.html`, `deleteme.html`,
`comments.html`) live in `backend/app/webassets/assets` and are embedded in the Go binary. They are
plain files: the bundler builds no HTML. `iframe.html` links `remark.css` itself, so the dev server
extracts CSS to files as the production build does, and after it `custom.css`, an empty file here
that an instance owner replaces with their own styles. The three pages that name a site spell it
`site_id:"remark"`, exactly, because the server replaces that text with the first configured site,
and `comments.html` carries `{% REMARK_URL %}`, which the server fills in too. `counter.mjs`, the
comment counter for host pages, is a script written by hand in the same directory and served as
written: no transpiling and no minifying, so its syntax is what an old browser gets. Its types are
JSDoc comments, and it is type checked and linted with the widget. It has to stay a classic script
with no module syntax, since the server answers `counter.js` with its bytes, and
`TestFS_CounterIsAClassicScript` checks that. The widget
addresses the images by name through `webAssetUrl` in `app/common/web-asset.ts`; the bundle resolves
no image files. The comment form fetches `emoji.json` relative to its own document on the first `:`
typed (`emoji-data.ts`), and `emoji-search.ts` matches names against it. The message catalogues are
fetched the same way: `app/utils/loadLocale.ts` asks for `/web/<locale>.json`, only for a locale
listed in `tasks/supportedLocales.json`, and never for English. The embed script fetches no
catalogue: it names the comments and profile frames when it creates them, from
`app/common/frame-names.ts`, since VoiceOver in Safari keeps the name a frame had when it was created.
`translation:generate` writes that file from the catalogues, and `translation:check` fails when it is
out of date, so a changed translation of either name needs the generate step again. `en.json` is not read by the widget:
the English text is the `defaultMessage` in the code, `translation:generate` copies it into `en.json`,
and the file exists as the reference translators work from and the extraction checks compare against.
Change English text in the code and regenerate; an edit made only in `en.json` changes nothing on
screen, and `extract-messages.unit.test.ts` fails until the two agree again. The frontend build wins
for any name present in both, which is what
lets an operator override one by dropping a file next to the frontend files in `--web-root`. That
directory replaces the embedded frontend outright when it exists, so an override belongs in a
populated one. These files are not built, and they are served unminified; deno formats them with the
rest of the repository, apart from `emoji.json` and the SVG icons. Three kinds
are checked all the same: `counter.mjs` by the type check and the linter, the catalogues by
`translation:check` and the unit tests, and `emoji.json` by a unit test. The development server
(`devHandler` in `frontend/build/serve.go`) serves the build output first and `backend/app/webassets/assets`
second, matching the backend's order, so links to them resolve on the dev port too.

The published entry scripts, `embed`, `counter` and `last-comments`, stay classic scripts under
both suffixes: old pages load `embed.js` with a plain script tag, and the server answers a `.js`
name with the bytes of the `.mjs` file. That promise covers these three only. A private module the
widget imports in future may use module syntax and needs no classic `.js` twin. When the first one
lands, `TestWeb_EveryBundleServesUnderBothSuffixes`, which today requires every emitted `.mjs` to
parse as a classic script, is narrowed to the listed entry points.

## Verifying a build didn't regress

There's no automated build-output diff in CI. Before merging a change to the build tooling, such as a new esbuild in `frontend/build/go.mod`, manually diff the build output against a clean `master` checkout:

- `frontend`: expect minified identifiers to differ — that's normal churn from an esbuild bump. The stylesheets should be identical: class names, values and the order of the rules.
- `site`: asset URLs carry a content hash, so a stylesheet or script change moves the filename on every page referencing it. Anything else differing is a real regression.

## i18n is a hand-written binding, and extraction reads `id` and `defaultMessage` pairs

`app/common/intl.ts` provides `createIntl`, `defineMessages` and `IntlShape`, and `intl`, the
widget's one formatter: `remark.ts` sets it with `setIntl` before anything is drawn, the locale stays
for the life of the page, and the parts import it. The module imports nothing, and it is where
every rule below is implemented. A message
with tags is formatted with a handler per tag, and the handler returns the node the tagged text goes
into, as the widget's footer does with its link. `translation:extract` is `tasks/extract-messages.ts`, a script with no
dependencies, run by deno. It reads every `id` written just before its `defaultMessage`, both as plain strings,
in an object literal, whatever function they are passed to, so
renaming a helper loses nothing. It has no parser: it tells a key from a ternary, an assignment or a
destructuring default by the formatter's spacing, which the format check enforces, and it reads comments like
code, so a commented-out message keeps its key. A text given by a variable is not seen at all.

It fails instead of writing in these cases, because `tasks/generateDictionary.ts` calls
`removeAbandonedKeys` and `translation:generate` would otherwise delete the lost keys from every
catalogue in `backend/app/webassets/assets/`:

- a `defaultMessage` given as a string that it cannot pair with a plain-string `id` (an `id` after
  its text or held in a variable), or a string that goes on into a concatenation or a call
- a template literal with an expression
- one `id` is defined twice with different text
- a key in `en.json` is no longer in the source. When the message was removed on
  purpose, `deno task translation:extract --allow-removal` writes the file and `translation:generate`
  then drops the key from the catalogues; `make frontend-translations ARGS=--allow-removal` runs
  both in the checks image

`tasks/extract-messages.unit.test.ts` covers each case, and checks that the whole widget source
yields exactly the keys and texts of `en.json`.

The binding implements `{name}` interpolation and paired `<tag>text</tag>` rich text, and
nothing else of ICU: no plural, select or selectordinal, no typed arguments such as
`{n, number}`, and no apostrophe quoting. A plural or select form has braces the placeholder
rule rejects, so it falls back to English wherever values are passed and shows its raw text
where they are not; `''` simply stays as two apostrophes.

`translation:check` reads the messages out of the source itself and writes nothing. It fails on
a key of any catalogue that the source no longer has, and on a message of the source that
`en.json` lacks; a translation that lacks a message is not an error, since the widget shows that
one in English. It also validates every translated value's markup and placeholders against the
English string it translates, mirroring the binding's rule, and the catalogue sweep in
`app/common/intl-catalogues.unit.test.ts` additionally formats the two messages that carry a link in every shipped catalogue.
`app/common/intl.unit.test.ts` covers the formatter's own edge cases -- broken markup, an
unclosed tag, a regex metacharacter in a tag name -- which are the ones no shipped catalogue can
produce and so no sweep can reach. What
neither catches is unsupported ICU syntax, since a plural form is well-formed text as far as
both are concerned. A message the binding cannot resolve falls back to the English source
rather than reaching the page, so without these checks a broken translation is invisible in
the interface.

## `*.unit.test.ts` runs with no packages, and that is what it is for

The widget's tests are this layer and the e2e suite in `e2e/`, which drives the widget in real browsers. `*.unit.test.ts`
files, in `app/` and in `tasks/`, import nothing but the module under test, its fixtures and the
`node:` modules deno provides (`node:test`, `node:assert`), and run straight from source:

```sh
make frontend-checks CHECKS=test     # in the checks image, from the repository root
deno task test                       # with deno installed, from frontend
```

The `unit` job in `ci-frontend.yml` runs the `test` task in the same checks image, with
`--coverage` added, and `release.yml` runs it there again as a second gate. The layer's value is that a function over plain values can be tested without a
bundler, a DOM or a package, and what keeps that true is `--no-remote --no-npm` in the task:
an import that needs fetching fails instead of quietly acquiring a dependency. `deno test` fails when it finds no test file, so a renamed suffix cannot pass as a
green run. It takes a file for a test by its name, `*.test.ts`, so the suffix has to stay.

The count deno prints is not the number of tests: a top-level `describe` or `it` is one entry
under "passed", and whatever is nested in it is a step.

A module that mixes computation with browser state gets split instead of skipped:
`app/hooks/session-storage.ts` holds the reading and writing the Telegram subscription keeps its
link with. It takes the store as an argument instead of reading the `sessionStorage`
global, which is what lets a test hand it a plain object. The same goes for the paging and reload
races in `app/state/loading.ts`, which takes the request for comments, the page size, the state
and what changes it, and for the reader across frames in `app/state/reader-sync.ts`, which takes
the channel, the API and what shows a reader.

A module that reads the browser only as it loads, such as `common/settings.ts` reading the page's
address or `common/constants.ts` reading localStorage, can be loaded as it is: a test imports
`app/tests/browser-globals.ts` before it, and ES modules are evaluated in the order they are
imported. That is how `app/common/fetcher.unit.test.ts`, `loading.unit.test.ts` and
`components/auth/auth.api.unit.test.ts` load their subjects, with `fetch` and `document.cookie`
stood in for by the test itself. `components/auth/oauth-signin.unit.test.ts` stands in for the
window the sign-in opens and listens on as well.
