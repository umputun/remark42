---
worth: yes
where: backend/app/store
added: 2026-12-12
---

# rpc test fixtures reply with a fixed id and fail on the next jrpc bump

go-pkgz/jrpc [#25](https://github.com/go-pkgz/jrpc/pull/25) (merged after v0.5.0) makes `Client.Call` reject
a reply without an error whose `id` is non-zero and differs from the request's. Three tests reuse one
client for several calls while their handler always answers `"id":1`, so after the bump the second call
returns `response id 1 does not match request id 2` instead of the empty list or `rpccall.ErrNoResult`
the test expects:

- `backend/app/store/engine/remote_test.go` `TestRemote_NullResult`: `UserDetail`, then `Find`
- `backend/app/store/admin/remote_test.go` `TestRemote_NullResult`: `Admins`, then `Key`, `Email`, `Enabled`
- `backend/app/store/image/remote_store_test.go` `TestRemote_NoResult`: `Load`, then `Info`

Fix: have each handler decode the request's `id` and echo it, or give each call its own client. Echoing
already works with jrpc v0.5.0, so it can land before the bump and keep a Dependabot bump green.
Production servers (memory_store example, remark42.mongo, mongo-ds.r42) echo the id through
`jrpc.EncodeResponse(id, ...)` and are unaffected.
