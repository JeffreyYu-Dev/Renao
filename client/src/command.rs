//! The command palette: find a file, go to a library, or do something, from
//! the keyboard.

use gpui::{
    AnyElement, ClipboardItem, Context, Div, FontWeight, HighlightStyle, Keystroke, MouseButton, SharedString,
    StyledText, Window, div, prelude::*, px,
};

use crate::{
    Renao, Screen, Toast,
    data::Place,
    files::Folder,
    menus::{Act, command, shortcut_label},
    screens::note,
    shade,
    ui::*,
};

#[derive(Default)]
pub struct Command {
    /// The highlighted row, counting through all groups.
    at: usize,
    /// The files that are looking for a new folder.
    moving: Option<(Folder, Vec<SharedString>)>,
}

/// What a row does when it's picked.
#[derive(Clone, PartialEq)]
enum Pick {
    File(Folder, SharedString),
    Folder(Folder),
    Act(Act),
    StartMove,
    MoveTo(Folder),
    MoveToNew(SharedString),
    NewFolder(SharedString),
    NewNote(SharedString),
    Search(SharedString),
    Ask(SharedString),
    Compare(SharedString),
}

struct Row {
    glyph: AnyElement,
    title: SharedString,
    detail: String,
    place: Option<Place>,
    keys: &'static str,
    pick: Pick,
}

struct Group {
    title: String,
    rows: Vec<Row>,
}

/// How many files to list at once.
const FILES: usize = 4;

fn glyph(name: &str) -> AnyElement {
    row().size(px(28.)).flex_none().justify_center().child(icon(name, 16., MUTE)).into_any_element()
}

fn act_row(icon: &str, title: impl Into<SharedString>, keys: &'static str, pick: Pick) -> Row {
    Row { glyph: glyph(icon), title: title.into(), detail: String::new(), place: None, keys, pick }
}

/// Everything there is to do without a file.
const DEEDS: [(&str, &str, &str, Act); 17] = [
    ("folder-plus", "New folder", "⇧⌘N", Act::NewFolder),
    ("notebook-text", "New note", "⌥⌘N", Act::NewNote(None, None)),
    ("plus", "Add files…", "⌘U", Act::AddFiles),
    ("refresh-cw", "Pause syncing", "", Act::Pause),
    ("monitor-smartphone", "Connect a device", "", Act::ConnectDevice),
    ("folder-plus", "New library", "", Act::NewLibrary),
    ("tag", "New label", "", Act::NewLabel),
    ("user-plus", "Invite people", "", Act::Invite),
    ("palette", "Change the theme", "", Act::Settings),
    ("settings", "Settings", "⌘,", Act::Settings),
    ("notebook-text", "Go to Notes", "", Act::Go(Screen::Notes)),
    ("star", "Go to Favourites", "", Act::Go(Screen::Favourites)),
    ("tag", "Go to Labels", "", Act::Go(Screen::Labels)),
    ("users", "Go to Team", "", Act::Go(Screen::Team)),
    ("monitor-smartphone", "Go to Devices", "", Act::Go(Screen::Devices)),
    ("trash-2", "Go to Recently deleted", "", Act::Go(Screen::Deleted)),
    ("log-out", "Sign out", "", Act::SignOut),
];

impl Renao {
    pub fn open_command(&mut self) {
        if self.dialog.is_some() || self.screen == Screen::SignIn {
            return;
        }
        (self.menu, self.open_menu) = (None, None);
        self.peeking = false;
        self.command = Some(Command::default());
        self.fill("command", "", false);
    }

    /// "Harbour Park / Drawings"
    pub fn trail(&self, (library, path): &Folder) -> String {
        let mut names = vec![self.library_at(*library).name.to_string()];
        names.extend(path.iter().map(|p| p.to_string()));
        names.join(" / ")
    }

    fn file_result(&self, folder: Folder, file: &crate::data::File) -> Row {
        let detail = self.trail(&folder);
        let glyph = row().size(px(28.)).flex_none().child(self.thumb(&file.name, file.folder, file.place.local));
        let pick = if file.folder {
            Pick::Folder((folder.0, [folder.1.as_slice(), std::slice::from_ref(&file.name)].concat()))
        } else {
            Pick::File(folder, file.name.clone())
        };
        Row { glyph: glyph.into_any_element(), title: file.name.clone(), detail, place: Some(file.place), keys: "", pick }
    }

