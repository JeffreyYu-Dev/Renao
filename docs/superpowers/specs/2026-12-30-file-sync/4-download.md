# 4. Download

Built 2026-12-31. Part of [file sync](README.md). Needs piece 3.

**Done when** a change on one computer shows up on the other within seconds, and an
interrupted download carries on.

## Hearing about changes

Each library counts its changes, and each file has the number of its latest one. A device
remembers the last number it handled.

| Route | What it does |
| ----- | ------------ |
| `GET /libraries/:id/changes?after=41` | Files changed since then, oldest first, 1,000 at a time |
| `GET /events?library=X` | Stays open, and says "library X is at 57", first at once and then when something changes |
| `POST /libraries/:id/versions` | The chunk lists of up to 100 versions |
| `POST /libraries/:id/links` | Signed links to download up to 100 chunks |

`/events` only says that there's news. The news itself comes from `changes`. A missed message
does no harm, because the number shows the gap. The daemon also asks when it connects again.

- A device that was off for months gets each file's latest state, not all steps in between.
- Deleted files stay in the list with their id, so that device also learns about those.
- The connection sends a sign of life each minute. The server checks then whether the device is
  still signed in, and closes it if not.
- With several servers, Postgres `LISTEN` and `NOTIFY` tell all of them.
- `/events` has its own time limit: 30 seconds for each line. Other responses end after 30 seconds.
- The answer to an upload, move or delete has the file's new number too. So the daemon can tell news
  from before that from news after it.

## What to do with news

The daemon keeps news in a table, `incoming`, until it's done. What it does depends on the file here:

| The file here | What happens |
| ------------- | ------------ |
| Isn't here | It's downloaded |
| Is still the agreed version | It's replaced, moved or deleted |
| Was changed to the same contents | They agree, and nothing is sent |
| Was changed to something else | Neither side is touched. The edit goes up as a side branch, see [piece 5](5-conflicts.md) |
| Was deleted, and edited elsewhere | The edit wins, and the file comes back |
| Was edited, and deleted elsewhere | The edit wins. It's uploaded, and the file comes back there |
| Was moved, and deleted elsewhere | It stays, as a new file. If the server hears of the move first, it's deleted |
| Was moved on both sides | The move that reaches the server last wins |
| Is another file at the same path | Nothing is written. Since piece 5 they're two edits of one file. If only capitals or accents differ, it waits as `name_taken`, until one is renamed |
| Is on its way up, or has a move or delete on its way | It waits for the answer |

A folder keeps its capitals on a Mac: `photos` stays `photos`, although the server says `Photos`. A
file's own name does change.

## Writing a file

What's about to be done on the disk is noted in `incoming` first. After a crash it's finished or undone
before anything else, or half a move would look like somebody's edit.

1. Is there room on the disk for all of it, with 100 MB left? If not, the file needs attention, and others go on.
2. Make `.renao/incoming/<version>`.
3. For each chunk: copy it from the old file if that has it, otherwise download it. Open it,
   check that its hash is its name, and write it in its place.
4. Hash the whole file. Save it to the disk, and set its time and whether it can be run. It keeps the
   permissions and Finder tags of the file it replaces, which don't sync.
5. Look at the file it replaces once more. If it changed since the last look, stop, and treat it
   as two edits, see piece 5.
6. Swap the two in one step, with `renamex_np` on macOS and `renameat2` on Linux. Then check the
   old one, which is now in `.renao`. If somebody saved in that last instant, swap
   them back and treat it as two edits. If both were edited by then, the new one is kept beside it, as
   `name (kept 2026-12-31 10.04).txt`. Otherwise the old one is removed.
7. Note the new state in the table.

Some drives can't swap, such as USB sticks with exFAT. There the old one has to be moved to `.renao` and
checked, and then the new one takes its place. For an instant, there's no file. *Not built yet: for now
the new one is renamed over the old one, so an edit in that instant is lost. See the known problems in
`daemon/README.md`.*

So a program never sees half a file, and a crash never leaves one in the folder.

**Resuming.** The daemon hashes what's already in the unfinished file, and downloads the chunks
that don't match. That needs no extra bookkeeping, and also finds damage from a power cut. A download
that's begun is finished even if a newer version arrives meanwhile. Otherwise a large file that changes often
would never arrive.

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

## Tried for real

On 2026-12-31, with the real server, Postgres and SeaweedFS and two daemons on one Mac:

- **A new file, a rename and a delete** were on the other computer 2.0 to 2.3 seconds later. An edit 0.3
  seconds after the file had arrived took 5.8 seconds, because it counted as still changing.
- **Killed 20 times during a 2 GB file:** the same on both. 16 of 1,591 chunks were fetched twice. The same
  during 1,000 small files: 4.
- **The server gone for a minute, then the bucket:** it carried on by itself, and all was done 16 seconds after.
- **Two small edits in a 1 GB file:** 2.2 MB were downloaded.
- **A damaged chunk in the bucket:** the file waited and said so, the old one stayed, and others arrived.
- **A search for a sentence from the files, keys, tokens and links** in the logs found nothing.
- **5,000 random runs of two computers** with crashes: always the same files in the end, and nothing lost.
- **Time and memory** are in `daemon/README.md`.
