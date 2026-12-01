# remark42 review profile

## What it is

- Self-hosted comment engine: one Go server (`backend/`, BoltDB storage by default, an RPC store
  supported, go-pkgz auth and rest) plus a plain TypeScript widget (`frontend/apps/remark42`)
  embedded on other sites through an iframe.
- Open source, two maintainers, independent operators running released Docker images and binaries
  behind their own reverse proxies, upgrading in place.

## What a real failure looks like

- A reader's session reaches another site or another reader: a token taken from a URL, a cookie set
  for the wrong frame, a sign-out that leaves one cookie pair alive, an XSRF check skipped.
- Cross-site authorization: an admin of one site reaching another site's data or actions, or an admin
  action reachable by a non-admin.
- A blocked or held comment shown to someone who should not see it (public endpoints, RSS, last
  comments, the widget).
- Untrusted comment HTML executing in the widget, or on the host page through last comments.
- Per-IP controls keyed on an address a client chose: rate limits, vote dedup, anonymous ids, when
  trusted proxies are configured.
- Outbound requests the server makes for user input (image proxy, avatars, OAuth info URLs) reaching
  internal addresses or leaking credentials across origins.
- Data loss or corruption in the store, a backup that does not restore, an import or migration that
  silently drops comments, a write lost at shutdown.
- An upgrade that breaks an existing deployment's configuration or stored data without a documented
  change.
- Shipped compatibility: the Docker image and binaries must serve the public `embed`, `counter` and
  `last-comments` entries as classic scripts under both `.js` and `.mjs`, frontend build output must
  win over the embedded `/web` assets, and the browser floor in `engines` must hold. Generated CSS
  module class names are not part of the public contract.
- In the widget: comments not drawn or drawn for the wrong post, a deep link that does not land, a
  form that loses the reader's text, a frame that never reports its height.

## Blast radius

- Backend auth, session and storage code: potentially every signed-in reader and every site on an
  affected deployment.
- Widget: every page that embeds it on an affected deployment; a broken bundle breaks comments on all
  of them at once.

## Reporting bar

- Report material defects: wrong behavior a real deployment can hit, security holes reachable by an
  untrusted reader or embedding page, and deviations from a documented rule in `AGENTS.md` or
  `frontend/AGENTS.md`.
- Compare against the review base. A behavior that already shipped by design is not a new defect:
  with no trusted proxies configured, forwarding headers are trusted from any client, as documented
  and as in v1.18.0. Report a regression or a newly introduced unsafe default.
- Noise here: style the linters already enforce (`backend/.golangci.yml`, eslint, stylelint,
  prettier), hypothetical attacks that need a compromised admin or server, alternative designs
  without a concrete defect, and missing tests where existing tests already assert the affected
  behavior. Code that is only exercised, not asserted, is not covered.
- Operator misconfiguration that the docs already warn about is not a defect.

## Deliberate conventions

- No futureproofing: every endpoint and API field is in use; an unused one is a finding.
- The widget uses no framework and no shipped entry reaches `node_modules`; state is one plain object
  changed through `change()`, records are replaced and never edited in place, and every change of the
  comments bumps `comments.revision`, so an in-flight reload cannot overwrite a newer comment.
- Widget TypeScript is erasable syntax only, and type-only imports say so.
- Backend tests wait on conditions, not on real time: a bare `time.Sleep` before an assertion on
  state is a defect, while sleeping to a computed deadline or inside a `testing/synctest` bubble is
  deliberate.
- Any change to `backend/go.mod` or `backend/go.sum` carries `go mod tidy` in
  `backend/_example/memory_store` in the same commit; that example is not vendored.

## Where the rules live

- `AGENTS.md`, `frontend/AGENTS.md`, `CONTRIBUTING.md`, `site/content/docs/`, `backend/.golangci.yml`.
