mod blocks;
mod browser;
mod command;
mod daemon;
mod data;
mod devices;
mod dialogs;
mod disk;
mod disk_browser;
mod drop;
mod files;
mod fixes;
mod history;
mod home;
mod labels;
mod libraries;
mod menus;
mod notes;
mod people;
mod picture;
mod screens;
mod settings;
mod sidebar;
mod setup;
mod sign_in;
mod sync;
#[cfg(all(test, target_os = "macos"))]
mod tests;
mod theme;
mod together;
mod ui;

use std::{borrow::Cow, cell::Cell, collections::HashMap, rc::Rc, time::Duration};

use blocks::Writing;
use command::Command;
use daemon::Daemon;
use data::{Adding, Data};
use dialogs::Dialog;
use disk::{Back, Disk};
use drop::Dropping;
use files::{Folder, Sort};
use gpui::{
    AnyElement, App, AssetSource, Bounds, ClickEvent, Context, Div, FocusHandle, KeyBinding,
    KeyDownEvent, MouseButton, Pixels, Point, SharedString, Size, Stateful, Task, TitlebarOptions, Window,
    WindowAppearance, WindowBounds, WindowOptions, actions, anchored, deferred, div, point, prelude::*, px,
    size,
};
use menus::{Act, Menu};
use setup::Setup;
use sign_in::SignIn;
use sync::News;
use ui::*;

actions!(renao, [Find, ToggleSidebar, Dismiss, OpenSettings, Quit]);

const MAC: bool = cfg!(target_os = "macos");

const TITLE_BAR: f32 = 44.;
const SIDEBAR: f32 = 240.;
const RAIL: f32 = 52.;
/// Below this window width the sidebar turns into a rail of icons.
const RAIL_BELOW: f32 = 1100.;

struct Assets;

macro_rules! embed {
    ($path:expr, $folder:literal, $end:literal, $($name:literal)*) => {
        match $path {
            $(concat!($folder, "/", $name, $end) => {
                Some(include_bytes!(concat!("../assets/", $folder, "/", $name, $end)).as_slice())
            })*
            _ => None,
        }
    };
}

impl AssetSource for Assets {
    fn load(&self, path: &str) -> gpui::Result<Option<Cow<'static, [u8]>>> {
        let icons = embed!(path, "icons", ".svg",
            "arrow-down" "arrow-down-up" "arrow-left" "arrow-right" "arrow-up" "bold" "calendar"
            "check" "chevron-down" "chevron-right" "chevron-up" "chevrons-up-down" "circle-check"
            "circle-dot" "clock" "cloud" "cloud-download" "cloud-off" "columns-3" "copy" "ellipsis"
            "external-link" "eye" "file" "file-image" "file-spreadsheet" "folder" "folder-input"
            "folder-open" "folder-plus" "footprints" "git-merge" "github" "google" "grip-vertical"
            "hard-drive" "heading-1" "heading-2" "history" "house" "image" "info" "italic" "kanban" "laptop" "layout-grid"
            "lightbulb" "link" "list" "list-checks" "list-filter" "log-out" "logo" "map-pin"
            "message-circle" "monitor" "monitor-smartphone" "moon" "mouse-pointer-2"
            "notebook-text" "palette" "panel-left" "paperclip" "pen-line" "pencil" "plus" "pointer"
            "quote" "refresh-cw" "ruler" "search" "settings" "share" "smartphone" "sprout" "star"
            "star-filled" "sun" "table" "tag" "text" "trash-2" "triangle-alert" "type" "underline"
            "undo-2" "upload" "user" "user-plus" "users" "x");
        let types = embed!(path, "types", ".svg",
            "dwg-small" "dwg-medium" "dwg-large" "skp-small" "skp-medium" "skp-large" "pdf-small"
            "pdf-medium" "pdf-large" "docx-small" "docx-medium" "docx-large" "xlsx-small"
            "xlsx-medium" "xlsx-large" "pptx-small" "pptx-medium" "pptx-large" "psd-small"
            "psd-medium" "psd-large" "jpg-small" "jpg-medium" "jpg-large" "mp4-small" "mp4-medium"
            "mp4-large" "zip-small" "zip-medium" "zip-large" "file-small" "file-medium" "file-large"
            "folder-small" "folder-medium" "folder-large");
        let pictures = embed!(path, "pictures", ".png",
            "autumn" "avenue" "bench" "brick" "document" "drawing" "drawings-stack" "grasses"
            "invoice" "paving" "photos-stack" "pond" "sketch" "spreadsheet" "steps");
        let people = embed!(path, "people", ".png", "dana" "lena" "marcus" "priya" "sam" "tom");
        let plans = embed!(path, "plans", ".svg", "planting-plan-v7");
        let covers = embed!(path, "covers", ".png", "avenue" "grasses" "steps");
        Ok(icons.or(types).or(pictures).or(covers).or(people).or(plans).map(Cow::Borrowed))
    }

    fn list(&self, _: &str) -> gpui::Result<Vec<SharedString>> {
        Ok(Vec::new())
    }
}

