# Server

Users, sign-in, sessions, libraries, and the files in them. Everything about files is in
Postgres, and their encrypted contents are in a bucket. They never pass through the server.

## Run it

    cp .env.example .env    # then fill it in
    docker compose up -d --build

`MASTER_KEY` protects the keys that people's files are encrypted with. **If it's lost or
changed, nobody can read their files again.** Keep a copy, but not with the database's
backups: whoever has both can read everything. The server doesn't start with another one
than before.

This starts the server on http://localhost:8080, Postgres and a bucket. The server creates
and updates its tables when it starts.

The bucket is called `renao`, on http://localhost:8333, with the key `renao` and the secret
`renao-development`. It runs SeaweedFS. See [The bucket](#the-bucket).

- After changing the code, run the same command again.
- `docker compose logs -f server` shows the log.
- `docker compose down` stops them and keeps the data. Add `-v` to delete the
  data too.

To run the server without a container, start only the other two. The `BUCKET_` settings have
to be in `.env` then, as in `.env.example`:

    docker compose up -d postgres seaweedfs
    go run ./cmd/server

## Test it

    TEST_DATABASE_URL=postgres://renao:renao@localhost:5432/renao \
    TEST_BUCKET_URL=http://localhost:8333 go test ./...

Each test makes its own schema and removes it, so your data is safe. In the bucket, tests
only touch objects they made. Without `TEST_DATABASE_URL`, tests that need Postgres are
skipped, and without `TEST_BUCKET_URL` those that need a bucket.

## Routes

| Route                          | Signed in | What it does                                    |
| ------------------------------ | --------- | ----------------------------------------------- |
| `GET /auth/:provider`          |           | Starts sign-in with `github` or `google`        |
| `GET /auth/:provider/callback` |           | Where the provider sends the browser back       |
| `POST /auth/token`             |           | Swaps an app's login code for tokens            |
| `POST /auth/refresh`           |           | Replaces the tokens                             |
| `POST /auth/logout`            |           | Signs this device out                           |
| `POST /auth/logout-all`        | yes       | Signs every device out                          |
| `GET /me`                      | yes       | The signed-in user                              |
| `PATCH /me`                    | yes       | Changes their name, with `{"name": "..."}`      |
| `PUT /me/picture`              | yes       | Changes their picture. The body is a PNG or JPEG |
| `DELETE /me/picture`           | yes       | Removes their picture                           |
| `GET /me/storage`              | yes       | `used_bytes` in all their libraries, and `limit_bytes` |
| `GET /pictures/:id`            |           | A picture somebody chose                        |
| `GET /sessions`                | yes       | The devices they're signed in on                |
| `DELETE /sessions/:id`         | yes       | Signs one of them out                           |
| `GET /libraries`               | yes       | Their libraries                                 |
| `POST /libraries`              | yes       | Makes one, with `{"id", "user_id", "name"}`     |
| `PATCH /libraries/:id`         | yes       | Renames it, with `{"name": "..."}`              |
| `GET /libraries/:id/key`       | yes       | Its key, in base64. Never log it                |
| `POST /libraries/:id/uploads`  | yes       | Starts an upload, and says which chunks are missing |
| `GET /uploads/:id`             | yes       | Which chunks are still missing                  |
| `POST /uploads/:id/links`      | yes       | Signed links for up to 100 chunks. Never log them |
| `POST /uploads/:id/stored`     | yes       | These were sent. The server looks for them in the bucket |
| `POST /uploads/:id/finish`     | yes       | Makes the new versions, and answers for each file |
| `POST /libraries/:id/changes`  | yes       | Moves and deletes, up to 1,000 at once          |
| `POST /libraries/:id/settle`   | yes       | Which version of up to 1,000 files wins. See [Two edits](#two-edits) |
| `GET /libraries/:id/changes?after=41` | yes | Files that changed since then, oldest first, 1,000 at a time |
| `POST /libraries/:id/versions` | yes       | The chunk lists of up to 100 versions           |
| `POST /libraries/:id/links`    | yes       | Signed links to get up to 100 chunks. Never log them |
| `GET /files/:id/versions?before=41` | yes  | A file's versions, newest first, 1,000 at a time. See [History](#history) |
| `POST /files/:id/restore`      | yes       | Makes a version the newest, with `{"version_id": "..."}`, or brings a deleted file back |
| `PATCH /versions/:id`          | yes       | Gives a version a title or a tag, with `{"title": "...", "tag": "..."}` |
| `GET /libraries/:id/deleted?before=41` | yes | Deleted files that can still be brought back, the last one first, 1,000 at a time |
| `GET /events?library=<id>`     | yes       | Stays open, and says when a library changed. See [Downloads](#downloads) |

Browsers use cookies. Apps send `Authorization: Bearer <access token>`, and put
`{"refresh_token": "..."}` in the body of refresh and logout.

A user's `avatar_url` is their provider's picture until they choose or remove one.
After that, signing in leaves it alone. The same goes for their name.

A library is a folder that syncs. The daemon picks its id, so making it twice gives one
library. It also sends the id of the user it's for, and gets a 409 if somebody else has
signed in since. Somebody else's library is a 404 everywhere. Who may use one is decided in
one place, `MayUse` in `internal/libraries`.

Those about uploads, changes, settling, versions and links may have a body of 8 MB and take 2 minutes.
`/events` has no limit, but each line has to arrive within 30 seconds. Others get 16 KB and 15
seconds.

To protect a new route, add it to the `protected` group in
`internal/httpapi/httpapi.go`. Its handler gets the user from `identity(c)`.

## Uploads

An upload is one large file, or up to 100 small ones. The daemon picks its id.

1. **Start** sends the names of all chunks and what each file is based on. From then on, a
   chunk is a number: its position in that list.
2. **Links** makes a signed link for each chunk, for 15 minutes. It fixes the size and the
   SHA-256 of the encrypted chunk, and never overwrites. So a leaked link can't do any harm.
3. **Stored** checks that they're in the bucket.
4. **Finish** makes the versions in one transaction. It locks the library first, so the
   numbers in `last_change` appear in order. Asking twice gives the same answer.

Each file gets its own answer, in `finish` and in `changes`:

| Result       | Meaning                                                              |
| ------------ | -------------------------------------------------------------------- |
| `committed`  | The server has it. If it had exactly this before, there's no new version |
| `outdated`   | Somebody changed it since the version it's based on. Nothing changed |
| `branched`   | The same, but it was sent with `side`, so it's on a side branch now. `branch` says which |
| `name_taken` | Another file has that name, apart from capitals and accents. Nothing changed |
| `gone`       | The file was deleted so long ago that nothing is left of it. It has to go up as a new one |

An upload that isn't finished runs out 30 days after its last chunk. See [Cleanup](#cleanup).

Each person may store `STORAGE_LIMIT_GB`, old versions included. If starting an upload would go over that, the answer
is a 507 with `{"missing_bytes": 1234}`. Chunks that were already sent are kept.

## Two edits

An edit that was made without knowing about a newer one is `outdated`. If the daemon sends it with `"side": true`,
the server keeps it as a side branch of the same file, in `side_branches`. A new file whose path is taken by another
one with exactly that path becomes a side branch of that one. If only capitals or accents differ, it's `name_taken`.

- **The main line doesn't change** by that. The next edits from the same computer go on the same side branch.
- **The same contents** as the newest version aren't a side branch. Neither are those of any earlier version, if the
  edit isn't based on one: that's a computer that joined with an old copy, and it gets the newest one.
- **`changes` lists the file again** whenever its side branches change, with all of them in `branches`.
- **Deleting** a file that has side branches ends one. On its own side branch, that gives it up. Otherwise the side
  branch becomes the main line.

`settle` ends all side branches of a file at once:

    {"files": [{"file_id": "…", "keep": "…", "separate": false, "seen": ["…", "…"]}]}

`keep` is the version that wins. With `separate` there's none, and each side branch becomes a file beside it. `seen` is
what somebody chose from: the newest version of the main line and of each side branch. If there's anything newer by
now, the answer is `outdated`, and nothing changes. All versions stay in the history, whatever was chosen.

## History

Restoring adds a version with the chunks of the old one, so nothing is sent and nothing is lost. If another file has
the name of a deleted one by now, the answer is `name_taken`, and nothing changes.

| What                               | How long it's kept                                             |
| ---------------------------------- | -------------------------------------------------------------- |
| The newest version, and that of each side branch | Always                                           |
| Versions with a title or a tag     | As long as the file                                            |
| Older versions                     | 30 days after they were replaced, and then the last one of each day (UTC) |
| Deleted files, with their history  | 30 days. Then only the id stays, for computers that were off   |
| Unfinished uploads                 | 30 days after the last chunk                                   |

## Cleanup

It runs when the server starts and then each hour, in `internal/files/cleanup.go`. A Postgres lock lets only one server
do it at a time. It can be stopped at any moment, and the next run goes on.

1. It removes uploads, then versions and files, as in the table above.
2. Chunks that nothing uses go from `chunks` to `bucket_trash`.
3. Seven days later the objects are deleted from the bucket. So a backup of the database from up to 7 days ago still works.

Only this job deletes from the bucket, with `BUCKET_CLEANUP_KEY` and `BUCKET_CLEANUP_SECRET`. Without them, the objects
wait in `bucket_trash`.

**It counts first.** If a run would remove over 1,000 chunks of a library and over 20% of them, it logs an error and
leaves that library alone. If that's right, such as after somebody deleted a lot, confirm it for the next run:

    docker compose exec postgres psql -U renao -c "UPDATE libraries SET cleanup_confirmed = true WHERE id = '<id>'"

**Backups, before real use.** The bucket is worthless without the database, and both are without `MASTER_KEY`. So back up
Postgres each day to somewhere else, keep the master key safe in a second place, and try once to bring everything back.

## Downloads

Each library counts its changes in `last_change`, and each file has the number of its latest one.
A daemon asks for what changed after the last number it knows. It gets each file as it is now, also
deleted ones, and not the steps in between.

`/events` only says that there's news. It takes up to 1,000 libraries, each as `library=<id>`, and
sends lines of JSON: first the number of each, then each new one.

    {"library": "7f3a…", "change": 57}

- An empty line each minute shows that it's still there. The server also checks then whether the
  device is still signed in, and ends it if not.
- Postgres `NOTIFY` tells all servers, in the same transaction as the change. Each server listens
  with one connection. If that breaks, it reads the numbers again.
- A slow reader only gets the latest number, and holds up nobody.

## The bucket

It holds only encrypted chunks, under random names. Only `internal/bucket` knows S3, so
another bucket needs only other settings:

| Setting             | What it is                                                         |
| ------------------- | ------------------------------------------------------------------ |
| `BUCKET_URL`        | Where the server reaches it                                        |
| `BUCKET_PUBLIC_URL` | Where people's computers reach it. Links are signed for this one. `BUCKET_URL` if empty |
| `BUCKET_NAME`, `BUCKET_KEY`, `BUCKET_SECRET` | Which one, and how to sign in             |
| `BUCKET_REGION`     | `auto` if empty, which is right for Cloudflare R2                  |

**Before production, run its tests on R2.** They show whether links there fix the size and the
checksum, refuse to overwrite, and get exactly one object (`TestDownload`). So far they've only run on SeaweedFS. Use an empty bucket made
for this:

    TEST_BUCKET_URL=https://<account>.r2.cloudflarestorage.com TEST_BUCKET_NAME=<name> \
    TEST_BUCKET_KEY=<key> TEST_BUCKET_SECRET=<secret> go test -v ./internal/bucket

## Layout

- `cmd/server`: starts everything
- `internal/auth`: users, sessions, tokens and providers
- `internal/libraries`: libraries, and who may use them
- `internal/files`: uploads, files and their versions, moves and deletes, and telling who watches
- `internal/bucket`: signs links and checks objects. The only part that knows S3
- `internal/keys`: makes library keys, and encrypts them with the master key. In production,
  a key service has to do that before real people's files go in. It only needs another
  `Wrapper`
- `internal/httpapi`: routes, cookies and middleware
- `internal/database`: the connection and migrations. To change the schema, add a
  file to `migrations/`. Never edit one that has run
- `internal/config`: settings
