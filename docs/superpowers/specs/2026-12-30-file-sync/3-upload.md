# 3. Upload

Built on 2026-12-30, with [this plan](../../plans/2026-12-30-upload.md). Part of [file sync](README.md). Needs pieces 1
and 2. This says how it was built, also where that differs from the first draft.

**Done when** changes reach the server by themselves, and killing the daemon at any moment
costs at most the chunks that were being sent.

## From file to bucket

Don't start on a folder while the daemon is looking at it. Until a look ends, a moved file can be in
the table as added.

```
file ─→ split ─→ name ─→ already there? ─→ compress ─→ encrypt ─→ bucket ─→ commit
        MinCDC   BLAKE3   skip if so       zstd        XChaCha20
```

| Step | How | Why |
| ---- | --- | --- |
| Split | MinCDC, 512 KB to 2 MB | An edit changes one or two chunks, and the rest keep their names |
| Name | BLAKE3 with the library's naming key | The same contents get the same name, so nothing is sent twice. Without the key, nobody can check whether we store a certain file |
| Compress | zstd. Kept as it was if that isn't smaller, as with photos and video | Has to come before encrypting, because encrypted data doesn't compress |
| Encrypt | XChaCha20-Poly1305 with a new random nonce | Also notices any change to the stored chunk |

The whole file also gets a hash with the same key, its **content id**. It tells whether two
versions are the same without comparing chunks, even if chunk sizes changed in between.

What's stored:

```
1 byte   format, now 1
1 byte   compression: 0 none, 1 zstd
24 bytes nonce
rest     encrypted chunk, with 16 bytes that prove it wasn't changed
```

The proof also covers the first two bytes, the library's id and the chunk's name. A chunk
can't be passed off as another.

The library is `zeebo/blake3`, which is fast on Apple silicon too. Check it against
BLAKE3's official test values.

## The upload link

Like YouTube: ask for a link, send to it, and after an interruption ask it what's missing.
YouTube answers with a number of bytes. Ours answers with chunks, because we send only
those that changed.

```
daemon                                     server                     bucket
  │ POST /libraries/:id/uploads              │                          │
  │   its id, path, based on, chunk names    │                          │
  │─────────────────────────────────────────→│                          │
  │←──────── chunks 2 and 5 are missing      │                          │
  │                                          │                          │
  │ POST /uploads/7f3a…/links  (2 and 5, sizes and checksums)           │
  │─────────────────────────────────────────→│                          │
  │←──────── a signed link for each, for 15 minutes                     │
  │                                          │                          │
  │ PUT chunk 2, PUT chunk 5 ──────────────────────────────────────────→│
  │                                          │                          │
  │ POST /uploads/7f3a…/stored  (2 and 5)    │ are they there, with     │
  │─────────────────────────────────────────→│ the right size? ────────→│
  │←──────── nothing is missing              │                          │
  │                                          │                          │
  │ POST /uploads/7f3a…/finish               │                          │
  │─────────────────────────────────────────→│                          │
  │←──────── version 8                       │                          │
```

| Route | What it does |
| ----- | ------------ |
| `POST /libraries/:id/uploads` | Starts an upload, and says which chunks are missing |
| `GET /uploads/:id` | Which chunks are still missing. This is how it resumes |
| `POST /uploads/:id/links` | Signed links for up to 100 chunks |
| `POST /uploads/:id/stored` | These chunks are sent. The server checks each one in the bucket |
| `POST /uploads/:id/finish` | Commits, or says what's still missing |
| `POST /libraries/:id/changes` | Moves and deletes, up to 1,000 at once. Each names the version it's based on, so a file that was edited elsewhere isn't deleted |

- The daemon picks the upload's id, as it does for libraries, and saves the chunk list before the
  server hears of it. So a crash never means splitting a large file again.
- The names are sent once. After that, a chunk is a number: its position in the upload.
- Links are asked for a batch at a time, up to 100 chunks or 8 MB. A link fixes the checksum of the
  encrypted chunk, so the chunk has to be encrypted first.
- Moves and deletes go first, and always through `changes`. An upload only has a path for a new file.
  So a file that was moved and edited takes two steps, and an edit here can't undo a move made
  elsewhere.
- The upload link lasts 30 days after the last chunk, as the app promises. It only works for
  the signed-in owner, so a leaked one is useless.
- One upload holds one big file, or up to 100 small ones. Otherwise a folder of 50,000 small
  files would take forever. `finish` answers for each file.
- If two computers send the same chunk at once, the first copy stays, and either is good. Links refuse
  to overwrite, so a leaked one can't destroy a chunk. The bucket answers 412, which tells the daemon
  that it's there. The server saves the size that the bucket reports.
- `finish` twice gives the same answer, in case the first one got lost on the way.

## Committing

In one Postgres transaction:

1. Lock the library's row.
2. Is the file still at the version this edit was based on? If not, answer "outdated" and
   change nothing. The daemon keeps it waiting. Since piece 5, it sends it again as a side branch.
