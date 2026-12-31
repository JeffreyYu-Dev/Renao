# 2. Libraries and keys

Approved and built 2026-12-30. Part of [file sync](README.md). Needs piece 1.

**Done when** a chosen folder has a library on the server, a second computer can connect
its own folder to the same library, and each computer can get the library's key.

## What a library is

**Each folder you choose is one library.** Choose Documents and Projects, and you have two
libraries.

```
Mac                              Server             Linux
~/Documents  ───────────────→  Documents
~/Projects   ───────────────→  Projects  ←───────  ~/work/projects
```

The folder can have another name or place on each computer. What links them is the
library's id.

### Why not one root folder with a library for each folder in it

That was the other idea, and it's how Dropbox feels. Two things get awkward:

- Files directly in the root belong to no library.
- Choose Documents, and each of its 40 folders becomes a library. Renaming or deleting a
  folder then renames or deletes a library.

What the root does well can still be had. A library from another computer goes in
`~/Renao/<name>` unless another place is chosen, so one folder does collect them. To share
only one folder in Projects, choose that folder by itself.

The app and the daemon already keep a list of chosen folders, so this fits what's built.

### Connecting a second computer

A folder that's chosen gets a **new** library. Two folders both called Documents are never
joined by name, because that would mix the files of two computers without asking.

Until the app has a design for it, connecting is a command:

    renao libraries                         # the libraries in this account
    renao connect <library> [folder]        # ~/Renao/<name> if no folder is given

If the folder already has files, piece 5 says how the two are joined.

`connect` can also take a folder that's already chosen. It then leaves the library it had, and its list
of files starts anew. It refuses a folder inside or around another chosen one, and one that another
library has. If `~/Renao/<name>` has something in it already, the folder must be given: the files
could be another library's, or somebody else's.

The same folder chosen twice, through a link or with other capitals on a Mac, is one library. One inside
another gets the name it has in there.

A folder inside another chosen folder isn't a library. It syncs as part of the outer one,
as it does now.

## Folders belong to an account

Today the list of folders belongs to the computer. If somebody else signs in, the first
person's files would go to the second person's account.

- Each folder row gets the user's id and the library's id. "Has chosen folders" is also
  kept for each user.
- A folder only syncs while its own user is signed in.
- Someone else who signs in has no folders yet, and goes through the setup steps.
- Folders chosen before this change go to whoever signs in first.

`cmd/daemon` connects the two, so `folders` still doesn't know about `session`.

## Keys

Each library has its own random 32-byte key, made by the server. From it the daemon makes
two others with BLAKE3's key derivation: one names chunks, the other encrypts them.

The server never stores a library's key as it is. It encrypts it with a **master key**, and
stores the result in Postgres. The master key is never in Postgres or the bucket.

```go
// Wrapper protects library keys with the master key.
type Wrapper interface {
    Wrap(ctx context.Context, library uuid.UUID, key []byte) ([]byte, error)
    Unwrap(ctx context.Context, library uuid.UUID, wrapped []byte) ([]byte, error)
}
```

- In development, the master key comes from `MASTER_KEY` in `.env`.
- The server doesn't start with another master key than before, so that no new keys are wrapped with it.
- In production it should be in a key service, such as AWS KMS or Google Cloud KMS. That
  service encrypts and decrypts, but never gives the master key out, not even to us.

The daemon asks for a key when it starts, and keeps it in memory only. Without the server
it can still notice changes, and hashes them once it's back.

## What if the server is hacked?

Most real leaks are a copy of a database, a bucket left open, or a stolen backup. Those are
covered. Full control of the running server isn't, and can't be while it holds the keys.

| What's stolen | Can they read files? | Why |
| ------------- | -------------------- | --- |
| The bucket | No | Chunks are encrypted |
| The database or a backup | No | Library keys are encrypted with the master key |
| Both | No | The master key is in neither |
| A signed link | One encrypted chunk | And the link stops working after 15 minutes |
| One person's computer | That person's files | Signing it out stops anything new |
| Control of the running server | **Yes** | It can ask for the keys, as it's allowed to |

So the aim for the last one is to make it hard, slow, noticed, and not destructive:

1. **A key service in production.** An attacker can only ask it for keys one at a time,
   while they're inside. Every request is in a log they can't change, and one switch
   turns it off.
2. **An alarm** when far more keys are asked for than usual.
3. **No power to destroy.** The credentials for uploads and downloads can't delete.
   Only the cleanup job's can. Overwriting a chunk destroys it too, so check what the bucket
   offers against both, such as a lock. Keep database backups somewhere the server can't
   reach.
4. **Little to attack.** Only Postgres, the bucket and the key service are reachable from
   the server, and only HTTPS from outside. Keep it updated.
5. **Private libraries, later.** For files that not even we may be able to read. The key
   stays on the person's devices, with a recovery key, and cloud search is off for them.

Before real people's files go in: do 1 and 3. The alarm can follow.

## Server

```sql
CREATE TABLE libraries (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id     uuid NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
    name         text NOT NULL,
    wrapped_key  bytea NOT NULL,
    last_change  bigint NOT NULL DEFAULT 0,  -- counts up with each change
    stored_bytes bigint NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL DEFAULT now()
);
```

`RESTRICT`, because deleting a user first has to free what they have in the bucket.

| Route | What it does |
| ----- | ------------ |
| `GET /libraries` | The user's libraries |
| `POST /libraries` | Makes one. The daemon sends the id, so trying again can't make two, and the user's id, so it can't end up with somebody who signed in meanwhile |
| `PATCH /libraries/:id` | Renames it |
| `GET /libraries/:id/key` | The key, for a signed-in owner. Never logged |

Each query checks the owner. Somebody else's library is "not found". One SQL condition does
this check, so sharing later changes only that.

## Parts

| Part | Does |
| ---- | ---- |
| `server/internal/libraries` | Libraries and who may use them |
| `server/internal/keys` | Making, wrapping and unwrapping keys |
| `daemon/internal/cloud` | The daemon's calls to the server for syncing. Gets `AccessToken` |
| `daemon/internal/folders` | Also the user and library of each folder |

## Tests

- Two accounts on one computer: neither sees or syncs the other's folders.
- Another user's library: every route says not found.
- `POST /libraries` twice with one id: one library.
- A wrapped key that's moved to another library's row doesn't open.
- Keys never appear in either log.
- The old folder list survives the database change.
