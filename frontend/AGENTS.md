# Frontend gotchas

Non-obvious constraints in the frontend toolchain and widget. Read before bumping dependencies or the node version, and before changing how the widget renders or how translations are extracted.

## npm runs inside images only

Nothing on a developer's machine or a CI runner installs packages. The type check,
eslint, stylelint and prettier run in the image built from `frontend/apps/remark42/Dockerfile.checks`
(`make frontend-checks`, and `make frontend-format` to apply fixes); the image calls the package.json
scripts, so it does not repeat them; the production `Dockerfile` installs packages in its test stage, and
`.oss-scanner/Dockerfile` in its own image. The build, the development server, the translation
scripts, the size check and the dependency-free tests need no packages and run as `go` and `node`
commands. Do not add a step that runs `npm install` or `npm ci` on a host.

## The node version is pinned in many places, not one

CI staying green does **not** mean every pin is consistent: CI compares only `.nvmrc` and the installation page against `package.json` (`scripts/check-documented-versions.sh`, run by `ci-docs-versions.yml`), and the other places below can silently drift. After changing the node version, grep the whole repo and update every one of these, not just the ones CI exercises:

- `Dockerfile` (production image) and `frontend/apps/remark42/Dockerfile.checks` — `FROM node:X-alpine`
- `frontend/.nvmrc` — what a human running `nvm use` gets. It sat at `16` through the whole node-20 migration because nothing red pointed at it; `check-documented-versions.sh` now fails when it differs from `engines.node`.
- `frontend/apps/remark42/package.json`'s `engines` block
- `node:` matrices and `node-version:` values in `.github/workflows/ci-frontend.yml` (every entry, not just the first) and `release.yml`
- `.oss-scanner/Dockerfile` — `FROM node:X-bookworm`
- the versions stated in `site/content/docs/getting-started/installation/index.md` (checked by CI), `site/content/docs/contributing/frontend/index.md` and the release procedure in the root `AGENTS.md`
- the dependency-free commands live in `package.json` as `test:unit`, `translation:extract`, `translation:check` and `size-check`, and are **repeated inline** in the `unit`, `translations-check` and `size-limit` jobs of `ci-frontend.yml`, which install no packages by design. Change a script and that job keeps running the old one, green

`engines.node` states the major we support, currently `>=26`, which is the active LTS; 24 has dropped to maintenance. Individual dev dependencies can be stricter within that major; do not chase those patch floors into `engines` or the docs, or every lockfile refresh becomes a documentation change.

## One manifest, at `frontend/apps/remark42`

`frontend/` holds no `package.json` and no lockfile. Everything npm reads lives in
`frontend/apps/remark42`: the dependencies, `engines`, the `overrides` block and
`package-lock.json`.

The directory nesting is kept because every path in the repository points at it, from the Dockerfile
and the workflows to the published contributing docs. `frontend/` still carries `.nvmrc` and this
file, neither of which npm reads.

## `overrides` pin vulnerable transitive versions

Most entries in `overrides` raise a transitive dependency past a security fix. An entry for a package nothing installs any more does nothing, so drop it in the change that removes the last package pulling it in; the lockfile's `packages` section shows what is installed.

npm hoists the whole tree to the top of `node_modules`, so every `@types` package any dependency pulls in sits where the compiler looks for types. `tsconfig.json` lists the ones the code is written against in `types`; without the list every hoisted typing loads too, and one can change what the DOM types allow.

## The bundle is compiled by `frontend/build`

The widget is built by the go program in `frontend/build`, which calls esbuild through its go API.
The `build` and `dev` scripts name it (`go -C ../../build run .`, with `-serve` for the development
server, which keeps its build in memory), and so do the Dockerfile and
`scripts/prepare-release-assets.sh`. There is no bundler configuration in JavaScript: the entries,
the browser floor and the CSS handling are all in `build.go`, each with the reason beside it. The
build needs go and nothing npm installs: no entry bundles a package. `build_test.go` builds a small fixture app, so the builder's own tests
need nothing installed.

