//! Dragging: files inside the window, and files from other apps.

use std::time::Duration;

use gpui::{
    App, Context, DragMoveEvent, Entity, ExternalPaths, FontWeight, Pixels, Point, SharedString, Stateful, Task,
    Window, div, prelude::*, px, relative,
};

use crate::{
    Renao, Screen,
    data::{Adding, size_label},
    dialogs::Dialog,
    files::Folder,
    screens::note,
    ui::*,
};

/// Files on their way from one folder to another.
#[derive(Clone)]
pub struct Dragged {
    pub from: Folder,
    pub names: Vec<SharedString>,
    /// Whether the first one is a folder.
    pub folder: bool,
}

/// What hangs on the pointer while files are dragged.
pub struct Preview {
    first: SharedString,
    count: usize,
    /// Whether the first one is a folder.
    folder: bool,
    /// From the corner of the row to where it was grabbed.
    grabbed: Point<Pixels>,
}

impl Preview {
    pub fn new(dragged: &Dragged, grabbed: Point<Pixels>, _: &mut Window, cx: &mut App) -> Entity<Self> {
        let first = dragged.names.first().cloned().unwrap_or_default();
        Self::of(first, dragged.names.len(), dragged.folder, grabbed, cx)
    }

    pub fn of(first: impl Into<SharedString>, count: usize, folder: bool, grabbed: Point<Pixels>, cx: &mut App) -> Entity<Self> {
        let first = first.into();
        cx.new(|_| Self { first, count, folder, grabbed })
    }
}

impl Render for Preview {
    fn render(&mut self, _: &mut Window, _: &mut Context<Self>) -> impl IntoElement {
        let (first, count) = (self.first.clone(), self.count);
        div().pl(self.grabbed.x + px(12.)).pt(self.grabbed.y + px(14.)).child(
            row()
                .h(px(40.))
                .pl(px(6.))
                .pr(px(10.))
                .gap(px(10.))
                .rounded(px(9.))
                .border_1()
                .border_color(rgb(ACCENT))
                .bg(rgb(HOVER))
                .shadow(shadow(8., 24., 0.35))
                .font_family("Inter")
                .child(type_icon(&first, self.folder, true, 28.))
                .child(name(first))
                .when(count > 1, |d| d.child(pill(count))),
        )
    }
}

fn pill(count: usize) -> gpui::Div {
    row()
        .h(px(20.))
        .px(px(7.))
        .rounded_full()
        .bg(rgb(ACCENT))
        .text_size(px(SMALL))
        .text_color(rgb(0xffffff))
        .font_weight(FontWeight::SEMIBOLD)
        .child(count.to_string())
}

/// Files from another app, held over the window.
pub struct Dropping {
    pub items: Vec<Adding>,
    /// The zone they're over.
    pub over: Option<Zone>,
    /// The library whose folders are showing, after a pause over it.
    pub inside: Option<(usize, usize)>,
    pause: Option<Task<()>>,
}

#[derive(Clone, Debug, PartialEq)]
pub enum Zone {
    Into(Folder),
    CloudOnly(Folder),
    NewLibrary,
}

/// How long to hold still over a library before its folders show.
const PAUSE: Duration = Duration::from_millis(800);

impl Renao {
    /// Another app's files moved over the window.
    pub fn files_over_window(&mut self, e: &DragMoveEvent<ExternalPaths>, _: &mut Window, cx: &mut Context<Self>) {
        // Files can't be added to real libraries here yet, only in the Finder.
        let real = self.is_real() && matches!(self.screen, Screen::AllFiles | Screen::Folder(_));
        if real || self.dropping.is_some() || self.dialog.is_some() || !self.in_app() {
            return;
        }
        let items = dropped(e.drag(cx).paths());
        self.dropping = Some(Dropping { items, over: None, inside: None, pause: None });
        cx.notify();
    }

    fn over_zone(&mut self, zone: &Zone, inside: bool, cx: &mut Context<Self>) {
        let Some(dropping) = &mut self.dropping else { return };
        if inside == (dropping.over.as_ref() == Some(zone)) {
            return;
        }
        dropping.over = inside.then(|| zone.clone());
        dropping.pause = match zone {
            Zone::Into((library, path)) if inside && path.is_empty() && dropping.inside.is_none() => {
                let library = *library;
                Some(cx.spawn(async move |this, cx| {
                    cx.background_executor().timer(PAUSE).await;
                    let _ = this.update(cx, |this, cx| {
                        let has_folders = this.library_at(library).files.iter().any(|f| f.folder);
                        if let Some(dropping) = this.dropping.as_mut().filter(|_| has_folders) {
                            dropping.inside = Some(library);
                            cx.notify();
                        }
                    });
                }))
            }
            _ => None,
        };
        cx.notify();
    }

    fn drop_on(&mut self, zone: &Zone, paths: &ExternalPaths) {
        self.dropping = None;
        self.adding = dropped(paths.paths());
        let (to, keep) = match zone {
            Zone::Into(folder) => (folder.clone(), true),
            Zone::CloudOnly(folder) => (folder.clone(), false),
            Zone::NewLibrary => {
                self.open(Dialog::NewLibrary);
                return;
            }
        };
        self.adding_to = to;
        self.ticks = vec![keep];
        self.add_files();
    }

