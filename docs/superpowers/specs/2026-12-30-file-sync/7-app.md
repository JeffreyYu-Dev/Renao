# 7. Show it in the app

A list, not a design. Part of [file sync](README.md). Parts of it can start once piece 3 works.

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
computer joins. Until then that's `renao connect`.

## The contract

`sync.proto` starts in piece 1 and grows with each piece. It sends facts:

- each folder's state: up to date, syncing, paused, away or signed out
- files in progress, with bytes done and in total
- what needs attention, with the reason

At most 4 updates a second, and none while nothing happens. In the app only `daemon.rs` knows about it.
