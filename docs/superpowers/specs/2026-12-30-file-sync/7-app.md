# 7. Show it in the app

Part of [file sync](README.md). Mostly built on 2026-12-31. The designs are in Figma, in "Choosing libraries" and "Files
that need you", and [`docs/ui-features.md`](../../../ui-features.md) says what each screen does now.

**Done when** the app shows what the daemon is really doing, instead of sample data.

Everything here can be seen, so it follows the rule in `CLAUDE.md`: Figma, approval, then code. Many of
these screens already exist with sample data, so most of the work is connecting them. This list is for
planning. The designs decide the rest.

| What | Exists with sample data | Needs a design |
| ---- | ----------------------- | -------------- |
| Syncing screen: what's going up and down, how far | Yes | |
| "Everything is synced" on Home and in the sidebar | Yes | |
| Uploads carrying on after a crash | Yes | |
| Pause and resume, upload speed | Yes | |
| Files that are stuck, and why | Yes, for some reasons | The other reasons in piece 5 |
| Two edits: keep one, merge, or two separate files | Yes | How to compare files that aren't text |
| Name clash: rename one | Something similar for adding files | Yes |
| Choosing a folder: new library, or one you already have | No | Yes, in setup and Settings |
| A folder that's away, such as on a drive | No | Yes |
| History with side branches, names and tags, going back, and deleted files | Yes | What a version without a title is called |
| Space used in the cloud | Yes | |

The most important new one is choosing between a new library and an existing one, since it's how a second
computer joins.

## What's left

Designed, and built once the designs are approved:

- The list of libraries can't load, and why each library can't connect
- Home, when files have two edits
- Syncing isn't running
- Naming a version, and the way to the history of a file that isn't deleted

Not designed: merging two edits by itself, and stopping an upload. The daemon can't do either yet.

## Tried for real

On 2026-12-31, with the server, Postgres, SeaweedFS, two daemons and the app on one of them, on one computer: setting up with
a library of the other computer and a new folder, both ways of syncing, pausing, two edits settled each way, a name
that's taken, a deleted file that's put back, going back a version, a folder that moved and was found, a library that
moved, going offline and back, and `kill -9` during an upload, which went on. An edit was on the other
computer after 2 to 4 seconds.

## The contract

`sync.proto` starts in piece 1 and grows with each piece. It sends facts:

- each folder's state: up to date, syncing, paused, away or signed out
- files in progress, with bytes done and in total
- what needs attention, with the reason

At most 4 updates a second, and none while nothing happens. In the app only `daemon.rs` knows about it.
