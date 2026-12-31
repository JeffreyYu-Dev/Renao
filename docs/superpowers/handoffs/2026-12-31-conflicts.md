# Handoff: piece 5, two edits and clashing names

For a new chat. Everything it needs is in the repo and here.

## Where it stands

Steps 1 to 3 below are done, and step 4 is under way. Don't ask the open questions again.

- **The plan** is [2026-12-31-conflicts.md](../plans/2026-12-31-conflicts.md). Jeffrey said yes to it, and its ticked boxes are
  what's done. It also has Jeffrey's answers.
- **The branch** is `conflicts`, from `dd516e9`. Nothing is pushed.
- **Tasks 1 to 3 are done and committed:** clutter stays out, the server keeps side branches, and it settles them. The server
  is complete for this piece, but for its docs in task 9.
- **Task 4 is next,** and nothing of it is written. It begins at `f4c0803`. Tasks 5 to 9 follow, then one review of the whole
  branch by a fresh reviewer, one round of fixes, and the question to Jeffrey before pushing.
- **The ledger** is `.superpowers/sdd/2026-12-31-conflicts/progress.md`, which git ignores. It has every decision that the plan didn't
  make. The final message has to list them, with what each costs if it's wrong.

**Known for task 4:**

- The server writes "none" as `00000000-0000-0000-0000-000000000000`, also in the `file_id` of a refusal. The daemon has to read that as
  empty, or `name_taken` seems to come with a file. An empty text isn't an id for the server, so leave `branch` and `based_on` out
  instead.
- `memoryServer` stands for all computers at once, and side branches need the name of each. It could have a small wrapper for each device.
- The server's tests in `branches_test.go` and `settle_test.go` write a file's versions as one line of text. The same lines in
  `TestMemoryServer` show that both servers answer alike.

**While working:**

- Run the ledger's scripts from the root of the repo, and always write its path as `/Users/yakult/Documents/...`. With `documents` or from
  `daemon/`, they begin a second ledger.
- Without `TEST_DATABASE_URL` and `TEST_BUCKET_URL`, the server's tests are skipped and still say `ok`.
- The tests of `syncengine` take over two minutes. Run `TestRandomComputers` beside the others.
- Not run yet on this branch: the daemon's tests with `-race`, 5,000 seeds, `cargo test`, and Linux.
- `/tmp/renao-check` has copies of the server from checking the tests. Nobody needs them, and Jeffrey can delete them.

## What to do

1. Read `CLAUDE.md`, `daemon/README.md`, `server/README.md`, and in
   `docs/superpowers/specs/2026-12-30-file-sync/` the files `README.md`, `5-conflicts.md` and `4-download.md`.
   Skim `6-cleanup.md`, which decides what of the history stays.
2. `5-conflicts.md` changed after it was approved, so ask Jeffrey about it, and about the open questions below.
3. Write the plan in `docs/superpowers/plans`, show it, and wait for a yes.
4. Build it on a new branch from an up-to-date `main`, tests first. One review of the whole branch at the
   end. Ask before pushing.

**Done when** no order of edits on two computers loses anybody's work, and everything that needs a person is in
one list. Showing it in the app is piece 7, and needs Figma first.

## Where things are

- Pieces 1 to 4 are done: noticing changes, libraries and keys, uploading, downloading. Check that `download` is
  in `main`.
- **What waits now.** An edit that came second is `outdated` in `files`, and the version that was first waits as `outdated`
  in `incoming`. Neither side is touched. Two files at one path are `name_taken` in both tables.
- **The rules** for one file are in `decide` in `arrived.go`, without disk or network. A new outcome belongs there,
  with a line in `TestDecide`. `TestDecideEnds` checks that they never go in circles.
- **The disk** is only changed by `placer` in `place.go`. It notes what it does before it does it, and checks before and after.
- **Server:** `internal/files/commit.go` answers `outdated`. Side branches begin there. `changes_since.go` lists
  what changed, and has to list a file when its side branches change.