    fn command_groups(&self) -> Vec<Group> {
        let Some(command) = &self.command else { return Vec::new() };
        let query = self.typed("command");
        let wanted = query.to_lowercase();
        let has = |text: &str| text.to_lowercase().contains(&wanted);

        if let Some((from, names)) = &command.moving {
            let inside = |to: &Folder| names.iter().any(|n| to.0 == from.0 && to.1.starts_with(&[from.1.as_slice(), std::slice::from_ref(n)].concat()));
            let mut folders: Vec<Folder> = self.libraries().map(|at| (at, Vec::new())).collect();
            let deeper = self.everything().into_iter().filter(|(_, f)| f.folder);
            folders.extend(deeper.map(|((at, path), f)| (at, [path.as_slice(), std::slice::from_ref(&f.name)].concat())));
            folders.retain(|to| to != from && !inside(to) && has(&self.folder_name(to)));
            // The same library first.
            folders.sort_by_key(|(at, path)| (*at != from.0, path.len()));
            let rows = folders.into_iter().take(FILES + 1).map(|to| Row {
                glyph: row().size(px(28.)).flex_none().child(type_icon("", true, true, 28.)).into_any_element(),
                title: self.folder_name(&to),
                detail: if to.1.is_empty() { self.data.groups[to.0.0].name.to_string() } else { self.trail(&(to.0, to.1[..to.1.len() - 1].to_vec())) },
                place: None,
                keys: "",
                pick: Pick::MoveTo(to),
            });
            let mut groups = vec![Group { title: "Folders".into(), rows: rows.collect() }];
            if !query.is_empty() {
                let title = format!("New folder called \"{query}\"");
                let mut new = act_row("folder-plus", title, "", Pick::MoveToNew(query.to_string().into()));
                new.detail = format!("in {}", self.folder_name(from));
                groups.push(Group { title: "Somewhere new".into(), rows: vec![new] });
            }
            groups.retain(|g| !g.rows.is_empty());
            return groups;
        }

        let deeds = |all: bool| {
            let deeds = DEEDS.iter().take(if all { DEEDS.len() } else { 5 });
            let deeds = deeds.map(|(icon, title, keys, act)| match act {
                Act::Pause if self.data.sync.paused => (*icon, "Resume syncing", *keys, act),
                _ => (*icon, *title, *keys, act),
            });
            deeds
                .filter(|(_, title, ..)| has(title))
                .map(|(icon, title, keys, act)| act_row(icon, title, keys, Pick::Act(act.clone())))
        };

        if query.is_empty() {
            let mut groups = Vec::new();
            if self.screen == Screen::Library && !self.selected.is_empty() {
                let title = match self.selected.as_slice() {
                    [one] => one.to_string(),
                    several => format!("{} files", several.len()),
                };
                groups.push(Group { title, rows: vec![
                    act_row("folder-input", "Move to…", "⇧⌘M", Pick::StartMove),
                    act_row("share", "Share…", "", Pick::Act(Act::Share)),
                    act_row("history", "Version history", "⌘Y", Pick::Act(Act::Versions)),
                ] });
            }
            let recent = ["Planting plan v7.dwg", "Soil report.docx", "Site survey 2026.pdf"];
            let all = self.everything();
            let recent = recent.iter().filter_map(|name| all.iter().find(|(_, f)| f.name == *name));
            let recent = recent.map(|(folder, file)| self.file_result(folder.clone(), file)).collect();
            groups.push(Group { title: "Recent".into(), rows: recent });
            groups.push(Group { title: "Do something".into(), rows: deeds(false).collect() });
            groups.retain(|g| !g.rows.is_empty());
            return groups;
        }

        let mut files: Vec<_> = self.everything().into_iter().filter(|(_, f)| has(&f.name)).collect();
        // Files near the top come first, then names that start with the words.
        files.sort_by_key(|(folder, f)| (folder.1.len(), !f.name.to_lowercase().starts_with(&wanted)));
        let rows: Vec<_> = files.into_iter().take(FILES).map(|(folder, f)| self.file_result(folder, f)).collect();
        let libraries = self.libraries().filter(|at| has(&self.library_at(*at).name)).map(|at| {
            let library = self.library_at(at);
            let mut row = act_row("folder", library.name.clone(), "", Pick::Folder((at, Vec::new())));
            row.detail = library.files_count.to_string();
            row.place = Some(Place { local: library.local, cloud: true, uploading: None });
            row
        });
        let libraries: Vec<_> = libraries.collect();
        let notes = self.data.notes.iter().filter(|n| has(&n.title)).take(FILES).map(|n| {
            let inside = n.parent.as_ref().map(|p| self.note_title(p));
            let mut row = act_row("file", n.title.clone(), "", Pick::Act(Act::OpenNote(n.id.clone())));
            row.glyph = self::row().size(px(28.)).flex_none().justify_center().child(self.note_icon(&n.id, 16.)).into_any_element();
            row.detail = inside.map_or(n.space.to_string(), |p| format!("{} / {p}", n.space));
            row
        });
        let notes: Vec<_> = notes.collect();
        let mut deeds: Vec<_> = deeds(true).collect();
        let nothing = notes.is_empty() && rows.is_empty() && libraries.is_empty() && deeds.is_empty();
        let words = SharedString::from(query.to_string());
        let mut search = act_row("search", format!("Search inside files for \"{query}\""), "", Pick::Search(words.clone()));
        let mut ask = act_row("message-circle", format!("Ask about \"{query}\""), "", Pick::Ask(words.clone()));
        if nothing {
            let to = if self.screen == Screen::Library { self.folder() } else { ((0, 0), Vec::new()) };
            let mut new = act_row("folder-plus", format!("New folder called \"{query}\""), "", Pick::NewFolder(words.clone()));
            let mut page = act_row("notebook-text", format!("New note called \"{query}\""), "", Pick::NewNote(words));
            page.detail = format!("in {}", self.library_at(to.0).name);
            search.title = "Search inside files".into();
            search.detail = "Reads the words in every document".into();
            ask.detail = "Answers from your files, with sources".into();
            new.detail = format!("in {}", self.folder_name(&to));
            return vec![Group { title: "Try this instead".into(), rows: vec![search, ask, new, page] }];
        }
        if let Some(name) = self.data.versions.keys().find(|n| has(n) && n.ends_with(".dwg")) {
            let compare = act_row("git-merge", "Compare planting plan 6 and 7", "", Pick::Compare(name.clone()));
            deeds.insert(0, compare);
        }
        deeds.extend([search, ask]);
        let mut groups = vec![
            Group { title: "Files".into(), rows },
            Group { title: "Notes".into(), rows: notes },
            Group { title: "Libraries".into(), rows: libraries },
            Group { title: "Do something".into(), rows: deeds },
        ];
        groups.retain(|g| !g.rows.is_empty());
        groups
    }

