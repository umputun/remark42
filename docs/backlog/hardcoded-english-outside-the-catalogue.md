---
worth: yes
where: frontend/apps/remark42/app/components/auth/sign-in.ts
added: 2026-10-17
---

# the sign-in form's provider tabs never reach the translation catalogue

When more than one form provider is enabled, the sign-in dropdown labels its provider tabs with
the provider id cut to six letters (`provider.slice(0, 6)`), so a visitor sees "anonym" and
"email" in every language. The text is written into the component instead of going through
`defineMessages`, so `translation:extract` never sees it.

Fix: give each form provider a translated label in place of the truncated id. That needs new keys
in all catalogues.
