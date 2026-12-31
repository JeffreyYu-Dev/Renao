# 4. Download

Approved 2026-12-30. Part of [file sync](README.md). Needs piece 3.

**Done when** a change on one computer shows up on the other within seconds, and an
interrupted download carries on.

## Hearing about changes

Each library counts its changes, and each file has the number of its latest one. A device
remembers the last number it handled.

| Route | What it does |
| ----- | ------------ |
| `GET /libraries/:id/changes?after=41` | Files changed since then, oldest first, 1,000 at a time |
| `GET /events` | Stays open, and says "library X is at 57" when something changes |
| `GET /versions/:id` | The version's chunk list |
| `POST /libraries/:id/links` | Signed links to download up to 100 chunks |

`/events` only says that there's news. The news itself comes from `changes`. A missed message
does no harm, because the number shows the gap. The daemon also asks when it connects again.

- A device that was off for months gets each file's latest state, not all steps in between.
- Deleted files stay in the list with their id, so that device also learns about those.
- The connection sends a sign of life each minute. The server checks then whether the device is
  still signed in, and closes it if not.
- With several servers, Postgres `LISTEN` and `NOTIFY` tell all of them.
- `/events` needs its own time limit. The server now ends responses after 30 seconds.

## Writing a file

1. Is there room on the disk? If not, the file needs attention, and others go on.
2. Make `.renao/incoming/<version>`.
3. For each chunk: copy it from the old file if that has it, otherwise download it. Open it,
   check that its hash is its name, and write it in its place.
4. Save it to the disk, and set its time and whether it can be run.
5. Look at the file it replaces once more. If it changed since the last look, stop, and treat it
   as two edits, see piece 5.
6. Swap the two in one step, with `renamex_np` on macOS and `renameat2` on Linux. Then check the
   old one, which is now in `.renao`. If somebody saved in that last instant, swap
   them back and treat it as two edits. Otherwise the old one is removed.
7. Note the new state in the table.

Some drives can't swap, such as USB sticks with exFAT. There it's a plain rename, and the check
in step 5 is the last one.

So a program never sees half a file, and a crash never leaves one in the folder.

**Resuming.** The daemon hashes what's already in the unfinished file, and downloads the chunks
that don't match. That needs no extra bookkeeping, and also finds damage from a power cut.

**Its own changes.** Writing a file causes an event. The next look finds that the table and the
folder agree, so nothing is sent back.

**Side branches.** A file whose edit is on a side branch isn't replaced until somebody settles it.

**Deletes and moves.** A file is only deleted if it's still the agreed version. The server has it
for 30 days. Folders that end up empty are removed if a sync emptied them.

## What it can't prevent

Somebody has a document open while a newer version arrives. The program still shows the old one,
and saving writes that over the new one. All sync apps have this. The newer version isn't lost: it's
in the history, see piece 6.

## Paths from the server

A path is refused if it's absolute, has `..` in it, starts with `.renao`, or goes through a link.
Otherwise a hacked server could write anywhere on the computer.

## Tests

- Two daemons and a server: random changes on both sides, with pauses and crashes. Afterwards both
  folders are the same.
- Kill it after each step. No half file is ever in the folder.
- Damage a chunk in the bucket: it's refused, and the old file stays.
- Save the file during steps 5 and 6: both contents still exist.
- Each kind of bad path.
- A full disk.
- One small change in a 1 GB file downloads less than 5 MB.
