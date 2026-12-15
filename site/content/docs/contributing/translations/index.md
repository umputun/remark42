---
title: Interface Translations
---

## Add a New Language to Remark42

Translation files are stored in the [/backend/app/webassets/assets](https://github.com/umputun/remark42/tree/master/backend/app/webassets/assets)
directory, one `<code>.json` file per language, with content like the following. The server embeds them and serves them under `/web/`, and the widget fetches the one for its locale:

```json
{
  "auth.back": "Back",
  "auth.email-address": "Email address",
  "auth.loading": "Loading...",
  <...>
}
```

`en.json` is different from the other files: the widget never loads it. The English text lives in
the widget's code, and `make frontend-translations` copies it into `en.json`, which serves as the
reference that every other file translates. To change an English message, change it in the code
and run the extraction and generation steps below; an edit made only in `en.json`
does not reach the page, and CI fails until the file and the code agree again.

{{< note "🚨" >}}
Translations support `{name}` placeholders and paired tags such as `<a>text</a>`. ICU plural,
select and typed-argument syntax is not supported: a message using one either falls back to
English or shows the raw syntax on the page, depending on the message. Apostrophe quoting is not
supported either, so `''` stays as two apostrophes.

You may drop a tag from the English string if your language reads better without the link. If
you keep it, it has to stay paired and keep the same name, and every placeholder has to be one
the English string already uses. A tag that is broken, stray, nested or unknown, or a placeholder
the widget does not supply, makes that whole message fall back to English.

CI checks every value's tags and placeholders against the English string it translates, and
renders the two messages that carry a link. It cannot tell that an ICU form is unsupported,
since that is ordinary text to it, so open your translation in the interface before sending
it.
{{< /note >}}

### Add a new translation

We truly appreciate people spending time contributing their translations to remark42. Please go through the steps
below to have your translation available to all remark42 users and included in the next release.

1. Create a fork of [umputun/remark42](https://github.com/umputun/remark42) repo, and if you already have one, please pull the latest changes from the upstream master branch. It could be done like that:

   ```shell
   git remote add upstream https://github.com/umputun/remark42.git
   git fetch upstream
   git rebase upstream/master
   git push
   ```

1. Add the code of the language you want to translate into, normally its [two-letter ISO 639-1 code](https://en.wikipedia.org/wiki/List_of_ISO_639-1_codes), to the list in [frontend/tasks/supportedLocales.json](https://github.com/umputun/remark42/blob/master/frontend/tasks/supportedLocales.json)

   {{< note "↔️" >}}
   If the language is written right-to-left (e.g. Arabic, Hebrew, Persian), also add its code to
   `RTL_LOCALES` in [frontend/app/common/direction.ts](https://github.com/umputun/remark42/blob/master/frontend/app/common/direction.ts).
   That is the only place direction is configured — once the code is listed there, the widget
   mirrors its layout for that locale automatically; no other change is needed.
   {{< /note >}}

1. Run `make frontend-translations` in the root directory of your fork. It needs Docker and installs nothing: it reads the messages out of the widget's code and writes them into every catalogue, creating the file for the new language. It stops when a message in `en.json` is no longer in the code; if you removed that message on purpose, run `make frontend-translations ARGS=--allow-removal`. With [deno](https://deno.com) installed, `deno task translation:extract` and then `deno task translation:generate` in the `frontend` folder do the same without Docker
1. Translate all values in the newly created JSON file in
   [backend/app/webassets/assets/](https://github.com/umputun/remark42/tree/master/backend/app/webassets/assets)
1. Run `make frontend-translations` again (or `deno task translation:generate` in `frontend`). It copies the translated names of the comments and profile frames into `frontend/app/common/frame-names.ts`, which the embed script uses to name the frames for screen readers
1. Run `make frontend-checks CHECKS=translation:check` in the root directory of your fork (or `deno task translation:check` in `frontend`) to validate the translation keys, tags and placeholders
1. Update the [documented locale list](https://github.com/umputun/remark42/blob/master/site/content/docs/configuration/frontend/_index.md#locales) with the language name and code
1. Commit all changes above in your fork
1. Test your changes in the interface:

   1. Uncomment `locale: "ru"` line in [backend/app/webassets/assets/index.html](https://github.com/umputun/remark42/blob/master/backend/app/webassets/assets/index.html)
      and replace `ru` with your translation language code. That single change is enough for
      both the translated text and, if you added the code to `RTL_LOCALES` above, the mirrored
      layout — the widget determines left-to-right or right-to-left automatically from the
      locale, so nothing else needs configuring to preview either.
   2. Start the backend from the root directory of your fork:

      ```shell
      docker compose -f compose-dev-frontend.yml up --build
      ```

   3. Start the frontend in another terminal:

      ```shell
      cd frontend
      go -C build run . -serve
      ```

   4. Open <http://127.0.0.1:9000/web/>, log in, make a comment, make a reply to a comment, and check your translation
   5. Take a screenshot of that page with your translation in place

1. After all previous steps are done, create a [Pull Request](https://github.com/umputun/remark42/pulls) to umputun/remark42 repo with your changes, attaching a screenshot or two from your local test instance to it
