---
title: Site URL migration
---

Here is an example of how to move your comments after your posts are moved, from `https://example.org/blog/<slug>` to `https://example.org/post/<slug>` in that example.

Remap exports the site's comments, clears the site and imports them back with the new addresses, so a failure in the middle leaves the site incomplete: make a [backup](https://remark42.com/docs/backup/backup/) first. Afterwards every comment is marked as imported, and the stored hashes of the voters' IP addresses are gone, so the same-IP vote restriction (`VOTES_IP`) starts afresh.

## Rules file

First, create a `rules` file in the server's data directory, `/srv/var` in the container and `./var` on the host.

Each row holds an old and a new address separated by exactly one space. An address ending in `*` is a prefix: the row moves every address that starts with it, keeping the rest of the address. An exact row wins over a prefix row, and a longer prefix over a shorter one:

```
https://example.org/old-url-1/ https://example.org/new-url-1/
https://example.org/blog/* https://example.org/post/*
```

The second row does the move from the example above. A double space, a tab or an empty row between rules fails the whole request with `bad row`.

On Linux, the container makes its own `app` user the owner of `./var` at every start, which can stop a host user other than root from writing the file there. Write it through the container instead:

```shell
docker exec remark42 sh -c 'echo "https://example.org/blog/* https://example.org/post/*" > var/rules'
```

or set `APP_UID` to your host user's ID to keep `./var` writable for you.

## Applying the remap

After rules file is ready, run the following command (`ADMIN_PASSWD` must be enabled on the server for it to work):

```shell
docker exec -it remark42 remark42 remap -s <your site ID> -f var/rules
```

In `docker exec -it remark42 remark42 ...`, the first `remark42` is the container name and the second is the Remark42 binary inside it. The command takes `ADMIN_PASSWD`, `REMARK_URL` and `SECRET` from the container's environment. It sends the request to `REMARK_URL`, the public address, so the request goes through your reverse proxy; to send it to the server directly, add `--url=http://127.0.0.1:8080`, using the port the server listens on inside the container.

Outside the container, set `REMARK_URL` and `SECRET` in the environment, or pass `--url` and `--secret`:

```shell
remark42 remap --url <REMARK_URL> --secret <SECRET> --admin-passwd <password> -s <your site ID> -f var/rules
```

The command above sends a _request_ to start the remap job and exits before the job is done. `docker logs remark42` shows `imported N comments from M records` when it is done, or a line with `remap for site={site ID} failed` and the error. A remap is refused with 409 while an import, another remap or a backup of the site runs.

## Threads stored under an escaped address

Older versions of Remark42 stored some page addresses with HTML escapes in them: `?a=1&b=2` became `?a=1&amp;b=2`, an apostrophe became `&#39;`, `<` and `>` became `&lt;` and `&gt;`, and a backslash was doubled. Posting a comment on such a page answered with an error, yet the comment was stored under the escaped address, which the page never asks for, so the page did not show it; the last comments widget could. The server now keeps these characters as the page sends them, so on an upgraded site such a page starts a second thread at the right address, and the old one stays hidden. A remap with one exact row per escaped address moves the old comments into the visible thread. If the list in step 2 comes out empty, the site has no such threads.

In the API calls below, the address goes into `url` URL-encoded: unencoded, the `&` of `?a=1&b=2` ends the parameter, and the call acts on another address.

1. Make a [backup](https://remark42.com/docs/backup/backup/) of the site.

2. List the commented addresses that look escaped, with the number of comments and the time of the last one (the command needs `jq`):

   ```shell
   curl -sS --fail 'https://remark42.example.com/api/v1/list?site=<your site ID>&limit=0' \
     | jq -r '.[] | "\(.count) \(.last_time) \(.url)"' | grep -E '&(amp|#39|lt|gt);|\\\\'
   ```

3. Check every address before you add it:
   - Its unescaped form has to be a real page of the site, and the escaped form must not be a page of its own: an address can contain `&amp;` on purpose. Leave such an address out.
   - Read the old thread with `GET /api/v1/find?site=<your site ID>&url=<escaped address>&format=plain`. Its comments join the page's thread with the remap, and readers who got the error may have posted the same text again. Delete what should not appear with `DELETE /api/v1/admin/comment/{id}?site=<your site ID>&url=<escaped address>` (see the [API](https://remark42.com/docs/contributing/api/)).
   - If the old address is read-only (`"read_only": true` in the `info` of that answer), the thread at the right address becomes read-only too. With `READONLY_AGE` set, the merged thread starts at its oldest comment, and once that is older than `READONLY_AGE` the thread is read-only for good: leave the address out if the page has to keep taking comments.

4. Write one row per address into the `rules` file, the escaped address first:

   ```
   https://example.org/page?a=1&amp;b=2 https://example.org/page?a=1&b=2
   https://example.org/it&#39;s https://example.org/it's
   ```

   Do not use a prefix row, and do not unescape every address of the site: an address that contains `&amp;` on purpose would move to another page. Write the file with a text editor, or copy it into the container with `docker cp rules remark42:/srv/var/rules`: the `echo` command above breaks on an apostrophe.

5. A comment posted while the remap runs can be lost, as during a [restore](https://remark42.com/docs/backup/restore/), so run it when the site is quiet.

   Note the total number of comments with the first command below, apply the remap as described above, then run the other two. The second prints `"status":"completed"` once the remap has stopped; if it fails with 504, a timeout on the way ended the wait, so run it again. The third gives the total to compare:

   ```shell
   curl -sS --fail 'https://remark42.example.com/api/v1/list?site=<your site ID>&limit=0' | jq '[.[].count] | add'
   curl -sS --fail -u admin:<ADMIN_PASSWD> 'https://remark42.example.com/api/v1/admin/wait?site=<your site ID>'
   curl -sS --fail 'https://remark42.example.com/api/v1/list?site=<your site ID>&limit=0' | jq '[.[].count] | add'
   ```

   The two threads of a page become one, and each comment keeps its time, replies and score. The log line `imported N comments from M records` should show the same number twice. On a site where an older version ran an import, a restore or a remap, the total can fall by the number of deleted comments, which those counted. Run the list from step 2 again: an address still in it did not match its row, as a row that differs from the stored address by one character moves nothing. Then open each page and check that its thread holds the old comments: a typo in the second address moves them to another page.

6. If a page should take comments and its thread became read-only by the flag, clear it with `PUT /api/v1/admin/readonly?site=<your site ID>&url=<address>&ro=0`. Restoring the backup from step 1 brings the comments back where they were, but leaves that flag in place, so clear it the same way.
