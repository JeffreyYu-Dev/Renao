# 5. Two edits and clashing names

Built 2026-12-31, but for what's marked below. Part of [file sync](README.md). Needs piece 4.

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
3. Otherwise the MacBook sends its edit again as a side branch, by itself. It's v6, and the server has both. Edits
   that waited from before this piece go the same way.
4. The app says that the file was changed in two places.

**Until somebody chooses, each computer keeps the file it has.** The MacBook shows the MacBook's
edit, and all others show the main line. So nobody's work disappears from under them. Further edits
on the MacBook go on its side branch. Everything else goes on syncing.

**Old contents aren't an edit.** If a folder is joined and has a file as it was in an earlier version, it's simply
updated. Otherwise a computer that lost its database and was behind would ask about every file that had changed. If
somebody went back to those contents on purpose, they get the newer ones, and theirs are in the history.

**After the update, each daemon asks for the whole list once.** It could have missed side branches from before it knew
of them.

### Settling it

| Choice | What happens |
| ------ | ------------ |
| Keep mine, or keep theirs | A new version with those contents. It has both as parents |
| Merge both | Put the merged contents in the file here, and then keep mine |
| Keep both as separate files | The side branch becomes a new file beside it, `Soil report (MacBook Pro).docx` |

These are the choices the app already shows. After that, every computer gets the same file. Both edits
stay in the history whatever was chosen, so a wrong choice can be undone.

Any of the person's computers can settle it. Until the app can, it's
`renao settle <file> mine|theirs|both`.

- **Settling ends all side branches of a file at once,** so there's never half an answer. With three or more versions,
  `theirs` needs a name: `renao settle <file> theirs "MacBook Pro"`. Without one, it lists the computers.
- **`renao settle <folder> mine`** settles everything in that folder. That's the one answer for a joined folder.
- **It's refused if something changed since:** another computer has a newer version, or the latest edit here isn't on
  the server yet. Otherwise somebody would replace a version they never heard of.

Merging contents automatically isn't part of this. It needs to understand each kind of file, and comes
later, first for plain text.

### Files the system writes by itself

macOS and Windows keep rewriting `.DS_Store`, `._*`, `desktop.ini` and `Thumbs.db`. They don't sync, so
nobody is asked about them. Those that were uploaded before stay on the server until piece 6, and on each
computer. If a sync empties a folder but for its `.DS_Store`, that goes with the folder. Otherwise deleted folders
would stay behind on every Mac. Any other clutter keeps the folder, because it could be somebody's own file.

### Deletes

Deleted here and edited there: the edit wins, and the file comes back. This works since piece 4.

Deleting a file that has two edits: on the computer with the side branch, that gives up its edit, and the main line comes
back. Elsewhere, the side branch becomes the main line and comes back, because an edit beats a delete. Both stay in the
history.

### Joining two folders that already have files

This is the first sync on a second computer, and also what happens if the daemon's database is lost.
There's no agreed version, so the contents decide. After a lost database, an edit that wasn't sent yet counts as two
edits, because nothing says what it was based on.

| | |
| --- | --- |
| Same path, same contents | They agree. Nothing is sent. Since piece 4 |
| Same path, other contents | Two edits, as above. One answer can settle all of them |
| Same path, contents of an earlier version | It's updated, as above |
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
one has here waits in the same way.

**A file `Photo` and a folder `photo/`** are both taken by the server. A computer that can't have both lists one as a taken
name, and nothing is lost. Refusing it on the server needs a new index over all folders, for something this rare.

Changing only capitals, `photo.jpg` to `Photo.jpg`, is a rename of one file and works.

## Needs attention

Two edits are in the daemon's `edits` table. Everything else that needs a person is in its `files` table, or in `incoming` if
it's about a download, in `waiting`. All of it goes through `WatchSync`. The reasons about uploading are there since piece 3, and those about downloading since piece 4:

| Reason | What helps |
| ------ | ---------- |
| Two edits | Settle it |
| Clashing names | Rename one |
| No permission to read or write | Change the permission |
| No room on this computer | Free some space |
| No room in the cloud | Free some space there. Not built: piece 6 brings the limit |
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
| `POST /libraries/:id/settle` | Which version of each file wins, or that they become separate files. Up to 1,000 files |

An upload can say that it's for a side branch. Merging one needs nothing of its own. `changes` also lists a file when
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

## Tried for real

On 2026-12-31, with the real server, Postgres and SeaweedFS and two daemons on one Mac:

- **The same four files edited on both while one was off:** both listed them 0.2 seconds after it started. Each choice, made on
  either computer, gave both the same files 0.1 seconds later, with every edit in the history.
- **A folder with 1,300 files joined,** 1,000 of them the same, 200 different and 100 older ones: only the 200 were listed, and the
  100 were updated. `renao settle <folder> mine` took 0.6 seconds.
- **Killed 20 times at random, three times over,** one or both daemons at once, while about 430 edits were made to 8 files on both and
  settled in between: no contents were missing. Each edit was in the history, unless the same person had already replaced it on the
  same computer before it was sent. Both folders were the same in the end.
- **10,000 files that were all different:** listed in 0.1 seconds, and settled with one command in 18 seconds.
- **One database deleted** while that computer was behind and had a side branch: the file that was behind was updated, the one with
  two edits was listed as before, and nothing was sent twice.
- **A search for a sentence from the files, keys, tokens and links** in the logs found nothing.
- **5,000 random runs of two or three computers** with crashes, lost answers and random choices: always the same files in the end, no
  side branch left, and no version lost. They found two bugs, which are fixed.
- **Memory** is in `daemon/README.md`.
