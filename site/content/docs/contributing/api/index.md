---
title: API
---

## Authentication

A request is authenticated in one of three ways:

- the `JWT` cookie set at login, with the `X-XSRF-TOKEN` header carrying the value of the `XSRF-TOKEN` cookie. An expired cookie token is renewed, unless it expired more than `AUTH_TTL_COOKIE` ago. A widget framed by another site over HTTPS sends `X-Remark42-Partitioned-Cookie: 1` with its requests, and when it uses a session of its own, the session's cookies are `__Host-JWT-EMBEDDED` and `__Host-XSRF-TOKEN-EMBEDDED`, used in the same way;
- the token in the `X-JWT` header, with no XSRF header; a token in the `jwt` query parameter is ignored. A header token must not be expired, and it takes precedence over the cookie, so a request carrying one does not renew the cookie session. With `AUTH_SEND_JWT_HEADER` set, a response that issues or renews a token carries it in the `X-JWT` header, which the built-in CORS policy does not expose to cross-origin scripts. A response served from the session of a widget framed by another site, which lives in that widget's own cookies, carries none;
- Basic auth as user `admin` with the `ADMIN_PASSWD` password, which makes the request an admin of every site.

Calls marked _auth required_ and all admin calls need `site` in the query, and it has to be the site the user signed in to; otherwise the answer is 403. Basic-auth requests are exempt from this check. Under `/api/v1`, a Basic-auth request that the browser marks as cross-site, or that carries an `Origin` other than the `REMARK_URL` origin, is rejected with 403.

A client can name the user it shows as signed in by sending their percent-encoded id in the `X-Remark42-User` header, as the widget does. A comment change, preview, vote, picture upload, change of an email or Telegram subscription, `PUT /api/v1/website`, `POST /api/v1/deleteme` or admin call authenticated as another user then changes nothing and gets 403 with error code 23.

Anonymous users get 403 from the email and Telegram subscription calls, `PUT /api/v1/website`, `POST /api/v1/deleteme` and `POST /api/v1/picture`, and from `PUT /api/v1/vote/{id}` unless both `ANON_VOTE` and `VOTES_IP` are set.

With `SUBSCRIBERS_ONLY` set, creating, editing and previewing comments, voting, uploading a picture, `PUT /api/v1/website`, `POST /api/v1/deleteme` and the email and Telegram subscription calls get 403 for anyone who is not a paid Patreon subscriber, the Basic-auth admin included. The paid status counts for two weeks from the sign-in with Patreon.

## Errors and limits

Requests are rate-limited per client address and URL path, so that, for example, each comment ID has its own counter. Requests a browser makes for a page of another site (`Sec-Fetch-Site: cross-site` or `same-site`) are counted apart from the rest, under the same limits. The limits are not part of the API and can change between releases. At present, in requests per second, they are:

- 2 under `/auth/`, except 20 on `GET /auth/status`;
- 10 on the open `/api/v1` calls, except 20 on `GET /api/v1/config` and `GET /api/v1/find`;
- 20 on `GET /api/v1/user`, and 10 on `GET /api/v1/userdata` and `GET /api/v1/email`;
- 10 on `/api/v1/img`, `/api/v1/picture/{user}/{id}` and `/api/v1/qr/telegram`, and on the admin calls;
- `UPDATE_LIMIT` (0.5 by default, 10 when it is 0) on the other calls that need auth: comment changes, preview, votes, picture upload, email and Telegram subscription, `PUT /api/v1/website`, and `POST /api/v1/deleteme`;
- 100 on avatars, 50 on `/robots.txt`, `/email/unsubscribe.html`, `/email/subscribe.html` and `/email/login.html`, and 20 on `/web/`.

A request over the limit gets 429 with a plain-text body.

Request bodies are limited to 64 KiB for comment creation, editing and preview and for email subscription and confirmation, to 128 KiB for `POST /api/v1/counts`, to 32 MiB for a picture upload and for the approval of a comment, and to 256 MiB for `POST /api/v1/admin/import/form`.

