# Faster uploads and downloads

Proposed on 2027-01-01. Nothing here is approved or built. Part of [file sync](2026-12-30-file-sync/README.md).

It's in two parts. [Part 1](#part-1-the-app-stays-the-same) only makes things faster, and nobody sees a difference.
[Part 2](#part-2-the-app-changes) changes what the app does, such as choosing what to download. Part 1 doesn't need part 2.

## In short

- **The database is the bottleneck, not the network.** The app's questions and the upload share one connection, and
  the questions take almost all of it.
- **Fix that first** (ideas 1 and 2). Other changes would only wait for the same connection.
- **Then run the stages side by side** (ideas 3 to 6), for uploads and downloads.
- **Before production, decide about packing small files** (idea 7). It changes how they're stored, so it's easiest
  while there's no data to keep.
- **Choosing what to download** is the best way to make a new computer feel fast. Much of what it needs is there.

## What was measured

An upload of 607,516 files, 35.4 GB, on one Mac, with the server, Postgres and the bucket in Docker on the same Mac.

| | |
| --- | --- |
| Speed in the first two full minutes | 9,068 and 5,421 files a minute |
| Speed after that | mostly 1,000 to 2,300 files a minute |
| Daemon | about one full core |
| Server, Postgres and bucket | under 3% of a core each |
| Calls to the server | 1 to 80 ms |

On a copy of the daemon's database, with its SQLite driver and simplified versions of its queries:

| | |
| --- | --- |
| Counting everything in the top folder, which the app asks for | 735 ms |
| Counting what's left, which the daemon does up to once a second | 252 ms |
| Claiming, saving and settling 100 files | 3.4 ms |
| Files a minute while the app's count runs all the time, on the same connection | about 3,000 |
| The same, with a connection of its own for the app | about 1,370,000 |

A cache of 64 MB instead of 2 MB changed nothing, and an index with all the columns only brought 735 ms down to 563 ms.
So the answer is to count less, and not to count faster.

What's in the folder:

| | Files | Size |
| --- | --- | --- |
| `node_modules` | 540,206 | 8.1 GB |
| `target` | 31,826 | 18.1 GB |
| Python environments | 5,479 | 0.4 GB |
| Everything else | about 30,000 | 8.7 GB |

598,000 of the files are 512 KB or less. Of the files sent so far, 25% had the same contents as another one. Without
those, and compressed, what was sent is about 39% of the files' size.

**Not measured:** how fast it is with the app closed, and anything on R2. What's said about R2 below is calculated, with
50 ms for each request.

## Part 1: the app stays the same

| | Idea | Helps | Work |
| --- | --- | --- | --- |
| 1 | A second database connection, only for reading | Both | Small |
| 2 | Keep counts instead of counting again | Both | Medium |
| 3 | Run the stages side by side | Both | Large |
| 4 | Read each small file once | Uploads | Small, with 3 |
| 5 | More transfers at once, as many as help | Both, on R2 | Small |
| 6 | Fewer calls to the server | Uploads, on R2 | Medium |
| 7 | Pack small files together | Both, on R2 | Large |
| 8 | Important files first | How it feels | Small |
| 9 | Copy duplicates instead of fetching them | Downloads | Small |
| 10 | Fetch from a computer nearby | Downloads | Large |

### 1. A second database connection, only for reading

`database.go` allows one connection, to save memory. While the app lists a folder, the upload can't save anything. SQLite
in WAL mode lets others read while one writes, so the app's questions get their own connection.

- Uploads, downloads and looks stay on the connection they have.
- What the app reads may be a moment old. It asks again after each change anyway.
- Costs: some memory, to be measured. And a long read keeps the WAL file from shrinking until it's done.

### 2. Keep counts instead of counting again

The app asks for the list of a folder and then for its totals, and each goes through every file below it
(`list.go`, `disk.rs:469`). It does so again half a second after the last answer if anything changed, also for the top folder
of each library on every screen. The daemon's own count (`engine.go`, `update`) goes through everything that isn't sent yet.

In steps, each useful alone:

1. Answer the list and the totals from one pass.
2. Wait longer between two lists if the last one took long, such as 10 times as long as it took.
3. Keep the library's totals in a table, changed in the same transaction as the files. Then the daemon never counts.
4. The same for each folder. A change then also touches every folder above it, so add up a batch before saving.

Kept counts can drift if there's a bug. Count once after each full look, and log it if they differ.

### 3. Run the stages side by side

Now one batch of up to 100 small files goes through everything before the next one starts. While it's being sent, nothing
is read. Downloads work the same way.

```
claim ─→ read, hash ─→ ask server ─→ compress, encrypt ─→ send ─→ commit
  1       4 workers      batches         4 workers       16 to 64    1
```

- **Limits are in bytes, not files.** When sending is slow, reading waits. 32 MB under way is a place to start, to stay
  within the 75 MB that the daemon may take.
- **One worker commits.** SQLite has one writer, and the server locks the library for each commit anyway.
- **Still saved before it's sent,** so a crash costs no more than what was under way.
- **Moves and deletes still go first.** Nothing new starts until they're done, because a new file may need a name that
  they free.
- **Open uploads are resumed only after a start.** Now `round` resumes every open one it finds, which would take those
  that are still under way.
- **Large files keep their own lane,** and always leave room for small ones.

Downloads are the same the other way: fetch, decrypt and check, write, put in place. Flushing to disk stays once for a
batch, before anything is put in place.

After this, the server's commits would be the next limit. The slowest seen was 80 ms for 100 files, so about 75,000 files a
minute. Saving a batch with a few large queries, and not some for each file, would raise that.

**No message queue.** The `files` and `uploads` tables are one already, and survive a crash. The server is almost idle, so a
broker would only add a step.

### 4. Read each small file once

A file is read and hashed when it's split, and again just before it's sent. The second time notices a file that changed
in between. Small files can stay in memory from one step to the next, so what's sent is exactly what was hashed. Large
files are still read twice.

### 5. More transfers at once

Four chunks are sent at once by default, and 16 at most. Most of these files are tiny, so that leaves the network unused. Start with
16, add more while it gets faster, and take some away when requests fail or get slower. Count bytes as well, so that large chunks
can't fill the memory.

Go also keeps only two unused connections to a server by default. With HTTP/1.1, others are closed and opened again all the time,
so raise `MaxIdleConnsPerHost` in `send.go`.

### 6. Fewer calls to the server

A batch takes at least five calls, one after another: start, links, stored, finish, and sending in between. These could be two:

- **Open:** names, sizes and checksums go together, and links for what's missing come back. Everything then has to be
  encrypted before it's known to be missing. That's wasted for duplicates, so only do it for small files.
- **Commit:** says what was sent and finishes the upload.

For 583,000 files on R2, that saves about 15 minutes of waiting without idea 3, and much less with it.

### 7. Pack small files together

Each small file is an object of its own. Packs of about 8 MB would make about 700 objects of those 598,000 files. A new
computer can fetch whole packs as well.

For the 583,000 files that were left, waiting for the bucket on R2:

| | |
| --- | --- |
| 4 at once, as now | about 2 hours |
| 64 at once | about 8 minutes |
| In packs | under a minute |

[File sync](2026-12-30-file-sync/README.md#approaches) decided against packs, because freeing space means writing them again. That's
still the price. It could be smaller:

- Only files under 512 KB go in packs. Larger chunks stay as they are.
- A chunk keeps its name, its key and its proof. Only where it's stored changes: which pack, from where, how long.
- A pack is never changed. Once more than half of it isn't used, the cleanup writes the rest to a new one.
- Small edits don't wait for a pack to fill. They go alone, as now.

[The cleanup](2026-12-30-file-sync/6-cleanup.md) is where a mistake would lose data, so this needs a spec of its own.

### 8. Important files first

Everything still syncs, in another order: recent edits, then somebody's own files, and last what can be made again, such as
`node_modules` and `target`. About 30,000 files would be safe first, and the other 577,000 follow. Now they go by folder and name.

It takes an index for the new order. An edit should also go before everything that's waiting from a first upload.

### 9. Copy duplicates instead of fetching them

If a file with the same contents is here already, copy that. On APFS a clone is made at once and takes no room, and
`clone_darwin.go` can do that. The copy has to be hashed before it's put in place, as any download.

### 10. Fetch from a computer nearby

If another computer of the same person is on the same network, it can send the chunks. They stay encrypted, and are checked as
if they came from the bucket. It needs a way for computers to find and trust each other, and macOS asks for
permission to use the local network. Only worth it if slow internet turns out to be the problem.

### What's possible

If the rest compresses as well as what was sent, 27 GB becomes about 11 GB. That's at least 15 minutes at 100 Mbit/s, or 1.5 minutes at
1 Gbit/s. It's a limit of the network, and not a promise.

## Part 2: the app changes

Nothing here is decided. All of it can be seen, so it needs a design in Figma and a yes first.

### Choose what to download

Now a computer that connects a library downloads all of it. Instead it could show everything and fetch only what somebody wants.

| | What somebody sees | Work |
| --- | --- | --- |
| A. Choose folders | When connecting, or later: which folders to keep here. The rest shows in the app as in the cloud | Medium |
| B. Fetch one by one | A, and a Download button on each file and folder, and Free up space | Medium, after A |
| C. Fetch when opened | Every file shows in Finder, and downloads when a program opens it | Very large |

**A, then B, is the best next step.** C feels best, but on a Mac it means a File Provider extension, which decides where the folder is and
how files get there. That replaces much of how downloads work now, and Linux would need something else.

What's there already:

- The `incoming` table has every file that the server has and this computer doesn't. A file that nobody asked for could stay there, with
  a new reason to wait.
- The app lists those files as "Not here yet".
- The daemon can fetch one version to open it, without syncing it.
- The sample screens have Cloud only, Free up space and which folders to keep here, so there are designs to start from.

What must not go wrong:

- **Not here isn't deleted.** The daemon takes a missing file for a deleted one, and would delete it everywhere. Freeing up space has to be noted in
  the database before the file goes, and survive a crash in between.
- **Only free what the server has.** The same check as before replacing a file: it's still what both sides agreed on.
- **New files in a folder that isn't kept here.** Somebody can make a folder with that name. Its files upload as new ones, or wait if the
  name is taken, as now.
- **Search, Finder and other programs** can't see what isn't here, with A and B. The app has to say that clearly.

It helps downloads only. The first upload takes as long as before.

### Leave out what can be made again

Without `node_modules`, `target` and Python environments, this folder has 95% fewer files and 75% less data. Nothing else
saves as much. But file sync [decided](2026-12-30-file-sync/README.md) that everything syncs, so this would change that.
Idea 8 gets much of the benefit without it.

If it's ever wanted: a choice for each library, off at first, and the app always says what's left out.

## Order

| Step | What | Why then |
| --- | --- | --- |
| 1 | Ideas 1 and 2 | The cause of today's problem. Measure again before going on |
| 2 | Idea 8 | Small, and the files that matter are safe first |
| 3 | Ideas 3, 4 and 5, for uploads and then downloads | Needs step 1 |
| 4 | Ideas 6 and 9 | Easier once the stages are separate |
| 5 | Test on R2, then decide about idea 7 | Before there's data to keep |
| Any time | Choose what to download, A then B | Doesn't depend on the others, but needs a design |

To compare, measure the same each time: 10,000 small files and one 1 GB file, as in `daemon/README.md`, and also 100,000
small files with the app open on that folder. The last one is what went wrong here, and nothing tests it yet.

## To decide

1. Does a new computer start with everything, as now, or ask what to keep?
2. If it asks, is it for each folder only, or for single files too?
3. Are packs worth a more difficult cleanup?
4. Does everything still sync, or may a library leave out what can be made again?