Five things about the build are easy to undo by accident:

- `engines` is the browser floor for the scripts and the styles alike. There is no browserslist
  query, so the list does not move when a browser database is updated; raising a version is a
  decision to drop that browser.
- `lowered` keeps nested rules expanded into one selector per parent. Left to itself esbuild writes
  one `:is()` over the parents, which has the specificity of its heaviest argument, so the rule
  starts beating rules it used to lose to.
- nothing adds vendor prefixes or font fallbacks for browsers below the floor. A property that
  needs a prefix in a supported browser has to be written with it.
- CSS module classes ship as `<module>_<class>` in letters, such as `c_b`, and esbuild's own short
  names are switched off for it. Its names start at one letter, and `p` or `w` is what the backend's
  code highlighter marks tokens with inside a comment, and what the host page that last-comments
  renders into may use for anything. `compile` renames the classes after the build and minifies the
  scripts in a second pass. The names are not an interface: they move whenever a class or a module
  is added.
- the order of a stylesheet is the order of the `@import` lines in `app/remark.css` and
  `app/last-comments.css`. No script imports a stylesheet, so nothing else orders them, and a
  stylesheet on neither list is not shipped; `app/styles/class-names.unit.test.ts` fails for one.

The `data-testid` attributes ship in the bundle as written; nothing strips them.

`tsconfig.json` types but never emits. Its `target` does not choose the output syntax, which is
`engines`' job, but esbuild does read the file: the `baseUrl` the imports resolve from, `verbatimModuleSyntax`, and from `target` that class fields are assigned in
the constructor. The build does not type check: the checks image does (`make frontend-checks CHECKS=types`), in the
Dockerfile's test step and in `release.yml`.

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
`state/comments.ts` loads under node as well, after `app/tests/browser-globals.ts` and with `fetch`
stood in for, which is how `comments.unit.test.ts` tests a function that talks to the server.

## Type-only imports have to say so

esbuild compiles one file at a time with no type information, as node does for the unit tests, so it
cannot tell that an import is types-only. Left unmarked, the module and everything it imports stay in the bundle, and a single
type import of a component that reads the state is enough to pull the state and the API into an
entry that never uses them.

`verbatimModuleSyntax` in `tsconfig.json` and `@typescript-eslint/consistent-type-imports` are what
enforce this, and the fix has to be a separate `import type { ... }` statement. Inline
`import { type X }` does **not** work here: verbatim semantics keep the statement, so the module is
still loaded. That is also why `no-duplicate-imports` runs with `allowSeparateTypeImports`, since a
module legitimately appears twice.

## Only syntax that erases

esbuild and node's test runner both drop the types one file at a time, so the sources use only
TypeScript that disappears with them: no `enum`, no `namespace` that holds values, no parameter
property and no `import x = require()`. `erasableSyntaxOnly` in `tsconfig.json` fails the type check
on any of them; node fails only the files a unit test loads. A set of named values is a `const`
object with `as const` and a type of its values, as `CommentMode` in `common/types.ts` is.

## Held-back majors

These were deliberately not bumped because each is a config-migration or bundle-changing major, not a drop-in update — don't bump them opportunistically inside an unrelated dependency PR:

- `eslint` 10 and `typescript` 7

## `/web` has a second source