    fn zone(&self, id: usize, zone: Zone, icon_name: &str, title: String, detail: String, cx: &mut Context<Self>) -> Stateful<gpui::Div> {
        let over = self.dropping.as_ref().is_some_and(|d| d.over.as_ref() == Some(&zone));
        let (moved, dropped) = (zone.clone(), zone);
        let label = col()
            .relative()
            .items_center()
            .gap(px(4.))
            .px(px(18.))
            .py(px(14.))
            .rounded(px(10.))
            .when(!over, |d| d.bg(rgb(PANEL)))
            .child(icon(icon_name, 20., if over { ACCENT_INK } else { MUTE }).mb(px(6.)))
            .child(name(title))
            .child(text(NOTE, if over { ACCENT_INK } else { MUTE }, detail));
        landing_zone(over)
            .id(("zone", id))
            .h_full()
            .child(label)
            .on_drag_move(cx.listener(move |this, e: &DragMoveEvent<ExternalPaths>, _, cx| {
                this.over_zone(&moved, e.bounds.contains(&e.event.position), cx);
            }))
            .on_drop(cx.listener(move |this, paths: &ExternalPaths, _, cx| {
                this.drop_on(&dropped, paths);
                cx.notify();
            }))
    }

    /// Covers the page with places to drop on, while files are held over it.
    pub fn landing_zones(&self, cx: &mut Context<Self>) -> Option<gpui::Div> {
        let dropping = self.dropping.as_ref()?;
        let pad = if self.narrow() { 16. } else { 20. };
        let cover = col().absolute().inset_0().top(px(56.)).occlude().rounded_b(px(9.)).bg(rgb(PANEL)).p(px(pad)).gap(px(14.));
        let hint = |label: String| row().justify_between().gap_4().child(note(label)).child(note("Esc to cancel").flex_none());

        if self.screen == Screen::Library {
            let to = self.folder();
            let place = self.folder_name(&to);
            let add = self.zone(0, Zone::Into(to.clone()), "laptop", format!("Add to {place}"), "On this computer and in the cloud".into(), cx);
            let cloud = self.zone(1, Zone::CloudOnly(to), "cloud", "Cloud only".into(), "Takes no space here".into(), cx);
            let who = match self.shared_names(self.library) {
                Some(who) => format!("{who} can open {place}, so they'll see these files"),
                None => format!("Only you can open {place}"),
            };
            let zones = row().flex_1().min_h_0().gap_4().child(add.flex_1()).child(cloud.w(relative(0.33)));
            return Some(cover.child(zones).child(hint(who)));
        }

        let mut zones: Vec<(Zone, &str, String, String)> = Vec::new();
        match dropping.inside {
            Some(at) => {
                let library = self.library_at(at);
                let top = (at, Vec::new());
                zones.push((Zone::Into(top), "folder-open", library.name.to_string(), "Outside its folders".into()));
                for folder in library.files.iter().filter(|f| f.folder).take(5) {
                    let to = (at, vec![folder.name.clone()]);
                    zones.push((Zone::Into(to), "folder", folder.name.to_string(), folder.size.to_string()));
                }
            }
            None => {
                for at in self.libraries().take(5) {
                    let who = self.shared_names(at).map_or("Only you".into(), |who| format!("Shared with {who}"));
                    zones.push((Zone::Into((at, Vec::new())), "folder", self.library_at(at).name.to_string(), who));
                }
                zones.push((Zone::NewLibrary, "folder-plus", "New library".into(), "Made from what you drop".into()));
            }
        }
        let title = match dropping.inside {
            Some(at) => format!("Drop on a folder in {}", self.library_at(at).name),
            None => "Drop on a library".into(),
        };
        let count = zones.len();
        let tiles: Vec<_> = zones
            .into_iter()
            .enumerate()
            .map(|(i, (zone, icon, title, detail))| self.zone(i, zone, icon, title, detail, cx))
            .collect();
        let head = row().justify_between().child(heading(title)).child(note(adding_summary(&dropping.items)));
        let grid = div().grid().grid_cols(count.min(3) as u16).gap_4().flex_1().min_h_0().children(tiles);
        let help = if dropping.inside.is_some() { "They sync as soon as you let go" } else { "Hold still over a library to open its folders" };
        Some(cover.child(head).child(grid).child(hint(help.into())))
    }
}

/// A dashed, hatched area that takes files, or a tinted one while they're over it.
pub fn landing_zone(over: bool) -> gpui::Div {
    let zone = row().relative().justify_center().rounded(px(10.)).overflow_hidden();
    if over {
        zone.border_2().border_color(rgb(ACCENT)).bg(rgb(TINT))
    } else {
        zone.border_1()
            .border_dashed()
            .border_color(rgb(LINE2))
            .child(hatch(LINE).absolute().inset_0().rounded(px(9.)))
    }
}

/// "4 items, 329 MB"
pub fn adding_summary(items: &[Adding]) -> String {
    let size: f64 = items.iter().map(|a| crate::data::megabytes(&a.detail)).sum();
    let count = if items.len() == 1 { "1 item".into() } else { format!("{} items", items.len()) };
    if size > 0. { format!("{count}, {}", size_label(size)) } else { count }
}

/// Reads the names and sizes of dropped files. Folders aren't looked into.
pub fn dropped(paths: &[std::path::PathBuf]) -> Vec<Adding> {
    let item = |path: &std::path::PathBuf| {
        let info = std::fs::metadata(path).ok();
        let folder = info.as_ref().is_some_and(|i| i.is_dir());
        let size = info.map_or(0., |i| i.len() as f64 / 1e6);
        Adding {
            name: path.file_name().unwrap_or_default().to_string_lossy().into_owned().into(),
            folder,
            detail: if folder { "Folder".into() } else { size_label(size).into() },
        }
    };
    paths.iter().map(item).collect()
}
