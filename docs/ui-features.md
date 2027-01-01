# What the app shows, and what's behind it

Checked against the code on 2026-12-30, at commit `445bd11`. File sync was checked again on
2026-12-31, when it was connected, and libraries and files on 2027-01-01.

The whole interface of the desktop app is built, but most of it runs on sample data. This
lists every feature in it, what works, and what's left to build. When you connect a
feature, change its row here in the same commit.

**In short:** signing in, the first steps after it, libraries and the files in them, how syncing
goes, and bringing files back are real. Everything else is sample data, and changes to it are gone
when the app quits. Without a daemon, such as after "Continue offline", the libraries and files are
sample data too. "Real" in this list means with a daemon.

| Word | Meaning |
| ---- | ------- |
| **Real** | Works with the daemon, the server or this computer |
| **Partly** | Some of it is real. The row says which part |
| **Sample** | Looks and reacts right, but only changes sample data in memory |
| **Nothing** | Can be clicked, and nothing happens |

Contents: [Overview](#overview) · [Decide first](#decide-first) ·
[Before connecting anything](#before-connecting-anything) · [Order](#order) ·
[Features](#features) · [Buttons that do nothing](#buttons-that-do-nothing) ·
[Text that's fixed in the code](#text-thats-fixed-in-the-code)

## Overview

| Area | Now | Covered by a spec? |
| ---- | --- | ------------------ |
| [Signing in and setting up](#signing-in-and-setting-up) | Real | [Sign-in](superpowers/specs/2026-12-30-auth-design.md), [daemon API](superpowers/specs/2026-12-30-daemon-api-design.md) |
| [Window, sidebar and menus](#window-sidebar-and-menus) | Partly | |
| [Home](#home) | Sample, but for the sync card and two edits | Only that card, [piece 7](superpowers/specs/2026-12-30-file-sync/7-app.md) |
| [Libraries and files](#libraries-and-files) | Mostly real | [Pieces 1 to 4](superpowers/specs/2026-12-30-file-sync/README.md), but not the file commands |
| [Adding files](#adding-files) | Sample | Name clashes, [piece 5](superpowers/specs/2026-12-30-file-sync/5-conflicts.md) |
| [Syncing and offline](#syncing-and-offline) | Real | [Pieces 3 to 5 and 7](superpowers/specs/2026-12-30-file-sync/README.md) |
| [History and deleted files](#history-and-deleted-files) | Partly | [Piece 6](superpowers/specs/2026-12-30-file-sync/6-cleanup.md), but not comparing |
| [Favourites, pins and labels](#favourites-pins-and-labels) | Sample | No |
| [Search, Ask and the command palette](#search-ask-and-the-command-palette) | Sample | No |
| [Team](#team) | Sample | No |
| [Sharing and links](#sharing-and-links) | Sample | No |
| [Notes and boards](#notes-and-boards) | Sample | No |
| [Working in a file together](#working-in-a-file-together) | Sample | No |
| [Devices](#devices) | Sample | The server can already list and end sessions |
| [Settings](#settings) | Partly | Only a few rows |

The file sync specs are approved, and pieces 1 to 6 are built.

### What exists behind the app

- **Daemon API** (`api/renao/daemon/v1`): `StartSignIn`, `SignOut`, `WatchSession`,
  `SetName`, `SetPicture`, `GetPicture`, `CheckFolder`, `SetFolders`, `WatchFolders`,
  `ListLibraries`, `ConnectLibrary`, `GetStorage`, `WatchSync`, `ListChanges`, `ListFinished`, `Settle`,
  `TryNow`, `RenameFile`, `SetPaused`, `SetUploadLimit`, `ListVersions`, `ListDeleted`, `ListEdits`,
  `OpenVersion`, `Restore`, `NameVersion`, `ListFolder`, `GetTotals`, `MakeFolder`, `MoveFiles`,
  `CopyFiles` and `DeleteFiles`.
- **Server**: sign-in, the user's name and picture, sessions, libraries, and the files in them with
  their history. `GET /sessions`,
  `DELETE /sessions/:id` and `POST /auth/logout-all` work, but the app doesn't use them.
- **Sync engine**: keeps folders the same on all computers, both ways. See
  [`daemon/README.md`](../daemon/README.md).

## Decide first

The interface and the specs disagree here, or the interface leaves a question open. Each
one changes what gets built.

| # | Question | Why it matters |
| - | -------- | -------------- |
| 1 | What does somebody who's signed in see in the parts that aren't built? | Today they see the sample team, its libraries and its files, with their own name on them. Before anyone else uses the app, each part has to be real, empty or hidden. Empty and hidden states need a design |
| 2 | Is a library a folder you chose, or something you make? | [Piece 2](superpowers/specs/2026-12-30-file-sync/2-libraries-and-keys.md) says each chosen folder is a library, and setup and Settings work like that. The New library dialog, which is still a sample, asks for a name and people, and never for a folder |
| 3 | Do two edits become two files, or get merged? | **Decided and built.** They stay one file with a side branch until somebody keeps one or makes two files. Merging the contents by itself comes later. See [piece 5](superpowers/specs/2026-12-30-file-sync/5-conflicts.md) |
| 4 | Files that are only in the cloud: now or later? | The specs leave them for later. The app has them everywhere: Status, Keep on this computer, Cloud only, the space limit, and which libraries a device keeps |
| 5 | Do empty folders sync? | The specs say no, and it's built like that: a new folder is on other computers once there's a file in it. An empty one has no status in the list |
| 6 | How does a device get connected? | Signing in already adds one. The app also has a code to type and devices waiting nearby, but the sign-in screen has nowhere to enter a code |
| 7 | Do labels and favourites belong to a person or to a library? | It decides who sees them, and where they're stored. The interface suggests labels are shared and favourites are personal |
| 8 | Is a note a file in a library, or a record on the server? | It decides whether notes work through file sync, and how several people write in one |
| 9 | Do approvals stay? | Home shows files that wait for approval. Nothing in the app can ask for one or give one |
| 10 | What's the web address for links? | Every link uses the made-up `twofold.example`, and nothing opens links yet |

## Before connecting anything

Most features need these, so they come first.

- [ ] **Ids instead of names.** The app finds files, labels and versions by their name, and
  libraries by their position in a list. Two files with one name in different folders get
  mixed up, for example in `Renao::holder` and `Renao::picture_of`.
- [ ] **Facts instead of text.** Sizes, counts and dates in `data.rs` are text, such as
  "24 GB" and "Today, 14:20". Sorting reads them back out of the text. Take bytes and times
  from the daemon, and let the app write the words.
- [ ] **Lists that update.** The app holds everything in memory at once. Follow the pattern
  of `WatchSession` and `WatchFolders`: the daemon sends the current state, then changes.
- [ ] **Waiting, and failing.** Sample changes are instant and always work. Real ones need
  a state for loading and one for an error. New ones need a design.
- [x] **Undo.** For real files it does the opposite action, such as restoring a deleted file.
  For the sample it puts back a copy of the data.
- [ ] **A place for settings.** Nothing chosen in the app is kept, not even the theme.
  Settings of this computer fit in the daemon's `settings` table.

Each connection follows the steps in [`daemon/README.md`](../daemon/README.md). Connecting
something that's already drawn needs no new design. Anything new that people can see does.

## Order

A suggestion. Each step is useful by itself.

1. **Decide 1 to 5** above. They change the file sync specs or the first screens.
2. **Small things that need no sync**: keep settings and themes, remove a folder in
   Settings, change the name and picture after setup, open a file in its own app, Show in
   Finder.
3. **Real libraries and files** in the sidebar and All files. Done, and so are how they sync, two
   edits, history and deleted files, pieces 1 to 7. Adding files from the app is left.
4. **Comparing versions** of documents and pictures.
5. **Devices**, since the server already has sessions.
6. **Favourites, pins and labels**, and searching by name.
7. **Sharing and teams.** The first step with several people. Links come with it.
8. **Space on this computer**: files only in the cloud, and the limit.
9. **Notes**, then **working together**, then **Ask** and searching inside files. Each is
   about a product of its own, and needs its own spec.

## Features

All code is in `client/src/`. "Left to build" says what's missing, not how to do it.

### Signing in and setting up

`sign_in.rs`, `setup.rs`, `picture.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Sign in with GitHub or Google | Real | |
| Waiting for the browser, open the page again, go back | Real | |
| Messages: cancelled, email not verified, took too long, no server, no daemon | Real | |
| Sign out | Real | |
| Continue offline | Partly | Opens sample data. Should show the files on this computer |
| Name and picture, step 1 of 2 | Real | |
| What to sync, step 2 of 2: libraries in the account, and folders to add, each as a new library or one that exists | Real | |

### Window, sidebar and menus

`sidebar.rs`, `main.rs`, `menus.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Back and forward, hiding the sidebar, icon rail, small window | Real | |
| The user's name, email and picture | Real | |
| Sync status: Not running, Offline, stuck, Paused, Synced, Syncing | Real | |
| List of libraries and folders, with drag and drop | Real | Which ones are unfolded isn't kept |
| Labels with counts | Sample | See [labels](#favourites-pins-and-labels) |
| Space used on this computer and in the cloud | Real | The limit for this computer is only in the sample |
| Switching between a team and Personal, New team | Nothing | Teams on the server |
| Pause and resume syncing | Real | |
| Appear away | Sample | See [Team](#team) |
| Help | Nothing | Decide where it goes |
| Messages with Undo, for 8 seconds | Partly | Real for real files. Putting back what was just deleted takes about 2 seconds, and nothing shows meanwhile |

### Home

`home.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Date at the top | Sample | Today's date |
| Needs you: files with two edits, with Choose | Real | |
| Needs you: two edits of one file, Compare and Merge both | Sample | Hidden with a daemon. Merging needs the daemon to read the documents |
| Needs you: files waiting for approval | Sample | Decide if it stays. There's no way to ask or approve |
| Needs you: files without a label | Sample | Label suggestions |
| Pick up where you left off | Sample | Remember which files were opened, and their pictures |
| While you were away, Mark all as seen | Sample | Changes by others since the last visit, and what was seen |
| Pinned folders: drag in, unpin | Sample | Keep the pins |
| Sync card | Real | |

### Libraries and files

`disk_browser.rs` and `disk.rs` for real files, `browser.rs` and `files.rs` for the sample, `screens.rs`, `menus.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| All files: every library with size, status and latest change, and those in the account that aren't here | Real | Shared groups need sharing |
| New library: name, where to keep it, people | Sample | Hidden with a daemon. There, a library is a folder you choose, with Add a folder |
| Rename a library | Sample | `PATCH /libraries/:id`, piece 2 |
| Delete a library | Sample | Not in the specs. The dialog says it goes for good for everyone, history included, and can't be undone. Check that against the 30 days for files |
| Leave a library | Sample | Sharing |
| Folders, path at the top, back and forward | Real | |
| List, Columns and Gallery | Partly | Pictures of files: real ones show their type. The daemon has to make them. Remember the choice |
| Filters: All, Not backed up, Not here yet | Real | The sample has On this computer, Cloud only and labels. Real ones need files only in the cloud, and labels |
| Sort by name, date, status and size | Real | By label, with real labels. Remember the choice |
| Select several, with ⌘, Shift and ⌘A | Real | |
| Open a file | Real | In the sample it only shows Quick look |
| Open with | Nothing | List the apps that can open it |
| Quick look | Sample | Shows a bundled picture or an icon. Needs real previews. Does nothing for real files |
| New folder, New folder inside, New folder with these | Real | |
| Rename, Duplicate, Move, drag, ⌥-drag to copy | Real | |
| Delete, with a question if something isn't backed up yet | Real | The sample asks if others have it open. That needs presence |
| Paste | Nothing | It's always off, and there's no way to copy a file to paste |
| Show in Finder | Real | Does nothing in the sample |
| Keep on this computer, for a file, folder or library | Sample | Files only in the cloud |
| Status: synced, uploading, downloading, waiting, two edits, needs you | Real | |
| Details panel: where, changed, and if it's here and backed up | Real | Added by and shared with are only in the sample. They need who changed what, from the server |
| Details panel: who has it open, Join | Sample | Presence |
| Empty library, and the numbers under the list | Real | |

The app never changes the folder itself. It asks the daemon to, so one place knows which files
are being downloaded. See [Files](../daemon/README.md#files).

### Adding files

`dialogs.rs`, `drop.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Choose files and folders, or drop them on the window | Sample | Gone with a daemon: there, files are added in Finder. In the sample, picking them, and their names and sizes, is real. Nothing is copied, and folders aren't looked into |
| Places to drop: this folder, cloud only, another library, new library | Sample | Copying. Cloud only needs decision 4 |
| Hold over a folder to open it | Real | |
| Choose the folder and label, keep on this computer | Sample | The dialog starts with sample files |
| Name already there: keep as an earlier version, keep both, skip | Sample | "Earlier version" adds nothing to the history today |
| Doesn't fit: cloud only, raise the limit, settings | Sample | The real free space on the disk |
| Progress | Sample | Stays at 1% |

### Syncing and offline

`screens.rs`, `dialogs.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Going up and down: percent, time left, checking | Real | |
| Carrying on after a crash, with what was already sent | Real | Without the message that says so |
| Changed while the app was closed | Sample | The daemon syncs them, but doesn't say which they were |
| Finished today, with each file's history and Show in Finder on a right-click | Real | The daemon keeps the last 1,000 |
| The daemon isn't running | Real | Starting it from the app |
| Needs a fix: each reason, with Rename, Choose, Try now, Show storage or Show in Finder | Real | Nothing in the app frees space for real files. Stop needs the daemon. The sample has it, and real files don't |
| A folder that isn't there, such as on a drive: Find it | Real | |
| Find a file that moved | Sample | The daemon notices moves by itself. May not be needed |
| Cloud is full: what to remove | Sample | Limits in piece 6, and how much each choice frees |
| Two edits: keep one, or both as separate files, for one file or all | Real | Merge both needs the daemon to read the documents. The sample has it, and real files don't |
| Offline: waiting to upload | Real | |
| Offline: ready to open | Sample | Hidden with a daemon |
| Offline: needs a connection, Download later | Sample | Files only in the cloud |
| Offline: Try again | Real | |

### History and deleted files

`screens.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Library history: month chart, pick a day, filter by person | Sample | A list of changes in a library. Piece 6 only lists a file's versions. The month is fixed |
| Versions of a file, with side branches | Real | |
| Compare documents: inline or side by side | Sample | Read text out of both versions. Only the newest sample has changes |
| Compare drawings: on top, side by side or a slider | Sample | Pictures of both versions. The buttons change nothing. For real files the page says that it can't show what changed |
| Go back to this version | Partly | Real for real files. For the sample it says it did, and changes nothing |
| Save as a new file | Sample | Download the old version under a new name. Hidden for real files |
| Name this version | Partly | Real for real files. For the sample it does nothing |
| Recently deleted: from where, when, days left | Real | The server doesn't say who deleted it |
| Put back | Real | |
| Put back in… | Sample | Another place means a move as well. Hidden for real files |
| Delete for good, one or all | Sample | The server only deletes after 30 days. Hidden for real files |

### Favourites, pins and labels

`screens.rs`, `labels.rs`, `home.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Favourite files, folders, libraries and notes | Sample | Keep them. Decision 7 |
| New, edit and delete a label, colours, labels inside labels | Sample | Labels on the server. Decision 7 |
| Put a label on files, by menu or by dragging | Sample | One label for each file today |
| Page of a label, with filters | Sample | Find files by label in all libraries |
| Counts | Sample | They're kept by hand, not counted from the files |
| Needs a label: suggestions, Add, Add all | Sample | Something that makes suggestions. "Add" changes the count, but doesn't label the file |
| Rules: when a name, the words or a library match, add a label | Sample | Rules can be made and turned off, but never run. "Has the words" needs the contents of files |

### Search, Ask and the command palette

`screens.rs`, `command.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Command palette ⌘K: find by name, run commands | Partly | Commands and finding work, on sample files |
| Recent files | Sample | Three fixed names |
| Search page, with place, type and label | Sample | Filters a fixed list of results. Needs an index |
| Search inside files | Sample | Read the text of each type of file |
| Ask: a question, an answer and its sources | Sample | One fixed question and answer |
| Ask a follow-up | Nothing | The button and Return do nothing. Needs a model, and the text index above |
| Ask about this file | Sample | Opens Ask, but doesn't say which file |
| Everywhere or this computer only | Sample | Decide what runs where, and what leaves the computer |

Searching by name can be done in the daemon as soon as its table of files exists.

### Team

`screens.rs`, `people.rs`, `dialogs.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| People, with their role | Sample | Teams, members and roles on the server |
| Change access: Can edit, Can view | Sample | Check it on the server for every request |
| Invite by email, with a role and libraries | Sample | Sending email, accepting, and an invite that runs out |
| Copy invite link | Sample | A real link |
| Remove from team | Sample | Their access has to end on all their devices |
| Shared libraries, and who can open them | Sample | Sharing |
| Who's here, on which device, working on what | Sample | Presence: a connection to the server that says this |
| Appear away, Show when I'm here | Sample | Tell the server. Today it only hides you in your own window |
| Follow and Join | Sample | Presence that also sends the page and position |
| See someone's changes | Sample | Library history, by person |
| Copy email address | Real | On sample people |

### Sharing and links

`dialogs.rs`, `menus.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Share a file, folder, library or note | Sample | Sharing on the server. The specs only have whole libraries, for later |
| Only people added, or anyone with the link | Sample | A web page that opens the link |
| Add people, choose what they can do | Sample | People who don't have an account yet |
| Remove somebody | Missing | The dialog can't do it. Needs a design |
| Copy link: file, version, note, block, comment | Sample | Copies a made-up address. The app has to open its own links too |

### Notes and boards

`notes.rs`, `blocks.rs`

Writing works well, but no note is saved. Notes are in the sidebar by library, and under
Private.

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Pages inside pages: new, rename, duplicate, move, delete | Sample | Saving, and decision 8 |
| Blocks: text, headings, lists, to-dos, toggles, quotes, callouts, tables | Sample | Saving. `/` and shortcuts such as `#` and `-` work |
| Bold, italic and underline | Sample | They cover a whole block, not the chosen words |
| Selecting text, copying it, redo | Missing | There's a caret, but no selection. Undo and paste work |
| Accents and other languages | Missing | Keys are read one by one, so typing with an input method doesn't work |
| File and photo blocks from a library | Sample | Real files and pictures |
| Mentions with @ | Sample | They're coloured, but nobody is told |
| Icon and cover | Partly | The icon can be changed. Covers only come from the sample |
| Status, people, text and files at the top | Partly | Only the status can be changed, and nothing can be added |
| Comments: reply, edit, delete, mark as done | Sample | Saving, and telling people. Done ones are removed, not kept |
| Open beside another page | Real | |
| Favourite, share, copy link | Sample | See the parts above |
| Page history | Nothing | Versions of a page |
| Boards as columns, a table or a calendar | Sample | The calendar starts in January 2027. Dates have no year |
| Cards: stage, person, date, amount, sort, filter, find | Sample | Dates come from a fixed list. The amount can't be changed |
| Making a board, and adding or renaming its stages | Missing | Boards only exist in the sample. Needs a design |
| Others writing on the page | Sample | Same as working in a file together |

### Working in a file together

`together.rs`, `people.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Edit a document together | Sample | Reading and writing real files, such as `.docx` and `.xlsx`. Files without sample text open empty |
| Others' carets and pointers | Sample | They don't move. Needs a live connection, and a way to combine edits |
| Text styles, to-dos, tables | Sample | Writing them back to the file |
| Suggesting, and Keep | Sample | A suggestion can be kept, but not turned down. Text that was there before isn't remembered |
| Mark up a drawing: draw, write, pin, measure | Sample | Saving marks with a version. Lengths assume the scale of the sample |
| Zoom | Real | |
| Comments and marks, with replies | Sample | Saving, and telling people |
| Open in the drawing's own program | Nothing | Same as opening a file |
| "A version is saved when the last person leaves" | Sample | A promise in the text. Nothing does it |

Nothing in the file sync specs covers this. They leave several people in one file for later.

### Devices

`devices.rs`, `dialogs.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Your devices, and when each last synced | Sample | `GET /sessions` has the name, the kind and when it was last used. The daemon needs a call for it |
| Disconnect | Sample | `DELETE /sessions/:id` exists. Decide what happens to the files on that device |
| Devices of the team | Sample | Teams, and the setting that shows them |
| Rename | Sample | The server can't change a session's name yet |
| Pause syncing on another device | Sample | A setting that the other device picks up |
| Choose which libraries it keeps | Sample | The same |
| What's on its screen, network, connected since | Sample | The screen is a picture from the sample. Connected since is in the session |
| Connect a device with a code, or one nearby | Sample | One fixed code. Decision 6 |

Sessions on the server also include browsers, so the list needs a rule for those.

### Settings

`settings.rs`, `theme.rs`

| Feature | Now | Left to build |
| ------- | --- | ------------- |
| Themes: dark, light or automatic, accent, pattern | Partly | Work at once, but aren't saved |
| Make your own theme, with a check that it's readable | Partly | Works, but isn't saved. Can't be changed or deleted afterwards |
| Folders to sync: add, change, drop, and libraries that only sync elsewhere | Real | |
| Folders to sync: remove one | Missing | Only possible during setup. Needs a design. `SetFolders` can already do it |
| Limit for this computer | Sample | Enforcing it. Needs files only in the cloud |
| Keep favourites on this computer | Sample | The same |
| Start when I log in | Sample | Setting it up with the system, for the daemon |
| Pause on metered connections | Sample | Noticing one, in the daemon |
| Upload speed | Real | |
| Answers, and only from this computer | Sample | Come with Ask |
| Account: name, email, sign out | Real | |
| Account: change the name or picture | Missing | Only possible during setup. Needs a design. The daemon can already do it |
| Account: team and its cloud space | Partly | The space is the real one of the account. Teams |
| Sign out everywhere | Missing | The server has `POST /auth/logout-all`. Needs a design |
| Ask before a new device joins, let the team see my devices | Sample | Checks on the server |

## Buttons that do nothing

These run `Act::Nothing` in `menus.rs`, except the Ask button, which has no action at all.
`grep -n "Act::Nothing" client/src/*.rs` finds them. The hits that aren't here are how
menus work, not buttons.

| Button | Where |
| ------ | ----- |
| Default app, Choose an app… | Right-click a file, Open with |
| Show in Finder | Right-click an empty place in a library of the sample |
| Paste (always off) | The same |
| Name this version | Right-click a version of a sample file |
| Page history | Right-click a note |
| Open in (program) | A drawing that's open together |
| Help | Account menu |
| Team name, Personal, New team | Team menu |
| Ask | Ask page |

These say they worked, but didn't: **Go back to this version** for sample files, **Add** on a label
suggestion, and every **Copy link**.

## Text that's fixed in the code

Most sample data is in `client/data.json` and `moments.json`. This is written in the code
instead, so it stays when the data becomes real.

| Text | Where |
| ---- | ----- |
| "Only the part you changed, 16 of 88 KB" | `screens.rs`, Syncing |
| "This Mac has 212 GB free" | `dialogs.rs`, Doesn't fit |
| "Night lighting sketch.psd", and that it was found on the Desktop | `dialogs.rs`, Find |
| "498 of 500 GB used", the video that doesn't fit, and how much each choice frees | `dialogs.rs`, Cloud is full |
| Both edits of "Soil report.docx" | `dialogs.rs`, Merge |
| Three recent files | `command.rs` |
| "Studio team", "You own this team" | `settings.rs`, Account |
| The drawing for "Planting plan v7.dwg", and its scale | `together.rs` |
| January 2027 as the first month of the calendar | `notes.rs` |
| `twofold.example` in links | `menus.rs`, `dialogs.rs`, `command.rs`, `blocks.rs` |

To see the app in other states, run `MOMENT=<name> cargo run` in `client/`, with `quiet`,
`after-a-crash`, `stuck` or `arriving`.
