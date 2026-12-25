---
title: Premoderation
---

## Overview

With `PREMODERATION` set to anything but `none`, a new comment can be held for approval. A held comment is stored as usual but its text is not shown on the site: it is hidden from everyone except its author and the site's admins, and it is left out of the comment counts, the RSS feeds and the notifications to the comment's readers. An admin approves or rejects it from the actions under the comment, or with the [API](https://remark42.com/docs/contributing/api/).

The parameter takes one of four values:

| Value   | What is held                                                                                                                               |
| ------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `none`  | nothing, every comment is approved on arrival                                                                                              |
| `links` | a comment that contains a link, until its author has a published comment with a link, after which they are trusted with links; the default |
| `first` | every comment of a user until one of their comments is approved, after which their comments are approved on arrival                        |
| `all`   | every comment                                                                                                                              |

Admins and verified users are never held, whatever the value. Under `links`, one published comment with a link on the site is enough for its author to be trusted with links there: one an admin approved, or one posted while it was not held, with `PREMODERATION=none` for example. A comment that is held, rejected or deleted does not count, and only about the author's latest 2,000 comments on the site are checked. Approving a comment does not release the author's other held comments, which wait for their own approval.

A comment that is edited is checked again: under `all` a changed text is held again, a change of case included, and under `links` a comment without links that gains one is held again unless its author is trusted with links. A published comment with a link makes its author trusted by itself, so changing or removing its links keeps it published, as does leaving the text as it was. An edit never releases a held comment, whatever the value: only an admin's approval does.

### Pages on other hosts

With [`ALLOWED_HOSTS`](https://remark42.com/docs/configuration/parameters/) set, `links` also holds every new comment on a page whose address is on another host than the ones listed there and the host of `REMARK_URL`, with or without a link in the comment, and for an author who is trusted with links as well. `http` and `https` are treated alike, the port does not matter, and `*.example.com` covers the subdomains of `example.com` only. A page known by a path or an ID, without a host, is not affected.

Nothing more is held when `ALLOWED_HOSTS` is empty, names no host, as `'self'` alone does, or has an entry that allows any host, such as `*` or `https:`.

## Approving and rejecting

Only an admin can approve a held comment, so on an instance with no admin set `PREMODERATION=none`, or held comments stay hidden. The setting applies to every site of the instance.

An admin approves or rejects a held comment from the actions under it. Approving makes the comment visible to everyone and notifies the authors of the comments above it, as they were not told about it while it was held. They are notified once: a comment rejected after its approval and approved again is not announced again, and neither is a comment published on arrival that a rejection or an edit holds later. Rejecting leaves the comment held, so it stays visible to its author and the admins only.

Under `first`, approving a held comment also approves the other held comments of the same author, and each of them is announced to its readers. Approving a comment that is already approved changes nothing, so a comment of the same author rejected afterwards stays held.

The same is available over the API:

```shell
curl -X PUT 'https://your.remark42.example/api/v1/admin/comment/{id}/approve?site={site-id}&url={post-url}&approved=1' \
  -u admin:{admin-password}
```

`approved=1` approves the comment, any other value rejects it. See the [API documentation](https://remark42.com/docs/contributing/api/) for the full list of endpoints.

## Turning premoderation off

A comment held while `PREMODERATION` had another value stays held after it is changed to `none`: it is still hidden from everyone except its author and the admins, and left out of the counts. An admin approves it as before, with Approve under the comment, the only premoderation action the widget offers then. A rejection is refused under `none`, as nothing is held under it.

## Admin status is per site

An instance can serve several sites, each with its own list of admins. A user who is an admin of one site is not an admin of another, so they do not see that site's held comments and their own comments there are held like anyone else's. The basic-auth admin, the one signing in with `ADMIN_PASSWD`, is an admin of every site.

## Remote stores

With `STORE_TYPE=rpc`, the remote store keeps the hold: it stores `pendingApproval` and `released` with the comment, leaves held comments out of the post counts, and returns them in the site's last comments and a user's comments only to requests marked as admin ones. A remote store built before premoderation drops the hold, so a held comment is shown to everyone at once. Remark42 logs an error when a comment it created held is stored without the hold, and announces it to admin destinations only, but it can't hide the comment again. As `PREMODERATION` defaults to `links`, set it to `none` until the remote store keeps the hold.

## Notifications

A held comment is announced to admin destinations only, and the authors of the comments above it are not told until it is approved. A published comment that an edit holds again is announced to admin destinations in the same way. Telegram, Slack and the webhook carry it without the text and the post title, with "comment is pending approval" in place of the text, while the admin email marks the subject as pending and shows the comment. See [Notifications](https://remark42.com/docs/configuration/notifications/) for the details.
