//! How the real files look: the libraries on All files and in the sidebar, and a folder as a list,
//! columns or cards. What happens to them is in `disk.rs`. Long folders only draw what can be seen.

use std::{ops::Range, path::{Path, PathBuf}};

use gpui::{
    AnyElement, App, ClickEvent, Context, Div, Entity, FontWeight, MouseButton, MouseDownEvent, Pixels, Point,
    SharedString, Stateful, Window, div, prelude::*, px, uniform_list,
};
use jiff::Zoned;

use crate::{
    Naming, Renao, Screen,
    daemon::{
        Error,
        files::{Entry, FileState, Kind},
        sync::{FolderState, Phase},
    },
    data::SyncFolder,
    dialogs::{field, tree_line},
    disk::{FILTERS, in_all, passes},
    drop::Preview,
    files::Sort,
    libraries::{pick_folders, reason, warned},
    menus::{Act, MenuKind, command},
    screens::{header, note, screen},
    setup::folder_name,
    sidebar::{connector, nav_row},
    sync::{clock, day_and_time, size},
    ui::*,
};

/// Real files on their way from one folder to another.
#[derive(Clone)]
pub struct Carried {
    paths: Vec<PathBuf>,
    /// Whether the first one is a folder.
    folder: bool,
}

impl Carried {
    fn preview(&self, grabbed: Point<Pixels>, _: &mut Window, cx: &mut App) -> Entity<Preview> {
        let first = self.paths.first().map(|path| folder_name(path)).unwrap_or_default();
        Preview::of(first, self.paths.len(), self.folder, grabbed, cx)
    }
}

pub const SHOW: &str = if crate::MAC { "Show in Finder" } else { "Show in file manager" };

/// "Today, 14:20", or the day.
fn changed(at: Option<i64>, now: &Zoned) -> String {
    let Some(at) = at else { return String::new() };
    let day = clock(at, now);
    // Only today's has a time instead of a day.
    if day.contains(':') { day_and_time(at, now) } else { day }
}

/// How a library is doing.
fn library_state(state: Option<&FolderState>) -> Div {
    let Some(state) = state else { return div() };
    match state.changes.saturating_sub(state.stuck_changes) + state.to_download {
        _ if state.phase == Phase::Away => status("hard-drive", MUTE, "Not connected"),
        0 if state.phase == Phase::Looking => status("search", MUTE, "Checking"),
        0 if state.stuck > 0 => status("triangle-alert", WARN, "Needs you"),
        0 => status("circle-check", GREEN, "Synced"),
        n => status("refresh-cw", ACCENT_INK, format!("Syncing {}", crate::sync::files(n as usize))),
    }
}

/// A message in the middle of a page.
fn in_the_middle(glyph: &str, color: Color, title: impl Into<SharedString>, detail: &'static str, buttons: Vec<Stateful<Div>>) -> Div {
    col()
        .flex_1()
        .min_h_0()
        .items_center()
        .justify_center()
        .px_4()
        .child(icon(glyph, 20., color).mb(px(10.)))
        .child(name(title).line_height(px(18.)))
        .when(!detail.is_empty(), |d| d.child(note(detail).mt(px(4.))))
        .when(!buttons.is_empty(), |d| d.child(row().mt_4().gap_2().children(buttons)))
}

impl Renao {
    // ---- All files ----

    pub fn disk_libraries(&self, cx: &mut Context<Self>) -> AnyElement {
        let (narrow, now) = (self.narrow(), Zoned::now());
        let folders = &self.data.settings.folders;
        let widths: &[f32] = if narrow { &[170., 190.] } else { &[210., 170., 270.] };
        let rows = folders.iter().enumerate().map(|(i, folder)| {
            let at = folder.location();
            let totals = self.listing(&at).filter(|listing| listing.entries.is_ok()).map(|listing| listing.totals);
            let away = self.is_away(&at);
            let detail = match totals {
                _ if away => "Its drive isn't connected".to_string(),
                Some(totals) => in_all(totals.counts.files, totals.size),
                None => String::new(),
            };
            let latest = totals.filter(|_| !away).and_then(|totals| totals.changed);
            let mut cells = vec![
                // There's no room for the words below each other, and the status says it too.
                self.disk_cell(&folder.name, true, !away, if narrow && away { String::new() } else { detail }),
                library_state(self.disk_state(&at)).into_any_element(),
                note(changed(latest, &now)).into_any_element(),
                note(self.short_path(&at)).into_any_element(),
            ];
            if narrow {
                cells.remove(2);
            }
            let line = table_row(widths, self.disk_row_height(), cells).id(("library", i)).flex_none();
            self.leads_to(line, at, cx)
        });
        let rows: Vec<_> = rows.collect();
        let titles: &[&str] = if narrow { &["Name", "Status", "Folder"] } else { &["Name", "Status", "Latest change", "Folder"] };
        let here = (!folders.is_empty())
            .then(|| section("On this computer", 5.).flex_none().child(table(Some(table_head(widths, titles)), rows)));
        let elsewhere = self.disk_elsewhere(cx);
        let none = folders.is_empty() && elsewhere.is_none();
        let ready = self.libraries_known();
        let add = |id, icon, label, cx: &mut Context<Self>| {
            button(id, icon, label, Style::Solid).when(!ready, |d| d.opacity(0.5)).on_click(cx.listener(move |_, _, _, cx| {
                if ready {
                    Self::pick_new_folder(cx);
                }
            }))
        };
        let actions = row().when(!none, |d| d.child(add("add-folder", Some("plus"), "Add a folder", cx)));
        let about = note("Folders that stay the same on all your computers");
        let content = if none && self.libraries.list.is_some() {
            let choose = add("choose-folder", None, "Choose a folder", cx);
            let detail = "A library is a folder that stays the same on all your computers";
            in_the_middle("folder-plus", MUTE, "No libraries yet", detail, vec![choose]).into_any_element()
        } else {
            let page = page().gap(px(28.)).when(narrow, |d| d.px_4().py_3());
            page.children(here).children(elsewhere).into_any_element()
        };
        let head = header("All files", about, actions);
        screen(if narrow { head.pl_4() } else { head }, content)
    }