#[derive(Clone, Debug, PartialEq)]
enum Screen {
    Home,
    AllFiles,
    /// A real folder, by its path. `Library` is one of the sample's.
    Folder(std::path::PathBuf),
    Library,
    History,
    Versions(SharedString),
    /// The notes, before any are written. Otherwise the last one opens.
    Notes,
    Note(SharedString),
    /// A file that several people are in.
    Together(SharedString),
    Syncing,
    Favourites,
    Labels,
    /// The files with one label.
    Label(SharedString),
    Team,
    Devices,
    Deleted,
    Search,
    Ask,
    SignIn,
    /// The steps after the first sign-in.
    Setup,
}

struct Input {
    focus: FocusHandle,
    text: String,
    /// The whole text is selected, so typing replaces it.
    all: bool,
}

/// Every text field, by id.
const INPUTS: [&str; 21] = [
    "search", "ask", "invite", "share", "command", "naming", "library", "label", "rule", "email", "find-folder",
    "theme", "background", "text", "accent", "write", "reply", "find-card",
    "your-name", "new-name", "version-name",
];

/// What the open name field is for.
#[derive(Clone, PartialEq)]
enum Naming {
    Folder { with_chosen: bool },
    File(SharedString),
    /// The selected file, in the panel beside the list.
    Details(SharedString),
    Library((usize, usize)),
    Device(usize),
}

/// A place to go back to.
#[derive(Clone, PartialEq)]
struct Spot {
    screen: Screen,
    folder: Folder,
}

/// The parts of the sample data that "Undo" brings back.
#[derive(Default)]
struct Snapshot {
    files: Option<Vec<data::Group>>,
    deleted: Option<Vec<data::Deleted>>,
    notes: Option<Vec<data::Note>>,
    papers: Option<Vec<data::Paper>>,
    devices: Option<Vec<data::Device>>,
    labels: Option<(Vec<data::Label>, Vec<data::Rule>, Vec<data::Suggestion>)>,
}

/// What the message at the bottom can undo.
enum Undo {
    Sample(Snapshot),
    Files(Back),
}

impl From<Snapshot> for Undo {
    fn from(before: Snapshot) -> Self {
        Self::Sample(before)
    }
}

impl From<Back> for Undo {
    fn from(back: Back) -> Self {
        Self::Files(back)
    }
}

/// A message at the bottom of the window, for a few seconds.
struct Toast {
    icon: &'static str,
    title: SharedString,
    detail: SharedString,
    undo: Option<Undo>,
    timer: Option<Task<()>>,
}

const TOAST: Duration = Duration::from_secs(8);

impl Toast {
    fn new(icon: &'static str, title: impl Into<SharedString>, detail: impl Into<SharedString>) -> Self {
        Self { icon, title: title.into(), detail: detail.into(), undo: None, timer: None }
    }

    fn with_undo(mut self, undo: impl Into<Undo>) -> Self {
        self.undo = Some(undo.into());
        self
    }
}

struct Renao {
    data: Data,
    sign_in: SignIn,
    /// What the daemon said about syncing last. `data` has it in words.
    news: News,
    page: history::Page,
    libraries: libraries::Libraries,
    disk: Disk,
    /// The file with two edits that the user chooses for.
    edits: Option<fixes::Edits>,
    /// Why a file can't have the name that was typed.
    name_problem: Option<SharedString>,
    /// What was given to other apps, which there aren't in tests.
    #[cfg(test)]
    opened: Vec<std::path::PathBuf>,
    setup: Setup,
    screen: Screen,
    /// Where the back and forward buttons lead.
    back: Vec<Spot>,
    forward: Vec<Spot>,
    /// The open library, as (group, library) indexes, and the folders below it.
    library: (usize, usize),
    path: Vec<SharedString>,
    /// Names of the selected files in the open folder, or in Recently deleted.
    selected: Vec<SharedString>,
    /// What to sort by, and whether it's turned around.
    sort: (Sort, bool),
    naming: Option<Naming>,
    /// The page that was open last, and the one open next to it.
    last_note: Option<SharedString>,
    beside: Option<SharedString>,
    /// Where the user is writing, and what the text was before.
    writing: Option<Writing>,
    undos: Vec<blocks::Before>,
    /// The line being written in, as it was last drawn.
    caret: blocks::Caret,
    /// The comment or mark that's in use, by its place on the page.
    thread: usize,
    /// Which of its answers is being changed.
    changing: Option<usize>,
    /// A mark that's being drawn, and where the drawing is in the window.
    sketch: Option<data::Mark>,
    plan: Rc<Cell<Point<Pixels>>>,
    zoom: f32,
    /// Whoever the user goes along with.
    following: Option<SharedString>,
    /// The user would rather not be seen.
    away: bool,
    /// The device that's selected.
    device: usize,
    /// Libraries whose folders show in the sidebar.
    unfolded: Vec<(usize, usize)>,
    /// Selected version in a file's history, and history day.
    version: usize,
    day: Option<u32>,
    /// Hides what happened while the user was away.
    seen: bool,
    dialog: Option<Dialog>,
    /// The picked option and the ticked boxes of the open dialog.
    choice: usize,
    ticks: Vec<bool>,
    adding: Vec<Adding>,
    adding_to: Folder,
    invitees: Vec<SharedString>,
    menu: Option<Menu>,
    command: Option<Command>,
    toast: Option<Toast>,
    /// Files held over the window from another app.
    dropping: Option<Dropping>,
    /// The folder that files are being dragged over.
    over: Option<Folder>,
    /// Current choice of each dropdown and segmented control, by id.
    picks: HashMap<SharedString, SharedString>,
    open_menu: Option<SharedString>,
    inputs: HashMap<&'static str, Input>,
    /// The field to focus at the next render.
    focus_next: Option<&'static str>,
    focus: FocusHandle,
    look: Look,
    system_is_dark: bool,
    /// The sidebar is hidden by choice in a wide window, and shown over the
    /// content for a moment in a small one.
    collapsed: bool,
    peeking: bool,
    /// Set between pressing the title bar and moving the window with it.
    moving: bool,
    /// Measured at the start of every render.
    viewport: Size<Pixels>,
}