- **API:** `renao status` and `renao changes` show what waits, through `sync.proto`. `renao settle` is new.
- `TestRandomComputers` in `computers_test.go` has two computers change the same files, with crashes. At its end,
  `settleOne` copies what waits to a new name and deletes the original. With piece 5 it should settle with the
  real choices, and check that every content that was ever saved is in the history.

## Open questions for Jeffrey

Answered on 2026-12-31: yes to all three. Clutter doesn't sync at all, and the spec says so now.

- **Where an edit's side branch is made.** Proposal: the daemon sends an outdated edit again as a side branch by itself,
  without asking, because then the server has it too.
- **Two files at one path when a folder is joined.** The spec calls them two edits of one file. Now they're two files, and
  one has to be renamed. Proposal: as in the spec, a side branch of the file on the server.
- **`.DS_Store` and such.** The last edit wins without a question. Proposal: exactly the four names in the spec.

## Watch out for

- **Outdated edits from before this piece** have no chunks on the server anymore, or never had. They're sent again.
- **Never change a row that's `sending` or `asked`.** An answer is on its way.
- **Old news.** Compare change numbers, as `answer` in `incoming.go` does. A list that was asked for before an answer
  can come after it.
- **The random test finds what nobody thinks of.** In piece 4 it found four bugs, each of which stopped a folder or a file
  for good. Run it with 5,000 seeds after each change to `place.go` or `arrived.go`.
- **Memory.** 8.7 MB idle, and 29 MB at its peak while downloading 1 GB. The limits are 15 MB and 75 MB.
- Never change an existing migration. The next ones are `0005` for the server and `0007` for the daemon.

## Before production

- Run the bucket tests on R2. See [The bucket](../../../server/README.md#the-bucket). It needs a bucket and keys
  from Jeffrey.

## Known problems on exFAT and HFS+

The review of piece 4 found these. Jeffrey decided to fix them later, on their own. APFS and Linux's usual drives
don't have them.

1. **An edit can be lost without swaps.** `exchange` in `place.go` renames the new file over the old one, so an edit
   from that instant, or of a program that still has the old one open, is gone. Move the old one to `<version>.old`,
   rename the new one without replacing, and check the old one as with swaps. `recoverPut` has to know the states
   between. Run `TestSavedMeanwhile` and `TestSavedWhileRemoving` without swaps too.
2. **Accents can stop a folder.** Rows have the drive's spelling, and `isFree` and `holder` look for the server's. Then
   `savePut` fails because there's a row with that path, and `recover` fails the same way each time.
3. **exFAT says that every file can be run.** So the same contents don't agree when a folder is connected, and new files
   go up as ones that can be run. Find out once whether a drive keeps that, as with swaps, and otherwise go by the table.

## Small things left

None of these blocks piece 5.

- A file that's edited within 2 seconds of its arrival goes up after 6 seconds instead of 2.
- Chunks are fetched in batches of up to 8 MB, and a batch begins once the last one is saved. On a slow connection to a
  server far away, a longer list could be faster.
- `._` files, which macOS makes on exFAT drives, sync like any others. Downloads make some too.
- A file in `.renao/incoming` that ends in `.old` and that the table doesn't know stays there for good, because it
  could be somebody's only copy.
- After a drive goes away in the middle of a download and comes back, `renao status` can say too little is left, until
  the daemon starts again.
- If another account signs in at just the wrong moment, up to 100 files of the first one wait an hour as failing.
- Two files that swap names and differ in capitals, such as `a.jpg` to `B.jpg` and `b.jpg` to `A.jpg`, never settle.
- If a power cut takes a file that was just being put in place, on a drive without a journal, that counts as a delete.
- New files in more than 200 folders at once can wait 10 seconds longer.
- If a proxy holds back `/events`, nothing else tells the daemon that there's news.
- Everything under "Small things left" in [the last handoff](2026-12-30-download.md#small-things-left).

## Tests

    cd daemon && go vet ./... && go test -race ./...
    cd server && TEST_DATABASE_URL=postgres://renao:renao@localhost:5432/renao \
      TEST_BUCKET_URL=http://localhost:8333 go test ./...
    cd client && cargo test