    /// A row that opens a library.
    fn leads_to(&self, line: Stateful<Div>, at: PathBuf, cx: &mut Context<Self>) -> Stateful<Div> {
        let menu = self.menu_on_click(MenuKind::DiskLibrary(at.clone()), cx);
        self.takes_real_files(line, at.clone(), cx)
            .cursor_pointer()
            .hover(|s| s.bg(rgb(SUB)))
            .on_mouse_down(MouseButton::Right, menu)
            .on_click(Self::on(cx, move |this| this.open_folder(at.clone())))
    }

    /// The libraries of the account that don't sync here.
    fn disk_elsewhere(&self, cx: &mut Context<Self>) -> Option<Div> {
        let title = "In your account, not on this computer";
        let line = || row().h(px(52.)).px(px(10.)).gap_3().flex_none().border_b_1().border_color(rgb(LINE));
        if self.libraries.list.is_none() && self.libraries.failed {
            let again = button("load-again", None, "Try again", Style::Outline).on_click(Self::on(cx, Self::load_libraries_again));
            let glyph = row().size(px(28.)).flex_none().justify_center().child(icon("triangle-alert", 16., WARN));
            let words = stack("Can't load your libraries", "The ones on this computer still open").flex_1();
            return Some(section(title, 5.).flex_none().child(line().child(glyph).child(words).child(again)));
        }
        let libraries = self.elsewhere();
        if libraries.is_empty() {
            return None;
        }
        let rows = libraries.into_iter().enumerate().map(|(i, library)| {
            let own = self.short_path(&self.libraries.made_in(&library.name));
            let about = match self.libraries.apart.get(&library.id) {
                Some(why) => warned(library.name.clone(), reason(why)),
                None => stack(library.name.clone(), format!("Goes in {own}")).flex_1(),
            };
            let into = library.clone();
            let choose = button(("choose-folder", i), None, "Choose a folder", Style::Outline).on_click(cx.listener(move |_, _, _, cx| {
                let library = into.clone();
                pick_folders(cx, |this, paths, cx| {
                    if let Some(path) = paths.into_iter().next() {
                        this.sync_in(library, path, cx);
                    }
                });
            }));
            let here = button(("sync-here", i), None, "Sync here", Style::Outline).on_click(cx.listener(move |this, _, _, cx| {
                this.sync_here(&library, cx);
                cx.notify();
            }));
            line().child(type_icon("", true, true, 28.)).child(about).child(row().flex_none().gap_2().child(choose).child(here))
        });
        Some(section(title, 5.).flex_none().child(col().children(rows.collect::<Vec<_>>())))
    }

    // ---- The sidebar ----

    /// The libraries on this computer, with the folders of those that are unfolded.
    pub fn disk_tree(&self, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let mut rows = Vec::new();
        // The file whose history shows counts as its folder.
        let open = match &self.screen {
            Screen::Folder(at) => Some(at.as_path()),
            Screen::Versions(file) => Path::new(file.as_ref()).parent(),
            _ => None,
        };
        let library = open.and_then(|at| self.disk_library(at)).map(SyncFolder::location);
        for (i, folder) in self.data.settings.folders.iter().enumerate() {
            let at = folder.location();
            let away = self.is_away(&at);
            let mut folders: Vec<&Entry> = self.entries(&at).iter().filter(|entry| entry.is_folder() && !away).collect();
            folders.sort_by_cached_key(|entry| entry.name.to_lowercase());
            let unfolded = self.disk.unfolded.contains(&at);
            let on = open == Some(&at);
            let (glyph, ink) = (if away { "hard-drive" } else { "folder" }, if away && !on { MUTE } else { INK });
            let fold = at.clone();
            let chevron = row()
                .id("unfold")
                .size(px(20.))
                .mr(px(-3.))
                .flex_none()
                .justify_center()
                .rounded(px(5.))
                .hover(|s| s.bg(rgb(HOVER)))
                .child(icon(if unfolded { "chevron-up" } else { "chevron-down" }, 14., MUTE))
                .aria_label("Show folders")
                .on_click(Self::on(cx, move |this| {
                    if !this.disk.unfolded.remove(&fold) {
                        this.disk.unfolded.insert(fold.clone());
                    }
                }));
            let to = at.clone();
            let menu = self.menu_on_click(MenuKind::DiskLibrary(at.clone()), cx);
            let line = self
                .takes_real_files(nav_row(SharedString::from(format!("disk {i}")), on), at.clone(), cx)
                .when(i > 0, |d| d.mt(px(2.)))
                .px(px(8.))
                .gap(px(10.))
                .font_weight(FontWeight::NORMAL)
                .text_color(rgb(ink))
                .child(icon(glyph, 16., ink))
                .child(div().flex_1().truncate().child(folder.name.clone()))
                .when(!folders.is_empty(), |d| d.child(chevron))
                .on_mouse_down(MouseButton::Right, menu)
                .on_click(Self::on(cx, move |this| this.open_folder(to.clone())));
            rows.push(line.into_any_element());
            let count = if unfolded { folders.len() } else { 0 };
            for (j, entry) in folders.into_iter().take(count).enumerate() {
                let inside = at.join(&entry.name);
                let on = library.as_ref() == Some(&at) && open.is_some_and(|open| open.starts_with(&inside));
                let (to, carried) = (inside.clone(), Carried { paths: vec![inside.clone()], folder: true });
                let id = SharedString::from(format!("disk {i} {}", entry.name));
                let line = self
                    .takes_real_files(nav_row(id, on), inside, cx)
                    .flex_1()
                    .min_w_0()
                    .px(px(8.))
                    .font_weight(FontWeight::NORMAL)
                    .text_color(rgb(if on { INK } else { MUTE }))
                    .child(div().truncate().child(entry.name.clone()))
                    .when(entry.here, |d| d.on_drag(carried, |carried, at, window, cx| carried.preview(at, window, cx)))
                    .on_click(Self::on(cx, move |this| this.open_folder(to.clone())));
                rows.push(row().h(px(28.)).flex_none().child(connector(28., 16., j + 1 == count)).child(line).into_any_element());
            }
        }
        rows
    }