3. Is the name free? If not, answer "name taken". It waits too. But if the file there has the same
   path and the same contents, apart from how accents are written, they simply agree. Linux can have two
   such names in one folder. The daemon then lets the second one wait, or deleting one would delete the
   other on the server.
4. Save the version and its chunk list.
5. Note the version it came from. That's what makes the history a tree, like git's.
6. Add 1 to the library's `last_change`, and give the file that number.

Because of the lock, numbers appear in order. A device that has seen change 41 can't miss
a 40 that arrives late.

Another device sees the version only after this, so it never sees half a file.

If the contents are what the server has already, there's no new version.

**Files that wait.** The file on disk stays as it is, others go on, and `renao status` counts it. It's
tried again at once when it changes here. Otherwise each hour if the name is taken, it can't be read or
sending fails, and not at all if it was changed elsewhere. No version has the chunks of a refused edit,
so until piece 5 that edit can only be opened on the computer where it was made.

## Resuming

The daemon saves the chunk list and the upload link in SQLite before it sends anything.

| What happened | What it does |
| ------------- | ------------ |
| The daemon or computer crashed | Asks the link what's missing and sends that |
| The internet went away | Waits 1 second, then twice as long each time, up to 5 minutes |
| A signed link ran out | Asks for a new one |
| The upload link ran out | Starts a new upload. Chunks that are still there are skipped |
| The file changed while it was being sent | Each chunk is hashed again just before sending. If one differs, the file is split again. Chunks that didn't change aren't sent again |
| The daemon lost its database | Splits everything again. The server has the chunks, so nothing is sent |
| A file never stops changing | It waits until the file rests. Anything else could store a mix of two states that never existed |
| An answer to a move or delete got lost | It was noted before it was sent, so it's asked again |
| The bucket refuses a chunk | Tries 5 times, then the file waits an hour, and others go on |

At most 4 chunks are sent at once, so at most those are lost. That number and an upload speed
limit are settings.

Two uploads run at a time on the whole computer: one for files over 8 MB, and one for the rest. So a
100 GB video doesn't hold up a small edit. They share the 4 chunks, and large files take at most 3.

## Server

This is the idea. The real tables are in `server/internal/database/migrations/0004_files.sql`.

```sql
CREATE TABLE chunks (
    library_id  uuid NOT NULL REFERENCES libraries (id),
    name        bytea NOT NULL,          -- 32 bytes
    size        integer NOT NULL,
    stored_size integer,
    object_key  uuid NOT NULL UNIQUE,    -- its name in the bucket, random
    stored_at   timestamptz,             -- null until it's in the bucket
    PRIMARY KEY (library_id, name)
);

CREATE TABLE files (
    id          uuid PRIMARY KEY,
    library_id  uuid NOT NULL REFERENCES libraries (id),
    path        text,                    -- null once a deleted file is gone for good
    path_key    bytea,                   -- SHA-256 of the comparable name, see piece 5
    version_id  uuid,                    -- the newest
    last_change bigint NOT NULL,
    deleted_at  timestamptz
);
CREATE UNIQUE INDEX files_path ON files (library_id, path_key) WHERE deleted_at IS NULL;
CREATE INDEX files_changes ON files (library_id, last_change);

CREATE TABLE versions (
    id          uuid PRIMARY KEY,
    file_id     uuid NOT NULL REFERENCES files (id),
    size        bigint NOT NULL,
    content_id  bytea NOT NULL,
    modified_at timestamptz NOT NULL,
    executable  boolean NOT NULL,
    user_id     uuid NOT NULL REFERENCES users (id),
    device_name text NOT NULL,           -- sessions get deleted, so not a reference
    created_at  timestamptz NOT NULL DEFAULT now(),
    replaced_at timestamptz,             -- when a newer one arrived
    number      integer NOT NULL,        -- 7 for "v7", counted for each file
    parent_id   uuid REFERENCES versions (id),  -- what it was made from
    merged_id   uuid REFERENCES versions (id),  -- the side branch it brought in
    title       text,                    -- "Added compost advice", if somebody named it
    tag         text,                    -- "Sent to client"
    UNIQUE (file_id, number)
);

CREATE TABLE version_chunks (
    version_id uuid NOT NULL REFERENCES versions (id) ON DELETE CASCADE,
    position   integer NOT NULL,
    library_id uuid NOT NULL,
    chunk      bytea NOT NULL,
    PRIMARY KEY (version_id, position),
    FOREIGN KEY (library_id, chunk) REFERENCES chunks (library_id, name)
);
CREATE INDEX version_chunks_chunk ON version_chunks (library_id, chunk);

CREATE TABLE uploads (
    id         uuid PRIMARY KEY,
    library_id uuid NOT NULL REFERENCES libraries (id),
    request    jsonb NOT NULL,           -- the files, and what each is based on
    result     jsonb,                    -- set by finish
    expires_at timestamptz NOT NULL
);

CREATE TABLE upload_chunks (
    upload_id  uuid NOT NULL REFERENCES uploads (id) ON DELETE CASCADE,
    library_id uuid NOT NULL,
    chunk      bytea NOT NULL,
    PRIMARY KEY (upload_id, chunk),
    FOREIGN KEY (library_id, chunk) REFERENCES chunks (library_id, name)
);
CREATE INDEX upload_chunks_chunk ON upload_chunks (library_id, chunk);
```

