---
title: Telegram
---

You can enable Telegram for a user or admin [notifications](https://remark42.com/docs/configuration/notifications/) and user auth.

To set up notifications or auth with Telegram, first, you need to create a bot and write its access token to the remark42 configuration.

`TELEGRAM_API_URL` can point both features at a compatible proxy or Bot API server. Set it to an HTTP or HTTPS origin with an optional base path, without the trailing `/bot`; for example, `https://telegram-proxy.example.com/api`. Remark42 appends `/bot<TELEGRAM_TOKEN>/<method>`, so the token is present in every API request path. Use an endpoint and request logs that protect it as a secret. An invalid custom URL stops startup when Telegram authentication or notifications request it.

## Getting bot token for Telegram

To get a token, talk to [BotFather](https://core.telegram.org/bots/features#botfather). All you need is to send `/newbot` command and choose a name and a username for your bot (the username must end in `bot`). That is it, and you got a token which you'll need to write down into remark42 configuration as `TELEGRAM_TOKEN`.

_Example of such a "talk"_:

```
Umputun:
/newbot

BotFather:
Alright, a new bot. How are we going to call it? Please choose a name for your bot.

Umputun:
example_comments

BotFather:
Good. Now let's choose a username for your bot. It must end in `bot`. Like this, for example: TetrisBot or tetris_bot.

Umputun:
example_comments_bot

BotFather:
Done! Congratulations on your new bot. You will find it at t.me/example_comments_bot. You can now add a description, about section and profile picture for your bot, see /help for a list of commands. By the way, when you've finished creating your cool bot, ping our Bot Support if you want a better username for it. Just make sure the bot is fully operational before you do this.

Use this token to access the HTTP API:
12345678:xy778Iltzsdr45tg

For a description of the Bot API, see this page: https://core.telegram.org/bots/api
```

## Authentication

To enable Telegram authentication for the users, set the variable `AUTH_TELEGRAM=true`.

## Notifications

### Notifications for administrators

To integrate notifications about any comment on your sites with remark42 with [Telegram](https://telegram.org)

1. Set `NOTIFY_ADMINS=telegram`
2. Set up your notification destination and add its ID to remark42 configuration as `NOTIFY_TELEGRAM_CHAN`

   Notifications can be sent to:
   - **Channels**: Create [a channel](https://telegram.org/faq_channels) and **add your bot as Administrator**
   - **Groups**: Create a group and add your bot to it
   - **Individual users**: Use the user's Telegram ID

   For the ID, you can use:
   - **Public channels/groups**: Use the username without the @ symbol (e.g., `mygroup` instead of `@mygroup`)
   - **Private channels/groups**: Use the numeric ID
   - **Users**: Use the user's numeric Telegram ID

   To obtain IDs:
   - For public channel/group ID: Forward any message from it to [@JsonDumpBot](https://t.me/JsonDumpBot) and look for `id` in `forward_from_chat`
   - For private channels/groups: Use [these instructions](https://github.com/GabrielRF/telegram-id#web-channel-id) or [@myidbot](https://t.me/myidbot)
   - For user ID: Users can get their ID from [@myidbot](https://t.me/myidbot)

   Note: When using channels or groups, ensure the bot has "Post messages" permission.

The destination in `NOTIFY_TELEGRAM_CHAN` receives admin notifications whenever `NOTIFY_ADMINS` or `NOTIFY_USERS` includes `telegram`. To use Telegram for user notifications only, include `telegram` in `NOTIFY_USERS`, omit it from `NOTIFY_ADMINS`, and leave `NOTIFY_TELEGRAM_CHAN` empty.

### Notifications for users

Enabling Telegram user notifications allows users to sign up for notifications about replies to their messages. To do it, set the variable `NOTIFY_USERS=telegram`.

A signed-in user who is not anonymous subscribes under the comment form, where "Telegram" in "Get replies to your comments by Telegram" shows a link to your bot, and on a wide screen also a QR code, or from the box offering a subscription under a comment they have just posted, see [Notifications](/docs/configuration/notifications/). The user opens the bot in Telegram, presses "Start" there and then clicks "Check" in the widget. The link works for 10 minutes. Notifications go to the Telegram account that presses "Start" on that link, so it should be opened only by the user who asked for it.

At start, Remark42 asks Telegram for the bot's details. If that fails, Remark42 refuses to start when `AUTH_TELEGRAM` or `TELEGRAM_API_URL` is set; otherwise it logs one warning and runs without any Telegram notifications.

### Technical details

Telegram notifications formatting is [limited](https://core.telegram.org/bots/api#html-style) by Telegram API and, because of that, lose most of the formatting of the original comment. Notification implementation of the remark42 backend takes the rendered HTML of the comment and strips it of the unsupported tags before sending it to Telegram. To mitigate this, `h1`-`h3` are replaced with `<b>` and `h4`-`h6` with `<i><b>`. Links and images are removed, and the text of a link is kept, as in email notifications. The text of the comment, and of the comment it replies to, is shortened at a word boundary to at most 100 bytes, about 100 characters of Latin text, ending in `...`. Each keeps at most 4096 bytes of formatting tags and is cut where they run out, and tags that do not pair up are closed or dropped, since Telegram refuses a message whose tags do not nest. The post title is shortened to 255 characters.
