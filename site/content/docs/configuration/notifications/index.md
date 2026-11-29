---
title: Notifications
---

There are two types of notifications, "Admin" and "User" notifications. Admin notifications will forward every new comment on the site to your desired location, like email or Telegram channel. User notifications will allow users to subscribe to replies to their comments. Enabling user notifications doesn't enable them by default; for example, users need to click a button in the interface to subscribe to email notifications even if they are logged in by email.

[Email](https://remark42.com/docs/configuration/email/) and [Telegram](https://remark42.com/docs/configuration/telegram/) notifications are described on separate pages.

## Slack admin notifications

To integrate notifications from remark42 with [Slack](https://slack.com), you need a Slack app with a bot token, created as described below.

### Create a Slack Bot

1. Create a [Slack app](https://api.slack.com/apps/new) if you don't already have one, or select an existing app you've created.
2. Click the OAuth & Permissions tab in the left sidebar.
3. Below Bot Token Scopes, select the `chat:write`, `chat:write.public`, and `channels:read` scopes. Then click Add an OAuth Scope.
4. Scroll to the top of the page, and click on Install to workspace.
5. You should see the "_View basic information about public channels in your workspace_", "_Send Message as ..._" and "_Send messages to channels ... isn't a member of_" as the permission, then click allow.
6. You can then see the token, in the form of `xoxb-...-...-...`

### Remark42 configuration

The Slack token which you obtained before should be used as `NOTIFY_SLACK_TOKEN`.

You also need to set `NOTIFY_ADMINS=slack` for the Slack notification to be active.

By default, the notifications are sent to the `general` channel on Slack. If you need another channel, you can specify it with `NOTIFY_SLACK_CHAN`, either as a channel name or as an ID. A value made of `C`, `G`, `D`, `U` or `W` followed by upper-case letters and digits only is taken as the ID of a channel, private channel, direct message or user and used as is; any other value is a channel name, which Remark42 looks up through the Slack API, and the lookup is what needs the `channels:read` scope.

```
    - NOTIFY_ADMINS=slack
    - NOTIFY_SLACK_CHAN=general
    - NOTIFY_SLACK_TOKEN=xoxb-....
```

### Verify the notifications on Slack

If all goes fine, you should be able to see the following message on your Slack notification channel:

> New comment from _author_ → _original author_
>
> > [↦ Demo | Remark42](http://127.0.0.1:8080/web/#remark42__comment-11288987987)
> > This is the comment written by the _author_

## WebHook admin notifications

You need to set `NOTIFY_ADMINS=webhook` to enable WebHook notifications on all new comments and set at least `NOTIFY_WEBHOOK_URL` for them to start working. Without the URL, or with a template that does not parse, the webhook is not created and the server logs `notifications are not fully set up` at start; the other notification types keep working.

Additionally, you might want to set `NOTIFY_WEBHOOK_TEMPLATE` (which is Go Template, `{"text": {{.Text | escapeJSONString}}}` by default) and `NOTIFY_WEBHOOK_HEADERS`, which is HTTP header(s) in format `Header1:Value1,Header2:Value2,...`. `.Text` is the comment's rendered HTML with its links and images, so a receiver that displays it as HTML should filter it.

Remark42 sends the rendered template as the body of a `POST` request to `NOTIFY_WEBHOOK_URL`. The request has no `Content-Type` header unless `NOTIFY_WEBHOOK_HEADERS` sets one, for example `Content-Type:application/json`. `NOTIFY_WEBHOOK_TIMEOUT` (`5s` by default) limits the whole request. A 307 or 308 redirect is followed, up to 10 times, with the same body and headers, when it points to the same host name, letter case included; the port may change, and so may the scheme from `http` to `https`, but not back. Any other redirect, a 301, 302 or 303 or one to another host, counts as a failure. A final status outside 2xx counts as a failure: Remark42 logs it and does not retry.

Here are some additional common variables that you can use with your template:

| Variable      | Type        | Description                                                                                           |
|---------------|-------------|-------------------------------------------------------------------------------------------------------|
| `ID`          | `string`    |                                                                                                       |
| `Text`        | `string`    | Comment as rendered HTML                                                                              |
| `Orig`        | `string`    | Comment text as the user typed it, not sanitized                                                      |
| `User.Name`   | `string`    | [Full struct defined here](https://github.com/umputun/remark42/blob/master/backend/app/store/user.go) |
| `Locator.URL` | `string`    | Post URL                                                                                              |
| `Score`       | `int`       |                                                                                                       |
| `Timestamp`   | `time.Time` |                                                                                                       |

All possible variables are available in the [`Comment struct`](https://github.com/umputun/remark42/blob/master/backend/app/store/comment.go)
