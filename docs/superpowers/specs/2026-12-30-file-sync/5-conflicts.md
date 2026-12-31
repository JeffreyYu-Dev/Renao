# 5. Two edits and clashing names

Draft, changed on 2026-12-30 so that history works like git. Part of [file sync](README.md).
Needs piece 4.

**Done when** no order of edits on two computers loses anybody's work, and everything that
needs a person is in one list.

These are two different problems:

- **Two edits**: one file was edited in two places before it synced.
- **Clashing names**: two different files have names that can't exist together.

## Two edits

The app's timeline already shows this. The second edit becomes a side branch of the same file,
until somebody brings it back in:

```
v7  Merged both edits
│╲
│ v6  Added compost advice          the MacBook, based on v4
v5 │  Noted the wet north border    the iMac, it arrived first
│╱
v4  Updated lab results
```

1. The MacBook commits an edit based on v4. The server says "outdated", because it's at v5.
2. If v5 has the same contents, they agree and nothing else happens.
3. Otherwise the MacBook saves its edit as a side branch. Since piece 3 such edits wait, marked `outdated` in the
   daemon's `files` table, so those from before this piece have to become side branches too. Since piece 4, the
   newer version from elsewhere waits beside it in `incoming`, also as `outdated`, and isn't downloaded. Their
   chunks may be gone from the server by then, and are sent again if so. It's v6, and the server has both.
4. The app says that the file was changed in two places.

**Until somebody chooses, each computer keeps the file it has.** The MacBook shows the MacBook's
edit, and all others show the main line. So nobody's work disappears from under them. Further edits
on the MacBook go on its side branch. Everything else goes on syncing.

### Settling it

| Choice | What happens |
| ------ | ------------ |
| Keep mine, or keep theirs | A new version with those contents. It has both as parents |
| Merge both | The same, with contents that somebody or the app put together |
| Keep both as separate files | The side branch becomes a new file beside it, `Soil report (MacBook Pro).docx` |

These are the choices the app already shows. After that, every computer gets the same file. Both edits
stay in the history whatever was chosen, so a wrong choice can be undone.

Any of the person's computers can settle it. Until the app can, it's
`renao settle <file> mine|theirs|both`.

Merging contents automatically isn't part of this. It needs to understand each kind of file, and comes
later, first for plain text.

### Files the system writes by itself

macOS and Windows keep rewriting `.DS_Store`, `._*`, `desktop.ini` and `Thumbs.db`. They don't sync, so
nobody is asked about them. Those that were uploaded before stay on the server until piece 6, and on each
computer. If a sync empties a folder but for its `.DS_Store`, that goes with the folder.

### Deletes

Deleted here and edited there: the edit wins, and the file comes back. This works since piece 4.

### Joining two folders that already have files

This is the first sync on a second computer, and also what happens if the daemon's database is lost.
There's no agreed version, so:

| | |
| --- | --- |
| Same path, same contents | They agree. Nothing is sent. Since piece 4 |
| Same path, other contents | Two edits, as above. One answer can settle all of them. Since piece 4 both wait, as `name_taken` |
| Only on one side | Copied to the other. Nothing is deleted. Since piece 4 |

## Clashing names

Linux can have `Photo.jpg` and `photo.jpg` in one folder. A Mac normally can't. Letters with accents
can also be written in two ways that look the same.

The server compares names in one standard form: accents written one way (Unicode NFC), and without
the difference between capitals and small letters. `path_key` from piece 3 is the SHA-256 of that,
because Postgres can't index very long names. The name is always
kept and shown as the person wrote it.

The second file isn't uploaded. It stays where it is, and the person is asked to rename it. Once they
do, it uploads. This works since piece 3, in `renao status`. Since piece 4, a file from the server whose name another
one has here waits in the same way. Still missing: a file called `Photo` against a
folder in `photo/x.jpg`.

Changing only capitals, `photo.jpg` to `Photo.jpg`, is a rename of one file and works.

## Needs attention

Everything that needs a person is in the daemon's `files` table, or in `incoming` if it's about a download, in `waiting`,
and goes through `WatchSync`. The reasons about uploading are there since piece 3, and those about downloading since piece 4:

| Reason | What helps |
| ------ | ---------- |
| Two edits | Settle it |
| Clashing names | Rename one |
| No permission to read or write | Change the permission |
| No room on this computer | Free some space |
| No room in the cloud | Free some space there |
| Too large, over 100 GB | Nothing for now |
| Upload or download keeps failing | It tries again by itself each hour |

One file never holds up the rest. The daemon sends the reason, and the app picks the words. Until the
app shows them, `renao status` does.

A problem disappears from the list by itself when it's solved.

## Server

```sql
CREATE TABLE side_branches (
    id          uuid PRIMARY KEY,
    file_id     uuid NOT NULL REFERENCES files (id),
    version_id  uuid NOT NULL REFERENCES versions (id),  -- the newest on it
    device_name text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
```

The row goes when it's settled. The versions stay.

| Route | What it does |
| ----- | ------------ |
| `POST /files/:id/settle` | Which side branch, and one of the choices above |

An upload can say that it's for a side branch, or that it merges one. `changes` also lists a file when
its side branches change.

## Tests

- Every combination of nothing, edit, delete and move on two computers. None loses contents.
- Two edits at the same moment, many times: always one main line and one side branch.
- Each choice, made on either computer: both end up with the same file, and both edits are in the history.
- More edits on both sides before it's settled.
- The same edit on both: no side branch.
- `.DS_Store` changed on both: no question, and each keeps its own.
- Joining folders: empty, the same, and partly different.
- A lost daemon database: no files change, and nothing is sent.
- Names that differ in capitals or accents, from Linux to a Mac.
- The random test of piece 4, now with edits to the same files: every content that was ever saved is
  in the history.
