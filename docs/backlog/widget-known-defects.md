---
worth: yes
where: frontend/apps/remark42/app/state/loading.ts, frontend/apps/remark42/app/state/comments.ts, frontend/apps/remark42/app/components/auth/auth.module.css, frontend/apps/remark42/app/components/icon-button/icon-button.module.css, frontend/apps/remark42/app/components/comment-form/emoji-completion.js, frontend/apps/remark42/app/common/fetcher.ts, frontend/apps/remark42/app/components/comment/comment-element.js
added: 2026-11-30
---
# known widget defects

Seven defects on master, found while the widget's other defects were fixed, which none of those
fixes caused and each of which needs a change of its own. Paths are under
`frontend/apps/remark42/app`.

## An older thread request takes away the preloader of a newer one

`state/loading.ts`, `requestComments`: a request with the preloader sets `isFetching` when it goes
out, and its success clears it with no check that it is still the newest such request. The sort
picker stays usable while the thread loads, so a reader who changes the sort while the first page,
or an earlier change of sort, is on its way starts a second request. When the earlier one answers
first, the dots go away and the earlier order is drawn under the newly chosen sort. That draw
changes the comments, so the newer request asks again, and the chosen order appears only when its
second answer arrives.

Reproduce: hold every `/api/v1/find` request, change the sort, then release only the first. The
dots are gone and the thread shows the old order while the newer request is still open.

## A failed change of sort order shows no error

`state/comments.ts`, `updateSorting`, with `requestComments` in `state/loading.ts`: a failed
request with the preloader leaves `isFetching` set, and `updateSorting` only puts the previous sort
back into the picker. The list gives way to the loading dots, which stay until a later request with
the preloader succeeds, and nothing says the request failed. A failed first load looks the same.
A fix that only gives the list back after a failed request is not enough: the list would then stay
in the old order with nothing to say the new one failed.

Reproduce: load a thread, block `/api/v1/find` in the browser's developer tools, change the sort.

## Keyboard focus on the sign-in provider choices is invisible

`components/auth/auth.module.css`, `.radio` and `.provider`, with the markup from `openDropdown` in
`components/auth/sign-in.js`: with more than one form provider each choice is a native radio
button followed by its label. The radio is zero by zero pixels with zero opacity, and the label is
styled only for `:checked`, which the chosen one already matched. Tabbing into the group moves
focus with no visible change.

Reproduce: enable the anonymous and email providers, open the sign-in dropdown, press Tab until
focus reaches the provider choices.

## Icon buttons show no focus in forced colours mode

`components/icon-button/icon-button.module.css`, `.root:focus`, with the
`:focus:not(.focus-visible):not(.button)` rule in `styles/global.css`: Sign out and the profile's
close button draw focus with a `box-shadow` only, and the global rule removes their outline.
Forced colours mode computes `box-shadow` to `none`, so a keyboard user sees no focus on either.
The fix is a system colour outline on `:focus-visible` under `@media (forced-colors: active)` that
wins over the global reset: nothing adds `.focus-visible` or `.button` to these buttons, so a rule
of lower specificity, such as `.root:focus-visible` in the module, is overridden by
`outline: none`.

Reproduce: sign in, turn on forced colours (Windows contrast themes, or the rendering emulation in
Chrome's developer tools), press Tab until Sign out has focus.

## The emoji completion popup has no listbox role and no accessible name

`components/comment-form/emoji-completion.js`, `suggestions` and `activate`: typing `:` and a few
letters opens a list of matches. The textarea becomes a combobox that announces a listbox popup,
while the list is a plain `ul` of `role="option"` items with neither the listbox role nor a name.
The role is one attribute; the name, such as "Emoji suggestions", needs a new message in every
catalogue.

Reproduce: on a server with emoji enabled (`EMOJI=true`), sign in, type `:smi` into the comment
form, and inspect the popup in the accessibility tree.

## A sign-in error with a JSON `null` body shows no error

`common/fetcher.ts`, `responseError`, with `handleSubmit` and `errorText` in
`components/auth/sign-in.js`: for a status the catalogue has no message for (any but 401, 403, 409,
429 and 500) and a body that parses as JSON, the request rejects with the parsed body. A body of
`null` rejects with `null`, which the form takes as no error: the spinner stops and the form stays
without a word. The auth endpoints do not send such a body, and a gateway's HTML error page reaches
the general message, so it takes an unusual proxy to see it.

Reproduce: answer `GET /auth/anonymous/login` with status 502, `Content-Type: application/json`
and the body `null` (a route in a test, or a local override in the developer tools), then sign in
anonymously.

## Saving an edit clears a reply draft to the same comment

`components/comment/comment-element.js`, `formProps`, with `send` and `onInput` in
`components/comment-form/comment-form-element.js`: the reply form and the edit form of a comment
both keep their draft under the comment's id. Saving an edit removes that key, and typing in the
edit form overwrites it, so a reply drafted to one's own comment is lost.

Reproduce: on your own comment open Reply, type a few words, cancel, open Edit, save. Reply now
opens empty.