impl Renao {
    fn new(data: Data, window: &mut Window, cx: &mut Context<Self>) -> Self {
        let focus = cx.focus_handle();
        focus.focus(window, cx);
        // Shortcuts need something focused, even after a focused field goes away.
        cx.on_focus_lost(window, |this, window, cx| this.focus.focus(window, cx)).detach();
        cx.observe_window_appearance(window, |this, window, cx| {
            this.system_is_dark = is_dark(window.appearance());
            cx.notify();
        })
        .detach();
        cx.observe_window_activation(window, |this, window, cx| {
            // Folders may have been made in another app. The daemon has no news about empty ones.
            if window.is_window_active() {
                this.list_again();
                cx.notify();
            }
        })
        .detach();
        let input = |id| (id, Input { focus: cx.focus_handle(), text: String::new(), all: false });
        let mut inputs: HashMap<_, _> = INPUTS.map(input).into();
        inputs.get_mut("search").unwrap().text = data.search.query.clone();
        Self {
            data,
            sign_in: SignIn::default(),
            news: News::default(),
            page: history::Page::default(),
            libraries: libraries::Libraries::default(),
            disk: Disk::default(),
            edits: None,
            name_problem: None,
            #[cfg(test)]
            opened: Vec::new(),
            setup: Setup::default(),
            screen: Screen::Home,
            back: Vec::new(),
            forward: Vec::new(),
            library: (0, 0),
            path: Vec::new(),
            selected: Vec::new(),
            sort: (Sort::Name, false),
            naming: None,
            last_note: None,
            beside: None,
            writing: None,
            undos: Vec::new(),
            caret: blocks::Caret::default(),
            thread: 0,
            changing: None,
            sketch: None,
            plan: Rc::default(),
            zoom: 1.2,
            following: None,
            away: false,
            device: 0,
            unfolded: Vec::new(),
            version: 0,
            day: None,
            seen: false,
            dialog: None,
            choice: 0,
            ticks: Vec::new(),
            adding: Vec::new(),
            adding_to: ((0, 0), Vec::new()),
            invitees: Vec::new(),
            menu: None,
            command: None,
            toast: None,
            dropping: None,
            over: None,
            picks: HashMap::new(),
            open_menu: None,
            inputs,
            focus_next: None,
            focus,
            look: Look::new(),
            system_is_dark: is_dark(window.appearance()),
            collapsed: false,
            peeking: false,
            moving: false,
            viewport: window.viewport_size(),
        }
    }

    /// Past signing in and setting up.
    fn in_app(&self) -> bool {
        !matches!(self.screen, Screen::SignIn | Screen::Setup)
    }

    fn has_rail(&self) -> bool {
        self.collapsed || self.viewport.width < px(RAIL_BELOW)
    }

    /// Width of the main panel.
    fn main_width(&self) -> f32 {
        let side = if self.has_rail() { RAIL } else { SIDEBAR };
        f32::from(self.viewport.width) - side - 8.
    }

    /// Too little room for a side panel next to a table.
    fn narrow(&self) -> bool {
        self.main_width() < 920.
    }

    /// Column widths, scaled down with the window so names keep their space.
    fn columns<const N: usize>(&self, widths: [f32; N]) -> [f32; N] {
        let scale = (self.main_width() / 1060.).clamp(0.7, 1.);
        widths.map(|w| w * scale)
    }