    fn highlighted(&self) -> Option<Pick> {
        let at = self.command.as_ref()?.at;
        self.command_groups().into_iter().flat_map(|g| g.rows).nth(at).map(|r| r.pick)
    }

    /// Handles the keys that work the list. Returns whether it was one.
    pub fn command_key(&mut self, key: &Keystroke, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let count: usize = self.command_groups().iter().map(|g| g.rows.len()).sum();
        let empty = self.inputs["command"].text.is_empty();
        let Some(state) = &mut self.command else { return false };
        match key.key.as_str() {
            "down" => state.at = (state.at + 1) % count.max(1),
            "up" => state.at = (state.at + count.max(1) - 1) % count.max(1),
            "backspace" if empty && state.moving.is_some() => *state = Command::default(),
            "enter" => {
                if let Some(pick) = self.highlighted() {
                    match pick {
                        Pick::File(folder, name) if command(&key.modifiers) => {
                            self.command = None;
                            self.show(folder, name);
                        }
                        pick => self.pick(pick, window, cx),
                    }
                }
            }
            "c" if command(&key.modifiers) => {
                if let Some(Pick::File(_, name)) = self.highlighted() {
                    let link = format!("https://twofold.example/f/{}", name.replace(' ', "-"));
                    cx.write_to_clipboard(ClipboardItem::new_string(link));
                    self.command = None;
                    self.toast = Some(Toast::new("link", "Link copied", ""));
                }
            }
            _ => {
                // The best match for the new words is at the top.
                state.at = 0;
                return false;
            }
        }
        true
    }