    /// How much the libraries take on this computer, once that's known of all of them.
    pub fn used_here(&self) -> Option<String> {
        let folders = self.data.settings.folders.iter().map(SyncFolder::location).filter(|at| !self.is_away(at));
        let sizes: Option<Vec<u64>> = folders.map(|at| self.listing(&at).map(|listing| listing.totals.size)).collect();
        sizes.map(|sizes| match sizes.into_iter().sum() {
            0 => "0 GB".into(),
            all => size(all),
        })
    }

    /// Lets files be dropped on something that leads to a folder.
    fn takes_real_files(&self, line: Stateful<Div>, at: PathBuf, cx: &mut Context<Self>) -> Stateful<Div> {
        let over = self.disk.over.as_ref() == Some(&at) && cx.has_active_drag();
        let to = at.clone();
        line.when(over, |d| d.bg(rgb(TINT)).border_1().border_color(rgb(ACCENT)))
            .on_drag_move(cx.listener(move |this, e: &gpui::DragMoveEvent<Carried>, _, cx| {
                let inside = e.bounds.contains(&e.event.position);
                if inside != (this.disk.over.as_ref() == Some(&at)) {
                    this.disk.over = inside.then(|| at.clone());
                    cx.notify();
                }
            }))
            .on_drop(cx.listener(move |this, carried: &Carried, window, cx| {
                this.disk.over = None;
                this.move_on_disk(carried.paths.clone(), to.clone(), window.modifiers().alt, cx);
                cx.notify();
            }))
    }

    // ---- A folder ----

    fn show_button(&self, id: &'static str, at: &Path, style: Style, cx: &mut Context<Self>) -> Stateful<Div> {
        let glyph = (style == Style::Outline).then_some("folder");
        button(id, glyph, SHOW, style).on_click(Self::run(cx, Act::ShowSynced(at.into())))
    }

    /// The folders around this one, each a link. For a library it's where it is.
    fn disk_crumbs(&self, at: &Path, cx: &mut Context<Self>) -> Div {
        let way = self.way_to(at);
        let [parents @ .., _] = way.as_slice() else { return div() };
        if parents.is_empty() {
            return note(self.short_path(at));
        }
        let parents = parents.iter().enumerate().map(|(i, path)| {
            let link = note(folder_name(path)).id(("crumb", i)).cursor_pointer().hover(|s| s.text_color(rgb(INK)));
            let to = path.clone();
            let link = self.takes_real_files(link, path.clone(), cx).on_click(Self::on(cx, move |this| this.open_folder(to.clone())));
            row().min_w_0().when(i > 0, |d| d.child(note("/").px(px(5.)).flex_none())).child(link)
        });
        row().children(parents.collect::<Vec<_>>())
    }