Most `/api/v1` handlers report an error with an HTTP status and a JSON body, `{"error": "error text", "details": "what failed", "code": 4}`. Avatar errors carry only `error`, and a `GET /api/v1/admin/wait` timeout carries `status` and `site_id`. Rejections by the authentication, admin, site and anonymous-user checks have a plain-text body, and a request that runs out of its time limit gets 504 with an empty body. No call uses the body of a `GET` or `HEAD` request, and one that does not arrive within 5 seconds gets 408. The `code` values are:

```go
const (
    ErrInternal             = 0  // any internal error
    ErrCommentNotFound      = 1  // can't find comment
    ErrDecode               = 2  // failed to unmarshal incoming request
    ErrNoAccess             = 3  // rejected by auth
    ErrCommentValidation    = 4  // validation failed
    ErrPostNotFound         = 5  // can't find post
    ErrSiteNotFound         = 6  // can't find site
    ErrUserBlocked          = 7  // user blocked
    ErrReadOnly             = 8  // write failed on read only
    ErrCommentRejected      = 9  // general error on rejected comment change
    ErrCommentEditExpired   = 10 // too late for edit
    ErrCommentEditChanged   = 11 // parent comment cannot be changed
    ErrVoteRejected         = 12 // general error on vote rejected
    ErrVoteSelf             = 13 // vote for own comment
    ErrVoteDbl              = 14 // already voted for the comment
    ErrVoteMax              = 15 // too many votes for the comment
    ErrVoteMinScore         = 16 // min score reached for the comment
    ErrActionRejected       = 17 // general error for rejected actions
    ErrAssetNotFound        = 18 // requested file not found
    ErrCommentRestrictWords = 19 // restricted words in a comment
    ErrImgNotFound          = 20 // posted image not found in the storage
    ErrPremoderationFailure = 21 // unable to promote comment
    ErrImgTooManyPixels     = 22 // uploaded image exceeds the pixel limit
    ErrUserMismatch         = 23 // signed in as another user than the client shows
    ErrCommentRenderedSize  = 24 // comment text is too large once rendered
)
```

## Authorization

