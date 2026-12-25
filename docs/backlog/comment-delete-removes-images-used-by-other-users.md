---
worth: maybe
where: backend/app/store/service/pictures.go:deleteRemovedPictures
added: 2026-10-29
---

# comment delete removes images another user still shows

When a comment is deleted or a picture is edited out of it, `deleteRemovedPictures` keeps an upload that
another comment on the same page shows, or any other comment of its author on any site of the server. It does
not look at other users' comments on other pages. If one of them shows the upload, it is removed all the same,
and that comment then shows a broken image.

Surfaced by the revmux review of the image id traversal fix (round 1, pre-existing). Finding such a comment
means reading every comment of every site. The other option is to stop deleting files on comment delete and
leave orphans to a cleanup pass. Which one is a design call, hence `maybe`.
