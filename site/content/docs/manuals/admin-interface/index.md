---
title: Admin UI
aliases:
  - /docs/manuals/
---

Administrators are defined by `admin.shared.id` / `$ADMIN_SHARED_ID` and get the following extra control elements. On a device with a mouse, the controls below a comment appear when the pointer is over that row.

![Admin interface](images/admin-primary.png)

1. **Show settings: lists of hidden and blocked users.** A blocked user can be unblocked from the list, and blocked again from the same row until the list is opened again: the user gets back the block they had, until the time it would have ended, for a minute when it has ended meanwhile, or a permanent one when it was permanent. The question before a permanent block says it deletes the user's comments. Hidden users are every reader's own: any reader can hide a user with **Hide user** under a comment, and the list is kept in that reader's browser. A signed-in reader who is not an administrator finds the list in their profile, opened with their name above the comment form. A reader who is not signed in, or whose browser keeps the widget from storing anything, finds it under **Show settings**. Each comment of a hidden user is shown to that reader as the line "Comment by a user you have hidden", and the replies to it stay in the thread.
   ![Hidden and blocked users](images/admin-settings.png)

2. **Disable comments for the post.** Nobody can comment or vote on a disabled post, administrators included. **Enable comments** turns them back on, unless `READONLY_AGE` is set and the post's first comment is older than that many days.

3. **Block a user permanently, for a month, a week or a day.** A blocked user cannot post, edit or vote, and their comments are marked **Blocked**. A permanent block also deletes all of the user's comments. **Unblock** under the user's comment, or in the settings, lifts the block; it does not bring back comments deleted by a permanent block.
   ![Block users](images/admin-blocking.png)

4. **Delete a comment.** A deleted comment that has replies stays in the thread as "This comment was deleted", so the replies keep their place; one without replies disappears.
   ![Delete a comment](images/admin-delete.png)

5. **Pin a comment.** A pinned comment is also shown above all the others; **Unpin** removes it from there.

6. **Copy a comment.** Copies the author's name, the time and the text of the comment.

7. **Verify a user.** Administrators see a grey mark next to the name of every user who is not verified; clicking it verifies the user, and clicking the blue mark of a verified user removes the verification.

8. **Remove a user's website.** On a page with [`show_user_website`](/docs/configuration/frontend/#user-website), click the user's name to open their profile, then **Remove website**.

With [premoderation](https://remark42.com/docs/configuration/premoderation/) on, the same menu holds **Approve** / **Disapprove**, which releases a comment held for approval or takes its approval back. A comment that is waiting carries the label **Comment pending approval** above its text, which its author sees as well. With `PREMODERATION=none` only a comment held before premoderation was turned off offers **Approve**, and **Disapprove** is not offered.

Blocking, unblocking, deleting, pinning, unpinning, verifying and removing a website ask for confirmation first. **Disable comments** and **Enable comments** do not ask for confirmation.