- `GET /auth/{provider}/login?from=http://url&site=site_id&session=1` - perform "social" login with one of [supported providers](https://remark42.com/docs/configuration/authorization/#oauth-providers) and redirect to `url`. The host of `url` has to be the `REMARK_URL` host (any port) or one of `ALLOWED_HOSTS`, where entries with `*` do not count; for another host, the login completes without the redirect. A non-empty `session` value other than `0` makes the cookies session-only instead of using the default expiration
- `GET /auth/email/login?site=site-id&user=name&address=user@example.org&session=1` - send a sign-in token to the address, with `AUTH_EMAIL_ENABLE` set; see [email authentication](https://remark42.com/docs/configuration/email/). Returns `{"user": "name", "address": "user@example.org"}`. The address has to be a bare one: with a display name, a comment, a group, a quoted local part, a second address or spaces around it the call gets 403. `GET /auth/email/login?token=token&session=1` then signs the user in, within 30 minutes; a token used once gets 403. `session` works as for the social login, and each step reads its own: the sign-in link in the email keeps the value the first request had, and the token step uses the one it is sent with
- `GET /email/login.html?tkn=token` - the page the sign-in link in the login email opens, answers with an HTML page. `GET` shows whom the link signs in, and `POST` with the same query signs in the browser that sends it. The link works once, within 30 minutes, and leaves the token to paste valid
- `GET /auth/telegram/login?site=site-id` - start Telegram sign-in, with `AUTH_TELEGRAM` set. Returns `{"token": "token", "bot": "bot-name"}`; the user sends `/start token` to the bot. `GET /auth/telegram/login?site=site-id&token=token` then signs the user in. Both steps have to finish within 10 minutes; the call answers 404 while the bot has no message, and for an unknown, expired or already used token
- `GET /auth/anonymous/login?user=name&aud=site-id&session=1` - sign in anonymously, with `AUTH_ANON` set; `session` works as for the social login. The [authorization page](https://remark42.com/docs/configuration/authorization/#anonymous) describes the accepted names
- `GET /auth/user` - the signed-in user as stored in the token, 401 without a valid token or for a session the server refuses, such as a blocked user's. Admin Basic credentials, accepted when `ADMIN_PASSWD` is set, take precedence over the token and return the admin user
- `GET /auth/status` - returns `{"status": "logged in", "user": "name"}` or `{"status": "not logged in"}`, with the same checks as `/auth/user`
- `GET /auth/list` - list of enabled providers
- `GET /auth/logout` - logout

A login whose `site` or `aud` parameter names a site that is not enabled gets 403 with error code 6. With the default `ADMIN_TYPE=shared`, a site is enabled when `SITE` lists it; with `ADMIN_TYPE=rpc`, the remote admin store alone decides.

The authentication handler answers no other path under `/auth/` and returns 404 for it, apart from `/auth/{provider}/callback`, where a provider sends the user back, and `/auth/{provider}/logout` of a registered provider, which signs out as `/auth/logout` does. Paths under `/auth/handoff/` are internal to the widget framed by another site, which uses them to bring a sign-in made in a popup into its own cookies.

## Commenting

- `POST /api/v1/comment?site=site-id` - add a comment, _auth required_. A reply sets `pid` to the ID of the comment it answers, which must be a comment on the same post; otherwise the request is rejected with status 400. Replies are limited to 500 levels below a top-level comment, and a deeper reply is rejected with status 400. The body carries Markdown in `text`, the post's `locator`, and optionally `pid` and `title`; the server sets the other fields itself, `orig` included. Except for the Basic-auth admin, `locator.site` has to be the user's site. Returns status 201 with the stored `Comment`. A blocked user or a read-only post gets 403. The text gets 400 when it is empty, when its length in Unicode code points is outside `MIN_COMMENT_SIZE` and `MAX_COMMENT_SIZE` (2048 when that is 0 or less), or when a non-empty Markdown link or image destination does not start with `http://`, `https://` or `mailto:`. With `IMAGE_DISABLE` set, images are removed from the text, and a text left with nothing but empty markup gets 400. A text that renders to more than 128 bytes of HTML for each character `MAX_COMMENT_SIZE` allows, 256 KiB by default, gets 400 with error code 24

```go
type Comment struct {
    ID              string    `json:"id"`                    // comment ID, read only
    ParentID        string    `json:"pid"`                   // parent ID
    Text            string    `json:"text"`                  // comment text, after md processing
    Orig            string    `json:"orig,omitempty"`        // original comment text in Markdown, should never be rendered as HTML as-is!
    User            User      `json:"user"`                  // user info, read only
    Locator         Locator   `json:"locator"`               // post locator
    Score           int       `json:"score"`                 // comment score, read only
    Vote            int       `json:"vote"`                  // vote for the current user, -1/1/0
    Controversy     float64   `json:"controversy,omitempty"` // comment controversy, read only
    Timestamp       time.Time `json:"time"`                  // time stamp, read only
    Edit            *Edit     `json:"edit,omitempty"`        // pointer to have empty default in JSON response
    Pin             bool      `json:"pin,omitempty"`         // pinned status, read only
    Deleted         bool      `json:"delete,omitempty"`      // delete status, read only
    Imported        bool      `json:"imported,omitempty"`    // imported from a backup, read only
    PostTitle       string    `json:"title,omitempty"`       // post title
    PendingApproval bool      `json:"pendingApproval"`       // held for premoderation, read only
}

type Locator struct {
    SiteID string `json:"site,omitempty"` // site ID
    URL    string `json:"url"`            // post URL
}

type Edit struct {
    Timestamp time.Time `json:"time"`
    Summary   string    `json:"summary"`
}
```

- `POST /api/v1/preview?site=site-id` - preview comment in HTML, _auth required_. Body is `Comment` to render. The text gets the length, link, rendered size and stored-picture checks of a new comment, but not the restricted-words check, and the answer is the sanitised HTML. With `IMAGE_DISABLE` set, images are removed and a text left with nothing to show gets 400, as on creation
- `GET /api/v1/find?site=site-id&url=post-url&sort=fld&format=tree|plain` - find all comments for given post

This call returns the comments of a post. The plain format returns `{"comments": [...], "info": {...}}`, the sorted `Comment` list and the post's `PostInfo`. With `format=tree`, it returns this structure:

```go
type treeWithInfo struct {
    *service.Tree
    Info store.PostInfo `json:"info"`
}

type Tree struct {
    Nodes []*Node `json:"comments"`
}

type Node struct {
    Comment store.Comment `json:"comment"`
    Replies []*Node       `json:"replies,omitempty"`
}
```

Sort can be `time`, `active`, `score` or `controversy`. Supported sort order with prefix -/+, i.e., `-time`. For `tree` mode, the sort will be applied to top-level comments only, and all replies are always sorted by time.

The call takes more optional parameters:

- `view=user` fills only `id` and `user` of each comment that is not deleted; the other fields keep zero values, so in the `tree` format every comment becomes a top-level node.
- `since` (epoch time, milliseconds) returns only newer comments, and `info.count` then counts the matching comments that are neither deleted nor held for premoderation, before paging. The `tree` format ignores it.
- `limit`, when positive, returns the first `limit` comments; the `tree` format returns whole top-level threads, and always at least one. `info.count_left` is the number of comments after the page, deleted placeholders the result keeps included, and `info.last_comment` is the ID of the last returned comment, top-level in the `tree` format.
- `offset_id` returns the comments after the one with this ID, so `info.last_comment` passed as `offset_id` gives the next page. An ID not in the result starts from the beginning, and the `tree` format matches top-level comments only.

In the `tree` format, the first page of a request with `limit` (no `offset_id`) also carries `pinned` when more pages follow (`info.count_left` above zero) and the post has pinned comments that are not deleted: those comments, oldest first, wherever their pages are. A first page that holds the whole thread leaves it out, as its pins are in the tree.

Without `url`, the call returns up to 1000 latest comments of the site that are not deleted.

- `PUT /api/v1/comment/{id}?site=site-id&url=post-url` - edit or delete own comment, _auth required_, any number of times within `EDIT_TIME` since creation (a duration, `5m` by default; `0` refuses every edit and delete) and only while the comment has no reply that is not deleted. With `ADMIN_EDIT` set, an admin edits own comments without these limits. Another user's comment gets 403, and a deleted comment cannot be edited. Body is `EditRequest` JSON; `delete` set deletes the comment. Returns the updated `Comment`. The new text is checked as a new comment's is: it must not be empty, must fit `MIN_COMMENT_SIZE` and `MAX_COMMENT_SIZE`, and the destinations of its Markdown links and images must start with `http://`, `https://` or `mailto:`. The limit on its rendered size, with error code 24, is the same. With `IMAGE_DISABLE` set, images are removed from it, and a text left with nothing but empty markup gets 400. A request with `delete` set skips this check, even when it carries text.

```go
type EditRequest struct {
    Text    string `json:"text"`    // updated text
    Summary string `json:"summary"` // optional, summary of the edit
    Delete  bool   `json:"delete"`  // delete flag
}
```

- `GET /api/v1/last/{max}?site=site-id&since=ts-msec` - get up to `{max}` last comments, newest first, `since` (epoch time, milliseconds) is optional. `{max}` is 1000 at most, and `0` means 1000. Deleted comments are left out
- `GET /api/v1/id/{id}?site=site-id&url=post-url` - get comment by `comment id`. `url` is required: the comment is looked up among the post's comments, and without `url` the answer is 400
- `GET /api/v1/comments?site=site-id&user=id&limit=N&skip=M` - get comments by `user id`, newest first, returns `userComments` object. `limit` is 500 at most, and `0` means 500; `skip` skips that many comments. Deleted comments are left out of the list and of `count`. Comments held for premoderation are listed, and counted in `count`, for the user themselves and the site's admins only.

**Important**: original comment text in Markdown in the `orig` field should never be rendered as HTML as-is, only `text` containing HTML is sanitized and safe for render.

```go
type userComments struct {
    Comments []store.Comment `json:"comments"`
    Count    int             `json:"count"`
}
```

- `GET /api/v1/count?site=site-id&url=post-url` - get comment's count for `{url}`, returns `{"count": N, "locator": {"site": "site-id", "url": "post-url"}}`
- `POST /api/v1/counts?site=site-id` - get number of comments for posts from post body, a JSON array of post URLs of 128 KB at most. Returns an array of `PostInfo` with `url` and `count`; a URL that cannot be counted is left out
- `GET /api/v1/list?site=site-id&limit=5&skip=2` - list commented posts, returns array of `PostInfo`, limit=0 will return all posts

```go
type PostInfo struct {
    URL         string    `json:"url,omitempty"`
    Count       int       `json:"count"`
    CountLeft   int       `json:"count_left"`             // used only with returning search results limited by number, otherwise zero
    LastComment string    `json:"last_comment,omitempty"` // used only with returning search results limited by number
    ReadOnly    bool      `json:"read_only,omitempty"`
    FirstTS     time.Time `json:"first_time"`
    LastTS      time.Time `json:"last_time"`
}
```

- `GET /api/v1/user?site=site-id` - get user info, _auth required_

```go
type User struct {
    Name                 string `json:"name"`
    ID                   string `json:"id"`
    Picture              string `json:"picture"`
    IP                   string `json:"ip,omitempty"` // hashed client IP, in comments shown to site admins only
    Admin                bool   `json:"admin"`
    Blocked              bool   `json:"block,omitempty"`
    Verified             bool   `json:"verified,omitempty"`
    EmailSubscription    bool   `json:"email_subscription,omitempty"`    // replies come by email, with site set
    TelegramSubscription bool   `json:"telegram_subscription,omitempty"` // replies come by Telegram, with site set
    SiteID               string `json:"site_id,omitempty"`
    PaidSub              bool   `json:"paid_sub,omitempty"` // is paid Patreon subscriber
}
```

- `PUT /api/v1/vote/{id}?site=site-id&url=post-url&vote=1` - vote for comment, _auth required_. `vote=1` increases the score, and any other value, a missing one included, decreases it. A vote opposite to the user's earlier one cancels it, and a second one casts the opposite vote. Returns `{"id": "comment-id", "score": N, "vote": V}`, where `vote` is the user's vote now: 1, -1, or 0 for none. A vote for one's own comment, a repeated vote in the same direction, and a vote refused by `MAX_VOTES`, `POSITIVE_SCORE` or `VOTES_IP` get 400; a blocked user or a read-only post gets 403
- `GET /api/v1/userdata?site=site-id` - export user data to gz stream, _auth required_. The document is `{"info": {...}, "details": {...}, "comments": [...]}`: user info, notification email, Telegram and website (`details` is left out when none is stored), and up to 10,000 of the user's comments, newest first, the ones held for premoderation included. Deleted comments are left out
- `POST /api/v1/deleteme?site=site-id` - request deletion of user data, _auth required_. The call deletes nothing itself. It returns `{"site": "site-id", "user_id": "user-id", "token": "token", "link": "url"}`, and the data is deleted when an admin opens `link` within three months
- `GET /api/v1/config?site=site-id` - returns configuration (parameters) for given site. `edit_duration` is in seconds, `premoderation` reports whether comments can be held for approval, and `image_disabled` whether `IMAGE_DISABLE` refuses images

```go
type Config struct {
    Version               string   `json:"version"`
    Premoderation         bool     `json:"premoderation"`
    EditDuration          int      `json:"edit_duration"`
    AdminEdit             bool     `json:"admin_edit"`
    MinCommentSize        int      `json:"min_comment_size"`
    MaxCommentSize        int      `json:"max_comment_size"`
    Admins                []string `json:"admins"`
    AdminEmail            string   `json:"admin_email"`
    Auth                  []string `json:"auth_providers"`
    AnonVote              bool     `json:"anon_vote"`
    LowScore              int      `json:"low_score"`
    CriticalScore         int      `json:"critical_score"`
    PositiveScore         bool     `json:"positive_score"`
    ReadOnlyAge           int      `json:"readonly_age"`
    MaxImageSize          int      `json:"max_image_size"`
    ImageDisabled         bool     `json:"image_disabled"`
    EmailNotifications    bool     `json:"email_notifications"`
    TelegramNotifications bool     `json:"telegram_notifications"`
    EmojiEnabled          bool     `json:"emoji_enabled"`
    SimpleView            bool     `json:"simple_view"`
    SendJWTHeader         bool     `json:"send_jwt_header"`
    SubscribersOnly       bool     `json:"subscribers_only"` // enable commenting only for Patreon subscribers
}
```

- `GET /api/v1/info?site=site-id&url=post-url` - returns `PostInfo` for site and URL

## Streaming API

<details><summary>Not available</summary>
Streaming API supposed to provide server-sent events for post updates as well as a site update:

- `GET /api/v1/stream/info?site=site-id&url=post-url&since=unix_ts_msec` - returns stream (`event: info`) with `PostInfo` records for the site and URL. `since` is optional
- `GET /api/v1/stream/last?site=site-id&since=unix_ts_msec` - returns updates stream (`event: last`) with comments for the site, `since` is optional

It was removed in https://github.com/umputun/remark42/pull/826 due to not being used and affecting tests flakiness and could be returned if there will be a developer who would be willing to write frontend support for it.

Response example of `/stream/info`:

```
data: {"url":"https://radio-t.com/blah1","count":2,"first_time":"2019-06-18T12:53:48.125686-05:00","last_time":"2019-06-18T12:53:48.142872-05:00"}

event: info
data: {"url":"https://radio-t.com/blah1","count":3,"first_time":"2019-06-18T12:53:48.125686-05:00","last_time":"2019-06-18T12:53:48.157709-05:00"}

event: info
data: {"url":"https://radio-t.com/blah1","count":4,"first_time":"2019-06-18T12:53:48.125686-05:00","last_time":"2019-06-18T12:53:48.172991-05:00"}

event: info
data: {"url":"https://radio-t.com/blah1","count":5,"first_time":"2019-06-18T12:53:48.125686-05:00","last_time":"2019-06-18T12:53:48.188429-05:00"}

event: info
data: {"url":"https://radio-t.com/blah1","count":6,"first_time":"2019-06-18T12:53:48.125686-05:00","last_time":"2019-06-18T12:53:48.204742-05:00"}

event: info
data: {"url":"https://radio-t.com/blah1","count":7,"first_time":"2019-06-18T12:53:48.125686-05:00","last_time":"2019-06-18T12:53:48.220692-05:00"}

event: info
data: {"url":"https://radio-t.com/blah1","count":8,"first_time":"2019-06-18T12:53:48.125686-05:00","last_time":"2019-06-18T12:53:48.23817-05:00"}

event: info
data: {"url":"https://radio-t.com/blah1","count":9,"first_time":"2019-06-18T12:53:48.125686-05:00","last_time":"2019-06-18T12:53:48.254669-05:00"}
```

</details>

## RSS Feeds

- `GET /api/v1/rss/post?site=site-id&url=post-url` - RSS feed for a post
- `GET /api/v1/rss/site?site=site-id` - RSS feed for given site
- `GET /api/v1/rss/reply?site=site-id&user=user-id` - RSS feed for replies to user's comments

## Images Management

- `GET /api/v1/picture/{user}/{id}` - load stored image. A malformed or unknown ID gets 400, and stored content that is not an image gets 415. With `IMAGE_HOTLINK_PROTECTION` set, a request whose `Referer` is a web page on a host other than the `REMARK_URL` host and those in `ALLOWED_HOSTS` gets 403, see [Hotlink protection](https://remark42.com/docs/configuration/parameters/#hotlink-protection)
- `POST /api/v1/picture?site=site-id` - upload and store image, uses post form with `FormFile("file")`. Returns `{"id": "user/imgid"}`, _auth required_. Accepts GIF, JPEG, PNG and WebP. A file larger than `IMAGE_MAX_SIZE` bytes, reported as `max_image_size` in `/api/v1/config`, a file in another format, a malformed image or one over 16,777,216 pixels is rejected with 400, and so is a PNG over 8,388,608 pixels that is interlaced or has 16 bits per channel, or one over 4,194,304 with both; a form that cannot be parsed, a request over 32 MiB included, gets 500. With `IMAGE_DISABLE` set, every upload gets 403

_returned ID should be appended to load image URL on the caller side_

- `GET /api/v1/img?src=encoded-url&sig=signature` - load an external image through the server; `src` is the image URL in URL-safe base64 with padding, and `sig` is the signature the server adds to the image URLs in the comments and previews it returns. A preview's URLs also carry `exp`, the time their signature expires. A request without a valid signature gets 403
- `GET /api/v1/avatar/{id}` - load a user's avatar, also served as `/avatar/{id}`

## Email Subscription

- `GET /api/v1/email?site=site-id` - get user's email, _auth required_
- `POST /api/v1/email/subscribe?site=site-id` - makes confirmation token and sends it to the user over email, _auth required_. Body is `{"address": "user@example.org"}`. The address has to be a bare one, as for the email sign-in, except that spaces around it are dropped, and it must not have `?` or `#` in it, which the notification mailer does not take; otherwise the call gets 400. The token is valid for 30 minutes. A user signed in by email with the same address is subscribed at once, and the answer carries `"updated": true`. The older form sends an empty body and `address` in the query, and always sends the token

  Trying to subscribe to the same email a second time will return response code `409 Conflict` with explaining error message

- `POST /api/v1/email/confirm?site=site-id` - uses the token from the body, `{"token": "token"}`, to set email for the user, _auth required_. The older form sends an empty body and `tkn` in the query

  With email notifications configured, a user with an email set is notified about every reply in the threads under their comments, at any depth, except their own replies

- `DELETE /api/v1/email?site=site-id` - removes user's email, _auth required_
- `GET /email/subscribe.html?tkn=token` - the page the link in the subscription confirmation email opens, answers with an HTML page. `GET` shows the confirmation button, and `POST` with the same query sets the address, within 30 minutes
- `GET /email/unsubscribe.html?site=site-id&tkn=token` - unsubscribe from the link in a notification email, answers with an HTML page. `POST` with the same query does the same

## Telegram Subscription

- `GET /api/v1/telegram/subscribe?site=site-id` - start a subscription to notifications over Telegram, _auth required_. Returns `{"token": "token", "bot": "bot-name"}`; the user sends `/start token` to the bot. A user who already has a subscription gets 409, and a server without Telegram notifications answers 500
- `GET /api/v1/telegram/subscribe?site=site-id&tkn=token` - complete the subscription, _auth required_, as the user who started it and within 10 minutes of the first call. Returns `{"updated": true}`. 404 means the bot has no message yet, the token is unknown, expired or already used, or another user sent the request
- `DELETE /api/v1/telegram?site=site-id` - removes user's Telegram subscription, _auth required_
- `GET /api/v1/qr/telegram?url=https://t.me/...` - PNG with the QR code of a `https://t.me/` link, used for Telegram sign-in and subscription

## User Website

The widget shows and edits the website in the profile panel on a page that sets [`show_user_website`](/docs/configuration/frontend/#user-website). The comments do not carry it.

- `GET /api/v1/website?site=site-id&user=user-id` - get a user's website. Returns `{"website": "https://example.com"}`. The value is empty for a user without a website, for a blocked user and for an unknown ID alike
- `PUT /api/v1/website?site=site-id` - set the current user's website, _auth required_

  Body `{"website": "https://example.com"}`. Only `http`/`https` URLs with a domain name are accepted, not IP addresses or `localhost` (`400` otherwise), and the normalized value is returned. An empty value removes the website.

## Admin

- `DELETE /api/v1/admin/comment/{id}?site=site-id&url=post-url` - delete comment by `id`
- `PUT /api/v1/admin/user/{userid}?site=site-id&block=1&ttl=168h` - block (`block=1`) or unblock (any other value) a user. `ttl` is optional and uses Go duration syntax with units up to hours (`30m`, `24h`, `168h` for a week); there is no day unit. Without `ttl`, or with `ttl=0`, the block is permanent, and a permanent block also deletes all comments of the user. A `ttl` that does not parse, such as `7d`, or is negative is rejected with status 400 and changes nothing. Returns `{"user_id": "...", "site_id": "...", "block": true}`.
- `GET /api/v1/admin/blocked?site=site-id` - list of blocked users

```go
type BlockedUser struct {
    ID    string    `json:"id"`
    Name  string    `json:"name"`
    Until time.Time `json:"time"`
}
```

- `GET /api/v1/admin/export?site=site-id&mode=[stream|file]` - export all comments to JSON stream or gz file; while an import or remap runs on the site, the answer is 409
- `POST /api/v1/admin/import?site=site-id&provider=native` - import comments from the backup, uses post body. `provider` is `native` (the default when omitted), `disqus`, `wordpress` or `commento`; any other value is rejected with 400. `remark` is accepted as `native`. Returns 202 once the upload is saved and runs the import in the background; while another import or remap, or an export or automatic backup, runs on the site, the answer is 409. A native backup of another site is refused with 400 before anything is changed, and so is one whose metadata line names no site and whose first comment can't be read for one, a file that is not a native backup, one with a damaged or incomplete record, and one that ends with the error of a failed export
- `POST /api/v1/admin/import/form?site=site-id&provider=native` - import comments from the backup sent as `multipart/form-data` in the part named `file`, `provider` and responses as above
- `POST /api/v1/admin/remap?site=site-id` - remap comments to different URLs. Expect a list of "from-url new-url" pairs separated by \n. From-url and new-url parts are separated by space. If URLs end with an asterisk (\*), it means matching the prefix. Remap procedure based on export/import chain so make the backup first

```
http://oldsite.com* https://newsite.com*
http://oldsite.com/from-old-page/1 https://newsite.com/to-new-page/1
```

- `GET /api/v1/admin/wait?site=site-id&timeout=15m` - wait for completion for any async migration ops (import or remap). `timeout` is a Go duration, `15m` by default; when it runs out, the answer is 504. `"status": "completed"` means the operation has stopped, not that it succeeded; failures are reported in the server log
- `PUT /api/v1/admin/pin/{id}?site=site-id&url=post-url&pin=1` - pin (`pin=1`) or unpin (any other value) comment
- `PUT /api/v1/admin/comment/{id}/approve?site=site-id&url=post-url&approved=1` - approve (`approved=1`) or reject (any other value) a comment held for premoderation. Under `PREMODERATION=first`, approving a held comment also releases the author's other held comments. A deleted comment is left as it is. With `PREMODERATION=none` a rejection gets 400 and changes nothing, while an approval is accepted, for a comment held before premoderation was turned off. The body is optional: `{"text": "..."}` carries the text of the comment as the API returned it, and an approval gets 409 and changes nothing when the comment has another text by then. Returns `{"id": "...", "locator": {"site": "...", "url": "..."}, "approved": true}`
- `GET /api/v1/admin/user/{userid}?site=site-id` - get user's info, taken from the user's latest comment that is not deleted; a user without one gets 400
- `DELETE /api/v1/admin/user/{userid}?site=site-id` - delete the user's comments and stored details; succeeds even if the user has no comments or is already absent. The comments stay as deleted placeholders without the text and the user's name. The pictures the user uploaded that the user's comments show are removed too, except those that another user's comment on the same posts or the user's comment on another site of the instance shows. The avatar is kept, since every site of the instance shares it
- `PUT /api/v1/admin/readonly?site=site-id&url=post-url&ro=1` - set (`ro=1`) or clear (any other value) read-only status. A post that is read-only by `READONLY_AGE` cannot be cleared and gets 403
- `PUT /api/v1/admin/verify/{userid}?site=site-id&verified=1` - set (`verified=1`) or clear (any other value) verified status
- `DELETE /api/v1/admin/website/{userid}?site=site-id` - remove a user's website
- `PUT /api/v1/admin/title/{id}?site=site-id&url=post-url` - set the comment's `title` to the title of the post page
- `GET /api/v1/admin/deleteme?site=site-id&token=token` - process a user's deleteme request; a token older than three months gets 403, and already-deleted or dataless users return success (idempotent). Removes the comments, stored details and pictures as `DELETE /api/v1/admin/user/{userid}` does, and the avatar named in the token

_all admin calls require auth and admin privilege_

## Other

- `GET /ping` - returns `pong`
- `GET /robots.txt` - rules for crawlers