`privacy.html`, `markdown-help.html`, `400x400.jpeg`, the ghost avatar `ghost.svg`, the sign-in
provider icons, the emoji table `emoji.json`, the message catalogues `<locale>.json`, the widget's own document `iframe.html` and the pages
that host the widget (`index.html`, `counter.html`, `last-comments.html`, `deleteme.html`,
`comments.html`) live in `backend/app/webassets/assets` and are embedded in the Go binary. They are
plain files: the bundler builds no HTML. `iframe.html` links `remark.css` itself, so the dev server
extracts CSS to files as the production build does. The three pages that name a site spell it
`site_id:"remark"`, exactly, because the server replaces that text with the first configured site,
and `comments.html` carries `{% REMARK_URL %}`, which the server fills in too. `counter.mjs`, the
comment counter for host pages, is a script written by hand in the same directory: no type checking,
no lint, no transpiling. It has to stay a classic script with no module syntax, since the server
answers `counter.js` with its bytes, and `TestFS_CounterIsAClassicScript` checks that. The widget
addresses the images by name through `webAssetUrl` in `app/common/web-asset.ts`; the bundle resolves
no image files. The comment form fetches `emoji.json` relative to its own document on the first `:`
typed (`emoji-data.ts`), and `emoji-search.ts` matches names against it. The message catalogues are
fetched the same way: `app/utils/loadLocale.ts` asks for `/web/<locale>.json`, only for a locale
listed in `tasks/supportedLocales.json`, and never for English. `en.json` is not read by the widget:
the English text is the `defaultMessage` in the code, `translation:generate` copies it into `en.json`,
and the file exists as the reference translators work from and the extraction checks compare against.
Change English text in the code and regenerate; an edit made only in `en.json` changes nothing on
screen, and `extract-messages.unit.test.ts` fails until the two agree again. The frontend build wins
for any name present in both, which is what
lets an operator override one by dropping a file next to the frontend files in `--web-root`. That
directory replaces the embedded frontend outright when it exists, so an override belongs in a
populated one. These files sit outside this toolchain: prettier, stylelint and eslint do not
see them, and they are served unminified. `devServer.static` lists the build output first and that
directory second, matching the backend's order, so links to them resolve on the dev port too.

The published entry scripts, `embed`, `counter` and `last-comments`, stay classic scripts under
both suffixes: old pages load `embed.js` with a plain script tag, and the server answers a `.js`
name with the bytes of the `.mjs` file. That promise covers these three only. A private module the
widget imports in future may use module syntax and needs no classic `.js` twin. When the first one
lands, `TestWeb_EveryBundleServesUnderBothSuffixes`, which today requires every emitted `.mjs` to
parse as a classic script, is narrowed to the listed entry points.

## eslint config resolves from the process cwd

`eslint.config.mjs` lives in `apps/remark42`, and eslint loads the config next to the directory it
is *run from* rather than the one nearest the file being linted. Anything that invokes eslint has
to have `apps/remark42` as its working directory: it is where every script runs, and an IDE
integration needs
`"eslint.workingDirectories": ["frontend/apps/remark42"]`.

Rules that only exist under a plugin's flat-config export are spread in explicitly; the block that
re-enables project rules is the last entry in the array, because `eslint-config-prettier` (pulled in
by `prettierRecommended`) switches several of them off and later entries win.

## Verifying a build didn't regress

There's no automated build-output diff in CI. Before merging a dependency PR that touches the bundler/build tooling, manually diff the build output against a clean `master` checkout:
- `apps/remark42`: expect minified identifiers and css-module class names (e.g. `.c_b` → `.c_c`) to differ — that's normal churn from an esbuild bump or an added class. CSS values and the order of the rules should be identical.
- `site`: asset URLs carry a content hash, so a stylesheet or script change moves the filename on every page referencing it. Anything else differing is a real regression.

## Where the alerts actually were

When clearing Dependabot/audit alerts, check whether the flagged package is actually reachable from production code or only from the dev/test toolchain — `npm audit` does not distinguish. Several alerts here were in build-time-only tooling (webpack-dev-server, laravel-mix-equivalent dev deps) with no patched release available; those are lower-risk than a runtime dependency with the same severity label.

## i18n is a hand-written binding, and extraction reads `id` and `defaultMessage` pairs