    fn pick(&mut self, pick: Pick, window: &mut Window, cx: &mut Context<Self>) {
        let command = self.command.take();
        match pick {
            Pick::File(folder, name) => {
                self.show(folder, name);
                self.act(Act::Open, window, cx);
            }
            Pick::Folder((at, path)) => self.visit(at, path),
            Pick::Act(act) => self.act(act, window, cx),
            Pick::StartMove => {
                let moving = Some((self.folder(), self.selected.clone()));
                self.command = Some(Command { at: 0, moving });
                self.fill("command", "", false);
            }
            Pick::MoveTo(to) => {
                if let Some((from, names)) = command.and_then(|c| c.moving) {
                    self.move_files(&from, &names, &to, false);
                }
            }
            Pick::MoveToNew(name) => {
                if let Some((from, names)) = command.and_then(|c| c.moving) {
                    let folder = self.empty_folder(&name);
                    let made = self.put(&from, vec![folder]);
                    let to = (from.0, [from.1.as_slice(), &made].concat());
                    self.move_files(&from, &names, &to, false);
                }
            }
            Pick::NewFolder(name) => {
                let to = if self.screen == Screen::Library { self.folder() } else { ((0, 0), Vec::new()) };
                let folder = self.empty_folder(&name);
                let made = self.put(&to, vec![folder]);
                self.visit(to.0, to.1);
                self.selected = made;
            }
            Pick::NewNote(title) => {
                let at = if self.screen == Screen::Library { self.library } else { (0, 0) };
                let space = self.library_at(at).name.clone();
                self.make_note(None, Some(space), title);
            }
            Pick::Search(words) => {
                self.go(Screen::Search);
                self.fill("search", &words, false);
            }
            Pick::Ask(words) => {
                self.go(Screen::Ask);
                self.fill("ask", &words, false);
            }
            Pick::Compare(file) => self.go(Screen::Versions(file)),
        }
    }