Postgres itself refuses to delete a chunk that a version or an open upload uses. If the cleanup
removes a chunk just as an upload starts, starting it fails and is tried again, and then the chunk
counts as missing.

Limits: a chunk is at most 8 MB, so chunk sizes can be tuned without changing the server. A
file is at most 100 GB for now, about 80,000 chunks. These routes need a larger body limit than
today's 16 KB, 8 MB, and more than the 15 seconds that a request may take now.

## The bucket

- Production: Cloudflare R2. Downloads are free, and every other computer downloads what one
  uploads. The code only uses the S3 interface, with `aws-sdk-go-v2`.
- Development: SeaweedFS in `compose.yaml`. MinIO, the usual choice, was archived in 2026.
- Changing the bucket must only take other settings: address, region, name and keys.

**What signed links can do.** On SeaweedFS, tried on 2026-12-30:

| A link that fixes | A wrong upload gets | Stored |
| ----------------- | ------------------- | ------ |
| The size, and the body is larger, smaller or has no length | 403 | No |
| A SHA-256, and the body is damaged | 400 | No |
| `If-None-Match: *`, and the object exists | 412 | The first one stays |

**Before production: run the bucket tests on R2.** See `server/README.md`. If R2 doesn't fix the size or
the checksum, the size check in `stored` and the proof in each chunk still catch both, only later. If it
overwrites, a leaked link could replace a chunk for 15 minutes, so that one has to work.

## Tuning chunk sizes

`go test -run '^$' -bench ChunkSizes ./internal/chunks` takes a folder from `CHUNK_CORPUS`, and
prints for several sizes: the number of chunks, how much is saved, and how much is sent again
after a small edit at the start, middle and end. Sizes are two constants in `split.go`.

On 460 MB of build files, 38 of them, on 2026-12-30:

| Size            | Saved | Sent for a small edit | Chunks |
| --------------- | ----- | --------------------- | ------ |
| 16 to 64 KB     | 4.6%  | 30 KB                 | 13,559 |
| 64 to 256 KB    | 3.1%  | 121 KB                | 3,531  |
| 128 to 512 KB   | 2.6%  | 250 KB                | 1,731  |
| 256 KB to 1 MB  | 1.7%  | 466 KB                | 877    |
| **512 KB to 2 MB** | 0.8% | 887 KB              | 447    |
| 1 to 4 MB       | 0%    | 1.9 MB                | 235    |
| 2 to 8 MB       | 0%    | 3.1 MB                | 143    |

In 17 MB of small files, this project's own, size hardly matters: a small edit sends 3 to 10 KB, and
almost nothing is saved. The sizes stay as they are for now. 256 KB to 1 MB is the one to look at next: half
as much for each edit, for twice as many objects. Try it on real documents, photos and videos first.

## Parts

| Part | Does |
| ---- | ---- |
| `daemon/internal/chunks` | Split, name, compress, encrypt, and back. No disk or network |
| `daemon/internal/syncengine/sender.go` | What to send next |
| `daemon/internal/syncengine/upload.go` | One upload, from splitting to finishing |
| `daemon/internal/cloud` | Also the routes above, and sending to signed links |
| `server/internal/files` | Uploads, commits, versions |
| `server/internal/bucket` | Signs links and checks objects. The only part that knows S3 |

## Tests

- Sealing and opening a chunk. Changing any byte, the name or the library makes it fail.
- Kill the daemon after each step, start it again: the file arrives, and finished chunks aren't
  sent twice.
- Edit the file while it's being sent.
- A network that drops, repeats and delays requests.
- Two devices commit at once: one wins, the other hears "outdated".
- One small edit in a 1 GB file sends less than 5 MB.
- 10,000 small files: measure the time.
- Memory while sending, and that it goes down again a few minutes later.

## Tried for real

On 2026-12-30, with the real server, Postgres and SeaweedFS on one Mac:

- **Killed 20 times during a 2 GB file:** everything arrived. 30.4 MB was sent again, 1.5 MB each time.
- **The server gone for a minute, then the bucket:** it carried on 3 and 4 seconds after they were back.
- **All 1,004 files put together from the bucket** were the same as on disk.
- **A search for a sentence from the files, keys, tokens and links** in the database, the encrypted chunks
  and the logs found nothing.
- **A second computer with one file that differs:** it waited and said so, and nothing on disk changed.
- **Time and memory** are in `daemon/README.md`.
