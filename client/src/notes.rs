//! Notes: pages of blocks, the boards some of them are, and their list in the
//! sidebar.

use gpui::{
    AnyElement, Context, Div, FontWeight, MouseButton, MouseDownEvent, SharedString, Stateful, Window, div,
    prelude::*, px, rgba,
};

use crate::{
    Renao, Screen, Toast,
    blocks::{DraggedBlock, Hand, Held, Line, day_and_month, month_name},
    data::{Block, BlockKind, Card, Deleted, Doing, Note, Person, Sheet, Stage, Value},
    dialogs::Dialog,
    menus::{Act, MenuKind},
    people::pointer,
    screens::{note, screen},
    tip,
    ui::*,
};

/// Width of the text on a page.
const COLUMN: f32 = 708.;
/// Where pages go that only the user sees.
pub const PRIVATE: &str = "Private";

/// What a page can be about, and the colour it gets.
pub const ICONS: [(&str, &str, &str); 8] = [
    ("sprout", "green", "Plant"),
    ("calendar", "orange", "Calendar"),
    ("footprints", "blue", "Visit"),
    ("lightbulb", "yellow", "Idea"),
    ("ruler", "blue", "Measure"),
    ("map-pin", "orange", "Place"),
    ("list-checks", "green", "List"),
    ("file", "grey", "Page"),
];

/// What a page can be at, with its colour.
pub const STATUSES: [(&str, &str); 3] = [("Not started", "grey"), ("In progress", "blue"), ("Done", "green")];

/// The colour of a page's icon.
pub fn tone_color(tone: &str) -> Color {
    match tone {
        "green" => GREEN,
        "orange" => ORANGE,
        "blue" => ACCENT_INK,
        "yellow" => WARN,
        _ => MUTE,
    }
}

/// The dot, the background and the text of a coloured pill.
pub fn pill_colors(tone: &str) -> (u32, u32, u32) {
    match (tone, current().is_light()) {
        ("blue", false) => (0x4a83f0, 0x1d2f4f, 0xb7cdf8),
        ("orange", false) => (0xd9853b, 0x402b18, 0xf0c08d),
        ("green", false) => (0x4cb782, 0x1d3a2d, 0xa9dcc2),
        ("yellow", false) => (0xe8b93e, 0x3b3017, 0xf0d58d),
        (_, false) => (0x9a9da6, 0x2a2c31, 0xc9cbd1),
        ("blue", true) => (0x2f6be0, 0xdce7fb, 0x1d4796),
        ("orange", true) => (0xb4571a, 0xfbe5d0, 0x7a4300),
        ("green", true) => (0x1e7f53, 0xd9f0e4, 0x17603f),
        ("yellow", true) => (0x8a5a00, 0xf8ecc9, 0x6b4600),
        (_, true) => (0x6f737d, 0xe5e6e9, 0x353c4a),
    }
}

pub fn pill(label: impl Into<SharedString>, tone: &str) -> Div {
    let (color, bg, ink) = pill_colors(tone);
    row()
        .h(px(20.))
        .px(px(8.))
        .gap(px(6.))
        .flex_none()
        .rounded_full()
        .bg(rgb(bg))
        .child(dot(rgb(color)))
        .child(text(NOTE, ink.into(), label).font_weight(FontWeight::MEDIUM))
}

/// A page on its way to another column of the board.
#[derive(Clone)]
pub struct DraggedCard(pub SharedString);

