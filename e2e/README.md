# End-to-end tests

Drives the widget in a real browser through playwright-go against a remark42 built from this checkout.

The import path is `github.com/mxschmitt/playwright-go`, which is what the module declares even though its repository is [playwright-community/playwright-go](https://github.com/playwright-community/playwright-go). Do not rewrite it to match the repository URL: the versions that carry the matching path cannot install their driver.

## Prerequisites

- Docker with compose, which the suite shells out to
- A Go toolchain matching `e2e/go.mod`
- Network access on the first run: the Playwright driver and the browsers are downloaded into the user cache directory, `~/.cache/…` on Linux and `~/Library/Caches/…` on macOS, and that download is the slowest part of a cold run

## Running

```
make e2e
```

The suite brings the compose stack up itself when it does not find one already answering, and tears it down again afterwards. To keep the containers between runs, start them first:

```
make e2e-up
make e2e
make e2e-down
```

The default run admits four top-level tests at once. Each browser context has isolated cookies, storage, a unique thread URL and a stable test-only client IP, so the backend's per-IP controls remain local to one reader. The Telegram cases share one bot stub, and the last-comments case reads a site-wide feed, so those groups stay serial.

Run from `e2e/`; the compose path is relative to it. A single test:

```
cd e2e && go test -tags=e2e -run TestComment_ReplyNestsUnderItsParent -v ./...
```

`make e2e-ui` runs with a visible browser and leaves the stack up. The env vars behind it:

- `E2E_HEADLESS=false` shows the browser and slows it to 50ms a step
- `E2E_KEEP=1` leaves the containers running afterwards, which only matters when the suite brought them up itself
- `E2E_DEBUG=1` logs every HTTP response of status 400 or above
- `E2E_BROWSERS=chromium` narrows the engines the rendering tests use, which is the quickest way to shorten a local run

Rate-limit responses are logged whether or not `E2E_DEBUG` is set, because they surface otherwise as unexplained locator timeouts.

The build tag keeps these out of `go test ./...`; nothing runs without `-tags=e2e`.

## Coverage

```
make e2e-cover
```

Reports what the suite reaches in the backend. The backend runs in a container instead of in the
test process, so `go test -cover` sees nothing. `compose-e2e-coverage.yml` overlays the stack with
a `COVERAGE` argument that instruments the binary, and `e2e/coverage.sh` runs the suite and reports
the result. The widget is not measured.

The backend is built with `go build -cover` and mounts a profile directory per instance. The
profiles are merged into `e2e/coverage/e2e.cov` and the total printed.

The overlay is a separate file because a bind mount in the short form creates its host path when
it is missing. Carried in `compose-e2e-test.yml`, it would have an ordinary `make e2e` create
`e2e/coverage` itself, owned by whatever the daemon runs as. A plain run leaves no trace of
coverage, and `compose-e2e-test.yml` is what a plain run uses.

Three ways this could report nothing and still look like a result, so each one fails instead:

- **A killed instance writes no profile.** The instances are asked to stop with a 30 second grace,
  and every directory is then checked rather than the total, because seven clean exits and one kill
  merge into a plausible report with that instance's code reading as unreached. The failure names
  the services that produced nothing.
- **A failing suite still has coverage worth keeping.** The run's exit status is preserved, but the
  instances are stopped and the profiles merged either way, so the run that most needed explaining
  is not the one that discards its evidence.
- **A plain stack answers for an instrumented one.** `E2E_COVERAGE` feeds `e2e/stamp.sh` as well as
  the image build, so the two stacks carry different stamps and the suite refuses the one it was
  not built for. Only the value `1` instruments, in the stamp and in the Dockerfile alike, so
  `E2E_COVERAGE=0` is the plain build and not a third variant.

The profile is written in `atomic` mode and with the same `_mock.go` exclusion the unit run
applies, so the two are one population and can be reported as a single figure. Appending it to the
unit profile without repeating the `mode:` header is enough:

```
cat profile.cov > combined.cov && tail -n +2 e2e/coverage/e2e.cov >> combined.cov
cd backend && go tool cover -func=../combined.cov
```

The read has to run from `backend/`. `covdata` writes file names as full import paths, and
`go tool cover` resolves them through `go list`, so from the repository root, which has no
`go.mod`, it reports that no module provides the package instead of anything about coverage.

`atomic` is also the only mode `-race` accepts, so the instrumented build stays compatible if the
binary is ever built with it.

Three things the widget half has to get right, and each bites silently when it is wrong:

- **Both the page and its iframe carry counters.** The embed script runs in the page the test
  navigated, the widget runs in the frame below it, and a test may open more frames still, so
  every frame is asked and one with no bundle in it is not an error.
- **They belong to the document, so anything that replaces it throws them away.** A snapshot is
  taken before every navigation, every reload and the widget's own `destroy`, as well as at
  cleanup, because a test that acts and then reloads would otherwise report only what its last
  document ran, and the total would look reasonable while missing the steps the test exists for.
  Reading only at the end cost six points, and nothing about the figure said so.
- **The paths are the paths the bundle was built at.** The image builds under
  `/srv/frontend/apps/remark42`, which resolves nowhere on the host, so the prefix is stripped as
  the counters are read and the report runs from the package the remaining paths are relative to.

The one configuration that is not optional is `coverageGlobalScopeFunc: false` in `.babelrc.js`.
The default preamble reaches the global object through `new Function`, and the widget document is
served with `script-src 'self' 'unsafe-inline'`; the browser refuses it and the bundle throws
before rendering anything, so the widget never appears at all.

The instrumentation is a build argument on both halves and never what a published image ships.

## When something fails

A failed test writes a Playwright trace to `e2e/traces/`, which CI uploads as an artifact. Nothing else writes one, so a run carrying the artifact is a run with a failure to look at. Open one with `npx playwright show-trace e2e/traces/<name>.zip`.

CI does not retry a failing test. The suite is young enough that a failure is evidence about the suite itself, and a retry is what would hide an intermittent regression. `E2E_RUN_ID` stamps the threads a run uses with the CI run id, so a thread url in a trace names the run it came from. It does not carry the data across: the stack is disposable, and a local run against the same id gets those urls on an empty database.

Beyond that: `docker compose -f compose-e2e-test.yml logs` for the server side, and mailpit's web UI on <http://127.0.0.1:8025> for anything email.

A failing test also logs whatever the browser wrote to its console, which is where a failed request or a widget-side error shows up. Those are context only. What does fail a test on its own is an uncaught exception in the page and a rate-limit response, both of which otherwise corrupt a run silently: a widget that throws while rendering still satisfies most assertions here, and a refused `/auth/status` renders as a signed-out reader.

## The stack the suite runs against

The suite refuses a running stack that was not brought up from the sources under test. Every checkout builds the image tag the compose file names, so a stack from another worktree, or from this one before an edit, answers on these ports and passes every readiness probe while serving code nobody is looking at.

`e2e/stamp.sh` digests the content of `backend`, `frontend`, `Dockerfile`, `docker-init.sh`, `.dockerignore`, the two e2e compose files, `e2e/telegramstub` and `e2e/oauthstub`, which are the other two images compose builds from sources here; compose puts it in the container's environment and the suite reads it back. It digests content and not `HEAD`, so a commit touching only the suite does not invalidate a stack. `make e2e-up` stamps the same way, so a stack started by hand is accepted. On a mismatch the failure says to run `make e2e-down`.

Before pushing, `cd e2e && go vet -tags=e2e ./...` and `golangci-lint run --build-tags=e2e --config ../backend/.golangci.yml`. CI runs both, and neither is covered by a plain `go vet ./...` because of the build tag.

## The stack

`compose-e2e-test.yml` at the repository root runs fourteen services, each bound to the loopback interface since it holds a known secret and an admin shared id:

- **remark42** on `:8080`, with the dev oauth2 provider on `:8084`, anonymous and email sign-in
- **remark42-shortedit** on `:8081`, with `EDIT_TIME=15s` and anonymous sign-in only, since the dev oauth2 provider's port is fixed at 8084 and cannot be published twice. It exists so the expired-edit path is observable without holding a test open for the default five minutes
- **remark42-adminedit** on `:8082`, with `ADMIN_EDIT=true` and the same short window, for the unlimited window an admin is supposed to get
- **remark42-jwtheader** on `:8083`, with `AUTH_SEND_JWT_HEADER=true`, where the token arrives in a header as well as in a cookie and the frontend keeps a copy itself, and with `AUTH_TTL_JWT=15s`, so a case can outlive that copy without waiting out the default five minutes
- **remark42-noauth** on `:8085`, with no auth provider at all, which the widget has to say something about, and with `ALLOWED_HOSTS` set to its own address so it doubles as the instance that refuses to be framed elsewhere
- **remark42-anonvote** on `:8086`, with `ANON_VOTE` and the `VOTES_IP` it depends on, since the default configuration turns an anonymous vote down
- **host-site** on `:8090`, an nginx serving `e2e/hostsite/`, which is a page on an origin the widget is not served from. Every other host page here is served by remark42 itself, so without it the separate-domain setup the manuals describe is never exercised. `post.html` embeds the main instance; `restricted.html` embeds the one whose `ALLOWED_HOSTS` names only itself, which is the refusal case; `last-comments.html` renders the last comments widget, and `last-comments-palette.html` renders it on a page that declares its own variables under the names the widget reads
- **remark42-https** on `:8443`, the widget over TLS with `AUTH_SAME_SITE=none` and `AUTH_SEND_JWT_HEADER=true`. On an https address the backend gives a widget framed by another host the embedded pair, partitioned cookies of its own, in either header mode, so those cookies are observable here. Anonymous and email sign-in are both enabled, since the third-party cases run each flow: the embedded pair is added to whichever sign-in sets the cookies, whatever the provider, and that is an assumption worth measuring instead of asserting
- **remark42-https-cookie** on `:8447`, the same TLS instance with `AUTH_SEND_JWT_HEADER` and `AUTH_SAME_SITE` at their defaults, and `AUTH_TTL_JWT=15s`, so a framed session can be seen renewed in its embedded pair
- **remark42-https-shared** on `:8446`, the TLS instance with `AUTH_SAME_SITE=none`, header delivery off and `AUTH_TTL_JWT=15s`, where a frame on another site sees the shared pair, so a sign-out elsewhere can be checked against a reload of that frame after the token expired
- **host-site-https** on `:8444`, an nginx serving the same `e2e/hostsite/` over TLS, so the embed is cross-site *and* secure. `post-https.html` embeds remark42-https, `post-https-cookie.html` embeds remark42-https-cookie and `post-https-shared.html` embeds remark42-https-shared
- **remark42-telegram** on `:8087`, telegram auth pointed at the stub below through `TELEGRAM_API_URL`. It has its own instance because telegram is an auth provider, and adding it to the main one would change the provider list every other case reads out of the auth panel
- **telegram-stub** on `:8091`, which answers as the Telegram bot API for the four calls the auth flow makes, takes an injected update through `/control/send`, and exposes the bot's replies through `/control/sent`. Those endpoints represent the exchange inside Telegram that a browser cannot perform. Its source is `e2e/telegramstub/main.go`, which with `e2e/oauthstub/main.go` are the Go files in this module without the `e2e` build tag, and compose builds it as its own image from a throwaway module so the suite's browser tooling stays out of it
- **remark42-oauth** on `:8445`, OAuth over TLS through the custom OAuth2 provider, pointed at the stub below, with the settings a new installation has: `AUTH_SAME_SITE` and `AUTH_SEND_JWT_HEADER` left alone. `post-oauth.html` on host-site-https embeds it, so the sign-in popup runs for a widget framed by another site, and nothing but the handoff from the popup to the frame gives that frame a session
- **oauth-stub** on `:8493` over TLS for the browser and `:8092` over http for remark42's own calls, an OAuth2 provider on a name of its own, so the popup leaves for a third site as it does with a real provider. Its authorize page shows a sign-in link to click and says whether it still has an opener. Two cookies on its origin, which a test sets on its browser context, shape a run: `as` names the account, and `coop=1` makes the page send `Cross-Origin-Opener-Policy: same-origin`, which cuts the popup off from the frame that opened it, as some providers do. A browser applies that header only on a secure origin, which is why the page is served over TLS. Its source is `e2e/oauthstub/main.go`, built like the Telegram stub
- **mailpit** on `:8025`, which catches the email-auth verification message and the subscription token for the suite to read back

The TLS services read a self-signed certificate from `e2e/tls/`, which `e2e/tls/generate.sh` writes and `.gitignore` keeps out of the tree. `make e2e-up`, the workflow and `ensureStack` all run it before compose, so bringing the stack up by hand with a bare `docker compose up` is the one path that needs it run first. Every browser context and the readiness client accept that certificate, and they talk to nothing else.

The main instance enables the notify module (`NOTIFY_USERS=email`). Without it `email_notifications` is false in the config, the widget never renders the subscribe control, and the whole subscribe, confirm and unsubscribe flow is unreachable from a browser.

Only the first remark42 instance has the dev oauth2 provider, for the reason `remark42-shortedit` gives: the provider binds a port fixed at 8084, which cannot be published twice. `remark42-shortedit`, `remark42-jwtheader` and `remark42-anonvote` offer anonymous sign-in only. `remark42-adminedit` offers email sign-in only and sets `ADMIN_SHARED_ID` to the SHA-1-derived ID of `adminedit@example.com`, which is the address its browser case uses. `remark42-https` offers anonymous and email sign-in, `remark42-telegram` offers Telegram sign-in only, and `remark42-noauth` offers none.

Four settings exist for the tests and not for realism, and each is there for a reason:

- `REMARK_URL` uses a **hostname**, not `127.0.0.1`. The dev oauth2 server binds whatever host it reads out of `REMARK_URL` (`localBindAddr` in go-pkgz/auth), and a loopback bind inside a container cannot be published. The browser maps the names back with `--host-resolver-rules`.
- `UPDATE_LIMIT=100`, because the default of 0.5 updates a second rejects any test that posts twice in a row.
- Each browser context has its own forwarded client IP. Fresh contexts use the limiter's initial allowance; later auth actions wait one token-refill interval through `pauseForAuthLimit`. The limit is the bare literal `rateLimiter(2)` in `authRateLimiter` in `backend/app/rest/api/middleware.go`, which the `/auth/` route group uses, not a setting; the session probe at `/auth/status` has its own 20 a second.
- `TRUSTED_PROXY` stays unset. The stack is loopback-only, and the harness verifies that its per-context `X-Real-IP` reaches the backend and separates auth limiter buckets.

`VOTES_IP` follows the same reader model: one browser context is one voter IP. A vote-deduplication case that needs repeated actions from one reader must perform them in the same context.

## What this suite cannot reach

The stack carries TLS on two services, so behaviour the browser gates on the page protocol is reachable: `Secure` cookies, `SameSite=None`, `Partitioned`, and anything keyed on `window.location.protocol`. `https_test.go` is where those cases live. All but one run in Chromium, since the resolver rules the hostnames need are a Chromium flag. `TestHTTPS_WebKitFrameSessionSurvivesAFirstPartyCookie` runs in WebKit, which reaches the same names through a proxy the test starts, `loopbackProxy`.

That WebKit case runs on macOS only. The WebKit build Playwright ships for Linux keeps no cookie at all in a third-party frame, `Partitioned` included, so a session there ends at the reload whatever the server sends; the case probes for that and skips. CI runs on Linux, so it is not part of what CI proves, and it has to be run on a Mac after a change to how the widget's session is kept.

The Telegram fixture reaches both authentication and subscription. The stub answers `getMe`, `getUpdates`, `sendMessage` and `getUserProfilePhotos`, so it does not hold the widget against the public bot API's semantics, and the reader's handoff into the Telegram client is injected from the test process. The suite exercises both consumers of `TELEGRAM_API_URL`: auth signs a reader in through the bot, while notifications confirm, persist, remove and repeat a subscription through the same update poll.

The trap that remains is which cookie policy a run is under. Playwright's own default `--disable-features` argument carries `ThirdPartyStoragePartitioning`, and it beats both `--test-third-party-cookie-phaseout` and `--block-third-party-cookies` passed through `Args`. A run configured that way keeps an ordinary third-party cookie exactly as it would with no flags at all, so it proves nothing while looking like it proved something. The lever is `IgnoreDefaultArgs` on the launch options: drop that default entry and re-supply `--disable-features` without that one feature, which is what `TestHTTPS_SessionSurvivesThirdPartyCookieBlocking` does. Measured on a cross-site https embed:

| | ordinary third-party cookie | `Partitioned` cookie |
|---|---|---|
| Playwright defaults | kept | kept |
| partitioning left enabled | dropped | stored, with its partition key |

So a blocking run has to assert a control before anything it reports can be believed: set an ordinary `SameSite=None` cookie from inside the widget frame and require the browser to drop it. If it survives, the run is not blocking anything. The argument list is Playwright's own and version-specific, so that control is what keeps it from rotting silently.

That control has to read the cookie back through `document.cookie` in the same frame evaluate that writes it, never through `page.Context().Cookies()`. The two are separate channels with no ordering between them. In the Chromium that Playwright 1.62.1 ships, which is where this was measured (the suite's current version is in `e2e/go.mod`), `CookieJar::SetCookie` queues the write and returns, and the renderer's own `document.cookie` getter is the barrier that forces it to settle, while Playwright's context read is a browser-session `Storage.getCookies` that never touches that frame's jar. A control read that way can find the name absent because the write has not landed, which is the one outcome it exists to rule out. It also writes a valid `Secure; SameSite=None; Partitioned` sentinel and requires that one to be present, so "the browser refused the control" is distinguishable from "nothing was written at all".

None of that reaches the widget's own storage fallback, which the auth panel offers as `comments.html` when `IS_THIRD_PARTY && !IS_STORAGE_AVAILABLE`. `IS_STORAGE_AVAILABLE` stays true even with partitioning properly enforced, because Chromium partitions `localStorage` instead of denying it, so the probe behind that constant never throws and the condition cannot fire. That case needs WebKit, not a Chromium flag.

OAuth on a cross-site embed is in `handoff_test.go`. The callback lands in a popup, a top-level page of remark42's own site, so the session cookie it sets is that site's and a frame on another site never sees it; a `Partitioned` cookie does not help, since its partition is the popup's own site. The popup hands the sign-in over to the frame instead (`backend/app/rest/api/handoff.go`), and the frame is given a partitioned session of its own. The cases run it under the default policy and with third-party cookies blocked, with and without the provider cutting the popup off, and assert the embedded pair is partitioned, survives a reload and carries a comment. No engine Playwright ships blocks a popup, Chromium and Firefox open one without a user gesture whatever their flags, so the blocked-popup case stands the refusal in for by having `window.open` answer null, which is what a blocking browser returns

## Isolation

Each test gets its own comment thread from a query string on the demo page, since the demo page passes `window.location.href` as `remark_config.url` and remark42 keys comments by it. A per-run id keeps threads apart from those an earlier run left behind.

Thread URLs deliberately keep the underscores a test name carries, since collapse persistence keys off the page url and a url containing an underscore is the case worth covering.

## Browsers

The `iframe_test.go` group runs in Chromium, Firefox and WebKit. It is about rendering and not logic: the widget holds the frame hidden until its document reports itself inited, and the opaque canvas that guards against is a WebKit behaviour, so Chromium alone would not exercise it.

Those tests address the server as `127.0.0.1` and not by name, since `--host-resolver-rules` is a Chromium flag and they need no dev oauth2, which is the only reason the hostname exists.

Everything else runs in Chromium alone, for the same reason inverted: those tests sign in, sign-in needs the dev oauth2 provider, and reaching it by name from the host is Chromium-only. Running them in the other engines would mean putting the suite back inside the compose network. The one exception is the WebKit case in `https_test.go`, which signs in anonymously and reaches the TLS pair through a proxy.

## Selectors

Tests use the stable class hooks the widget keeps outside CSS modules (`.auth-button`, `.auth-dropdown`, `.auth-submit`, `.auth-error`, `.auth-input-username`, `.auth-input-email`, `.auth-token-textarea`, `.oauth-button`, `.oauth-icon`, `.telegram`, `.comment-actions`, `.comment-actions-additional`, `.raw-content`, `.sort-picker`, `.preloader`, `.profile-title`, `.profile-error`, `.comments-counter`), `title` attributes on icon-only controls, and visible text. These shapes are worth knowing:

- `.auth` only exists while signed out, so waiting on it hangs after sign-in. `widget()` waits on the comment form, which is present either way.
- The production build hashes every css-module class name to a short opaque id, so a component's own class is not something a test can hold. `role` is: the footer is `[role="contentinfo"]` and the edit countdown is `[role="timer"]`.
- Comments render through an IntersectionObserver, so one below the fold is an empty `article` with no text in it. That makes any absence assertion written as a text filter pass whether the comment is gone or merely off screen; count articles instead, which is what `articleCount` is for.
- Collapsing a thread hides the comment text, so a locator filtered by that text stops matching the element under test. `TestThread_CollapsePersistsAcrossReload` anchors on the comment's id instead.
- `text=Foo` matches a case-insensitive substring, so a comment whose own text contains the phrase satisfies a locator meant for the page's own copy, and two matches is a strict-mode failure. `text="Foo"` matches exactly. This surfaces late: a comment below the fold is empty under the IntersectionObserver, so the collision can pass locally and fail in CI.
- `?` is a single-character wildcard in the glob `page.Route` takes, so a pattern written with a query string never matches the request it names, the route is never intercepted, and the case passes against an unmodified response. Use a regexp for anything with a query string, as `TestProfile_LoadingAndFailureStates` does.