    fn toggle_sidebar(&mut self) {
        if self.viewport.width < px(RAIL_BELOW) {
            self.peeking = !self.peeking;
        } else {
            self.collapsed = !self.collapsed;
        }
    }

    /// Closes whatever is on top, one thing at a time.
    fn dismiss(&mut self) {
        if self.open_menu.take().is_some() || self.menu.take().is_some() {
            return;
        }
        if self.command.take().is_some() || self.close_dialog() || self.naming.take().is_some() {
            return;
        }
        if self.stop_writing() || self.beside.take().is_some() || self.following.take().is_some() {
            return;
        }
        self.peeking = false;
    }

    fn spot(&self) -> Spot {
        Spot { screen: self.screen.clone(), folder: self.folder() }
    }

    /// Clears what belongs to the page being left.
    fn leave(&mut self) {
        self.version = 0;
        self.day = None;
        self.open_menu = None;
        self.menu = None;
        self.naming = None;
        self.peeking = false;
        self.selected.clear();
        self.writing = None;
        self.undos.clear();
        self.sketch = None;
        self.thread = 0;
        self.changing = None;
        self.picks.remove("label-in");
        self.beside = None;
        self.drop_empty_comments();
    }

    fn go(&mut self, screen: Screen) {
        self.visit_spot(Spot { screen, folder: self.folder() });
    }

    /// Opens a folder and selects its first file.
    fn visit(&mut self, library: (usize, usize), path: Vec<SharedString>) {
        if !path.is_empty() && !self.unfolded.contains(&library) {
            self.unfolded.push(library);
        }
        self.data.groups[library.0].open = true;
        self.visit_spot(Spot { screen: Screen::Library, folder: (library, path) });
    }

    fn visit_spot(&mut self, to: Spot) {
        let from = self.spot();
        if from != to {
            self.back.push(from);
            self.forward.clear();
        }
        self.arrive(to);
    }

    fn arrive(&mut self, spot: Spot) {
        self.leave();
        self.screen = match spot.screen {
            Screen::Notes => self.last_note().map_or(Screen::Notes, Screen::Note),
            screen => screen,
        };
        if let Screen::Note(id) = &self.screen {
            self.last_note = Some(id.clone());
        }
        (self.library, self.path) = spot.folder;
        if self.screen == Screen::Library {
            let first = self.sorted(self.here()).into_iter().find(|f| !f.folder).map(|f| f.name.clone());
            self.selected = first.into_iter().collect();
        }
    }

    fn step_back(&mut self) {
        if let Some(spot) = self.back.pop() {
            self.forward.push(self.spot());
            self.arrive(spot);
        }
    }

    fn step_forward(&mut self) {
        if let Some(spot) = self.forward.pop() {
            self.back.push(self.spot());
            self.arrive(spot);
        }
    }

    fn snapshot(&self) -> Snapshot {
        let (files, deleted) = (Some(self.data.groups.clone()), Some(self.data.deleted.clone()));
        Snapshot { files, deleted, ..Default::default() }
    }

    fn undo(&mut self, cx: &mut Context<Self>) {
        fn put<T>(place: &mut T, old: Option<T>) {
            if let Some(old) = old {
                *place = old;
            }
        }
        let before = match self.toast.take().and_then(|t| t.undo) {
            Some(Undo::Files(back)) => return self.undo_on_disk(back, cx),
            Some(Undo::Sample(before)) => Some(before),
            None => None,
        };
        if let Some(before) = before {
            put(&mut self.data.groups, before.files);
            put(&mut self.data.deleted, before.deleted);
            put(&mut self.data.notes, before.notes);
            put(&mut self.data.papers, before.papers);
            put(&mut self.data.devices, before.devices);
            if let Some(labels) = before.labels {
                (self.data.labels, self.data.rules, self.data.unlabelled) = labels;
            }
            self.selected.clear();
            self.writing = None;
        }
    }

    fn library(&self) -> &data::Library {
        self.library_at(self.library)
    }

    fn person(&self, id: &str) -> &data::Person {
        let mut everyone = self.data.people.iter().chain(&self.data.contacts);
        everyone.find(|p| p.id == id).unwrap_or(&self.data.people[0])
    }

    fn typed(&self, id: &str) -> &str {
        self.inputs[id].text.trim()
    }

    /// Fills a field in and focuses it.
    fn fill(&mut self, id: &'static str, text: &str, all: bool) {
        let input = self.inputs.get_mut(id).expect("every field is in INPUTS");
        input.text = text.to_string();
        input.all = all && !text.is_empty();
        self.focus_next = Some(id);
    }

    fn picked(&self, id: &str, default: &str) -> SharedString {
        self.picks.get(id).cloned().unwrap_or_else(|| default.to_string().into())
    }

