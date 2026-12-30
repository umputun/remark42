---
title: Frontend Configuration
aliases:
  - /docs/configuration/
---

## Configuration

- **`host`** `: string` – URL of the Remark42 server including the scheme, same as `REMARK_URL` in backend config, e.g. "https://demo.remark42.com". The [initialization script](#basic-configuration) needs it to build the script addresses. A page that loads the widget with its own `<script type="module" src="https://remark42.example.com/web/embed.mjs"></script>` can leave it out: the widget then uses the server's `REMARK_URL`
- **`site_id`** `: string` (required) – the `SITE` that you passed to Remark42 instance on start of backend.
- **`url`** `: string` (optional, `window.location.origin + window.location.pathname` by default) – full address of the page with comments, including the scheme and host. It identifies the comment thread and is used to build links to comments in the widget, notifications and RSS feeds. A relative address such as `/blog/my-first-blog-post/` breaks those links. If your site already uses relative addresses, [move the threads](/docs/backup/url-migration/) when you switch to full addresses. Otherwise, existing comments stay under the old addresses
  Note that if you use query parameters as significant part of URL (the one that actually changes content on page) you will have to configure URL manually to keep query params, as `window.location.origin + window.location.pathname` doesn't contain query params and hash. For example, default URL for `https://example.com/example-post?id=1#hash` would be `https://example.com/example-post`. Everything from `#` on is dropped, also from a `url` you set, so pages that differ only after `#` share one thread
- **`components`** `: ['embed' | 'last-comments' | 'counter']` (optional, `['embed']` by default) – an array of widgets that should be rendered on a page. You may use more than one widget on a page.
  Available components are:
  - `'embed'` – basic comments widget
  - `'last-comments'` – last comments widget, see [Last Comments](#last-comments-widget) section below
  - `'counter'` – counter widget, see [Counter](#counter-widget) section below
- **`node`** `: HTMLElement` (optional, the element with the id `remark42` by default) – the DOM element to mount the comments widget into. Mostly useful for [single-page applications](/docs/configuration/frontend/spa/), where the element is available as a component reference. Pass it in the configuration object given to `REMARK42.createInstance`
- **`max_shown_comments`** `: number` (optional) – initial number of top-level comments shown, on desktop and mobile alike; a "Show more" button below them shows 10 more of the loaded ones at a time, and once every loaded one is shown it loads the next page. A value that is not a positive whole number, `0` included, counts as not set. When it is not set, mobile shows 10 at first and desktop shows every loaded comment. The widget loads a thread in pages of about 100 comments, each top-level comment with all its replies, and a link to a comment not loaded yet loads the rest of the thread
- **`max_last_comments`** `: number` (optional, `15` by default) – maximum number of comments in the last comments widget
- **`default_sort`** `: string` (optional, `'-active'` by default) – comment order for a reader who has not picked one in the sort picker: `'-score'` (best), `'+score'` (worst), `'-time'` (newest), `'+time'` (oldest), `'-active'` (recently updated), `'+active'` (least recently updated), `'-controversy'` (most controversial) or `'+controversy'` (least controversial). A reader's own choice in the sort picker is remembered and wins over this setting
- **`theme`** `: 'light' | 'dark' | 'auto'` (optional, `'light'` by default) – changes UI theme, `'auto'` follows the visitor's system preference, see [Themes](#themes)
- **`page_title`** `: string` (optional, `document.title` by default) – title for current comments page
- **`locale`** `: enum` (optional, `'en'` by default) – interface localization, [check possible localizations](#locales)
- **`show_email_subscription`** `: boolean` (optional, `true` by default) – shows the email subscription control when email notifications for users are enabled on the backend; `false` hides it from readers and does not affect admin notifications
- **`show_telegram_subscription`** `: boolean` (optional, `true` by default) – shows Telegram subscription controls when Telegram user notifications are enabled on the backend
- **`show_subscription_offer`** `: boolean` (optional, `true` by default) – offers a registered reader with no email or Telegram subscription to subscribe to replies, in a box under the comment they have just posted, see [Notifications](/docs/configuration/notifications/); `false` turns the box off and leaves the subscription line under the comment form as it is
- **`show_rss_subscription`** `: boolean` (optional, `true` by default) – enables RSS subscription feature in interface
- **`show_user_website`** `: boolean` (optional, `false` by default) – shows a user's website in their profile and lets signed-in readers add their own, see [User website](#user-website)
- **`simple_view`** `: boolean` (optional, `false` by default) – simplifies the comment form, hiding the formatting toolbar and the preview button; `false` does not disable `SIMPLE_VIEW` enabled on the backend
- **`no_footer`** `: boolean` (optional, `false` by default) – hides footer with signature and links to Remark42
- **`inline_confirm`** `: boolean` (optional, `false` by default) – asks for confirmation of comment actions (delete, pin, verify, block, hide), of blocking and unblocking a user in the settings and of removing a user's website inline instead of with `window.confirm()`, which iOS Safari blocks inside iframes
- **`custom_properties`** `: object` (optional) – CSS custom properties for the widget, see [Matching your site's font](#matching-your-sites-font) and [Changing the widget's colors](#changing-the-widgets-colors)
- **`custom_properties_dark`** `: object` (optional) – CSS custom properties for the dark theme only, see [Changing the widget's colors](#changing-the-widgets-colors)

For a site written in TypeScript, there are [types to copy](#typescript).

Configuration example:

```html
<script>
var remark_config = {
  host: "https://remark42.example.com",
  url: "https://example.com/blog/my-first-blog-post/",
  site_id: "my_site",
  components: ["embed", "last-comments"],
  max_shown_comments: 100,
  max_last_comments: 100,
  theme: "light",
  page_title: "My custom title for a page",
  locale: "es",
  show_email_subscription: false,
  show_telegram_subscription: false,
  show_subscription_offer: false,
  show_rss_subscription: false,
  simple_view: true,
  no_footer: false,
  custom_properties: {
    "--font-family": "Georgia, serif",
    "--primary-color": "0, 100, 200",
  },
};
</script>
```

## Basic configuration

Place configuration on a page of your site.
Add following **initialization** script after it.

<!-- deno-fmt-ignore-start -->
```html
<script>!function(e,n){for(var o=0;o<e.length;o++){var r=n.createElement("script"),d=n.head||n.body;r.type="module",r.async=!0,r.defer=!0,r.src=remark_config.host+"/web/"+e[o]+".mjs",d.appendChild(r)}}(remark_config.components||["embed"],document);</script>
```
<!-- deno-fmt-ignore-end -->

Snippets written for older versions that load `embed.js`, `counter.js` or `last-comments.js` keep working: the server answers those names with the `.mjs` files.

## Comments

It's the main widget that renders a list of comments with ability of commenting.
Add following snippet in the place where you want to see Remark42 widget. The comments widget will be rendered in that place.

```html
<div id="remark42"></div>
```

{{< note "💡" >}}
**Note:** The configuration has to come before the initialization script, which reads it. The script and the `remark42` element can be in any order: the widget waits until the page has loaded.
{{< /note >}}

You can place any placeholder content inside the `remark42` div — it will be automatically removed once the comments widget has loaded. This is useful for showing a loading indicator or message while the widget initialises:

```html
<div id="remark42">Comments loading...</div>
```

If you want to set this up on a Single Page App, see the [appropriate doc page](https://remark42.com/docs/configuration/frontend/spa/).

### Themes

Remark42 has two themes: light and dark. You can pick one using a configuration object, but there is also a possibility to switch between themes in runtime. For this purpose, Remark42 adds an object named `REMARK42` to `window`, which contains a function `changeTheme`. Just call this function and pass a name of the theme that you want to turn on:

```js
window.REMARK42.changeTheme("light");
```

Set `theme` to `'auto'` to follow the visitor's system preference instead: the widget opens in dark when their system asks for a dark color scheme (the `prefers-color-scheme` media query) and in light otherwise, and switches as soon as that preference changes, without a reload. This suits a site whose own styles follow the same media query. `changeTheme("auto")` turns this on at runtime, and `changeTheme("light")` or `changeTheme("dark")` turns it off again.

`changeTheme` can be called as soon as `window.REMARK42` exists, even before the comments have finished loading: the widget opens in the last theme it was given. Set `theme` in the configuration object to the theme your page is in when it loads, so the widget does not have to switch after it appears.

### Matching your site's font

To match the widget's font to your site's, set `remark_config.custom_properties['--font-family']`
to the font your site uses. You don't need to modify or rebuild Remark42 itself to do this:

```js
var remark_config = {
  host: "REMARK_URL",
  site_id: "YOUR_SITE_ID",
  custom_properties: {
    "--font-family": "Georgia, serif",
  },
};
```

The widget reads this once, when it loads. Changing it after the widget is already showing has no
effect until the page is reloaded.

**Note:** `custom_properties` takes any of the color variables listed in
[Custom styles](/docs/configuration/frontend/custom-styles/), and those keep their names between
versions. What each one colors can change: the four color variables in
[Changing the widget's colors](#changing-the-widgets-colors) and `--font-family` are the ones meant
for this option. `--font-size`, for example, isn't wired to anything, because most components set
their own font size.

To change more than colors and the font, give the widget a stylesheet of your own: see
[Custom styles](/docs/configuration/frontend/custom-styles/).

#### Changing the widget's colors

`custom_properties` also takes four color variables:

- `--primary-color`: the fill of buttons, and accents such as the outline of a focused text field;
- `--primary-brighter-color`: the fill of a button under the pointer;
- `--link-color`: links;
- `--link-hover-color`: a link under the pointer.

Each value is a comma-separated `r, g, b` triplet without `rgb()` around it:

```js
var remark_config = {
  host: "REMARK_URL",
  site_id: "YOUR_SITE_ID",
  custom_properties: {
    "--primary-color": "0, 100, 200",
    "--primary-brighter-color": "0, 120, 230",
  },
};
```

A variable left out keeps its default, which differs between the light and the dark theme. A value
passed in `custom_properties` applies in both themes. To give the dark theme values of its own, pass
them in `custom_properties_dark` as well; while the widget is dark they win over the same names in
`custom_properties`:

```js
var remark_config = {
  host: "REMARK_URL",
  site_id: "YOUR_SITE_ID",
  custom_properties: {
    "--primary-color": "0, 100, 200",
  },
  custom_properties_dark: {
    "--primary-color": "90, 160, 255",
  },
};
```

`custom_properties_dark` takes any variable `custom_properties` does, `--font-family` included, and
follows the theme as it switches, through `changeTheme` or `'auto'`. Check a value passed only in `custom_properties`
on white and on the dark theme's dark grey.

The colors of highlighted code in comments, the `--chroma-` variables, follow the same rule: a value
passed in `custom_properties` applies in both themes, and the same name in `custom_properties_dark`
replaces it while the widget is dark.

`custom_properties` and `custom_properties_dark` reach the comments widget only. The last comments
widget renders into your page and keeps the defaults, and the counter takes its styling from your
page.

The numbered variables, `--color0` to `--color48`, were replaced by named ones and have no effect.

### Locales

Right now Remark42 is translated to English (en), Russian (ru), German (de), Finnish (fi), Spanish (es), Chinese (zh), Turkish (tr), Bulgarian (bg), Ukrainian (uk), Polish (pl), Vietnamese (vi), Belarusian (be), French (fr), Japanese (ja), Korean (ko), Brazilian Portuguese (pt-BR), Italian (it), Arabic (ar), Traditional Chinese (zh-tw), Thai (th), Czech (cs), Persian (fa), Macedonian (mk), Romanian (ro), Swedish (sv), Hebrew (he), Dutch (nl), Icelandic (is) and Hungarian (hu). You can pick one with `locale` in the [configuration object](#configuration). The codes `ua` and `bp`, which earlier versions used for Ukrainian and Brazilian Portuguese, still work. The code is matched without regard to case, so `pt-br` or `ZH-TW` work as well.

Do you want to translate Remark42 to other locales? Please see [this documentation](https://remark42.com/docs/contributing/translations/) for details.

### User website

With `show_user_website: true` a signed-in reader can add a website to their profile: click your name above the comment form, then **Add your website**. Anyone who opens the profile by clicking the user's name sees the website under the user's ID. Anonymous users cannot add one. An administrator can remove a user's website from the profile.

- An address has to be `http` or `https` with a domain name, without credentials. `localhost` and IP addresses are refused, including the forms browsers read as IPv4, such as `127.1` or `0x7f.0.0.1`. `example.com` is saved as `https://example.com`. Only the address itself is checked: the domain is not looked up.
- The link has `rel="nofollow ugc noopener noreferrer"`, so it gives spammers no search ranking.
- The website of a blocked user is not shown.
- The website is kept apart from the comments, as the subscription email is. It is part of the native backup, and it is removed with the user's other data.
- With `STORE_TYPE=rpc` the remote store has to support the `website` user detail. With one that does not, a website cannot be saved.

The option only controls what the page shows. Without it the widget neither shows websites nor asks the server for them, and the ones already added are kept.

### What the widget keeps in the reader's browser

The widget uses the browser's `localStorage` to save the sort order, collapsed threads, hidden users, the email address used for a successful email sign-in, and the text of comments that were typed and not sent.

It also keeps, for each of the last 500 pages with the widget that the reader opened, the time of the newest comment the page had then, and marks the comments posted after it with the `comment_new` class the next time the reader opens the page. Nothing is marked on a reader's first visit to a page, on the comments of the reader who is signed in, on comments awaiting approval, or in a browser that keeps the widget from storing anything. The time stays in that browser: another device has its own, and the server is not told.

Unsent text is saved per page for a new comment and per comment for a reply. The draft of a new comment returns after a reload, and the draft of a reply returns when the reply form is opened again; the text of an unsaved edit is kept only while the page is open. Drafts are not tied to an account: signing out clears the saved email address and leaves the drafts, so whoever opens the same page in the same browser profile finds them. A reader on a shared computer should empty the comment forms they used before leaving.

## Widgets

### Last comments widget

It's a widget that renders the list of last comments from your site.

Add this snippet to the bottom of web page, or adjust already present `remark_config` to have `last-comments` in `components` list:

```html
<script>
var remark_config = {
  host: "REMARK_URL",
  site_id: "YOUR_SITE_ID",
  components: ["last-comments"],
};
</script>
```

{{< note "💡" >}}
**Note:** `components` lists every widget the page uses, for example `["embed", "last-comments"]`.
{{< /note >}}

And then add this node in the place where you want to see last comments widget:

```html
<div class="remark42__last-comments" data-max="50"></div>
```

`data-max` sets the maximum number of comments for this widget, overriding `max_last_comments` in `remark_config`. If neither is set, the default is `15`.

### Counter widget

This widget displays the number of comments for the specified page.
Add this snippet to the bottom of web page, or adjust already present `remark_config` to have `counter` in `components` list:

```html
<script>
var remark_config = {
  host: "REMARK_URL",
  site_id: "YOUR_SITE_ID",
  components: ["counter"],
};
</script>
```

{{< note "💡" >}}
**Note:** `components` lists every widget the page uses, for example `["embed", "counter"]`.
{{< /note >}}

And then add a node like this in the place where you want to see a number of comments:

```html
<span
  class="remark42__counter"
  data-url="https://domain.com/path/to/article/"
></span>
```

You can use as many nodes like this as you need to. The script will find all of them by the class `remark42__counter`, and it will use the `data-url` attribute to define the page with comments.

Also, the script can use `url` property from `remark_config` object or `window.location.origin + window.location.pathname` if nothing else is defined.

## TypeScript

These types describe `window.remark_config` and `window.REMARK42`. Save them in your project as `remark42.d.ts`, in a folder your `tsconfig.json` includes, such as `src`. Keep the file free of imports and exports, so that every file of the project can use the types.

```ts
type RemarkTheme = "light" | "dark" | "auto";

interface RemarkConfig {
  host?: string;
  site_id: string;
  url?: string;
  components?: ("embed" | "last-comments" | "counter")[];
  node?: HTMLElement;
  max_shown_comments?: number;
  max_last_comments?: number;
  default_sort?: "-score" | "+score" | "-time" | "+time" | "-active" | "+active" | "-controversy" | "+controversy";
  theme?: RemarkTheme;
  page_title?: string;
  locale?: string;
  show_email_subscription?: boolean;
  show_telegram_subscription?: boolean;
  show_subscription_offer?: boolean;
  show_rss_subscription?: boolean;
  show_user_website?: boolean;
  simple_view?: boolean;
  no_footer?: boolean;
  inline_confirm?: boolean;
  custom_properties?: Record<string, string>;
  custom_properties_dark?: Record<string, string>;
}

interface RemarkInstance {
  changeTheme: (theme: RemarkTheme) => void;
  destroy: () => void;
}

interface Window {
  remark_config: RemarkConfig;
  /** Missing until the widget script has run */
  REMARK42?: {
    createInstance: (config: RemarkConfig) => RemarkInstance;
    /** Missing before the first widget is mounted and after `window.REMARK42.destroy()` */
    changeTheme?: (theme: RemarkTheme) => void;
    /** Missing before the first widget is mounted and after `window.REMARK42.destroy()` */
    destroy?: () => void;
  };
}
```

[Configuration](#configuration) describes the options, and [API for Single-Page Application](/docs/configuration/frontend/spa/) describes the methods.
