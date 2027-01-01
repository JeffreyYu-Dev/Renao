# Renao

A file sync app. `client/` is the desktop app (Rust, GPUI). Signing in,
syncing, and the libraries with their files are real, and the rest runs on sample data for now. `docs/ui-features.md` says which. `daemon/` (Go) runs on each computer, with the
sync engine and this computer's session. `server/` (Go) has users, sign-in and
sessions, on Postgres. See `server/README.md`.

## The app and the daemon

The daemon's core is watching and syncing files. Everything else in it, such as
signing in, is a feature beside that. The app and the `renao` command control it with
gRPC over a local socket, and `api/` is the contract. In the app, only
`client/src/daemon.rs` talks to the daemon. Read `daemon/README.md` before changing any
of this. It has the rules and the steps for adding to the API.

## UI changes: Figma first, then ask, then code

This applies to anything a person can see or click in the app: layout, text,
colours, icons, menus, dialogs, new screens and new states.

1. **Design it in Figma.** Don't touch the UI code in `client/` yet.
2. **Ask for approval.** Show a picture of each changed screen, link to it, and
   say what changed. Then stop and wait.
3. **Build it only after a clear yes** to that design. A request for a UI change
   is a request for the design, not approval to build it. If the design changes
   after the yes, ask again.
4. **Match the design.** Compare pictures of the app with Figma. If something
   has to differ, change Figma too and say so.

Code changes that nobody can see in the app don't need a design.

If Figma can't be reached, say so and wait. Don't build the UI without it.

## Figma

File: [File Sync Desktop App](https://www.figma.com/design/tgIHU2UaoCQf3hXZMg3PSz/File-Sync-Desktop-App)

### Where things go

| Page                 | What's on it                                                                |
| -------------------- | --------------------------------------------------------------------------- |
| App screens          | Whole windows, 1360 × 860                                                   |
| Small window         | The same screens at 820 × 580, named `<screen> / small`                     |
| Components and icons | Everything that's reused: menus, dialogs, sidebars, icons, previews, themes |

Each page is divided into sections by topic, such as "Browsing files" or
"Settings and themes".

- **A screen** goes in the section for its topic, to the right of the last one.
  Screens start 80 from the section's left and top, 80 apart. Widen the section
  to fit.
- **A new topic** gets its own section below the last one, 120 further down.
- **A component** goes on Components and icons, in the section for its topic.
  Never leave a main component on a screen.
- **A state** (menu open, empty, renaming, error) is its own screen, next to the
  one it belongs to.

### Names

- Screens say what's happening, in plain words: "Right-click a file", "Deleted,
  with undo".
- Components go by kind, then name: `Menu / File`, `Dialog / New label`,
  `Settings / Themes`, `icon/folder`.
- Layers say what they are: "Side panel: File details", not "Frame 12".

### Making and changing things

- Look for an existing component first, and use an instance of it.
- Anything on more than one screen should be a component. Some older parts are
  separate copies on each screen, the file details panel among them. When you
  change one of those, find and change every copy, on both window sizes.
- Use the colour variables (`Dark/ink`, `Light/ink` and so on), never plain hex
  colours. Each theme has the same 15.
- Text is Inter: 16 for page titles, 13 for body, 12 for notes, 11 for small
  details.
- Icons are Lucide, 16 in most places.
- Use auto layout for anything stacked or in a row.
- Draw the small window too if the change shows there.
- Save a named version before changing many screens, and another when done.

## UI code

All of it is in `client/src/`.

| To change                                                           | Look in                                          |
| ------------------------------------------------------------------- | ------------------------------------------------ |
| Buttons, cards, tags, switches, tables, text sizes                  | `ui.rs`                                          |
| Colours and themes                                                  | `theme.rs`                                       |
| Title bar, sidebar, icon rail                                       | `sidebar.rs`                                     |
| Real libraries and their files: All files, sidebar, list, details   | `disk_browser.rs`                                |
| What happens to real files: renaming, moving, deleting, undo        | `disk.rs`                                        |
| The same screens for the sample, and the parts that both use        | `browser.rs`                                     |
| Home, Labels, Devices, Notes                                        | `home.rs`, `labels.rs`, `devices.rs`, `notes.rs` |
| All files, Favourites, Syncing, history, Search, Ask, Team          | `screens.rs`                                     |
| Signing in and out, and who is signed in                            | `sign_in.rs`                                     |
| The steps after a first sign-in, and making pictures small          | `setup.rs`, `picture.rs`                         |
| Working in a file with others                                       | `together.rs`, `people.rs`, `blocks.rs`          |
| Right-click menus, and commands shared with buttons and shortcuts   | `menus.rs`                                       |
| Dialogs                                                             | `dialogs.rs`, and `settings.rs` for Settings     |
| Which libraries sync here, and in which folder                      | `libraries.rs`                                   |
| How syncing goes, in words, and what the daemon is asked for        | `sync.rs`                                        |
| What a file was before, and deleted files, from the daemon          | `history.rs`                                     |
| Files that wait: two edits, a taken name, a folder that isn't there | `fixes.rs`                                       |
| Command palette                                                     | `command.rs`                                     |
| Dragging and dropping                                               | `drop.rs`                                        |
| What happens to the sample's files                                  | `files.rs`                                       |
| What the UI shows, and its sample data                              | `data.rs`, `data.json`, `moments.json`           |
| App state, text fields, navigation                                  | `main.rs`                                        |
| Talking to the daemon                                               | `daemon.rs`, and `daemon/` for syncing and files |

### Adding things

- **A reusable piece** without state goes in `ui.rs`. If only one screen uses it,
  keep it in that screen's file.
- **A screen** needs a `Screen` variant in `main.rs`, a method that draws it, and
  a line in the `match` in `render`. Give it its own file unless it's small
  enough for `screens.rs`.
- **A dialog** needs a `Dialog` variant and a method in `dialogs.rs`.
- **A menu** needs a `MenuKind`, and a command needs an `Act`, both in
  `menus.rs`. Buttons, menus and shortcuts should run the same `Act`.
- **An icon** needs its SVG in `client/assets/icons/` and its name in the list in
  `Assets::load` in `main.rs`. Without the second, it won't show.
- **A text field** needs its id in `INPUTS` in `main.rs`.
- Use the colours from `theme.rs` (`INK`, `MUTE`, `LINE`…) and the sizes from
  `ui.rs`, so every theme works.
- Below a certain width, `narrow()` swaps the side panel for a bar under the
  list. Check both.

### Checking it

Run these in `client/`. Building needs `protoc` (`brew install protobuf`).

    cargo run                                      # open the app
    cargo test                                     # the interface tests, macOS only
    mkdir -p /tmp/shots && SHOTS=/tmp/shots cargo test    # also save pictures of the screens

Add a test to `tests.rs` for anything new that can be clicked or typed in, and
look at the pictures, wide and small, before calling it done.