    /// A click handler that changes the state and redraws.
    fn on(
        cx: &mut Context<Self>,
        change: impl Fn(&mut Self) + 'static,
    ) -> impl Fn(&ClickEvent, &mut Window, &mut App) + 'static {
        cx.listener(move |this, _: &ClickEvent, _, cx| {
            cx.stop_propagation();
            change(this);
            cx.notify();
        })
    }

    /// A click handler that runs one of the commands menus share.
    fn run(cx: &mut Context<Self>, act: Act) -> impl Fn(&ClickEvent, &mut Window, &mut App) + 'static {
        cx.listener(move |this, _: &ClickEvent, window, cx| {
            cx.stop_propagation();
            this.act(act.clone(), window, cx);
            cx.notify();
        })
    }

    fn segments(&self, id: &'static str, options: &[(&str, Option<usize>)], cx: &mut Context<Self>) -> Div {
        let current = self.picked(id, options[0].0);
        segment_box().children(options.iter().map(|(label, count)| {
            let value = SharedString::from(label.to_string());
            segment(SharedString::from(format!("{id}-{label}")), value.clone(), *count, value == current).on_click(Self::on(
                cx,
                move |this| {
                    this.picks.insert(id.into(), value.clone());
                },
            ))
        }))
    }

    /// Covers the window while a menu is open. The first click or scroll closes
    /// the menu, so it can't drift away from its button.
    fn backdrop(&self, cx: &mut Context<Self>) -> Stateful<Div> {
        let close = |this: &mut Self, cx: &mut Context<Self>| {
            (this.open_menu, this.menu) = (None, None);
            cx.notify();
        };
        let press = move |this: &mut Self, _: &gpui::MouseDownEvent, _: &mut Window, cx: &mut Context<Self>| {
            close(this, cx);
            cx.stop_propagation();
        };
        div()
            .id("menu-backdrop")
            .w(self.viewport.width)
            .h(self.viewport.height)
            .occlude()
            .on_mouse_down(MouseButton::Left, cx.listener(press))
            .on_mouse_down(MouseButton::Right, cx.listener(press))
            .on_scroll(cx.listener(move |this, _, _, cx| close(this, cx)))
    }

    fn select(
        &self,
        id: impl Into<SharedString>,
        current: &str,
        options: &[SharedString],
        width: f32,
        cx: &mut Context<Self>,
    ) -> Div {
        let id = id.into();
        let current = self.picked(&id, current);
        let toggle = id.clone();
        let menu = (self.open_menu.as_ref() == Some(&id)).then(|| {
            let items = options.iter().map(|option| {
                let (id, value) = (id.clone(), option.clone());
                row()
                    .id(SharedString::from(format!("{id}-{option}")))
                    .h(px(28.))
                    .px(px(8.))
                    .rounded(px(6.))
                    .cursor_pointer()
                    .when(*option == current, |d| d.bg(rgb(SEGMENT)))
                    .hover(|s| s.bg(rgb(SEGMENT)))
                    .child(option.clone())
                    .on_click(cx.listener(move |this, _, _, cx| {
                        cx.stop_propagation();
                        this.choose_option(id.clone(), value.clone(), cx);
                        this.open_menu = None;
                        cx.notify();
                    }))
            });
            let list = card()
                .relative()
                .occlude()
                .min_w(px(width))
                .p_1()
                .gap(px(2.))
                .bg(rgb(HOVER))
                .border_color(rgb(LINE2))
                .shadow_lg()
                .children(items.collect::<Vec<_>>());
            let list = enter(list, "menu", |list, t| list.opacity(t).top(px(-4. * (1. - t))));
            let backdrop = self.backdrop(cx);
            div()
                .absolute()
                .top(px(34.))
                .left_0()
                .child(deferred(anchored().position(point(px(0.), px(0.))).child(backdrop)).with_priority(1))
                .child(
                    deferred(anchored().snap_to_window_with_margin(px(8.)).child(list)).with_priority(2),
                )
        });
        div()
            .relative()
            .flex_none()
            .child(
                button(id, None, "", Style::Outline)
                    .w(px(width))
                    .pl(px(10.))
                    .pr(px(8.))
                    .gap_1()
                    .justify_between()
                    .child(div().flex_1().truncate().child(current))
                    .child(icon("chevron-down", 14., MUTE))
                    .on_click(Self::on(cx, move |this| this.open_menu = Some(toggle.clone()))),
            )
            .children(menu)
    }

    /// A one-line text field: typing, backspace and paste, always at the end.
    fn input(&self, id: &'static str, placeholder: &'static str, window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let Input { focus, text: value, all } = &self.inputs[id];
        let size = if id == "command" { TITLE } else { BODY };
        let focused = focus.is_focused(window);
        let caret = (focused && !all).then(|| {
            div().w(px(1.5)).h(px(size + 4.)).flex_none().bg(rgb(ACCENT))
        });
        let shown: SharedString = value.clone().into();
        let content = if value.is_empty() {
            row().children(caret).child(text(size, MUTE, placeholder))
        } else {
            let marked = *all && focused;
            let mark = div().when(marked, |d| d.px(px(2.)).ml(px(-2.)).rounded(px(2.)).bg(alpha(ACCENT, 0.45)));
            row().text_size(px(size)).child(mark.child(shown)).children(caret)
        };
        row()
            .id(id)
            .track_focus(focus)
            .flex_1()
            .h_full()
            .min_w_0()
            .overflow_hidden()
            .cursor_text()
            .child(content)
            .on_mouse_down(MouseButton::Left, cx.listener(move |this, _, _, cx| {
                this.inputs.get_mut(id).unwrap().all = false;
                cx.notify();
            }))
            .on_key_down(cx.listener(move |this, event: &KeyDownEvent, window, cx| {
                if this.type_key(id, event, window, cx) {
                    cx.stop_propagation();
                    cx.notify();
                }
            }))
    }

    /// Handles a key pressed in a text field. Returns whether it was one.
    fn type_key(&mut self, id: &'static str, event: &KeyDownEvent, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let key = &event.keystroke;
        if id == "command" && self.command_key(key, window, cx) {
            return true;
        }
        if key.key == "enter" {
            self.submit(id, window, cx);
            return true;
        }
        if id == "email" && (key.key == "," || key.key == "space") {
            self.add_invitee();
            return true;
        }
        let input = self.inputs.get_mut(id).unwrap();
        let mut typed = String::new();
        if key.modifiers.secondary(cx) {
            match key.key.as_str() {
                "a" => {
                    input.all = !input.text.is_empty();
                    return true;
                }
                "v" => typed = cx.read_from_clipboard().and_then(|c| c.text()).unwrap_or_default(),
                "backspace" => input.text.clear(),
                _ => return false,
            }
        } else if key.key == "backspace" {
            if input.text.is_empty() && id == "email" {
                self.invitees.pop();
                return true;
            }
            if input.all {
                input.text.clear();
            }
            input.text.pop();
        } else if let Some(char) = &key.key_char {
            typed = char.clone();
        } else {
            return false;
        }
        if std::mem::take(&mut input.all) {
            input.text.clear();
        }
        input.text.extend(typed.chars().filter(|c| !c.is_control()));
        if id == "version-name" {
            input.text = input.text.chars().take(history::LONGEST_NAME).collect();
        }
        true
    }

    /// Return was pressed in a field.
    fn submit(&mut self, id: &str, window: &mut Window, cx: &mut Context<Self>) {
        match id {
            "naming" if self.open_path_now().is_some() => self.finish_naming_on_disk(cx),
            "naming" => self.finish_naming(),
            "reply" => self.send_reply(),
            "invite" => self.act(Act::Invite, window, cx),
            "email" => self.add_invitee(),
            "library" => self.create_library(),
            "label" => self.create_label(),
            "rule" => self.create_rule(),
            "theme" => self.save_theme(),
            "your-name" => self.save_profile(cx),
            "new-name" => self.rename_stuck(cx),
            "version-name" => self.save_version_name(cx),
            _ => {}
        }
    }

    /// What just happened, with a way back.
    fn toast_bar(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let toast = self.toast.as_ref()?;
        let bar = row()
            .relative()
            .occlude()
            .h(px(44.))
            .max_w(self.viewport.width - px(32.))
            .pl(px(14.))
            .pr(px(7.))
            .gap(px(12.))
            .rounded(px(10.))
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(HOVER))
            .shadow(shadow(8., 24., 0.35))
            .child(icon(toast.icon, 16., MUTE))
            .child(name(toast.title.clone()))
            .when(!toast.detail.is_empty(), |d| d.child(text(NOTE, MUTE, toast.detail.clone())))
            .when(toast.undo.is_some(), |d| {
                d.child(button("undo", None, "Undo", Style::Outline).on_click(cx.listener(|this, _, _, cx| {
                    this.undo(cx);
                    cx.notify();
                })))
            })
            .child(
                icon_button("toast-close", "x", MUTE)
                    .aria_label("Close")
                    .on_click(Self::on(cx, |this| this.toast = None)),
            );
        let bar = enter(bar, "toast", |bar, t| bar.opacity(t).top(px(8. * (1. - t))));
        let holder = row().absolute().bottom(px(56.)).left_0().right_0().justify_center().child(bar);
        Some(holder.into_any_element())
    }
}