    pub fn command_palette(&self, window: &Window, cx: &mut Context<Self>) -> Option<Div> {
        let command = self.command.as_ref()?;
        let query = SharedString::from(self.typed("command").to_string());
        let groups = self.command_groups();
        let nothing = groups.first().is_some_and(|g| g.title == "Try this instead");
        let small = self.viewport.height < px(700.);
        let (top, tall) = if small { (60., 468.) } else { (112., 560.) };

        let chip = command.moving.as_ref().map(|(_, names)| {
            let label = if let [one] = names.as_slice() { format!("Move {one}") } else { format!("Move {} files", names.len()) };
            row()
                .h(px(24.))
                .px(px(8.))
                .flex_none()
                .rounded(px(6.))
                .bg(rgb(SEGMENT))
                .text_size(px(NOTE))
                .font_weight(FontWeight::MEDIUM)
                .child(label)
        });
        let placeholder = if chip.is_some() { "Where to?" } else { "Find a file, or type what you want to do" };
        let field = row()
            .h(px(52.))
            .pl(px(18.))
            .pr(px(16.))
            .gap(px(12.))
            .flex_none()
            .border_b_1()
            .border_color(rgb(LINE))
            .child(icon("search", 18., MUTE))
            .children(chip)
            .child(self.input("command", placeholder, window, cx))
            .child(key("esc"));

        let mut index = 0;
        let list = groups.into_iter().map(|group| {
            let rows = group.rows.into_iter().map(|line| {
                let i = index;
                index += 1;
                self.command_row(i, i == command.at, line, &query, cx)
            });
            let rows: Vec<_> = rows.collect();
            col()
                .flex_none()
                .child(
                    row()
                        .h(px(28.))
                        .px(px(8.))
                        .child(text(SMALL, MUTE, group.title).font_weight(FontWeight::MEDIUM)),
                )
                .children(rows)
        });
        let list: Vec<_> = list.collect();
        let sorry = nothing.then(|| {
            row().h(px(44.)).px(px(8.)).flex_none().child(note(format!("Nothing is called \"{query}\"."))) 
        });

        let hint = |keys: &'static str, label: &'static str| row().gap(px(6.)).child(key(keys)).child(text(SMALL, MUTE, label));
        let files = matches!(self.highlighted(), Some(Pick::File(..)));
        let footer = row()
            .h(px(36.))
            .px(px(16.))
            .gap(px(16.))
            .flex_none()
            .border_t_1()
            .border_color(rgb(LINE))
            .bg(rgb(SUB))
            .child(hint("↑↓", "Choose"))
            .map(|d| match (&command.moving, files) {
                (Some(_), _) => d.child(hint("↩", "Move here")).child(hint("⌫", "Back")),
                (_, true) => {
                    let (show, copy) = if crate::MAC { ("⌘↩", "⌘C") } else { ("Ctrl ↩", "Ctrl C") };
                    d.child(hint("↩", "Open")).child(hint(show, "Show in its folder")).child(hint(copy, "Copy link"))
                }
                _ => d.child(hint("↩", "Run")),
            });

        let palette = col()
            .relative()
            .w(px(640.))
            .max_h(px(tall))
            .rounded(px(14.))
            .overflow_hidden()
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(PANEL))
            .shadow(shadow(16., 48., 0.45))
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .child(field)
            .child(
                col().id("command-list").min_h_0().overflow_y_scroll().p(px(6.)).pb(px(8.)).children(sorry).children(list),
            )
            .child(footer);
        Some(
            div()
                .absolute()
                .inset_0()
                .occlude()
                .flex()
                .items_start()
                .justify_center()
                .pt(px(top))
                .bg(shade(1.))
                .on_mouse_down(MouseButton::Left, cx.listener(|this, _, _, cx| {
                    this.command = None;
                    cx.notify();
                }))
                .child(enter(palette, "palette", |palette, t| palette.top(px(-8. * (1. - t))).opacity(t))),
        )
    }

    fn command_row(&self, i: usize, on: bool, line: Row, query: &str, cx: &mut Context<Self>) -> AnyElement {
        let Row { glyph, title, detail, place, keys, pick } = line;
        // The matching letters stand out. ASCII folding keeps the offsets valid.
        let at = title.to_ascii_lowercase().find(&query.to_ascii_lowercase()).filter(|_| !query.is_empty());
        let style = HighlightStyle { color: Some(rgb(ACCENT_INK).into()), ..Default::default() };
        let title = StyledText::new(title).with_highlights(at.map(|at| (at..at + query.len(), style)));
        row()
            .id(("command", i))
            .h(px(40.))
            .pl(px(8.))
            .pr(px(10.))
            .gap(px(10.))
            .flex_none()
            .rounded(px(8.))
            .border_1()
            .border_color(if on { rgb(LINE) } else { gpui::rgba(0) })
            .when(on, |d| d.bg(rgb(SELECTED)))
            .when(!on, |d| d.hover(|s| s.bg(rgb(HOVER))))
            .cursor_pointer()
            .child(glyph)
            .child(
                row()
                    .flex_1()
                    .min_w_0()
                    .gap(px(8.))
                    .child(div().font_weight(FontWeight::MEDIUM).truncate().child(title))
                    .when(!detail.is_empty(), |d| d.child(note(detail).flex_1())),
            )
            // Synced is how it should be, so only the rest is worth a word.
            .children(place.filter(|p| p.uploading.is_some() || !(p.local && p.cloud)).map(|p| place_status(p).flex_none()))
            .when(!keys.is_empty(), |d| d.child(text(SMALL, MUTE, shortcut_label(keys))))
            .when(on, |d| d.child(key("↩")))
            .on_click(cx.listener(move |this, _, window, cx| {
                cx.stop_propagation();
                this.pick(pick.clone(), window, cx);
                cx.notify();
            }))
            .into_any_element()
    }
}
