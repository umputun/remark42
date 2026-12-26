---
worth: yes
where: frontend/app/components/auth/auth.css, frontend/app/components/icon-button/icon-button.css, frontend/app/components/comment-form/emoji-completion.ts, frontend/app/common/fetcher.ts, frontend/app/components/comment/comment-element.ts
added: 2026-11-30
---

# known widget defects

Five defects on master, found while the widget's other defects were fixed, which none of those
fixes caused and each of which needs a change of its own. Paths are under
`frontend/app`.

## Keyboard focus on the sign-in provider choices is invisible

`components/auth/auth.css`, `.auth-tabs-radio` and `.auth-tabs-item`, with the markup from
`openDropdown` in `components/auth/sign-in.ts`: with more than one form provider each choice is a
native radio button followed by its label. The radio is zero by zero pixels with zero opacity,
and the label is styled only for `:checked`, which the chosen one already matched. Tabbing into
the group moves focus with no visible change.

Reproduce: enable the anonymous and email providers, open the sign-in dropdown, press Tab until
focus reaches the provider choices.

## Icon buttons show no focus in forced colours mode

`components/icon-button/icon-button.css`, `.icon-button:focus`: Sign out and the profile's close
button draw focus with a `box-shadow` and set `outline: none`, so that they show their own ring
alone. Forced colours mode computes `box-shadow` to `none`, so a keyboard user sees no focus on
either. The fix is a system colour outline on `:focus-visible` under
`@media (forced-colors: active)` in the same stylesheet, placed after the `:focus` rule so that it
wins.

Reproduce: sign in, turn on forced colours (Windows contrast themes, or the rendering emulation in
Chrome's developer tools), press Tab until Sign out has focus.

## The emoji completion popup has no accessible name

`components/comment-form/emoji-completion.ts`, `suggestions` and `activate`: typing `:` and a few
letters opens a list of matches. The textarea becomes a combobox that announces a listbox popup,
and the list is a `ul` with `role="listbox"` and `role="option"` items, but it has no name. A name,
such as "Emoji suggestions", needs a new message in every catalogue.

Reproduce: on a server with emoji enabled (`EMOJI=true`), sign in, type `:smi` into the comment
form, and inspect the popup in the accessibility tree.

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

## Saving an edit clears a reply draft to the same comment

`components/comment/comment-element.ts`, `formProps`, with `send` and `onInput` in
`components/comment-form/comment-form-element.ts`: the reply form and the edit form of a comment
both keep their draft under the comment's id. Saving an edit removes that key, and typing in the
edit form overwrites it, so a reply drafted to one's own comment is lost.

Reproduce: on your own comment open Reply, type a few words, cancel, open Edit, save. Reply now
opens empty.