fn is_dark(appearance: WindowAppearance) -> bool {
    matches!(appearance, WindowAppearance::Dark | WindowAppearance::VibrantDark)
}

struct Tip(SharedString);

impl Render for Tip {
    fn render(&mut self, _: &mut Window, _: &mut Context<Self>) -> impl IntoElement {
        row()
            .h(px(24.))
            .px(px(8.))
            .rounded(px(6.))
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(HOVER))
            .shadow_md()
            .font_family("Inter")
            .child(text(SMALL, INK, self.0.clone()))
    }
}

fn tip(label: &'static str) -> impl Fn(&mut Window, &mut App) -> gpui::AnyView + 'static {
    move |_, cx| cx.new(|_| Tip(label.into())).into()
}

impl Render for Renao {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        self.viewport = window.viewport_size();
        let dark = self.look.is_dark(self.system_is_dark);
        theme::apply(self.look.colors(dark), self.look.pattern, window.scale_factor());
        if let Some(id) = self.focus_next.take() {
            self.inputs[id].focus.focus(window, cx);
        }
        if !cx.has_active_drag() {
            self.dropping = None;
            self.over = None;
            self.disk.over = None;
            self.setup.over = None;
        }
        self.refresh_page(cx);
        self.refresh_libraries(cx);
        self.refresh_folders(cx);
        if let Some(toast) = self.toast.as_mut().filter(|t| t.timer.is_none()) {
            toast.timer = Some(cx.spawn(async move |this, cx| {
                cx.background_executor().timer(TOAST).await;
                let _ = this.update(cx, |this, cx| {
                    this.toast = None;
                    cx.notify();
                });
            }));
        }
        let root = col()
            .relative()
            .size_full()
            .track_focus(&self.focus)
            .on_action(cx.listener(|this, _: &Find, _, cx| {
                this.open_command();
                cx.notify();
            }))
            .on_action(cx.listener(|this, _: &OpenSettings, window, cx| {
                if this.in_app() {
                    this.act(Act::Settings, window, cx);
                }
                cx.notify();
            }))
            .on_action(cx.listener(|this, _: &ToggleSidebar, _, cx| {
                this.toggle_sidebar();
                cx.notify();
            }))
            .on_action(cx.listener(|this, _: &Dismiss, window, cx| {
                if !cx.stop_active_drag(window) {
                    this.dismiss();
                }
                cx.notify();
            }))
            .on_key_down(cx.listener(|this, event: &KeyDownEvent, window, cx| {
                if let Some(act) = this.shortcut(&event.keystroke) {
                    this.act(act, window, cx);
                    cx.notify();
                }
            }))
            .on_drag_move(cx.listener(Self::files_over_window))
            .bg(rgb(BG))
            .font_family("Inter")
            .text_size(px(BODY))
            .line_height(gpui::relative(1.4))
            .text_color(rgb(INK));
        if self.screen == Screen::SignIn {
            return root.child(self.sign_in_screen(cx));
        }
        if self.screen == Screen::Setup {
            return root.child(self.setup_screen(window, cx));
        }

        let screen = match self.screen.clone() {
            Screen::Home => self.home(cx),
            Screen::AllFiles if self.is_real() => self.disk_libraries(cx),
            Screen::AllFiles => self.all_files(cx),
            Screen::Folder(at) => self.disk_folder(&at, window, cx),
            Screen::Library => self.files(window, cx),
            Screen::History => self.history(cx),
            Screen::Versions(file) => self.versions(&file, cx),
            Screen::Syncing if !self.data.online && !self.data.sync.stopped => self.offline(cx),
            Screen::Syncing => self.syncing(cx),
            Screen::Favourites => self.favourites(cx),
            Screen::Labels => self.labels(cx),
            Screen::Label(name) => self.label_page(&name, cx),
            Screen::Team => self.team(window, cx),
            Screen::Devices => self.devices(window, cx),
            Screen::Notes => self.no_notes(cx),
            Screen::Note(id) => self.note_page(&id, window, cx),
            Screen::Together(file) => self.together(&file, window, cx),
            Screen::Deleted => self.recently_deleted(cx),
            Screen::Search => self.search(window, cx),
            Screen::Ask | Screen::SignIn | Screen::Setup => self.ask(window, cx),
        };
        let rail = self.has_rail();
        // Each page gets its own id, and with it its own scroll position. The
        // columns of one library are one page.
        let in_columns = self.picked("view", "List") == "Columns";
        let page = match &self.screen {
            Screen::Folder(at) if in_columns => format!("{:?}", self.way_to(at).first()),
            Screen::Folder(at) => format!("{at:?}"),
            Screen::Library if !in_columns => format!("{:?}{:?}", self.library, self.path),
            _ => format!("{:?}{:?}", self.screen, self.library),
        };
        // The card's id changes with the page, so this plays for every new one.
        let screen = enter(div().relative().size_full().child(screen), "enter", |page, t| {
            page.opacity(t).top(px(8. * (1. - t)))
        });
        let peek = (rail && self.peeking).then(|| {
            let sidebar = self
                .sidebar(window, cx)
                .relative()
                .bg(rgb(BG))
                .border_r_1()
                .border_color(rgb(LINE))
                .shadow_lg()
                .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation());
            let sidebar = enter(sidebar, "slide", |side, t| side.left(px(-SIDEBAR * (1. - t))));
            let cover = div()
                .absolute()
                .inset_0()
                .top(px(TITLE_BAR))
                .occlude()
                .on_mouse_down(MouseButton::Left, cx.listener(|this, _, _, cx| {
                    this.peeking = false;
                    cx.notify();
                }))
                .child(sidebar);
            // Only the shade fades. A see-through sidebar would mix with the page.
            enter(cover, "peek", |cover, t| cover.bg(shade(t)))
        });
        root.child(self.title_bar(window, cx))
            .child(
                div()
                    .flex()
                    .flex_1()
                    .min_h_0()
                    .child(if rail { self.rail(cx) } else { self.sidebar(window, cx) })
                    .child(
                        div()
                            .relative()
                            .flex_1()
                            .min_w_0()
                            .pb_2()
                            .pr_2()
                            .child(
                                card()
                                    .id(SharedString::from(page))
                                    .relative()
                                    .size_full()
                                    .child(screen)
                                    .children(self.follow_frame(cx))
                                    .children(self.landing_zones(cx)),
                            )
                            .children(self.toast_bar(cx)),
                    ),
            )
            .children(peek)
            .children(self.open_dialog(window, cx))
            .children(self.command_palette(window, cx))
            .children(self.context_menu(cx))
    }
}

