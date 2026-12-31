# 1. Notice every change

Approved and built 2026-12-30. Part of [file sync](README.md). Only the daemon changes, and nothing is sent.

**Done when** `renao status` shows the right list after files are added, edited, renamed
and deleted, with the daemon running or not.

## What's wrong today

| Problem | Where |
| ------- | ----- |
| Files that were already there, or changed while the daemon was off, are never seen | `Engine.Run` only waits for events |
| Events are dropped when 1,024 are waiting, which one big copy can cause | Files are read in the same loop that receives events |
| Deletes and renames are ignored | `process` returns when the file is gone |
| Half-written files are read, and a long copy is read many times | Each event is handled at once |
| A link to a file outside the folder is followed | `os.Stat` instead of `os.Lstat` |
| A drive that's plugged in later isn't picked up | `syncFolder` logs the error and never tries again |

## How it works

```
event ─→ note the path ─→ wait until it's quiet ─┐
start ─→ look at everything ─────────────────────┼─→ compare with the table ─→ list of changes
now and then ─→ look at everything ──────────────┘
```

### The table

```sql
CREATE TABLE files (
    id          INTEGER PRIMARY KEY,
    folder_id   INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
    dir         TEXT NOT NULL,      -- inside the library, with /. Empty at the top
    name        TEXT NOT NULL,
    size        INTEGER NOT NULL,
    modified_ns INTEGER NOT NULL,
    inode       INTEGER NOT NULL,   -- the number the disk gives a file
    executable  INTEGER NOT NULL,
    change      TEXT NOT NULL,      -- none, added, edited, moved or deleted
    moved_from  TEXT NOT NULL DEFAULT '', -- the path the server knows, if it's another one
    UNIQUE (folder_id, dir, name)
) STRICT;
```

`change` is what still has to be uploaded. Until piece 3 it only grows. A deleted file
keeps its row until the server knows. Piece 3 adds the agreed version.

Changes add up. Added and then edited is still added. Added and then deleted is nothing, and
the row goes. Moved and then edited is edited, and `moved_from` keeps the first path.

### Comparing

| In the table | In the folder | It was |
| ------------ | ------------- | ------ |
| No | Yes | Added |
| Yes | Yes, with another size, time or inode | Edited, perhaps |
| Yes | No | Deleted |
| Yes | Yes, the same | Not changed, so it isn't opened |
| Yes | Couldn't look there | Unknown, so nothing happens |

"Perhaps", because some programs touch a file without changing it. Piece 3 hashes it, and
drops the change if the contents are the same.

Names are compared as the folder spells them. A Mac can write an accent in two ways, and on some
drives its events use another one than the folder does.

**Renames** look like one file gone and one new. A new file is saved as added at once. At the
end of the look, a missing file with the same inode, size and time as an added one has moved
there, and keeps its history. The new half may also come from an earlier look. If a move is
missed, it's a delete and an add. That's still correct, and sends nothing, because the server
already has the chunks.

One folder is compared at a time, and saved in batches of about 500 files, so that big folders
don't take much memory.

### When it looks at everything

- When the daemon starts, or a folder is chosen or comes back.
- When events may have been lost: macOS or Linux says so.
- Every 6 hours, for whatever nobody noticed.

Events come straight from macOS (FSEvents) and Linux (inotify), and only put a path in a set. The
library we used first hid lost events on Linux, and on macOS it remembered every file that ever
came or went.

If more than 1,000 paths are waiting, files make way for the folders they're in. If the set
still passes 10,000, it's emptied and everything is looked at instead.

Linux limits how many folders can be watched. If that limit is hit, log it, and look at
everything every 10 minutes instead.

### Waiting until a file is quiet

The disk notes when a file last changed in any way. A file is ready once that's 2 seconds ago.
If it isn't, look again after 2 seconds, and wait twice as long each time. A file that's still
changing after 5 minutes, such as a log, is taken as it is. Piece 3 notices if it changes while
it's being read. macOS says nothing about a file that a program keeps open, so after that, its growth
is only seen once it's closed, or at the next look at everything.

### When deletes don't count

Mistaking a problem for "everything was deleted" is the worst thing sync can do.

- **The marker.** Choosing a folder makes a hidden `.renao` folder in it, with a random id
  that's also in the database. If the marker is missing or has another id, the folder is
  *away*: nothing in it counts as deleted. This covers unplugged drives, and the empty
  folder Linux leaves in their place. If somebody deleted the marker, the folder
  has to be removed and chosen again, which starts its list anew. It isn't remade by itself,
  because it can't be told apart from the empty folder that a drive leaves. A folder where it can't be made, such as a read-only one, can't be chosen.
- **Folders that can't be read.** Everything the table has below them stays as it was.
- **A look that's cut short.** Deletes only count once everything was listed.
- **Another drive inside the folder.** It isn't looked into, because unplugging it would look like
  deleting. `renao status` counts it as not synced. It can be chosen as its own folder.

The marker is checked every 30 seconds, before each save and after each look. The system also says
when the folder is moved or its drive is ejected. When a folder comes back, it's watched anew and everything is looked at.

`.renao` also holds unfinished downloads in piece 4, because a finished file can only be
swapped into place from the same drive.

### What isn't synced

`.git` and temporary files sync like any others. What stays behind are things that aren't files, or
aren't the person's:

- `.DS_Store`, `desktop.ini`, `Thumbs.db` and names that start with `._`. macOS and Windows make these by
  themselves, and `renao status` doesn't count them. They did sync until piece 5.
- `.renao`, which belongs to this computer.
- `.Trashes`, `.Spotlight-V100` and `.fseventsd` at the top of a drive, when somebody syncs a
  whole drive. macOS keeps its trash and search index there, and refuses access.
- Links, sockets and devices. A link points to a place that may not exist on another computer.
- Files whose name isn't valid text (UTF-8), which only Linux allows.

`renao status` counts the last two, so it's never silent. A `.renaoignore`
file, for people who do want to leave something out, can come later.

Two effects to know about. Lock files from Word (`~$Report.docx`) also sync, so Word on the other
computer may say that somebody has the file open, which is true. And `node_modules` can mean tens
of thousands of small uploads.

## Parts

| Part | Does |
| ---- | ---- |
| `internal/syncengine/queue.go` | Which paths to look at, and when |
| `internal/syncengine/look.go` | Reads folders |
| `internal/syncengine/compare.go` | The rules above. No disk and no database, so it's easy to test |
| `internal/syncengine/index.go` | The `files` table |
| `internal/syncengine/engine.go` | Syncs one folder, and `group.go` all of them |
| `internal/folders` | Also makes the marker |
| `api/renao/daemon/v1/sync.proto` | `WatchSync`: each folder's state and how many changes wait |

`Engine.process` and its chunking go away until piece 3. `renao status` also lists the
folders, and `renao changes` lists what waits.

## Tests

- Each row of the comparing table, and moves of files and whole folders.
- Changes made while the daemon is stopped.
- Every kind of random change, in random order, ends with the table equal to the folder.
- 20,000 files copied in at once: none missing.
- Marker missing, folder unreadable, look stopped halfway: nothing is deleted.
- A file that grows for 10 seconds is reported once.
- A link to a file outside the folder is skipped.
- Memory and idle CPU, measured as in the daemon's README. Also the time to look at
  100,000 files.