/// Which weekday a month starts on, counting from Monday as 0, and its days.
fn month_shape(year: i32, month: usize) -> (u32, u32) {
    const DAYS: [u32; 12] = [31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
    const SHIFT: [i32; 12] = [0, 3, 2, 5, 0, 3, 5, 1, 4, 6, 2, 4];
    let leap = year % 4 == 0 && (year % 100 != 0 || year % 400 == 0);
    let y = if month < 2 { year - 1 } else { year };
    // Sakamoto's method, with Sunday as 0.
    let sunday = (y + y / 4 - y / 100 + y / 400 + SHIFT[month] + 1) % 7;
    (((sunday + 6) % 7) as u32, DAYS[month] + (leap && month == 1) as u32)
}

impl Renao {
    // ---- Finding pages ----

    pub fn note_at(&self, id: &str) -> Option<&Note> {
        self.data.notes.iter().find(|n| n.id == id)
    }

    pub fn note_mut(&mut self, id: &str) -> Option<&mut Note> {
        self.data.notes.iter_mut().find(|n| n.id == id)
    }

    pub fn note_title(&self, id: &str) -> SharedString {
        match self.note_at(id) {
            Some(note) if !note.title.is_empty() => note.title.clone(),
            _ => "Untitled".into(),
        }
    }

    pub fn note_icon(&self, id: &str, size: f32) -> gpui::Svg {
        let (name, tone) = self.note_at(id).map_or(("file", "grey"), |n| (&n.icon, &n.tone));
        icon(name, size, tone_color(tone))
    }

    /// The page to open when nobody asks for one in particular.
    pub fn last_note(&self) -> Option<SharedString> {
        let last = self.last_note.clone().filter(|id| self.note_at(id).is_some());
        last.or_else(|| self.data.notes.first().map(|n| n.id.clone()))
    }

    /// The pages inside a page. The cards of a board only show on the board.
    fn pages_in<'a>(&'a self, id: &'a str) -> impl Iterator<Item = &'a Note> {
        self.data.notes.iter().filter(move |n| n.card.is_none() && n.parent.as_deref() == Some(id))
    }

    /// A page with everything in it, itself first.
    pub fn with_inner(&self, id: &str) -> Vec<SharedString> {
        let mut found: Vec<SharedString> = vec![id.to_string().into()];
        let mut i = 0;
        while i < found.len() {
            let inner = self.data.notes.iter().filter(|n| n.parent.as_ref() == Some(&found[i]));
            let inner: Vec<_> = inner.map(|n| n.id.clone()).collect();
            found.extend(inner);
            i += 1;
        }
        found
    }

    fn trail_of(&self, note: &Note) -> Vec<SharedString> {
        let mut trail = Vec::new();
        let mut parent = note.parent.clone();
        while let Some(id) = parent.filter(|id| !trail.contains(id)) {
            parent = self.note_at(&id).and_then(|n| n.parent.clone());
            trail.insert(0, id);
        }
        trail
    }

    /// Libraries that have pages, then the user's own.
    fn spaces(&self) -> Vec<SharedString> {
        let mut spaces: Vec<SharedString> = Vec::new();
        for note in self.data.notes.iter().filter(|n| n.space != PRIVATE) {
            if !spaces.contains(&note.space) {
                spaces.push(note.space.clone());
            }
        }
        spaces.push(PRIVATE.into());
        spaces
    }

    // ---- Changing pages ----

    pub fn notes_snapshot(&self) -> crate::Snapshot {
        crate::Snapshot {
            notes: Some(self.data.notes.clone()),
            deleted: Some(self.data.deleted.clone()),
            ..Default::default()
        }
    }

    /// Adds a page inside another one or at the top of a space, and returns its id.
    pub fn make_note(&mut self, parent: Option<&SharedString>, space: Option<SharedString>, title: SharedString) -> SharedString {
        let above = parent.and_then(|id| self.note_at(id));
        let space = above.map(|n| n.space.clone()).or(space).unwrap_or(PRIVATE.into());
        let shared_with = match above {
            Some(note) => note.shared_with.clone(),
            None => {
                let library = self.libraries().find(|at| self.library_at(*at).name == space);
                library.map_or(Vec::new(), |at| self.library_at(at).shared_with.clone())
            }
        };
        let id = (1..).map(|n| SharedString::from(format!("note-{n}"))).find(|id| self.note_at(id).is_none());
        let id = id.unwrap_or_default();
        if let Some(above) = parent.and_then(|id| self.note_mut(id)) {
            above.open = true;
        }
        self.data.notes.push(Note {
            id: id.clone(),
            title,
            icon: "file".into(),
            tone: "grey".into(),
            space,
            parent: parent.cloned(),
            open: false,
            cover: None,
            edited: "just now".into(),
            starred: false,
            shared_with,
            properties: Vec::new(),
            blocks: vec![Block::new(BlockKind::Text, "")],
            threads: Vec::new(),
            stages: Vec::new(),
            card: None,
        });
        id
    }

    /// Makes a page, opens it and waits for its title.
    pub fn new_note(&mut self, parent: Option<SharedString>, space: Option<SharedString>) {
        let id = self.make_note(parent.as_ref(), space, SharedString::default());
        self.go(Screen::Note(id.clone()));
        self.write_at(Sheet::Note(id), Line::Title, 0);
    }

    /// Adds a card to a board and opens it next to it.
    pub fn new_card(&mut self, board: &SharedString, stage: SharedString) {
        let id = self.make_note(Some(board), None, SharedString::default());
        let who = self.data.user.clone();
        if let Some(note) = self.note_mut(&id) {
            note.icon = "sprout".into();
            note.card = Some(Card { stage, who, ..Card::default() });
        }
        self.open_beside(id.clone());
        self.write_at(Sheet::Note(id), Line::Title, 0);
    }

    pub fn open_beside(&mut self, id: SharedString) {
        let on_page = matches!(self.screen, Screen::Note(_)) && self.screen != Screen::Note(id.clone());
        if on_page && !self.narrow() {
            self.writing = None;
            self.beside = Some(id);
        } else {
            self.go(Screen::Note(id));
        }
    }

    pub fn duplicate_note(&mut self, id: &SharedString) {
        let Some(note) = self.note_at(id).cloned() else { return };
        let copy = self.make_note(note.parent.as_ref(), Some(note.space.clone()), SharedString::default());
        if let Some(new) = self.note_mut(&copy) {
            let title = format!("{} copy", note.title).into();
            *new = Note { id: copy.clone(), title, starred: false, edited: "just now".into(), threads: Vec::new(), ..note };
        }
    }

    pub fn move_note(&mut self, id: &SharedString, to: Option<SharedString>, space: SharedString) {
        // A page can't go into itself.
        let inner = self.with_inner(id);
        if to.as_ref().is_some_and(|to| inner.contains(to)) {
            return;
        }
        let undo = self.notes_snapshot();
        let place = to.as_ref().map_or(space.clone(), |to| self.note_title(to));
        for note in self.data.notes.iter_mut().filter(|n| inner.contains(&n.id)) {
            note.space = space.clone();
            if note.id == *id {
                note.parent = to.clone();
            }
        }
        if let Some(above) = to.and_then(|to| self.note_mut(&to)) {
            above.open = true;
        }
        let title = format!("{} moved to {place}", self.note_title(id));
        self.toast = Some(Toast::new("folder-input", title, "").with_undo(undo));
    }

    pub fn delete_note(&mut self, id: &SharedString) {
        let Some(note) = self.note_at(id).cloned() else { return };
        let undo = self.notes_snapshot();
        let title = self.note_title(id);
        let gone = self.with_inner(id);
        let (gone, kept): (Vec<_>, Vec<_>) =
            std::mem::take(&mut self.data.notes).into_iter().partition(|n| gone.contains(&n.id));
        self.data.notes = kept;
        let pages = if gone.len() == 1 { "1 page".to_string() } else { format!("{} pages", gone.len()) };
        let file = crate::data::File { folder: false, size: pages.into(), ..self.empty_folder(&title) };
        let left = |id: &SharedString| gone.iter().any(|n| n.id == *id);
        let open_gone = matches!(&self.screen, Screen::Note(open) if left(open));
        if self.beside.as_ref().is_some_and(left) {
            self.beside = None;
        }
        self.data.deleted.insert(0, Deleted { file, from: vec![note.space], when: "You, just now".into(), days: 30, notes: gone, at: None });
        self.writing = None;
        if open_gone {
            let next = note.parent.filter(|id| self.note_at(id).is_some());
            self.go(next.map_or(Screen::Notes, Screen::Note));
        }
        self.toast = Some(Toast::new("trash-2", format!("{title} deleted"), "").with_undo(undo));
    }

    /// Puts a card at the end of a column.
    pub fn move_card(&mut self, id: &SharedString, stage: &SharedString) {
        let Some(at) = self.data.notes.iter().position(|n| n.id == *id) else { return };
        let mut note = self.data.notes.remove(at);
        let board = note.parent.clone();
        if let Some(card) = &mut note.card {
            card.stage = stage.clone();
        }
        self.data.notes.push(note);
        if let Some(board) = board.and_then(|id| self.note_mut(&id)) {
            board.edited = "just now".into();
        }
    }

    pub fn change_card(&mut self, id: &str, change: impl FnOnce(&mut Card)) {
        if let Some(card) = self.note_mut(id).and_then(|n| n.card.as_mut()) {
            change(card);
        }
    }

    /// Adds the selected files to a page, and opens the page.
    pub fn add_to_note(&mut self, id: SharedString) {
        let files = std::mem::take(&mut self.selected);
        let blocks = files.into_iter().map(|name| Block { names: vec![name], ..Block::new(BlockKind::File, "") });
        let blocks: Vec<_> = blocks.collect();
        if let Some(note) = self.note_mut(&id) {
            note.blocks.extend(blocks);
            note.edited = "just now".into();
        }
        self.go(Screen::Note(id));
    }

    // ---- In the sidebar ----

    pub fn notes_tree(&self, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let mut rows = Vec::new();
        for space in self.spaces() {
            let to = space.clone();
            rows.push(
                row()
                    .h(px(28.))
                    .mt(px(12.))
                    .pl(px(8.))
                    .flex_none()
                    .child(text(SMALL, MUTE, space.clone()).flex_1().font_weight(FontWeight::MEDIUM))
                    .child(
                        icon_button(SharedString::from(format!("new in {space}")), "plus", MUTE)
                            .size(px(24.))
                            .mr(px(2.))
                            .aria_label("New page")
                            .tooltip(tip("New page"))
                            .on_click(Self::on(cx, move |this| this.new_note(None, Some(to.clone())))),
                    )
                    .into_any_element(),
            );
            let top = self.data.notes.iter().filter(|n| n.space == space && n.parent.is_none());
            for note in top {
                self.tree_page(note, 0, &mut rows, cx);
            }
        }
        rows
    }

    fn tree_page(&self, note: &Note, depth: usize, rows: &mut Vec<AnyElement>, cx: &mut Context<Self>) {
        let on = self.screen == Screen::Note(note.id.clone());
        let inside = self.pages_in(&note.id).next().is_some();
        let (id, go) = (note.id.clone(), note.id.clone());
        let chevron = row()
            .id("open-pages")
            .size(px(18.))
            .flex_none()
            .justify_center()
            .rounded(px(5.))
            .when(inside, |d| {
                d.hover(|s| s.bg(rgb(HOVER)))
                    .aria_label("Show the pages inside")
                    .child(icon(if note.open { "chevron-down" } else { "chevron-right" }, 14., MUTE))
                    .on_click(Self::on(cx, move |this| {
                        if let Some(note) = this.note_mut(&id) {
                            note.open ^= true;
                        }
                    }))
            });
        rows.push(
            row()
                .id(SharedString::from(format!("page {}", note.id)))
                .h(px(28.))
                .my(px(1.))
                .pl(px(3. + 18. * depth as f32))
                .pr(px(8.))
                .gap(px(4.))
                .flex_none()
                .rounded(px(6.))
                .cursor_pointer()
                .when(on, |d| d.bg(rgb(SELECTED)))
                .when(!on, |d| d.hover(|s| s.bg(rgb(PANEL))))
                .child(chevron)
                .child(self.note_icon(&note.id, 16.))
                .child(
                    name(self.note_title(&note.id)).flex_1().ml(px(2.)).text_color(rgb(if on { INK } else { MUTE })),
                )
                .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Note(note.id.clone()), cx))
                .on_click(Self::on(cx, move |this| this.go(Screen::Note(go.clone()))))
                .into_any_element(),
        );
        if note.open {
            for inner in self.pages_in(&note.id) {
                self.tree_page(inner, depth + 1, rows, cx);
            }
        }
    }

    // ---- The page ----

    pub fn no_notes(&self, cx: &mut Context<Self>) -> AnyElement {
        let new = button("first-note", Some("plus"), "New note", Style::Solid)
            .on_click(Self::on(cx, |this| this.new_note(None, None)));
        let hint = col()
            .size_full()
            .items_center()
            .justify_center()
            .gap(px(4.))
            .child(icon("notebook-text", 24., MUTE).mb(px(8.)))
            .child(name("No notes yet"))
            .child(note("Write with your team, next to the files it's about"))
            .child(row().mt(px(14.)).child(new));
        hint.into_any_element()
    }

    fn page_bar(&self, page: &Note, cx: &mut Context<Self>) -> Div {
        let crumb = |id: SharedString, glyph: AnyElement, label: SharedString, last: bool| {
            row()
                .id(id)
                .h(px(24.))
                .px(px(5.))
                .gap(px(6.))
                .min_w_0()
                .rounded(px(5.))
                .when(!last, |d| d.cursor_pointer().hover(|s| s.bg(rgb(HOVER))))
                .child(glyph)
                .child(text(BODY, if last { INK } else { MUTE }, label))
        };
        let slash = || text(BODY, MUTE, "/").flex_none();
        let space = page.space.clone();
        let glyph = if page.space == PRIVATE { "user" } else { "folder" };
        let first = crumb("space".into(), icon(glyph, 16., MUTE).into_any_element(), page.space.clone(), false).on_click(
            Self::on(cx, move |this| {
                let library = this.libraries().find(|at| this.library_at(*at).name == space);
                if let Some(at) = library {
                    this.visit(at, Vec::new());
                }
            }),
        );
        let trail = self.trail_of(page).into_iter().map(|id| {
            let to = id.clone();
            let link = crumb(format!("crumb {id}").into(), self.note_icon(&id, 16.).into_any_element(), self.note_title(&id), false);
            [slash().into_any_element(), link.on_click(Self::on(cx, move |this| this.go(Screen::Note(to.clone())))).into_any_element()]
        });
        let trail: Vec<_> = trail.flatten().collect();
        let sheet = Sheet::Note(page.id.clone());
        let people = self.everyone_in(&sheet);
        let comments = self.picked("comments", "closed") == "open";
        let id = page.id.clone();
        let more = id.clone();
        row()
            .h(px(44.))
            .pl(px(13.))
            .pr(px(12.))
            .gap(px(4.))
            .flex_none()
            .child(row().flex_1().min_w_0().gap(px(3.)).child(first).children(trail).child(slash()).child(crumb(
                "this page".into(),
                self.note_icon(&page.id, 16.).into_any_element(),
                self.note_title(&page.id),
                true,
            )))
            .when(!self.narrow(), |d| d.child(note(format!("Edited {}", page.edited)).flex_none().mr(px(8.))))
            .when(people.len() > 1, |d| d.child(self.faces(&people, 24., 3, PANEL).mr(px(2.))))
            .child(button("share-note", None, "Share", Style::Ghost).h(px(28.)).on_click(Self::run(cx, Act::ShareNote(id.clone()))))
            .child(
                icon_button("comments", "message-circle", if comments { INK } else { MUTE })
                    .when(comments, |d| d.bg(rgb(SELECTED)))
                    .aria_label("Comments")
                    .tooltip(tip("Comments"))
                    .on_click(Self::on(cx, move |this| {
                        this.picks.insert("comments".into(), if comments { "closed" } else { "open" }.into());
                    })),
            )
            .child(
                star("star-note", page.starred)
                    .aria_label("Favourite")
                    .tooltip(tip("Favourite"))
                    .on_click(Self::run(cx, Act::StarNote(id))),
            )
            .child(icon_button("more-note", "ellipsis", MUTE).aria_label("More").tooltip(tip("More")).on_click(cx.listener(
                move |this, e: &gpui::ClickEvent, _, cx| {
                    cx.stop_propagation();
                    this.open_menu_at(MenuKind::Note(more.clone()), f32::from(e.position().x) - 236., f32::from(e.position().y) + 18.);
                    cx.notify();
                },
            )))
    }

    pub fn note_page(&self, id: &SharedString, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let Some(page) = self.note_at(id) else {
            let bar = row().h(px(44.)).flex_none();
            return screen(bar, col().flex_1().items_center().justify_center().gap(px(4.)).child(name("This page was deleted")).child(note("It's in Recently deleted for 30 days")));
        };
        let sheet = Sheet::Note(id.clone());
        let comments = self.picked("comments", "closed") == "open";
        let content = if page.stages.is_empty() {
            self.page_body(page, false, window, cx).into_any_element()
        } else {
            self.board(page, window, cx)
        };
        let beside = self.beside.as_ref().and_then(|id| self.note_at(id)).map(|page| self.beside_panel(page, window, cx));
        let panel = (comments && beside.is_none()).then(|| self.comments_panel(&sheet, window, cx));
        let content = self.writable(row().flex_1().min_h_0().items_stretch(), cx).child(content).children(beside).children(panel);
        screen(self.page_bar(page, cx), content)
    }

    /// Another page, next to the one that's open.
    fn beside_panel(&self, page: &Note, window: &Window, cx: &mut Context<Self>) -> Div {
        let id = page.id.clone();
        let bar = row()
            .h(px(40.))
            .px(px(10.))
            .gap(px(4.))
            .flex_none()
            .child(
                button("beside-open", Some("external-link"), "Open", Style::Ghost)
                    .h(px(28.))
                    .on_click(Self::on(cx, move |this| this.go(Screen::Note(id.clone())))),
            )
            .child(div().flex_1())
            .child(icon_button("beside-close", "x", MUTE).aria_label("Close").on_click(Self::on(cx, |this| {
                this.beside = None;
                this.writing = None;
            })));
        let page = if page.stages.is_empty() {
            self.page_body(page, true, window, cx).into_any_element()
        } else {
            self.board(page, window, cx)
        };
        col().w(px(440.)).flex_none().border_l_1().border_color(rgb(LINE)).bg(rgb(PANEL)).child(bar).child(
            div().flex().flex_col().flex_1().min_h_0().child(page),
        )
    }

    /// Everything on a page. `small` is for the panel at the side.
    fn page_body(&self, page: &Note, small: bool, window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let sheet = Sheet::Note(page.id.clone());
        let cover = page.cover.as_ref().map(|picture| {
            // A short window leaves more of its height to the words.
            let height = match (small, self.viewport.height < px(700.)) {
                (true, _) | (_, true) => 168.,
                _ => 260.,
            };
            filled(format!("covers/{picture}.png"), |i| i).h(px(height)).w_full().flex_none()
        });
        let covered = cover.is_some();
        let (_, tint, _) = pill_colors(&page.tone);
        let menu = page.id.clone();
        let glyph = row()
            .id("note-icon")
            .flex_none()
            .cursor_pointer()
            .aria_label("Change icon")
            .map(|d| {
                if covered {
                    // The tile sits half on the cover.
                    d.size(px(64.)).mt(px(-33.)).justify_center().rounded(px(14.)).bg(rgb(tint)).child(self.note_icon(&page.id, 38.))
                } else {
                    d.size(px(52.)).mt(px(if small { 8. } else { 14. })).ml(px(-2.)).rounded(px(8.)).hover(|s| s.bg(rgb(HOVER))).child(self.note_icon(&page.id, 48.))
                }
            })
            .on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                cx.stop_propagation();
                this.open_menu_at(MenuKind::Icons(menu.clone()), e.position().x.into(), e.position().y.into());
                cx.notify();
            }));
        let size = if small { 26. } else { 36. };
        let hand = Hand { size, height: size + 8., ink: INK, mute: MUTE, weight: FontWeight::SEMIBOLD, done: false };
        let title = row().mt(px(12.)).mb(px(8.)).child(self.line(&sheet, Line::Title, "Untitled", hand, window, cx));
        let properties = self.properties(page, cx);
        let ruled = covered && !properties.is_empty();
        let blocks = self.block_list(&sheet, window, cx);
        let end = sheet.clone();
        let count = page.blocks.len();
        let rest = div()
            .id("below")
            .flex_1()
            .min_h(px(120.))
            .cursor_text()
            .drag_over::<DraggedBlock>(|s, _, _, _| s.border_t_2().border_color(rgb(ACCENT)))
            .on_drop(cx.listener({
                let sheet = sheet.clone();
                move |this, dragged: &DraggedBlock, _, cx| {
                    this.move_block(&sheet, dragged.at, count);
                    cx.notify();
                }
            }))
            .on_mouse_down(MouseButton::Left, cx.listener(move |this, _: &MouseDownEvent, _, cx| {
                cx.stop_propagation();
                this.write_below(&end);
                cx.notify();
            }));
        let pad = if small { 56. } else { 72. };
        let column = col()
            .flex_1()
            .w_full()
            .max_w(px(COLUMN + 2. * pad))
            .mx_auto()
            .px(px(pad))
            .pb(px(32.))
            .child(glyph)
            .child(title)
            .children(properties)
            .when(ruled, |d| d.child(div().h(px(1.)).mt(px(10.)).mb(px(16.)).flex_none().bg(rgb(LINE))))
            .when(!ruled, |d| d.child(div().h(px(8.)).flex_none()))
            .children(blocks)
            .child(rest);
        let id = SharedString::from(format!("scroll {}", page.id));
        col().id(id).flex_1().min_w_0().min_h_0().overflow_y_scroll().children(cover).child(column)
    }

    /// A click below the text goes on writing there.
    fn write_below(&mut self, sheet: &Sheet) {
        let Some(blocks) = self.blocks_mut(sheet) else { return };
        if !blocks.last().is_some_and(|b| b.kind == BlockKind::Text && b.text.is_empty()) {
            blocks.push(Block::new(BlockKind::Text, ""));
        }
        let last = blocks.len() - 1;
        self.write_at(sheet.clone(), Line::Block(last), 0);
    }

    fn properties(&self, page: &Note, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let line = |icon_name: &str, label: SharedString, value: AnyElement| {
            row()
                .h(px(30.))
                .flex_none()
                .child(row().w(px(160.)).flex_none().gap(px(8.)).child(icon(icon_name, 16., MUTE)).child(text(BODY, MUTE, label)))
                .child(row().flex_1().min_w_0().child(value))
                .into_any_element()
        };
        let people = |ids: &[SharedString]| {
            let people = ids.iter().map(|id| {
                let person = self.person(id);
                row().gap(px(8.)).flex_none().child(avatar_of(person, 20.)).child(person.name.clone())
            });
            row().gap(px(9.)).children(people.collect::<Vec<_>>()).into_any_element()
        };
        let mut rows = Vec::new();
        if let Some(card) = &page.card {
            let stage = self.stage_of(page).map_or("grey".into(), |s| s.tone.clone());
            let id = page.id.clone();
            let open = pill(card.stage.clone(), &stage).id("card-stage").cursor_pointer().on_click(cx.listener(
                move |this, e: &gpui::ClickEvent, _, cx| {
                    cx.stop_propagation();
                    this.open_menu_at(MenuKind::Card(id.clone()), e.position().x.into(), e.position().y.into());
                    cx.notify();
                },
            ));
            rows.push(line("circle-dot", "Stage".into(), open.into_any_element()));
            if !card.amount.is_empty() {
                rows.push(line("list", "How many".into(), div().child(card.amount.clone()).into_any_element()));
            }
            if !card.date.is_empty() {
                rows.push(line("calendar", "Date".into(), div().child(card.date.clone()).into_any_element()));
            }
            rows.push(line("user", "Who's on it".into(), people(std::slice::from_ref(&card.who))));
        }
        for property in &page.properties {
            let value = match &property.value {
                Value::Status(status) => {
                    let tone = STATUSES.iter().find(|(name, _)| status == *name).map_or("grey", |(_, tone)| *tone);
                    let id = page.id.clone();
                    pill(status.clone(), tone)
                        .id("status")
                        .cursor_pointer()
                        .on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                            cx.stop_propagation();
                            this.open_menu_at(MenuKind::Status(id.clone()), e.position().x.into(), e.position().y.into());
                            cx.notify();
                        }))
                        .into_any_element()
                }
                Value::People(ids) => people(ids),
                Value::Text(value) => div().truncate().child(value.clone()).into_any_element(),
                Value::Files(files) => {
                    let chips = files.iter().map(|file| {
                        let to = file.clone();
                        row()
                            .id(file.clone())
                            .h(px(22.))
                            .pl(px(4.))
                            .pr(px(7.))
                            .gap(px(6.))
                            .min_w_0()
                            .rounded(px(5.))
                            .bg(rgb(HOVER))
                            .cursor_pointer()
                            .hover(|s| s.bg(rgb(SEGMENT)))
                            .child(type_icon(file, false, true, 16.))
                            .child(text(BODY, INK, self.sheet_name(&Sheet::File(file.clone()))))
                            .on_click(Self::on(cx, move |this| this.open_file(&to)))
                    });
                    row().min_w_0().gap(px(8.)).children(chips.collect::<Vec<_>>()).into_any_element()
                }
            };
            rows.push(line(&property.icon, property.name.clone(), value));
        }
        rows
    }

    /// Opens a file where people can be in it together, or shows where it is.
    pub fn open_file(&mut self, file: &SharedString) {
        if self.data.papers.iter().any(|p| p.file == *file) {
            self.go(Screen::Together(file.clone()));
        } else if let Some(folder) = self.holder(file) {
            self.show(folder, file.clone());
        }
    }

    // ---- Blocks on the page ----

    fn block_list(&self, sheet: &Sheet, window: &Window, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let blocks = self.blocks(sheet);
        blocks.iter().enumerate().map(|(i, block)| self.block(sheet, i, block, window, cx)).collect()
    }

    fn block(&self, sheet: &Sheet, i: usize, block: &Block, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let body = Hand { size: 15., height: 24., ink: INK, mute: MUTE, weight: FontWeight::NORMAL, done: false };
        let here = self.writing.as_ref().filter(|w| w.sheet == *sheet);
        let on = here.is_some_and(|w| matches!(w.line, Line::Block(n) | Line::Inside(n) | Line::Cell(n, ..) if n == i));
        let line = |hint, hand, cx: &mut Context<Self>| self.line(sheet, Line::Block(i), hint, hand, window, cx);
        let toggle = || {
            let sheet = sheet.clone();
            move |this: &mut Self| {
                if let Some(block) = this.blocks_mut(&sheet).and_then(|b| b.get_mut(i)) {
                    block.on ^= true;
                    this.touch(&sheet);
                }
            }
        };
        let item = |first: AnyElement| {
            row().items_start().py(px(4.)).gap(px(10.)).child(row().h(px(24.)).w(px(16.)).flex_none().justify_center().child(first))
        };
        let content = match block.kind {
            BlockKind::Text => {
                let hint = if on || self.blocks(sheet).len() == 1 { "Write, or press / for blocks" } else { "" };
                row().py(px(4.)).child(line(hint, body, cx))
            }
            BlockKind::Heading => {
                let hand = Hand { size: 22., height: 30., weight: FontWeight::SEMIBOLD, ..body };
                row().pt(px(20.)).pb(px(6.)).child(line("Heading 1", hand, cx))
            }
            BlockKind::Subheading => {
                let hand = Hand { size: 18., height: 26., weight: FontWeight::SEMIBOLD, ..body };
                row().pt(px(16.)).pb(px(4.)).child(line("Heading 2", hand, cx))
            }
            BlockKind::Bullets => {
                let mark = div().size(px(5.)).rounded_full().bg(rgb(INK));
                item(mark.into_any_element()).child(line("List", body, cx))
            }
            BlockKind::Todo => {
                let tick = row()
                    .id("tick")
                    .size(px(16.))
                    .justify_center()
                    .rounded(px(3.))
                    .cursor_pointer()
                    .map(|d| if block.on { d.bg(rgb(ACCENT)).child(icon("check", 12., 0xffffff.into())) } else { d.border(px(1.5)).border_color(rgb(MUTE)) })
                    .aria_label("Done")
                    .on_click(Self::on(cx, toggle()));
                item(tick.into_any_element()).child(line("To-do", Hand { done: block.on, ..body }, cx))
            }
            BlockKind::Toggle => {
                let chevron = row()
                    .id("unfold")
                    .size(px(20.))
                    .flex_none()
                    .justify_center()
                    .rounded(px(4.))
                    .cursor_pointer()
                    .hover(|s| s.bg(rgb(HOVER)))
                    .child(icon(if block.on { "chevron-down" } else { "chevron-right" }, 16., INK))
                    .aria_label("Show or hide what's inside")
                    .on_click(Self::on(cx, toggle()));
                let inside = block.on.then(|| {
                    row().pl(px(26.)).pb(px(4.)).child(self.line(sheet, Line::Inside(i), "Write what goes inside", body, window, cx))
                });
                col().child(item(chevron.into_any_element()).child(line("Toggle", body, cx))).children(inside)
            }
            BlockKind::Quote => row().my(px(4.)).pl(px(14.)).py(px(2.)).border_l_2().border_color(rgb(INK)).child(line("Quote", body, cx)),
            BlockKind::Callout => row()
                .items_start()
                .my(px(4.))
                .px(px(16.))
                .py(px(14.))
                .gap(px(12.))
                .rounded(px(6.))
                .bg(rgb(HOVER))
                .child(row().h(px(24.)).flex_none().child(icon("lightbulb", 20., WARN)))
                .child(line("Callout", body, cx)),
            BlockKind::Table => self.table_block(sheet, i, block, window, cx),
            BlockKind::File => self.file_block(sheet, i, block, cx),
            BlockKind::Photos => self.photo_block(sheet, i, block, cx),
        };
        let group = SharedString::from(format!("block {sheet:?} {i}"));
        let label: SharedString = match block.kind {
            _ if !block.text.is_empty() => block.text.clone(),
            BlockKind::File | BlockKind::Photos => block.names.first().cloned().unwrap_or("File".into()),
            _ => "Empty line".into(),
        };
        let first_line = match block.kind {
            BlockKind::Heading => 24.,
            BlockKind::Subheading => 19.,
            BlockKind::Callout => 21.,
            _ => 5.,
        };
        let handle = |id: &'static str, icon_name| {
            row()
                .id(id)
                .size(px(20.))
                .justify_center()
                .rounded(px(4.))
                .cursor_pointer()
                .hover(|s| s.bg(rgb(HOVER)))
                .child(icon(icon_name, 16., MUTE))
        };
        let (add, menu, dragged) = (sheet.clone(), sheet.clone(), DraggedBlock { sheet: sheet.clone(), at: i, label });
        let handles = row()
            .absolute()
            .top(px(first_line))
            .left(px(-48.))
            .when(!on, |d| d.invisible().group_hover(group.clone(), |s| s.visible()))
            .child(
                handle("add-below", "plus")
                    .aria_label("Add a block below")
                    .tooltip(tip("Add a block below"))
                    .on_click(Self::on(cx, move |this| this.add_below(&add, i))),
            )
            .child(
                handle("grip", "grip-vertical")
                    .aria_label("Drag to move, or click for more")
                    .on_drag(dragged, |dragged, at, _, cx| Held::new(dragged.label.clone(), at, cx))
                    .on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                        cx.stop_propagation();
                        // To the left of the line, so the text stays readable.
                        this.open_menu_at(MenuKind::Block(menu.clone(), i), f32::from(e.position().x) - 262., f32::from(e.position().y) - 10.);
                        cx.notify();
                    })),
            );
        let writer = block.writer.as_ref().map(|id| self.person(id)).filter(|p| self.is_here(p)).map(|person| {
            div()
                .absolute()
                .top(px(first_line + 1.))
                .left(px(-32.))
                .when(on, |d| d.invisible())
                .group_hover(group.clone(), |s| s.invisible())
                .child(avatar_of(person, 20.))
        });
        let (to, right) = (sheet.clone(), sheet.clone());
        div()
            .group(group)
            .id(("block", i))
            .relative()
            .flex_none()
            // Reaches the handles, so they don't vanish on the way there.
            .ml(px(-48.))
            .pl(px(48.))
            .drag_over::<DraggedBlock>(|s, _, _, _| s.border_t_2().border_color(rgb(ACCENT)))
            .on_drop(cx.listener(move |this, dragged: &DraggedBlock, _, cx| {
                if dragged.sheet == to {
                    this.move_block(&to, dragged.at, i);
                }
                cx.notify();
            }))
            .on_mouse_down(MouseButton::Right, cx.listener(move |this, e: &MouseDownEvent, _, cx| {
                cx.stop_propagation();
                this.open_menu_at(MenuKind::Block(right.clone(), i), e.position.x.into(), e.position.y.into());
                cx.notify();
            }))
            .child(div().relative().child(content).child(handles).children(writer))
            .into_any_element()
    }

    fn table_block(&self, sheet: &Sheet, i: usize, block: &Block, window: &Window, cx: &mut Context<Self>) -> Div {
        let hand = |r: usize| Hand {
            size: 14.,
            height: 20.,
            ink: INK,
            mute: MUTE,
            weight: if r == 0 { FontWeight::MEDIUM } else { FontWeight::NORMAL },
            done: false,
        };
        let rows = block.rows.iter().enumerate().map(|(r, cells)| {
            let cells = cells.iter().enumerate().map(|(c, _)| {
                row().flex_1().min_w_0().px(px(10.)).py(px(7.)).when(c > 0, |d| d.border_l_1().border_color(rgb(LINE))).child(
                    self.line(sheet, Line::Cell(i, r, c), "", hand(r), window, cx),
                )
            });
            row().items_stretch().when(r == 0, |d| d.bg(rgb(SUB))).when(r > 0, |d| d.border_t_1().border_color(rgb(LINE))).children(cells.collect::<Vec<_>>())
        });
        let rows: Vec<_> = rows.collect();
        let add = |id: &'static str, label: &'static str, column: bool, cx: &mut Context<Self>| {
            let sheet = sheet.clone();
            text(NOTE, MUTE, label).id(id).cursor_pointer().hover(|s| s.text_color(rgb(INK))).on_click(Self::on(cx, move |this| {
                let Some(block) = this.blocks_mut(&sheet).and_then(|b| b.get_mut(i)) else { return };
                if column {
                    block.rows.iter_mut().for_each(|row| row.push(SharedString::default()));
                } else {
                    let wide = block.rows.first().map_or(1, |r| r.len());
                    block.rows.push(vec![SharedString::default(); wide]);
                }
            }))
        };
        col()
            .my(px(6.))
            .gap(px(6.))
            .child(col().rounded(px(6.)).border_1().border_color(rgb(LINE)).overflow_hidden().children(rows))
            .child(row().gap(px(14.)).child(add("add-row", "Add a row", false, cx)).child(add("add-column", "Add a column", true, cx)))
    }

    /// A line to click when a block has no file yet.
    fn choose_line(&self, sheet: &Sheet, i: usize, icon_name: &str, label: &'static str, cx: &mut Context<Self>) -> Div {
        let sheet = sheet.clone();
        div().py(px(4.)).child(
            row()
                .id("choose")
                .h(px(40.))
                .px(px(12.))
                .gap(px(10.))
                .rounded(px(6.))
                .bg(rgb(SUB))
                .cursor_pointer()
                .hover(|s| s.bg(rgb(HOVER)))
                .child(icon(icon_name, 16., MUTE))
                .child(text(BODY, MUTE, label))
                .on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                    cx.stop_propagation();
                    this.open_menu_at(MenuKind::Choose(sheet.clone(), i), e.position().x.into(), f32::from(e.position().y) + 12.);
                    cx.notify();
                })),
        )
    }

    fn file_block(&self, sheet: &Sheet, i: usize, block: &Block, cx: &mut Context<Self>) -> Div {
        let Some(file) = block.names.first() else {
            return self.choose_line(sheet, i, "file", "Choose a file from your libraries", cx);
        };
        let place = self.holder(file).map(|(at, _)| self.library_at(at).name.clone());
        let place = place.map_or("It isn't in your libraries any more".into(), |name| format!("Always the latest version from {name}"));
        let working = self.working_in(file).first().map(|(person, doing)| (*person, *doing));
        let working = working.map(|(person, _): (&Person, &Doing)| {
            let doing = if Self::together_verb(file).starts_with("Mark") { "marking it up" } else { "editing it" };
            row().gap(px(6.)).child(avatar_of(person, 16.)).child(note(format!("{} is {doing} now", person.first())))
        });
        let to = file.clone();
        let picture = self.picture_of(file).map(|path| {
            filled(path, |i| i.rounded_r(px(5.)))
                .w(px(150.))
                .h_full()
                .flex_none()
                .border_l_1()
                .border_color(rgb(LINE2))
        });
        div().py(px(8.)).child(
            row()
                .id("file-card")
                .h(px(86.))
                .rounded(px(6.))
                .border_1()
                .border_color(rgb(LINE2))
                .overflow_hidden()
                .cursor_pointer()
                .hover(|s| s.bg(rgb(SUB)))
                .child(
                    col()
                        .flex_1()
                        .min_w_0()
                        .px(px(16.))
                        .gap(px(3.))
                        .child(name(file.clone()))
                        .child(note(place))
                        .children(working),
                )
                .children(picture)
                .on_click(Self::on(cx, move |this| this.open_file(&to))),
        )
    }

    fn photo_block(&self, sheet: &Sheet, i: usize, block: &Block, cx: &mut Context<Self>) -> Div {
        if block.names.is_empty() {
            return self.choose_line(sheet, i, "image", "Choose photos from your libraries", cx);
        }
        let photos = block.names.iter().filter_map(|name| Some((name.clone(), self.picture_of(name)?)));
        let photos = photos.map(|(name, path)| {
            filled(path, |i| i.rounded(px(4.)))
                .id(name.clone())
                .h(px(136.))
                .min_w_0()
                .rounded(px(4.))
                .cursor_pointer()
                .on_click(Self::on(cx, move |this| this.open(Dialog::Look(name.clone()))))
        });
        div().py(px(6.)).child(div().grid().grid_cols(block.names.len().clamp(2, 3) as u16).gap(px(6.)).children(photos.collect::<Vec<_>>()))
    }

    // ---- The board ----

    /// The stage of a card, from the board it's on.
    pub fn stage_of(&self, page: &Note) -> Option<&Stage> {
        let board = self.note_at(page.parent.as_ref()?)?;
        let stage = &page.card.as_ref()?.stage;
        board.stages.iter().find(|s| s.name == *stage)
    }

    /// The cards that pass the filter, in the order that was asked for.
    fn cards(&self, board: &Note) -> Vec<(&Note, &Card)> {
        let wanted = self.typed("find-card").to_lowercase();
        let who = self.picked("board-who", "Anyone");
        let cards = self.data.notes.iter().filter(|n| n.parent.as_ref() == Some(&board.id));
        let cards = cards.filter_map(|n| n.card.as_ref().map(|c| (n, c)));
        let mut cards: Vec<_> = cards
            .filter(|(n, c)| n.title.to_lowercase().contains(&wanted) && (who == "Anyone" || self.person(&c.who).name == who))
            .collect();
        match self.picked("board-sort", "By hand").as_ref() {
            "Name" => cards.sort_by_key(|(n, _)| n.title.to_lowercase()),
            // The year starts in December here, with the oldest date.
            "Date" => cards.sort_by_key(|(_, c)| day_and_month(&c.date).map_or((99, 99), |(d, m)| ((m + 1) % 12, d))),
            _ => {}
        }
        cards
    }

    fn board(&self, page: &Note, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let sheet = Sheet::Note(page.id.clone());
        let hand = Hand { size: 36., height: 44., ink: INK, mute: MUTE, weight: FontWeight::SEMIBOLD, done: false };
        let title = row()
            .flex_none()
            .gap(px(12.))
            .child(self.note_icon(&page.id, 32.))
            .child(self.line(&sheet, Line::Title, "Untitled", hand, window, cx));
        let view = self.picked("board-view", "Board");
        let tabs = [("kanban", "Board"), ("table", "Table"), ("calendar", "Calendar")].map(|(icon_name, label)| {
            let on = view == label;
            row()
                .id(label)
                .h_full()
                .px(px(8.))
                .gap(px(6.))
                .cursor_pointer()
                .border_b_1()
                .border_color(if on { rgb(INK) } else { rgba(0) })
                .child(icon(icon_name, 16., if on { INK } else { MUTE }))
                .child(name(label).text_color(rgb(if on { INK } else { MUTE })))
                .on_click(Self::on(cx, move |this| {
                    this.picks.insert("board-view".into(), label.into());
                }))
        });
        let finding = self.picked("board-find", "closed") == "open";
        let tool = |id: &'static str, icon_name, label: &'static str, on: bool, kind: MenuKind, cx: &mut Context<Self>| {
            icon_button(id, icon_name, if on { ACCENT_INK } else { MUTE }).aria_label(label).tooltip(tip(label)).on_click(cx.listener(
                move |this, e: &gpui::ClickEvent, _, cx| {
                    cx.stop_propagation();
                    this.open_menu_at(kind.clone(), f32::from(e.position().x) - 100., f32::from(e.position().y) + 18.);
                    cx.notify();
                },
            ))
        };
        let find = icon_button("find-toggle", "search", if finding { INK } else { MUTE }).aria_label("Find a card").tooltip(tip("Find a card")).on_click(
            Self::on(cx, move |this| {
                this.picks.insert("board-find".into(), if finding { "closed" } else { "open" }.into());
                this.fill("find-card", "", false);
            }),
        );
        let field = finding.then(|| {
            row().w(px(150.)).h(px(28.)).px(px(8.)).rounded(px(6.)).border_1().border_color(rgb(LINE2)).child(self.input("find-card", "Find a card", window, cx))
        });
        let board = page.id.clone();
        let new = button("new-card", None, "New", Style::Accent)
            .h(px(28.))
            .font_weight(FontWeight::MEDIUM)
            .child(icon("chevron-down", 14., 0xffffff.into()))
            .on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                cx.stop_propagation();
                this.open_menu_at(MenuKind::NewCard(board.clone()), f32::from(e.position().x) - 150., f32::from(e.position().y) + 20.);
                cx.notify();
            }));
        let tools = row()
            .flex_none()
            .gap(px(4.))
            .children(field)
            .child(tool("filter", "list-filter", "Filter", self.picked("board-who", "Anyone") != "Anyone", MenuKind::BoardWho, cx))
            .child(tool("sort", "arrow-down-up", "Sort", self.picked("board-sort", "By hand") != "By hand", MenuKind::BoardSort, cx))
            .child(find)
            .child(div().w(px(4.)))
            .child(new);
        let bar = row()
            .h(px(40.))
            .flex_none()
            .justify_between()
            .border_b_1()
            .border_color(rgb(LINE))
            .child(row().h_full().gap(px(4.)).children(tabs))
            .child(tools);
        let cards = self.cards(page);
        let content = match view.as_ref() {
            "Table" => self.board_table(&cards, cx),
            "Calendar" => self.board_calendar(&cards, cx),
            _ => self.columns_of(page, &cards, cx),
        };
        let pad = if self.narrow() { 24. } else { 40. };
        col()
            .id(SharedString::from(format!("scroll {}", page.id)))
            .flex_1()
            .min_w_0()
            .min_h_0()
            .overflow_y_scroll()
            .px(px(pad))
            .pt(px(20.))
            .pb(px(24.))
            .gap(px(14.))
            .child(title)
            .child(bar)
            .child(content)
            .into_any_element()
    }

    fn columns_of(&self, page: &Note, cards: &[(&Note, &Card)], cx: &mut Context<Self>) -> AnyElement {
        let sheet = Sheet::Note(page.id.clone());
        let columns = page.stages.iter().enumerate().map(|(i, stage)| {
            let inside: Vec<_> = cards.iter().filter(|(_, c)| c.stage == stage.name).collect();
            let (color, ..) = pill_colors(&stage.tone);
            let (add, plus, menu) = ((page.id.clone(), stage.name.clone()), (page.id.clone(), stage.name.clone()), (page.id.clone(), stage.name.clone()));
            let small = |id: &'static str, icon_name| icon_button(id, icon_name, MUTE).size(px(20.));
            let head = row()
                .h(px(24.))
                .flex_none()
                .gap(px(8.))
                .child(pill(stage.name.clone(), &stage.tone))
                .child(text(NOTE, MUTE, inside.len().to_string()))
                .child(div().flex_1())
                .child(small("stage-more", "ellipsis").aria_label("More").on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                    cx.stop_propagation();
                    this.open_menu_at(MenuKind::Stage(menu.0.clone(), menu.1.clone()), e.position().x.into(), f32::from(e.position().y) + 12.);
                    cx.notify();
                })))
                .child(small("stage-add", "plus").aria_label("New page").on_click(Self::on(cx, move |this| this.new_card(&plus.0, plus.1.clone()))));
            let to = stage.name.clone();
            let cards = inside.into_iter().map(|(note, card)| self.board_card(&sheet, note, card, cx));
            let cards: Vec<_> = cards.collect();
            col()
                .id(("stage", i))
                .w(px(250.))
                .flex_none()
                .p(px(8.))
                .gap(px(8.))
                .rounded(px(10.))
                .border_1()
                .border_color(rgba(0))
                .bg(alpha(color, 0.08))
                .drag_over::<DraggedCard>(|s, _, _, _| s.border_color(rgb(ACCENT)))
                .on_drop(cx.listener(move |this, dragged: &DraggedCard, _, cx| {
                    this.move_card(&dragged.0, &to);
                    cx.notify();
                }))
                .child(head)
                .children(cards)
                .child(
                    row()
                        .id("new-page")
                        .h(px(28.))
                        .px(px(8.))
                        .gap(px(6.))
                        .flex_none()
                        .rounded(px(6.))
                        .cursor_pointer()
                        .hover(|s| s.bg(rgb(HOVER)))
                        .child(icon("plus", 14., MUTE))
                        .child(text(BODY, MUTE, "New page"))
                        .on_click(Self::on(cx, move |this| this.new_card(&add.0, add.1.clone()))),
                )
        });
        let columns: Vec<_> = columns.collect();
        row().id("columns").flex_none().w_full().items_start().gap(px(10.)).overflow_x_scroll().children(columns).into_any_element()
    }

    fn board_card(&self, board: &Sheet, page: &Note, card: &Card, cx: &mut Context<Self>) -> AnyElement {
        let who = self.person(&card.who);
        let mut detail = card.amount.to_string();
        if !card.date.is_empty() {
            let by = if card.stage == "To order" { "by " } else { "" };
            detail = if detail.is_empty() { format!("{by}{}", card.date) } else { format!("{detail}, {by}{}", card.date) };
        }
        let pointing = self.people_in(board).into_iter().find(|(p, d)| p.id != self.data.user && d.card.as_ref() == Some(&page.id));
        let picture = page.cover.as_ref().map(|cover| {
            filled(format!("pictures/{cover}.png"), |i| i.rounded_t(px(7.))).h(px(104.)).flex_none()
        });
        let (id, menu) = (page.id.clone(), page.id.clone());
        let title = self.note_title(&page.id);
        let held = title.clone();
        col()
            .id(SharedString::from(format!("card {}", page.id)))
            .relative()
            .flex_none()
            .rounded(px(8.))
            .border_1()
            .border_color(rgb(LINE))
            .bg(rgb(HOVER))
            .cursor_pointer()
            .hover(|s| s.border_color(rgb(LINE2)))
            .children(picture)
            .child(
                col().px(px(12.)).pt(px(11.)).pb(px(10.)).gap(px(6.)).child(name(title)).child(
                    row().h(px(20.)).gap(px(8.)).child(note(detail).flex_1()).child(avatar_of(who, 20.)),
                ),
            )
            .children(pointing.map(|(person, _)| div().absolute().left(px(126.)).top(px(58.)).child(pointer(person))))
            .on_drag(DraggedCard(page.id.clone()), move |_, at, _, cx| Held::new(held.clone(), at, cx))
            .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Card(menu), cx))
            .on_click(Self::on(cx, move |this| this.go(Screen::Note(id.clone()))))
            .into_any_element()
    }

    fn board_table(&self, cards: &[(&Note, &Card)], cx: &mut Context<Self>) -> AnyElement {
        let widths = self.columns([150., 150., 150., 180.]);
        let rows = cards.iter().map(|(page, card)| {
            let who = self.person(&card.who);
            let tone = self.stage_of(page).map_or("grey".into(), |s| s.tone.clone());
            let id = page.id.clone();
            table_row(&widths, ROW, vec![
                row().gap(px(10.)).min_w_0().child(self.note_icon(&page.id, 16.)).child(name(self.note_title(&page.id))).into_any_element(),
                pill(card.stage.clone(), &tone).into_any_element(),
                note(card.amount.clone()).into_any_element(),
                note(card.date.clone()).into_any_element(),
                row().gap(px(8.)).min_w_0().child(avatar_of(who, 20.)).child(text(NOTE, INK, who.name.clone())).into_any_element(),
            ])
            .id(SharedString::from(format!("row {id}")))
            .flex_none()
            .cursor_pointer()
            .hover(|s| s.bg(rgb(SUB)))
            .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Card(id.clone()), cx))
            .on_click(Self::on(cx, move |this| this.go(Screen::Note(id.clone()))))
        });
        let head = table_head(&widths, &["Name", "Stage", "How many", "Date", "Who"]).flex_none();
        table(Some(head), rows.collect::<Vec<_>>()).flex_none().into_any_element()
    }

    fn board_calendar(&self, cards: &[(&Note, &Card)], cx: &mut Context<Self>) -> AnyElement {
        // Months from January 2027, which is where the sample's dates are.
        let shift: i32 = self.picked("board-month", "0").parse().unwrap_or(0);
        let (year, month) = (2027 + shift.div_euclid(12), shift.rem_euclid(12) as usize);
        let (first, days) = month_shape(year, month);
        let step = |id: &'static str, icon_name, label: &'static str, by: i32, cx: &mut Context<Self>| {
            icon_button(id, icon_name, MUTE).aria_label(label).on_click(Self::on(cx, move |this| {
                this.picks.insert("board-month".into(), (shift + by).to_string().into());
            }))
        };
        let head = row()
            .flex_none()
            .gap(px(4.))
            .child(heading(format!("{} {year}", month_name(month))).flex_1())
            .child(step("month-back", "arrow-left", "Earlier", -1, cx))
            .child(step("month-on", "arrow-right", "Later", 1, cx));
        let names = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];
        let names = names.map(|day| text(SMALL, MUTE, day).px(px(8.)).pb(px(6.)).font_weight(FontWeight::MEDIUM));
        let cells = (first + days).div_ceil(7) * 7;
        let cells = (0..cells).map(|n| {
            let day = (n + 1).checked_sub(first).filter(|d| (1..=days).contains(d));
            let on_day = cards.iter().filter(|(_, c)| day_and_month(&c.date).is_some_and(|(d, m)| Some(d) == day && m == month));
            // The sample has no years, so its dates belong to one winter.
            let on_day = on_day.filter(|_| (year, month) == (2026, 11) || (year == 2027 && month < 11));
            let chips = on_day.map(|(page, _)| {
                let tone = self.stage_of(page).map_or("grey".into(), |s| s.tone.clone());
                let (color, bg, ink) = pill_colors(&tone);
                let id = page.id.clone();
                row()
                    .id(SharedString::from(format!("day {id}")))
                    .h(px(20.))
                    .px(px(5.))
                    .gap(px(5.))
                    .flex_none()
                    .rounded(px(4.))
                    .bg(rgb(bg))
                    .cursor_pointer()
                    .child(dot(rgb(color)))
                    .child(text(SMALL, ink.into(), self.note_title(&page.id)))
                    .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Card(id.clone()), cx))
                    .on_click(Self::on(cx, move |this| this.go(Screen::Note(id.clone()))))
            });
            col()
                .h(px(88.))
                .min_w_0()
                .p(px(6.))
                .gap(px(3.))
                .border_r_1()
                .border_b_1()
                .border_color(rgb(LINE))
                .when(day.is_none(), |d| d.child(hatch(LINE).size_full()))
                .children(day.map(|d| text(SMALL, MUTE, d.to_string())))
                .children(chips.collect::<Vec<_>>())
        });
        let grid = div().grid().grid_cols(7).border_t_1().border_l_1().border_color(rgb(LINE)).children(cells.collect::<Vec<_>>());
        col().flex_none().gap(px(10.)).child(head).child(col().child(div().grid().grid_cols(7).children(names)).child(grid)).into_any_element()
    }
}