/// What dims the window behind a dialog.
fn shade(t: f32) -> gpui::Rgba {
    gpui::Rgba { a: 0.55 * t, ..gpui::rgb(0x0d0e10) }
}

/// Whether the system asks apps to avoid motion.
#[cfg(target_os = "macos")]
fn prefers_less_motion() -> bool {
    objc2_app_kit::NSWorkspace::sharedWorkspace().accessibilityDisplayShouldReduceMotion()
}

#[cfg(not(target_os = "macos"))]
fn prefers_less_motion() -> bool {
    false
}

fn load_fonts(cx: &App) -> gpui::Result<()> {
    cx.text_system().add_fonts(vec![
        Cow::Borrowed(include_bytes!("../assets/fonts/Inter-Regular.ttf")),
        Cow::Borrowed(include_bytes!("../assets/fonts/Inter-Medium.ttf")),
        Cow::Borrowed(include_bytes!("../assets/fonts/Inter-SemiBold.ttf")),
    ])
}

fn bind_keys(cx: &mut App) {
    let (find, side, settings, quit) = if MAC {
        ("cmd-k", "cmd-b", "cmd-,", "cmd-q")
    } else {
        ("ctrl-k", "ctrl-b", "ctrl-,", "ctrl-q")
    };
    cx.bind_keys([
        KeyBinding::new(find, Find, None),
        KeyBinding::new(side, ToggleSidebar, None),
        KeyBinding::new(settings, OpenSettings, None),
        KeyBinding::new("escape", Dismiss, None),
        KeyBinding::new(quit, Quit, None),
    ]);
}

