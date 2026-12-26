---
worth: yes
where: frontend/app/common/fetcher.ts
added: 2026-11-30
---

# known widget defects

One defect on master, found while the widget's other defects were fixed, which none of those
fixes caused and which needs a change of its own. Paths are under
`frontend/app`.

## A sign-in error with a JSON `null` body shows no error

`common/fetcher.ts`, `responseError`, with `handleSubmit` and `errorText` in
`components/auth/sign-in.ts`: for a status the catalogue has no message for (any but 401, 403, 409,
429 and 500) and a body that parses as JSON, the request rejects with the parsed body. A body of
`null` rejects with `null`, which the form takes as no error: the spinner stops and the form stays
without a word. The auth endpoints do not send such a body, and a gateway's HTML error page reaches
the general message, so it takes an unusual proxy to see it.

Reproduce: answer `GET /auth/anonymous/login` with status 502, `Content-Type: application/json`
and the body `null` (a route in a test, or a local override in the developer tools), then sign in
anonymously.