`app/common/intl.ts` provides `createIntl`, `defineMessages` and `IntlShape`, and `intl`, the
widget's one formatter: `remark.ts` sets it with `setIntl` before anything is drawn, the locale stays
for the life of the page, and the parts import it. The module imports nothing, and it is where
every rule below is implemented. A message
with tags is formatted with a handler per tag, and the handler returns the node the tagged text goes
into, as the widget's footer does with its link. `translation:extract` is `tasks/extract-messages.ts`, a node script with no
dependencies. It reads every `id` written just before its `defaultMessage`, both as plain strings,
in an object literal, whatever function they are passed to, so
renaming a helper loses nothing. It has no parser: it tells a key from a ternary by prettier's
spacing, which eslint enforces, and it reads comments like code, so a commented-out message keeps
its key. A text given by a variable is not seen at all.

It fails instead of writing in these cases, because `tasks/generateDictionary.js` calls
`removeAbandonedKeys` and `translation:generate` would otherwise delete the lost keys from every
catalogue in `backend/app/webassets/assets/`:

- a `defaultMessage` given as a string that it cannot pair with a plain-string `id` (an `id` after
  its text or held in a variable), or a string that goes on into a concatenation or a call
- a template literal with an expression
- one `id` is defined twice with different text
- a key in `en.json` is no longer in the source. When the message was removed on
  purpose, `node ./tasks/extract-messages.ts --allow-removal` writes the file and `translation:generate`
  then drops the key from the catalogues

`tasks/extract-messages.unit.test.ts` covers each case, and checks that the whole widget source
yields exactly the keys and texts of `en.json`.

The binding implements `{name}` interpolation and paired `<tag>text</tag>` rich text, and
nothing else of ICU: no plural, select or selectordinal, no typed arguments such as
`{n, number}`, and no apostrophe quoting. A plural or select form has braces the placeholder
rule rejects, so it falls back to English wherever values are passed and shows its raw text
where they are not; `''` simply stays as two apostrophes.

`translation:check` validates every translated value's markup and placeholders against the
English string it translates, mirroring the binding's rule, and the catalogue sweep in
`app/common/intl-catalogues.unit.test.ts` additionally formats the two messages that carry a link in every shipped catalogue.
`app/common/intl.unit.test.ts` covers the formatter's own edge cases -- broken markup, an
unclosed tag, a regex metacharacter in a tag name -- which are the ones no shipped catalogue can
produce and so no sweep can reach. What
neither catches is unsupported ICU syntax, since a plural form is well-formed text as far as
both are concerned. A message the binding cannot resolve falls back to the English source
rather than reaching the page, so without these checks a broken translation is invisible in
the interface.

## `*.unit.test.ts` runs with no toolchain, and that is what it is for

The widget's tests are this layer and the e2e suite in `e2e/`, which drives the widget in real browsers. `*.unit.test.ts`
files, in `app/` and in `tasks/`, import nothing but the module under test, its fixtures and node's
own modules, and run under plain node straight from source:

```sh
node --test "app/**/*.unit.test.ts" "tasks/**/*.unit.test.ts"
```

The `unit` job in `ci-frontend.yml` runs them with **no package install step**, deliberately.
`release.yml` runs the same command, with no install either, as a second gate. The layer's value
is that a function over plain values can be tested without a bundler, a DOM or a `node_modules`, and the
absent install is the only thing that keeps that true: add an import that needs resolving and the
job goes red instead of quietly acquiring the dependency.

`node --test` exits 0 on a glob that matches nothing, so it cannot tell a renamed suffix from a
passing run. The CI step counts the files first and fails when none match. Two import rules follow
from node's ESM resolver, and they contradict the repository's usual style, so they are local to
this layer:

- **write the extension in full**, `./types.ts`. This is why the modules under `app/state`,
  `app/common/json-store.ts` and `app/utils/errorUtils.ts` carry it. `allowImportingTsExtensions` in `tsconfig.json` is what
  stops `tsc` rejecting it, and the builder resolves the explicit path unchanged
- **import by relative path**, never through the `common/…` alias, which only the builder and `tsc` know
  about. A type-only import of an alias is fine, since it erases before either runtime
  sees the file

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
`components/auth/auth.api.unit.test.ts` load their subjects, with `fetch`, `document.cookie` and,
for the OAuth sign-in, the window it opens and listens on stood in for by the test itself.
