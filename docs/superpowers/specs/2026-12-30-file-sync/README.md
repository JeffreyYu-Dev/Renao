# File sync

Approved 2026-12-30, with two changes: nothing is skipped as junk, and history works like
git, as the app shows it. On 2026-12-31 the first was changed again: `.DS_Store` and such don't sync. The pieces that changed because of that are marked below.

This is the overview. Each piece has its own document, and can be built, tried and
merged before the next one starts.

| Piece | What works when it's done | Status |
| ----- | ------------------------- | ------ |
| [1. Notice every change](1-notice-changes.md) | `renao status` lists what changed, including while the daemon was off | Built 2026-12-30 |
| [2. Libraries and keys](2-libraries-and-keys.md) | A folder belongs to a library and an account | Built 2026-12-30 |
| [3. Upload](3-upload.md) | Files reach the bucket encrypted, and uploads resume | Built 2026-12-30. Before production: [test R2](3-upload.md#the-bucket) |
| [4. Download](4-download.md) | A second computer gets the files, and downloads resume | Built 2026-12-31. Before production: [test R2](3-upload.md#the-bucket) |
| [5. Conflicts and clashes](5-conflicts.md) | Two edits to one file never lose either | Built 2026-12-31. Before production: [test R2](3-upload.md#the-bucket) |
| [6. History and cleanup](6-cleanup.md) | Deleted files can be restored for 30 days, then the space is freed | Built 2026-12-31. Before production: [test R2](3-upload.md#the-bucket) and [backups](6-cleanup.md#backups) |
| [7. Show it in the app](7-app.md) | The app shows real syncing. Needs Figma designs first | Mostly built 2026-12-31. [What's left](7-app.md#whats-left) |

Before building a piece, write its plan in `docs/superpowers/plans`. When it's done,
update its status here, and the READMEs of the daemon and the server.

## Why

When this was written, the daemon split a changed file into chunks, logged how many there were,
and stopped. It should keep folders the same on all of somebody's computers, and carry on where it
stopped after a crash.

## Goals

- No change is missed, whether or not the daemon was running.
- No edit is lost. When in doubt, keep both.
- An interrupted upload or download carries on from the last finished chunk.
- Only the changed parts of a file are sent.
- Someone who steals the bucket, the database or a backup of either can't read files.
- The daemon stays under 15 MB when idle with few files. With many it may take more, up to about
  75 MB, if it goes down again.

Not now:

- Sharing libraries with other people, and links
- Files that are only in the cloud and download when opened
- Search and Ask in the cloud
- Several people working in one file at the same time
- Empty folders. A folder syncs once there's a file in it
- Windows and phones

This would be a failure if somebody lost a file, even if everything else worked.

## The idea behind all of it

**Compare, don't follow events.** Events get lost, and none arrive while the daemon is
off. So the daemon keeps a table of what each file looked like, and compares it with the
folder. An event only says where to look. This one habit fixes missed changes, deletes,
renames and crashes.

For each file the daemon knows three things:

| | |
| --- | --- |
| **Here** | What's on this computer now |
| **Agreed** | The last version this computer and the server both had |
| **Server** | The server's newest version |

| What differs | What to do |
| ------------ | ---------- |
| Only here changed | Upload |
| Only the server changed | Download |
| Both changed, to the same contents | Note that they agree |
| Both changed, differently | Two edits: both go in the file's history, until somebody chooses |
| Deleted on one side, unchanged on the other | Delete on the other |
| Deleted on one side, edited on the other | The edit wins, and the file comes back |

## How it fits together

```
 daemon                                server                 storage
 ┌─────────────────────────┐          ┌──────────────┐       ┌──────────┐
 │ notice changes          │  lists   │ libraries    │──────→│ Postgres │
 │ split → name → compress │─────────→│ versions     │       └──────────┘
 │ → encrypt               │←─────────│ upload links │
 │                         │ changes  │ keys         │──────→ master key
 │ SQLite                  │          └──────────────┘
 └───────────┬─────────────┘
             │   encrypted chunks, directly, with short-lived links
             └──────────────────────────────────────────────→ bucket
```

Postgres holds everything about files. The bucket holds only encrypted chunks. File
contents never pass through our server, so it stays small.

## Decisions

**Decided by Jeffrey**

- BLAKE3 for hashes, a bucket for chunks, Postgres for everything about them.
- Uploads and downloads resume from the last finished chunk.
- The server sets up a link for each upload, like YouTube does.
- The server holds the keys.
- A scheduled job does the cleanup.
- Each folder you choose to sync is one library.
- Everything in a folder syncs, `.git` and temporary files too. Only `.DS_Store`, `._*`, `desktop.ini` and
  `Thumbs.db` are left out, because systems make them by themselves. Each computer keeps its own.
- History works like git, as the app already shows it: side branches, merging, names for
  versions, and going back.
- Chunk sizes get tuned later, by testing.

**Proposed**

| Question | Proposal | Piece |
| -------- | -------- | ----- |
| How are deletes noticed? | In the table, but not in the folder | 1 |
| How is an unplugged drive told apart from deleting everything? | A small hidden marker in the folder | 1 |
| What can't sync? | Links and other things that aren't files. `renao status` counts them, so it's never silent | 1 |
| Names that can't exist together? | The second one isn't uploaded, and the person is asked to rename it | 5 |
| Two edits of one file? | The second becomes a side branch of the same file, until somebody chooses | 5 |
| A hacked server? | Layers that limit it. It can't be ruled out while the server holds keys | 2 |
| How long is everything kept? | Deleted files 30 days. Old versions as long as the file, but only one a day after 30 days. Named ones always | 6 |
| Which bucket? | Cloudflare R2, through the common S3 interface, so it can be replaced | 3 |

## Approaches

**Who holds the keys**

1. **The server (picked).** Search, links, teams and signing in on a new computer work
   simply. Somebody who fully controls the running server can read files.
2. Only people's devices. Nobody else can ever read files. But GitHub and Google
   sign-in give no password to make a key from, so everyone needs a recovery key, and
   losing it with all devices loses the files. Search and Ask in the cloud can't work.

Private libraries, with keys only on devices, can be added later. The chunks look the
same, only the place of the key differs.

**How files are sent**

1. **Changed chunks, straight to the bucket (picked).** Only changes are sent, and any
   chunk can be retried alone.
2. One link for a whole file, exactly like YouTube. Simpler, but a small edit in a 2 GB
   file sends 2 GB again. A video is uploaded once, and a synced file changes often.
3. Chunks through our server. No links to sign, but we pay for and wait on all traffic.

**What to store in the bucket**

1. **One object for each chunk (picked),** with larger chunks than today.
2. Many small chunks packed in one object. Small edits send less, but freeing space
   means rewriting packs, which is the hardest part of such systems to get right.

## Chunk size

It's 512 KB to 2 MB, about 1.25 MB on average. Before piece 3 it was 16 to 64 KB, about
40 KB on average. [Piece 3](3-upload.md#tuning-chunk-sizes) compares more sizes. For 214 GB, the size in the app's sample data:

| Average chunk | Objects and rows | Writing them to R2, once |
| ------------- | ---------------- | ------------------------ |
| 40 KB | about 5.3 million | about $20 |
| 1.25 MB | about 170,000 | free, under 1 million a month |

Storing 214 GB on R2 costs about $3 a month either way, and downloads are free.

It can be changed later without breaking anything, because each version lists its own
chunks. The cost is that a file is sent whole the next time it changes.

## Words used here

| Word | Meaning |
| ---- | ------- |
| Library | A folder that syncs. It has the same id on every computer |
| File | One file in a library. It keeps its id when it's renamed |
| Version | The contents of a file at one moment, as a list of chunks. It knows which version it came from |
| Side branch | An edit made without knowing about a newer one. It's in the history, but not yet part of the main line |
| Chunk | A piece of a file, usually 1 to 2 MB |
| Commit | Telling the server about a new version, once all its chunks are there |

## Sources

- [YouTube's resumable uploads](https://developers.google.com/youtube/v3/guides/using_resumable_upload_protocol)
- [R2 prices](https://developers.cloudflare.com/r2/pricing/) and
  [signed links](https://developers.cloudflare.com/r2/api/s3/presigned-urls/)
- [MinIO is archived](https://github.com/minio/minio), so development uses something else
- [zeebo/blake3](https://github.com/zeebo/blake3), BLAKE3 for Go
