# Threat model

## What this project does and where untrusted input enters

Remark42 is a self-hosted comment engine. A Go server (`backend/`) stores comments in BoltDB and serves a REST API; a widget written without a framework, in TypeScript (`frontend/`) is embedded into third-party sites through an iframe and renders comments in the Remark42 origin. The pages that host the widget and the comment counter script `counter.mjs` are plain files in `backend/app/webassets/assets/`, embedded in the binary outside the widget build. One server can host several sites (`--site`), each with its own comments. With the default shared admin store (`--admin.type=shared`), the admin list and admin email are the same for every site (`store/admin/admin.go`); only the RPC admin store (`--admin.type=rpc`) can give each site its own admins.

Untrusted input comes from:

- anonymous visitors: every route in the open groups of `backend/app/rest/api/rest.go`, including `/api/v1/img`, RSS, counts and the unsubscribe page
- authenticated commenters: comment create, edit and preview, votes, image upload, email and Telegram subscriptions, account deletion. Login is cheap: OAuth providers, email confirmation, Telegram, and an optional anonymous login, so treat "authenticated" as "any internet user"
- OAuth providers and user-supplied avatar URLs
- remote servers the backend fetches from: the image proxy (`rest/proxy`) and the page title extractor (`store/service/title.go`)
- the host page that embeds the widget, through `postMessage` (`app/utils/post-message.ts`, `app/embed.ts`, `app/remark.ts`)
- the deletion link an administrator opens, `/web/deleteme.html?site_id=…&token=…`: the widget reads the token from the page address (`app/common/settings.ts`) and sends it to `GET /api/v1/admin/deleteme` with the administrator's session (`app/deleteme.ts`), and the token is whatever the sender of the link put there

With the RPC admin store, site admins are trusted for their own site but not for other sites on the same server. With the default shared admin store, every admin is an admin of every site by design, so an admin acting on another site is not an isolation break. The operator who sets the command-line flags is fully trusted.

## Components that matter most

- Comment rendering: markdown to HTML in `store/formatter.go`, sanitizing with bluemonday in `store/comment.go`, and every place that re-emits comment text: the widget, the last-comments widget, RSS, and email, Telegram, Slack and webhook notifications (`notify/`). Past reports were stored XSS and HTML injection through these paths, including the browser re-parsing text the server had already sanitized.
- Image proxy and title extractor: SSRF, protection bypass of `safehttp` (private, reserved and encoded address forms), responses that the browser can interpret as HTML in the Remark42 origin, and use of the server as an open relay.
- Authentication and authorization: JWT cookies and the XSRF header (go-pkgz/auth), `--secret` and per-site secrets from the RPC admin store (`--admin.rpc.secret_per_site`), the anonymous and email providers, the `--admin-passwd` Basic auth, admin checks on `/api/v1/admin`, and isolation between sites (a user or admin of one site affecting another). The Basic-auth user `admin` is an admin of every site. Its requests skip the XSRF check and the site match, and `rejectCrossSiteBasicAuth` in `rest/api/middleware.go` refuses them when they come from a cross-site browser request.
- Client IP handling: rate limits, vote de-duplication and anonymous identities depend on the client IP, so check how forwarded headers are trusted.
- Widget: iframe messaging origin checks, URL and locator handling, raw HTML insertion, clipboard and other DOM sinks.
- Embedded web assets: `counter.mjs` runs in the host page's origin and builds its API request from `remark_config` and the page address, and the file server (`rest/api/webfiles.go`) writes `REMARK_URL` and the first site ID into the HTML and scripts it serves.

Lower priority: admin import, export and remap parsers (`rest/api/migrator.go`, `migrator/`), which only admins reach, and the RPC store and admin backends, which talk to operator-configured servers.

## How to exercise it

The image contains `/src/backend`, `/src/frontend` and the git history in `/src/.git`; the docs, site and e2e directories are not in it. Go dependencies are vendored and work offline; the widget has no dependencies, and its tests run on the deno binary in the image.

- Backend tests: `cd /src/backend/app && go test ./...`. Tests in `rest/api` start the full server and are the easiest base for an end-to-end reproducer.
- Widget tests: `cd /src/frontend && deno task test`.
- Running server: `/usr/local/bin/remark42` is built with the widget embedded. A minimal local instance: `SECRET=test REMARK_URL=http://127.0.0.1:8080 remark42 server --site=remark --auth.anon --admin-passwd=password --store.bolt.path=/tmp/r42 --backup=/tmp/r42`, then use the API with `curl`. Admin basic auth is user `admin` with that password.

## How to rate severity

- Critical: unauthenticated code execution, authentication bypass, reading or forging another user's session, admin takeover.
- High: stored XSS that runs without unusual victim interaction, SSRF reaching internal or metadata addresses, crossing site isolation, privilege escalation from commenter to admin.
- Medium: reflected or interaction-heavy XSS, HTML injection into notifications, rate limit or vote manipulation, information disclosure about the server or other users.
- Low: issues that require a non-default insecure flag, and resource exhaustion of a single self-hosted instance.

A report should name the attacker position (anonymous, commenter, admin of another site), the flags it needs, and include a reproducer.

## Anything to leave alone

- Code in `backend/vendor`; report it only if Remark42 calls it in an unsafe way.
- The `--auth.dev` provider, which exists for local development.
- Missing hardening headers or cookie flags without a working attack.
- Behavior controlled entirely by the operator's own configuration.
- Measurements of the widget's height, scrolling or response time that tell the page around it a single fact about the visitor. A way to read text, an address, a session or an account is still wanted.
- Problems that need a malicious admin of a site they already run. With the RPC admin store, an admin acting on another site is still wanted.
