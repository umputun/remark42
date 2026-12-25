---
title: Restore Backup
---

Restore removes all comments of the site and the notification addresses users subscribed with, then imports the file, which brings back the comments and the addresses stored in it. Blocked and verified users and posts with comments disabled are kept and updated from the file.

Restore, like backup, import and URL migration, is an admin API call. The command signs in with `ADMIN_PASSWD`, and once the password is set it works from any address that can reach the server, so set it only while you need it. Signed-in administrators can make these calls without it. The recommended way to restore from the backup is to run the `restore` command inside the container:

`docker exec -it remark42 remark42 restore -f {backup-filename.gz} -s {your site ID}`

In `docker exec -it remark42 remark42 ...`, the first `remark42` is the container name and the second is the Remark42 binary inside it. The command sends the file to the server over HTTP at `REMARK_URL`, the public address in the container's environment, so the request goes through your reverse proxy and its request size limit. To send it to the server directly, add `--url=http://127.0.0.1:8080`, using the port the server listens on inside the container.

A file name without `/` is looked up in `${BACKUP_PATH}`, `/srv/var/backup` in the container. A name ending in `.gz` is unpacked on the fly. Without `-f`, the command restores `userbackup-{site ID}-{YYYYMMDD}.gz` of the current day if there is one, and otherwise the newest backup of the site that the `backup` command made that day.

`-s` must be the site the backup was made from. A backup names its site in the metadata line; where that line has no site, the site of the first comment counts. A backup of another site is refused before anything is changed: the command fails with status 400 and an error naming both sites, and the site given with `-s` keeps its comments, users and posts. A backup whose metadata line names no site is refused the same way when its first comment can't be read for one, and restored into the site given when it has no comments. The whole file is read before anything changes: a file that is not a Remark42 backup, such as a Disqus, WordPress or Commento export given to `restore` (import those as described in [Migration](https://remark42.com/docs/backup/migration/)), a backup with a damaged or incomplete record, and one that ends with the error of a failed export are refused with status 400, and the site keeps its comments. A gzipped backup that is cut off fails to unpack and is refused too. An unpacked file that lost whole lines at its end can't be told from a complete one, so check the number of comments in the server log after a restore. Otherwise restore deletes all comments of the site, then writes the comments of that site from the file and skips any of another site, or a line that is valid JSON but not a comment, which the server log reports.

The command only submits the job: it prints `accepted, the server runs it in the background and logs how it ends, status=202` and exits while the server imports the file in the background. The result is in the server's log (`docker logs remark42`): `import for site={site ID}, provider=native completed, comments={number}`, or a line with `failed` and the error. A second restore, import or URL migration for the same site is refused with 409 while one is running, and so is one started while a backup of the site is being made.

## Import/restore without removing existing comments

The `restore` command removes the existing comments on the site, and so does an import. To add comments from Disqus, WordPress or Commento while keeping the ones you have, combine two backups and restore the result. Stop all writes from step 1 until the server log confirms the final restore: a comment or subscription saved in between is in neither file and is lost. For example, block the site at the reverse proxy and run the commands with `--url=http://127.0.0.1:8080`, which reaches the server directly instead of through `REMARK_URL`.

1. Back up the site: `docker exec -it remark42 remark42 backup -s {your site ID} -f current.gz`
2. Import the comments from the other system as described in [Migration](https://remark42.com/docs/backup/migration/). This replaces the existing comments.
3. Back up the site again: `docker exec -it remark42 remark42 backup -s {your site ID} -f imported.gz`
4. Combine the two files, leaving out the metadata line of the second one:

   ```shell
   docker exec remark42 sh -c 'cd var/backup && { gunzip -c current.gz; gunzip -c imported.gz | tail -n +2; } > combined.json'
   ```

5. Restore the combined file: `docker exec -it remark42 remark42 restore -f combined.json -s {your site ID}`

Wait for each import or restore to finish in the server's log before running the next step.
