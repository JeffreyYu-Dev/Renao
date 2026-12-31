# 6. History and cleanup

Built 2026-12-31, but for the backups. Changed on 2026-12-30 so that history works like git. Part of [file sync](README.md). Needs piece 3. Best after 5.

**Done when** a deleted file can be brought back for 30 days, and space is freed after that without
ever removing a chunk that's still used.

## Getting something back

| Route | What it does |
| ----- | ------------ |
| `GET /files/:id/versions` | A file's versions |
| `GET /libraries/:id/deleted` | Deleted files, and how long they're still there |
| `POST /files/:id/restore` | Makes an old version the newest, or brings a deleted file back |
| `PATCH /versions/:id` | Gives a version a title or a tag |

Restoring adds a new version with the old chunks. Nothing is sent, and it can be undone. In the
daemon: `renao history <file>`, `renao deleted` and `renao restore`.

## What's kept

| | |
| --- | --- |
| The newest version | Always |
| The newest version of each side branch | Until it's settled, however long that takes. After that it's an older version. `side_branches` refers to it, so Postgres refuses to remove it before |
| Versions with a title or a tag | As long as the file |
| Older versions | All of them for 30 days, then the last one of each day |
| Deleted files, with their history | 30 days |
| Unfinished uploads | 30 days after the last chunk |

Git keeps everything, and the timeline would look broken if its start went missing. But a program that
saves by itself every minute makes hundreds of versions a day, so older days keep one. Where versions go,
the line in the timeline joins the ones on either side.

The app promises 30 days for deleted files and unfinished uploads. The rest is a proposal.

Old versions count towards the person's storage. If that becomes a problem, the first thing to add is a
way to see and remove the largest histories.

## The scheduled job

The server already runs a cleanup each hour, for old sessions. This adds to it, so no separate cron is
needed. A Postgres lock makes sure only one server does it at a time.

It works in this order, in small batches:

1. Remove uploads that ran out. Edits that were refused leave chunks behind too, which step 3 finds.
2. Remove the older versions that the table above doesn't keep, and the versions of files deleted more than 30 days ago. Also blank the path
   of those files. The id stays, so a computer that was off for months still learns about it.
3. Find chunks that no version and no open upload uses. Move them from `chunks` to `bucket_trash`.
4. Delete objects that have been in `bucket_trash` for 7 days, then their rows.

The table is there since piece 3. The server also puts an object in it if its size is impossible, and the
chunk then gets a new object.

```sql
CREATE TABLE bucket_trash (
    object_key uuid PRIMARY KEY,
    trashed_at timestamptz NOT NULL DEFAULT now()
);
```

### Why it can't delete something that's in use

This is where such systems lose data. The dangerous moment: the job decides a chunk is unused, while
somebody starts an upload that needs it.

- **Postgres refuses.** Versions and uploads refer to their chunks, so a chunk that's in use can't leave
  the table. Whichever of the two is first, the other sees it.
- **Names in the bucket are never used twice.** If a chunk is gone and gets uploaded again, it has a new
  random name. A late delete of the old one can't hit it.
- **Seven days.** If the database has to be restored from a backup of up to 7 days ago, the chunks it
  lists still exist. It's also far longer than a signed upload link works.
- **Its own credentials.** Only this job may delete from the bucket.
- **It counts first.** If a run would remove more than 20% of a library's chunks, and more than 1,000,
  it logs an error and skips that library until somebody confirms. A bug would look like this.

Every object gets its row before it's uploaded, so nothing in the bucket is ever unknown.

## Limits

Each user has a storage limit, and `libraries.stored_bytes` counts what's used, history included. It
changes in the same transaction as the chunks. When starting an upload would pass the limit, the server
says how much is missing, and the file needs attention. Chunks that were already sent are kept.

The number for the limit isn't decided. It's one setting, `STORAGE_LIMIT_GB`, and 500 if it's empty, as in the app's sample.

## Backups

The bucket is worthless without Postgres, because only that knows which chunks make a file. And both are
worthless without the master key. Before real use: daily Postgres backups kept somewhere else, the master
key safe in a second place, and one test that brings everything back.

## Tests

- With a clock that can be moved: each row of the table is right on day 29 and on day 31.
- After removing versions, every one that's left still leads back to the first.
- Uploads and the job at the same time, many times: every version can still be downloaded.
- Stop the job after each step and run it again: nothing is left behind or lost.
- Restore an old version and a deleted file.
- Restore a database backup from 6 days ago: every file in it can be downloaded.
- `stored_bytes` equals the sum of the chunks after each test.