fn main() {
    gpui_platform::application().with_assets(Assets).run(|cx: &mut App| {
        load_fonts(cx).expect("bundled fonts should load");
        bind_keys(cx);
        cx.on_action(|_: &Quit, cx| cx.quit());
        cx.on_window_closed(|cx, _| cx.quit()).detach();

        let options = WindowOptions {
            window_bounds: Some(WindowBounds::Windowed(Bounds::centered(
                None,
                size(px(1360.), px(860.)),
                cx,
            ))),
            window_min_size: Some(size(px(820.), px(580.))),
            app_owns_titlebar_drag: true,
            titlebar: Some(TitlebarOptions {
                title: Some("Renao".into()),
                appears_transparent: true,
                traffic_light_position: Some(point(px(16.), px(15.))),
            }),
            ..Default::default()
        };
        cx.set_reduce_motion(prefers_less_motion());
        cx.open_window(options, |window, cx| {
            cx.new(|cx| {
                // The setting may have changed while another app was in front.
                cx.observe_window_activation(window, |_, _, cx| {
                    cx.set_reduce_motion(prefers_less_motion());
                })
                .detach();
                // `MOMENT=stuck` starts at one of the moments in moments.json.
                // Those have nobody to sign in.
                if let Ok(moment) = std::env::var("MOMENT") {
                    return Renao::new(data::load_moment(&moment), window, cx);
                }
                let mut app = Renao::new(data::load(), window, cx);
                app.connect(Daemon::new(daemon::socket_path().unwrap_or_default()), cx);
                app
            })
        })
            .detach_and_log_err(cx);
        cx.activate(true);
    });
}
