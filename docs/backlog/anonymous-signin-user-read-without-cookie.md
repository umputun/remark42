---
worth: maybe
where: frontend/apps/remark42/app/components/auth/auth.api.ts:signin
added: 2026-11-29
---

# an anonymous sign-in can fail when the user read right after it goes out without the session cookie

`signin` calls the login endpoint and then `getSignedInUser`, which reads `GET /api/v1/user` at once. In
e2e run 46242944138 (WebKit, `TestCommentForm_CaretAndUndoSurviveTheToolbar`) the login answered 200 with
`Set-Cookie` for `JWT` and `XSRF-TOKEN`, and the user read 13 ms later went out with no `Cookie` header and
no `X-XSRF-TOKEN`, so it got 401 and the widget stayed signed out. `authHeaders` adds the XSRF header
whenever the frame can read that cookie, so the frame could not see it either. The trace is in the run's
`playwright-traces` artifact.

[Inference] WebKit had not yet made the login's cookies visible to the frame when the read went out. The
trace does not tell that apart from a cookie never made available in that frame. Seen once in about 30
e2e runs; the test passed when rerun alone.

`assertSignedIn` in `e2e/auth_test.go` cannot recover this case: its Tab fallback makes the widget
re-probe on focus, and those listeners serve the OAuth and email-token views, so an anonymous sign-in is
never retried. Its comment also attributes the miss to the `/auth/` rate limit, which answers 429, not
401.

Candidate fixes, undecided: retry the user read once on a 401 straight after a successful login, or take
the user from the login response for the fields it carries. The second runs into the missing site-scoped
fields that made #2260 read `/user` in the first place.