    pub fn disk_folder(&self, at: &Path, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let narrow = self.narrow();
        let title = SharedString::from(folder_name(at));
        let below = self.disk_crumbs(at, cx);
        let plain = |content: Div, cx: &mut Context<Self>| {
            screen(self.browser_header(title.clone(), self.disk_crumbs(at, cx), row(), cx), content)
        };
        let listed = self.listing(at).map(|listing| &listing.entries);
        if self.is_away(at) || listed == Some(&Err(Error::NotNow)) {
            let library = self.disk_library(at).cloned();
            let find = button("find-library", None, "Find it", Style::Outline).on_click(cx.listener(move |this, _, _, cx| {
                if let Some(library) = &library {
                    this.find_folder(library.clone(), cx);
                }
            }));
            let detail = "Connect it to see the files. Syncing goes on by itself then.";
            return plain(in_the_middle("hard-drive", MUTE, "The drive with this library isn't connected", detail, vec![find]), cx);
        }
        let actions = |cx: &mut Context<Self>| {
            let new = button("new-folder", None, "New folder", Style::Ghost).on_click(Self::run(cx, Act::NewFolder));
            row().when(!narrow, |d| d.child(new)).child(self.show_button("show-folder", at, Style::Outline, cx))
        };
        let entries = match listed {
            Some(Ok(entries)) => entries,
            Some(Err(_)) => {
                let show = button("show-folder", None, SHOW, Style::Outline).on_click(Self::run(cx, Act::ShowSynced(at.into())));
                let again = button("list-again", None, "Try again", Style::Outline).on_click(Self::on(cx, Self::list_again));
                let detail = "Change who can open it in Finder, then try again";
                let detail = if crate::MAC { detail } else { "Change who can open it, then try again" };
                return plain(in_the_middle("triangle-alert", WARN, "Renao isn't allowed to open this folder", detail, vec![show, again]), cx);
            }
            None => {
                let opening = note(format!("Opening {title}"));
                let header = self.browser_header(title, below, actions(cx), cx);
                return screen(header, col().flex_1().items_center().justify_center().child(opening));
            }
        };

        let header = self.browser_header(title, below, actions(cx), cx);
        if entries.is_empty() && self.naming.is_none() {
            let show = self.show_button("show-empty", at, Style::Solid, cx);
            let new = button("new-in-empty", None, "New folder", Style::Outline).on_click(Self::run(cx, Act::NewFolder));
            let detail = if crate::MAC {
                "Put files in this folder in Finder, and they show up here"
            } else {
                "Put files in this folder, and they show up here"
            };
            let message = in_the_middle("folder", MUTE, "Nothing here yet", detail, vec![show, new]);
            return screen(header, message.on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Empty, cx)));
        }

        let view = self.picked("view", "List");
        let pad = if narrow { 16. } else { 24. };
        let none = self.shown_entries(at).len() == 0 && self.naming.is_none();
        let content = match view.as_ref() {
            "Columns" => self.disk_columns(at, window, cx),
            _ if none => div().px(px(pad)).child(note("No files here match")).into_any_element(),
            "Gallery" => div().size_full().px(px(pad)).child(self.disk_cards(at, cx)).into_any_element(),
            _ => self.disk_list(at, pad, window, cx),
        };
        let counts = FILTERS.map(|filter| (filter, Some(entries.iter().filter(|entry| passes(entry, filter)).count())));
        let toolbar = row()
            .flex_none()
            .justify_between()
            .gap_2()
            .px(px(pad))
            .pt(px(if narrow { 12. } else { 20. }))
            .pb(px(14.))
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .child(self.segments("on-disk", &counts, cx))
            .child(self.view_buttons(cx).flex_none());
        let chosen = self.chosen_entries();
        // In a small window the bar about the chosen files takes the footer's place.
        let bar = narrow && !chosen.is_empty();
        let page = col()
            .id("files")
            .flex_1()
            .min_w_0()
            .min_h_0()
            .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Empty, cx))
            .on_mouse_down(MouseButton::Left, cx.listener(|this, _: &MouseDownEvent, _, cx| {
                // A click beside the files lets go of them, and saves a new name.
                if this.naming.is_some() {
                    this.finish_naming_on_disk(cx);
                } else {
                    this.selected.clear();
                }
                cx.notify();
            }))
            .child(toolbar)
            .child(div().flex_1().min_h_0().child(content))
            .when(!bar || self.naming.is_some() || self.disk.over.is_some(), |d| d.child(self.disk_footer(at, chosen.len(), pad)));
        let content = if narrow {
            col().child(page).children(bar.then(|| self.disk_bar(at, &chosen, cx)))
        } else {
            row().items_stretch().child(page).children((!chosen.is_empty()).then(|| self.disk_panel(at, &chosen, window, cx)))
        };
        screen(header, content.flex_1().min_h_0())
    }

    fn disk_footer(&self, at: &Path, chosen: usize, pad: f32) -> Div {
        let shown = self.shown_entries(at).len();
        let items = if shown == 1 { "1 item".into() } else { format!("{shown} items") };
        let totals = self.listing(at).map(|listing| listing.totals).unwrap_or_default();
        let place = if self.disk_library(at).is_some_and(|library| library.location() == at) { "library" } else { "folder" };
        let (left, right) = match (&self.disk.over, self.naming.is_some()) {
            (Some(to), _) => {
                let hold = if crate::MAC { "Hold ⌥ to copy instead" } else { "Hold Alt to copy instead" };
                (format!("Drop to move into {}", folder_name(to)), hold.to_string())
            }
            (_, true) => ("Press Return to save the name, or Escape to cancel".into(), String::new()),
            _ => {
                let all = match totals.counts.files {
                    0 => format!("No files in this {place}"),
                    files => format!("{} in this {place}", in_all(files, totals.size)),
                };
                (if chosen == 0 { items } else { format!("{items}, {chosen} selected") }, all)
            }
        };
        self.footer_bar(left, right, pad)
    }

    /// How a file or folder is doing.
    fn disk_status(&self, at: &Path, entry: &Entry) -> Div {
        let percent = |done: u64, total: u64| (done as f64 / total.max(1) as f64 * 100.).min(100.) as u8;
        let moving = (!entry.is_folder()).then(|| self.transfer_of(&at.join(&entry.name))).flatten();
        match (entry.kind, moving) {
            (_, Some(t)) if t.down => status("arrow-down", ACCENT_INK, format!("Downloading {}%", percent(t.done, t.total))),
            (_, Some(t)) => status("refresh-cw", ACCENT_INK, format!("Uploading {}%", percent(t.done, t.total))),
            (Kind::File(FileState::Synced), _) => status("circle-check", GREEN, "Synced"),
            (Kind::File(FileState::ToUpload), _) => status("arrow-up", MUTE, "Waiting to upload"),
            (Kind::File(FileState::ToDownload), _) => status("cloud-download", MUTE, "Waiting to download"),
            (Kind::File(FileState::TwoEdits), _) => status("git-merge", WARN, "Two edits"),
            (Kind::File(FileState::Waits(_)), _) => status("triangle-alert", WARN, "Needs you"),
            // An empty folder doesn't sync, so it's on no other computer.
            (Kind::Folder(counts), _) if counts.files + counts.to_download == 0 => div(),
            (Kind::Folder(counts), _) => match (counts.to_upload.saturating_sub(counts.waiting), counts.to_download) {
                _ if counts.waiting > 0 => status("triangle-alert", WARN, format!("{} need{} you", counts.waiting, if counts.waiting == 1 { "s" } else { "" })),
                (0, 0) => status("circle-check", GREEN, "Synced"),
                (0, down) => status("arrow-down", ACCENT_INK, format!("{down} to download")),
                (up, _) => status("arrow-up", ACCENT_INK, format!("{up} to upload")),
            },
        }
    }

    fn disk_row_height(&self) -> f32 {
        if self.narrow() { 40. } else { ROW }
    }

    /// An icon and a name, with a detail below it, or next to it in a small window.
    fn disk_cell(&self, file: &str, folder: bool, here: bool, detail: String) -> AnyElement {
        let words = if self.narrow() {
            row().min_w_0().gap(px(10.)).child(name(file.to_string())).child(text(SMALL, MUTE, detail).flex_none())
        } else {
            stack(file.to_string(), detail)
        };
        row().gap_3().min_w_0().child(type_icon(file, folder, here, 28.)).child(words).into_any_element()
    }

    /// Selecting, opening, dragging and the menu, for a file in any view. Folders also take what's
    /// dropped on them.
    fn disk_handles(&self, line: Stateful<Div>, at: &Path, entry: &Entry, cx: &mut Context<Self>) -> Stateful<Div> {
        let (path, folder) = (at.join(&entry.name), entry.is_folder());
        let (clicked, in_columns) = (SharedString::from(entry.name.clone()), self.picked("view", "List") == "Columns");
        let paths = if self.open_path_now() == Some(at) && self.selected.contains(&clicked) {
            self.chosen_entries().iter().filter(|entry| entry.here).map(|entry| at.join(&entry.name)).collect()
        } else {
            vec![path.clone()]
        };
        let line = if folder { self.takes_real_files(line, path.clone(), cx) } else { line };
        let line = if entry.here {
            line.on_drag(Carried { paths, folder }, |carried, at, window, cx| carried.preview(at, window, cx))
        } else {
            line
        };
        let (pressed, left, right) = (clicked.clone(), at.to_path_buf(), at.to_path_buf());
        line.cursor_pointer()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_click(cx.listener(move |this, e: &ClickEvent, window, cx| {
                cx.stop_propagation();
                let (more, run) = (command(&e.modifiers()), e.modifiers().shift);
                if this.naming.is_some() {
                    this.finish_naming_on_disk(cx);
                }
                if folder && !more && !run && (in_columns || e.click_count() == 2) {
                    this.open_folder(path.clone());
                } else {
                    if this.open_path_now() != Some(&left) {
                        this.open_folder(left.clone());
                    }
                    let shown: Vec<_> = this.shown_entries(&left).map(|entry| entry.name.clone().into()).collect();
                    this.choose(clicked.clone(), more, run, &shown);
                    if e.click_count() == 2 {
                        this.act(Act::Open, window, cx);
                    }
                }
                cx.notify();
            }))
            .on_mouse_down(MouseButton::Right, cx.listener(move |this, e: &MouseDownEvent, _, cx| {
                cx.stop_propagation();
                if this.open_path_now() != Some(&right) {
                    this.open_folder(right.clone());
                }
                this.choose_for_menu(pressed.clone());
                this.open_menu_at(MenuKind::Files, e.position.x.into(), e.position.y.into());
                cx.notify();
            }))
    }

    fn names_a_folder(&self) -> bool {
        matches!(self.naming, Some(Naming::Folder { .. }))
    }

    /// Whether this one's name is being typed.
    fn renames(&self, at: &Path, entry: &Entry) -> bool {
        self.open_path_now() == Some(at) && matches!(&self.naming, Some(Naming::File(name)) if name.as_ref() == entry.name)
    }

    // ---- List ----

    fn disk_widths(&self) -> [f32; 2] {
        if self.narrow() { [180., 110.] } else { [220., 140.] }
    }

    fn disk_list(&self, at: &Path, pad: f32, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let mut title = |label: &'static str, sort: Sort| {
            let on = self.sort.0 == sort;
            let arrow = if self.sort.1 { "chevron-down" } else { "chevron-up" };
            row()
                .id(label)
                .gap_1()
                .cursor_pointer()
                .child(text(SMALL, if on { INK } else { MUTE }, label).font_weight(FontWeight::MEDIUM))
                .when(on, |d| d.child(icon(arrow, 12., MUTE)))
                .on_click(Self::on(cx, move |this| this.sort_by(sort)))
                .into_any_element()
        };
        let widths = self.disk_widths();
        let head = table_row(&widths, HEAD, vec![title("Name", Sort::Name), title("Status", Sort::Status), title("Changed", Sort::Changed)]);
        let naming = self.names_a_folder().then(|| {
            let cell = row().gap_3().child(type_icon("", true, true, 28.)).child(self.name_field(window, cx));
            let blank = || div().into_any_element();
            table_row(&widths, self.disk_row_height(), vec![cell.into_any_element(), blank(), blank()]).flex_none().bg(rgb(TINT))
        });
        let (folder, count) = (at.to_path_buf(), self.shown_entries(at).len());
        let rows = cx.processor(move |this, range: Range<usize>, window, cx| {
            let now = Zoned::now();
            let rows = this.shown_entries(&folder).enumerate().skip(range.start).take(range.len());
            rows.map(|(i, entry)| this.disk_row(&folder, i, entry, &now, window, cx)).collect::<Vec<_>>()
        });
        col()
            .size_full()
            .px(px(pad))
            .child(head.flex_none().on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation()))
            .children(naming)
            .child(uniform_list("list", count, rows).flex_1().min_h_0())
            .into_any_element()
    }

    fn disk_row(&self, at: &Path, i: usize, entry: &Entry, now: &Zoned, window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let on = self.selected.iter().any(|name| name.as_ref() == entry.name);
        let first = if self.renames(at, entry) {
            row().gap_3().child(type_icon(&entry.name, entry.is_folder(), entry.here, 28.)).child(self.name_field(window, cx)).into_any_element()
        } else {
            self.disk_cell(&entry.name, entry.is_folder(), entry.here, entry.about())
        };
        let line = table_row(&self.disk_widths(), self.disk_row_height(), vec![
            first,
            self.disk_status(at, entry).into_any_element(),
            note(changed(entry.changed, now)).into_any_element(),
        ]);
        let line = line.id(("file", i)).w_full().flex_none();
        let line = line.when(on, |d| d.bg(rgb(TINT))).when(!on, |d| d.hover(|s| s.bg(rgb(SUB))));
        self.disk_handles(line, at, entry, cx)
    }

    // ---- Columns ----

    fn disk_columns(&self, at: &Path, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let way = self.way_to(at);
        // The last three folders, with the open one as far left as it can be.
        let first = way.len().saturating_sub(3);
        let columns = (first..first + 3).map(|level| {
            let column = col().flex_1().min_w_0().h_full().pt(px(6.)).px_2();
            let column = column.when(level < first + 2, |d| d.border_r_1().border_color(rgb(LINE)));
            let Some(folder) = way.get(level).cloned() else { return column };
            let (count, next) = (self.shown_entries(&folder).len(), way.get(level + 1).cloned());
            let head = row()
                .h(px(28.))
                .px_2()
                .flex_none()
                .child(text(SMALL, MUTE, folder_name(&folder)).flex_1().font_weight(FontWeight::MEDIUM))
                .child(text(SMALL, MUTE, count.to_string()));
            let naming = (next.is_none() && self.names_a_folder()).then(|| {
                let field = self.name_field(window, cx).w_full().flex_1();
                row().h(px(30.)).px_2().gap_2().flex_none().child(type_icon("", true, true, 16.)).child(field)
            });
            let rows = cx.processor(move |this, range: Range<usize>, window, cx| {
                let rows = this.shown_entries(&folder).enumerate().skip(range.start).take(range.len());
                rows.map(|(i, entry)| {
                    let on_path = next.as_ref().is_some_and(|next| folder.join(&entry.name) == *next);
                    let on = next.is_none() && this.selected.iter().any(|name| name.as_ref() == entry.name);
                    let label = if this.renames(&folder, entry) {
                        this.name_field(window, cx).w_full().flex_1().into_any_element()
                    } else {
                        let weight = if on_path { FontWeight::MEDIUM } else { FontWeight::NORMAL };
                        div().flex_1().truncate().font_weight(weight).child(entry.name.clone()).into_any_element()
                    };
                    let line = row()
                        .id(("item", i))
                        .h(px(30.))
                        .px_2()
                        .gap_2()
                        .rounded(px(6.))
                        .when(on_path, |d| d.bg(rgb(SELECTED)))
                        .when(on, |d| d.bg(rgb(TINT)))
                        .when(!on && !on_path, |d| d.hover(|s| s.bg(rgb(HOVER))))
                        .child(type_icon(&entry.name, entry.is_folder(), entry.here, 16.))
                        .child(label)
                        .when(!entry.here, |d| d.child(icon("cloud", 14., MUTE)))
                        .when(entry.is_folder(), |d| d.child(icon("chevron-right", 14., MUTE)));
                    div().h(px(31.)).w_full().child(this.disk_handles(line, &folder, entry, cx))
                })
                .collect::<Vec<_>>()
            });
            column.child(head).children(naming).child(uniform_list(("column", level), count, rows).flex_1().min_h_0())
        });
        let columns: Vec<_> = columns.collect();
        row().size_full().items_stretch().border_t_1().border_color(rgb(LINE)).children(columns).into_any_element()
    }

    // ---- Cards ----

    fn disk_cards(&self, at: &Path, cx: &mut Context<Self>) -> AnyElement {
        const ACROSS: usize = 3;
        // A new folder gets its name in the first card.
        let new = usize::from(self.names_a_folder());
        let (folder, count) = (at.to_path_buf(), self.shown_entries(at).len() + new);
        let rows = cx.processor(move |this, range: Range<usize>, window, cx| {
            range.map(|line| {
                let cards = (line * ACROSS..(line + 1) * ACROSS).map(|i| {
                    let slot = div().flex_1().min_w_0();
                    if i < new {
                        let field = this.name_field(window, cx).w_full();
                        return slot.child(card().h(px(202.)).p_3().gap_3().child(type_icon("", true, true, 56.)).child(field));
                    }
                    let entry = this.shown_entries(&folder).nth(i - new);
                    slot.children(entry.map(|entry| this.disk_card(&folder, i, entry, window, cx)))
                });
                row().h(px(214.)).w_full().items_start().gap_3().children(cards.collect::<Vec<_>>())
            })
            .collect::<Vec<_>>()
        });
        uniform_list("cards", count.div_ceil(ACROSS), rows).size_full().into_any_element()
    }

    fn disk_card(&self, at: &Path, i: usize, entry: &Entry, window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let on = self.selected.iter().any(|name| name.as_ref() == entry.name);
        let label = if self.renames(at, entry) { self.name_field(window, cx).w_full() } else { name(entry.name.clone()) };
        let picture = row()
            .relative()
            .h(px(142.))
            .flex_none()
            .justify_center()
            .overflow_hidden()
            .rounded_t(px(9.))
            .border_b_1()
            .border_color(rgb(LINE))
            .bg(rgb(if on { TINT } else { SUB }))
            // Hatched when the file isn't on this computer.
            .when(!entry.here, |d| d.child(hatch(LINE).absolute().inset_0().rounded_t(px(9.))))
            .child(type_icon(&entry.name, entry.is_folder(), entry.here, 56.));
        let words = col()
            .px_3()
            .pt(px(9.))
            .gap(px(3.))
            .child(row().gap_2().child(type_icon(&entry.name, entry.is_folder(), entry.here, 16.)).child(label.flex_1()))
            .child(self.disk_status(at, entry));
        let card = card().id(("card", i)).h(px(202.)).border_color(rgb(if on { ACCENT } else { LINE })).child(picture).child(words);
        self.disk_handles(card, at, entry, cx)
    }

    // ---- The selection ----

    fn disk_act(&self, id: &'static str, glyph: &'static str, label: &'static str, act: Act, cx: &mut Context<Self>) -> Stateful<Div> {
        button(id, Some(glyph), label, Style::Outline).on_click(Self::run(cx, act))
    }

    fn disk_title(chosen: &[&Entry]) -> (SharedString, String) {
        match chosen {
            [one] => (one.name.clone().into(), one.about()),
            several => (format!("{} files", several.len()).into(), size(several.iter().map(|entry| entry.size).sum())),
        }
    }

    /// The selection in a narrow window, below the list.
    fn disk_bar(&self, at: &Path, chosen: &[&Entry], cx: &mut Context<Self>) -> Div {
        let (title, detail) = Self::disk_title(chosen);
        let actions = match chosen {
            [one] => row()
                .child(self.disk_act("open-file", "folder-open", "Open", Act::Open, cx))
                .child(self.disk_act("show-file", "folder", SHOW, Act::ShowSynced(at.join(&one.name)), cx))
                .when(!one.is_folder(), |d| d.child(self.disk_act("versions", "history", "Versions", Act::Versions, cx))),
            _ => row()
                .child(self.disk_act("move-files", "folder-input", "Move to…", Act::Move, cx))
                .child(self.disk_act("delete-files", "trash-2", "Delete", Act::Delete, cx)),
        };
        let bar = row().h(px(52.)).flex_none().px_4().gap_4().border_t_1().border_color(rgb(LINE));
        bar.child(stack(title, detail).flex_1()).child(actions.flex_none().gap_2())
    }

    fn disk_panel(&self, at: &Path, chosen: &[&Entry], window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let panel = col()
            .id("side-panel")
            .w(px(292.))
            .flex_none()
            .overflow_y_scroll()
            .p(px(20.))
            .gap(px(20.))
            .border_l_1()
            .border_color(rgb(LINE))
            // A click beside the name field saves the name, as it does in the list.
            .on_mouse_down(MouseButton::Left, cx.listener(|this, _: &MouseDownEvent, _, cx| {
                if this.naming.is_some() {
                    this.finish_naming_on_disk(cx);
                    cx.notify();
                }
            }));
        let (title, about) = Self::disk_title(chosen);
        let places = self.disk_places(at, chosen);
        let [one] = chosen else {
            let list = chosen.iter().take(6).map(|entry| {
                row()
                    .h(px(28.))
                    .gap(px(10.))
                    .child(type_icon(&entry.name, entry.is_folder(), entry.here, 16.))
                    .child(div().flex_1().truncate().child(entry.name.clone()))
                    .child(note(size(entry.size)).flex_none())
            });
            let more = chosen.len().saturating_sub(6);
            return panel
                .child(col().flex_none().child(heading(title)).child(note(about)))
                .child(col().flex_none().children(list).when(more > 0, |d| d.child(note(format!("and {more} more")).pt_1())))
                .child(places)
                .child(
                    col()
                        .flex_none()
                        .gap_2()
                        .child(self.disk_act("move-files", "folder-input", "Move to…", Act::Move, cx))
                        .child(self.disk_act("delete-files", "trash-2", "Delete", Act::Delete, cx)),
                );
        };
        let detail = |label: &'static str, value: String| {
            row().h(px(24.)).child(note(label).w(px(92.)).flex_none()).child(text(NOTE, INK, value).min_w_0())
        };
        let details = col()
            .gap(px(5.))
            .child(detail("Where", self.way_in_words(at)))
            .child(detail("Changed", changed(one.changed, &Zoned::now())));
        let buttons = col()
            .flex_none()
            .gap_2()
            .child(self.disk_act("open-file", "folder-open", "Open", Act::Open, cx))
            .child(self.disk_act("show-file", "folder", SHOW, Act::ShowSynced(at.join(&one.name)), cx))
            .when(!one.is_folder(), |d| d.child(self.disk_act("versions", "history", "Version history", Act::Versions, cx)));
        let words = col().flex_1().min_w_0().child(self.panel_name(&title, window, cx)).child(note(about));
        panel
            .child(row().flex_none().gap_3().child(type_icon(&one.name, one.is_folder(), true, 28.)).child(words))
            .child(section("Details", 8.).flex_none().child(details))
            .child(places)
            .child(buttons)
    }

    /// Where the selected files are as they should be.
    fn disk_places(&self, at: &Path, chosen: &[&Entry]) -> Div {
        let all = chosen.len();
        let (here, cloud) = match chosen {
            [one] => {
                let moving = self.transfer_of(&at.join(&one.name));
                let percent = moving.map(|t| (t.down, (t.done as f64 / t.total.max(1) as f64 * 100.).min(100.) as u8));
                let here = match (one.to_come(), percent) {
                    (_, Some((true, percent))) => format!("Downloading, {percent}%"),
                    (0, _) => "Up to date".into(),
                    (n, _) if one.is_folder() => format!("{n} to download"),
                    _ => "Not here yet".into(),
                };
                let cloud = match (one.unsent(), percent) {
                    (_, Some((false, percent))) => format!("Uploading, {percent}%"),
                    (0, _) => "Backed up".into(),
                    (n, _) if one.is_folder() => format!("{n} to upload"),
                    _ => "Not backed up".into(),
                };
                (here, cloud)
            }
            several => {
                let here = several.iter().filter(|entry| entry.to_come() == 0).count();
                let cloud = several.iter().filter(|entry| entry.unsent() == 0).count();
                (format!("{here} of {all} files"), format!("{cloud} of {all} files"))
            }
        };
        let place = |i: usize, glyph, title: &'static str, detail: String| {
            card_row(i, ROW).px(px(14.)).gap_3().child(icon(glyph, 16., MUTE)).child(stack(title, detail).flex_1())
        };
        let places = card().rounded(px(12.)).child(place(0, "laptop", "This computer", here)).child(place(1, "cloud", "Cloud", cloud));
        section("Available on", 8.).flex_none().child(places)
    }

    // ---- Moving ----

    pub fn move_on_disk_dialog(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let Some(from) = self.open_path_now().map(Path::to_path_buf) else { return div() };
        let wanted = self.typed("find-folder").to_lowercase();
        let chosen: Vec<PathBuf> = self.chosen_entries().iter().map(|entry| from.join(&entry.name)).collect();
        let mut rows = Vec::new();
        for folder in self.data.settings.folders.iter().filter(|folder| !self.is_away(&folder.location())) {
            self.disk_branch(&folder.location(), 0, &wanted, &chosen, &mut rows, cx);
        }
        let what = match chosen.as_slice() {
            [one] => folder_name(one),
            several => format!("{} files", several.len()),
        };
        let nothing = rows.is_empty().then(|| note("No folder has that name").px_4().py_3());
        let tree = card().flex_none().py_1().children(rows).children(nothing);
        let find = field(36.).gap(px(10.)).child(icon("search", 16., MUTE)).child(self.input("find-folder", "Find a folder", window, cx));
        let body = col().child(find).child(tree);
        let (ready, to, paths) = (self.disk.to != from, self.disk.to.clone(), chosen);
        let go = button("move-here", None, "Move here", Style::Solid).when(!ready, |d| d.opacity(0.5)).on_click(cx.listener(move |this, _, _, cx| {
            if ready {
                this.dialog = None;
                this.move_on_disk(paths.clone(), to.clone(), false, cx);
                cx.notify();
            }
        }));
        let new = button("move-new", Some("folder-plus"), "New folder", Style::Ghost).on_click(cx.listener(|this, _, _, cx| {
            this.make_folder_to_move_to(cx);
            cx.notify();
        }));
        let detail = format!("From {}", folder_name(&from));
        self.dialog_frame(480., "folder-input", format!("Move {what}"), detail, body, Some(new), vec![self.cancel(cx), go], cx)
    }

    /// A folder to choose from, and those in it if it's unfolded or if one of them has the wanted name.
    fn disk_branch(&self, at: &Path, depth: usize, wanted: &str, chosen: &[PathBuf], out: &mut Vec<AnyElement>, cx: &mut Context<Self>) {
        // A folder can't move into itself.
        if chosen.iter().any(|path| path == at) {
            return;
        }
        let title = folder_name(at);
        let mut folders: Vec<&Entry> = self.entries(at).iter().filter(|entry| entry.is_folder() && entry.here).collect();
        folders.sort_by_cached_key(|entry| entry.name.to_lowercase());
        let leaf = self.listing(at).is_some() && folders.is_empty();
        let open = !wanted.is_empty() || self.disk.to.starts_with(at);
        let mut inner = Vec::new();
        if open {
            folders.iter().for_each(|entry| self.disk_branch(&at.join(&entry.name), depth + 1, wanted, chosen, &mut inner, cx));
        }
        if !title.to_lowercase().contains(wanted) && inner.is_empty() {
            return;
        }
        let on = self.disk.to == at;
        let about = match self.open_path_now() == Some(at) {
            true => "They're here now".to_string(),
            false => match at.parent().map(|parent| self.entries(parent)).unwrap_or_default().iter().find(|entry| entry.name == title) {
                Some(Entry { kind: Kind::Folder(counts), .. }) => crate::sync::files(counts.files as usize),
                _ => self.listing(at).map(|listing| crate::sync::files(listing.totals.counts.files as usize)).unwrap_or_default(),
            },
        };
        let ink = if on && self.open_path_now() != Some(at) { ACCENT_INK } else { MUTE };
        let to = at.to_path_buf();
        let line = tree_line(format!("tree {}", at.display()), depth, open, leaf, on, title, text(SMALL, ink, about));
        out.push(line.on_click(Self::on(cx, move |this| this.disk.to = to.clone())).into_any_element());
        out.extend(inner);
    }
}
