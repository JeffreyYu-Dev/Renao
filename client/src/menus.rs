//! Right-click menus, and the commands they share with buttons, shortcuts and
//! the command palette.

use gpui::{
    AnyElement, App, ClipboardItem, Context, Div, Keystroke, Modifiers, MouseDownEvent, Pixels, Point, Rgba,
    SharedString, Window, anchored, deferred, div, point, prelude::*, px,
};

use std::path::PathBuf;

use crate::{
    MAC, Naming, Renao, Screen, Toast,
    blocks::{KINDS, is_text},
    data::{BlockKind, File, Place, Sheet},
    dialogs::Dialog,
    disk_browser::SHOW,
    files::{Folder, Sort},
    notes::{ICONS, PRIVATE, STATUSES, pill_colors, tone_color},
    settings::Tab,
    together::ZOOMS,
    ui::*,
};

type At = (usize, usize);

/// A change to one block of a page or a document.
#[derive(Clone, Debug, PartialEq)]
pub enum Edit {
    Into(BlockKind),
    /// Makes a page of it, inside this one.
    Page,
    Comment,
    CopyLink,
    Duplicate,
    MoveTo(SharedString),
    Delete,
    /// Shows this file in it, or stops showing it.
    Put(SharedString),
}

#[derive(Clone, Debug, PartialEq)]
pub enum Act {
    // The selected files.
    Open,
    Look,
    Keep,
    Versions,
    Ask,
    Share,
    CopyLink,
    Label(SharedString),
    Star,
    Rename,
    Duplicate,
    Move,
    Delete,
    NewFolderWith,
    Together,
    AddToNote(SharedString),
    AddToNewNote,
    // The open folder.
    SelectAll,
    NewFolder,
    NewFolderInside,
    AddFiles,
    View(&'static str),
    Sort(Sort),
    KeepFolder,
    ShareFolder,
    // A library.
    OpenLibrary(At),
    NewFolderIn(At),
    LibraryHistory(At),
    KeepLibrary(At),
    ShareLibrary(At),
    StarLibrary(At),
    RenameLibrary(At),
    LeaveLibrary(At),
    // Recently deleted.
    PutBack,
    PutBackIn,
    DeleteForGood,
    // A version of the open file.
    Compare(usize),
    GoBack(usize),
    NameVersion(usize),
    // A file that finished syncing.
    HistoryOf(PathBuf),
    ShowSynced(PathBuf),
    // A real folder.
    OpenFolder(PathBuf),
    NewFolderAt(PathBuf),
    SaveVersion(usize),
    CopyVersion(usize),
    // Someone on the team.
    Changes(SharedString),
    Access(SharedString, SharedString),
    CopyEmail(SharedString),
    Remove(SharedString),
    Join(SharedString),
    TheirDevices(SharedString),
    // A page of notes.
    OpenNote(SharedString),
    OpenBeside(SharedString),
    /// Inside a page, or at the top of a library.
    NewNote(Option<SharedString>, Option<SharedString>),
    NewNoteInside,
    NoteIcon(SharedString, usize),
    NoteStatus(SharedString, &'static str),
    StarNote(SharedString),
    ShareNote(SharedString),
    CopyNote(SharedString),
    RenameNote(SharedString),
    DuplicateNote(SharedString),
    /// Into another page, or to the top of a library.
    MoveNote(SharedString, Option<SharedString>, SharedString),
    DeleteNote(SharedString),
    Block(Sheet, usize, Edit),
    // A card on a board.
    NewCard(SharedString, SharedString),
    CardStage(SharedString, SharedString),
    CardWho(SharedString, SharedString),
    CardDate(SharedString, &'static str),
    // A comment or a mark.
    Reply(usize),
    ThreadDone(usize),
    ThreadEdit(usize),
    ThreadDelete(usize),
    ThreadLink,
    Zoom(u32),
    /// Sets a dropdown or a filter.
    Pick(&'static str, SharedString),
    // A device.
    ConnectDevice,
    SeeDevice(usize),
    DeviceKeeps(usize),
    RenameDevice(usize),
    PauseDevice(usize),
    Disconnect(usize),
    // The app.
    Away,
    Invite,
    Settings,
    Pause,
    SignOut,
    NewLabel,
    /// For the selected files.
    NewLabelFor,
    /// Inside another one.
    NewLabelIn(SharedString),
    EditLabel(SharedString),
    DeleteLabel(SharedString),
    /// Answers a suggestion, with no label to leave the file as it is.
    Suggest(usize, Option<SharedString>),
    NewRule(SharedString),
    DeleteRule(usize),
    ShowFile(Folder, SharedString),
    NewLibrary,
    Go(Screen),
    /// Part of the design, but nothing in the sample can answer it.
    Nothing,
}

#[derive(Clone, Debug, PartialEq)]
pub enum MenuKind {
    /// The selection, whatever is in it.
    Files,
    Empty,
    Library(At),
    Deleted,
    Version(usize),
    /// A file that finished syncing.
    Synced(PathBuf),
    /// A real library.
    DiskLibrary(PathBuf),
    Person(SharedString),
    Account,
    Team,
    Label,
    /// A label in the sidebar or on its page.
    OneLabel(SharedString),
    /// A file on the page of its label.
    Labelled(Folder, SharedString),
    /// Every label, for a file that has none.
    Suggest(usize),
    /// A closer look at someone on the team.
    Who(SharedString),
    Note(SharedString),
    Icons(SharedString),
    Status(SharedString),
    Block(Sheet, usize),
    TurnInto(Sheet, usize),
    /// Files for a block that shows some.
    Choose(Sheet, usize),
    Card(SharedString),
    NewCard(SharedString),
    /// A column of a board.
    Stage(SharedString, SharedString),
    BoardWho,
    BoardSort,
    Thread(usize),
    Zoom,
    Device(usize),
}

pub struct Menu {
    pub kind: MenuKind,
    at: Point<Pixels>,
    /// The item whose own menu is open.
    sub: Option<usize>,
}

enum Then {
    Do(Act),
    More(f32, Vec<Entry>),
}

struct Item {
    icon: Option<&'static str>,
    label: SharedString,
    keys: String,
    then: Then,
    check: bool,
    danger: bool,
    off: bool,
    dot: Option<Rgba>,
    /// Colours the icon.
    tint: Option<Color>,
    /// Belongs to the item above it.
    inner: bool,
}

/// An item, or a line between two groups of them.
type Entry = Option<Item>;

impl Item {
    fn keys(mut self, keys: &str) -> Self {
        self.keys = shortcut_label(keys);
        self
    }

    fn check(mut self, on: bool) -> Self {
        self.check = on;
        self
    }

    fn danger(mut self) -> Self {
        self.danger = true;
        self
    }

    fn off(mut self) -> Self {
        self.off = true;
        self
    }
}

fn item(icon: &'static str, label: impl Into<SharedString>, act: Act) -> Item {
    Item {
        icon: (!icon.is_empty()).then_some(icon),
        label: label.into(),
        keys: String::new(),
        then: Then::Do(act),
        check: false,
        danger: false,
        off: false,
        dot: None,
        tint: None,
        inner: false,
    }
}

fn more(icon: &'static str, label: &'static str, width: f32, entries: Vec<Entry>) -> Item {
    Item { then: Then::More(width, entries), ..item(icon, label, Act::Nothing) }
}

/// A shortcut as this system writes it: "⇧⌘M", or "Ctrl+Shift+M".
pub fn shortcut_label(keys: &str) -> String {
    if MAC {
        return keys.into();
    }
    let names = [("⌘", "Ctrl+"), ("⌥", "Alt+"), ("⇧", "Shift+")];
    let held: String = names.iter().filter(|(key, _)| keys.contains(key)).map(|(_, name)| *name).collect();
    let key = keys.trim_start_matches(['⌘', '⌥', '⇧']);
    held + match key {
        "⌫" => "Delete",
        "↩" => "Enter",
        key => key,
    }
}

/// Whether the key that shortcuts use is held.
pub fn command(modifiers: &Modifiers) -> bool {
    if MAC { modifiers.platform } else { modifiers.control }
}

impl Renao {
    pub fn open_menu_at(&mut self, kind: MenuKind, x: f32, y: f32) {
        self.menu = Some(Menu { kind, at: point(px(x), px(y)), sub: None });
    }

    /// Opens a menu where the mouse is.
    pub fn menu_on_click(&self, kind: MenuKind, cx: &mut Context<Self>) -> impl Fn(&MouseDownEvent, &mut Window, &mut App) + 'static {
        cx.listener(move |this, e: &MouseDownEvent, _, cx| {
            cx.stop_propagation();
            if let MenuKind::Labelled((library, path), name) = &kind {
                // What the menu does, it does to the selection.
                (this.library, this.path, this.selected) = (*library, path.clone(), vec![name.clone()]);
            }
            this.menu = Some(Menu { kind: kind.clone(), at: e.position, sub: None });
            cx.notify();
        })
    }

    /// Every label to pick from, with those inside another one below it.
    fn label_choices(&self, act: impl Fn(SharedString) -> Act, on: impl Fn(&SharedString) -> bool) -> Vec<Entry> {
        let choice = |l: &crate::data::Label| {
            let entry = item("", l.name.clone(), act(l.name.clone())).check(on(&l.name));
            let color = l.color.is_some().then(|| self.label_color(&l.name));
            Some(Item { dot: color, inner: color.is_none(), ..entry })
        };
        self.data.labels.iter().map(choice).collect()
    }

    fn label_items(&self) -> Vec<Entry> {
        let chosen = self.chosen();
        let mut items = self.label_choices(Act::Label, |name| !chosen.is_empty() && chosen.iter().all(|f| f.label == *name));
        items.push(None);
        items.push(Some(item("plus", "New label…", Act::NewLabelFor)));
        items
    }

    fn sort_items(&self) -> Vec<Entry> {
        Sort::ALL.iter().map(|&(sort, label)| Some(item("", label, Act::Sort(sort)).check(self.sort.0 == sort))).collect()
    }

    fn file_items(&self) -> Vec<Entry> {
        let chosen = self.chosen();
        let keep = |on| Some(item("laptop", "Keep on this computer", Act::Keep).check(on));
        let share = || Some(item("share", "Share…", Act::Share));
        let link = || Some(item("link", "Copy link", Act::CopyLink).keys("⌥⌘C"));
        let label = || Some(more("tag", "Label", 176., self.label_items()));
        let starred = chosen.iter().all(|f| f.starred);
        let star_label = if starred { "Remove from favourites" } else { "Add to favourites" };
        let favourite = || Some(item("star", star_label, Act::Star));
        let rename = || Some(item("pencil", "Rename", Act::Rename).keys("↩"));
        let duplicate = || Some(item("copy", "Duplicate", Act::Duplicate).keys("⌘D"));
        let move_to = || Some(item("folder-input", "Move to…", Act::Move).keys("⇧⌘M"));
        let delete = |label: String| Some(item("trash-2", label, Act::Delete).keys("⌘⌫").danger());
        let versions = || Some(item("history", "Version history", Act::Versions).keys("⌘Y"));
        let ask = || Some(item("message-circle", "Ask about this file", Act::Ask));
        let to_note = || Some(more("notebook-text", "Add to a note", 220., self.add_to_note_items()));
        match chosen.as_slice() {
            [File { folder: true, place, .. }] => vec![
                Some(item("folder-open", "Open", Act::Open).keys("⌘O")),
                Some(item("folder-plus", "New folder inside", Act::NewFolderInside)),
                Some(item("notebook-text", "New note inside", Act::NewNoteInside)),
                None,
                keep(place.local),
                share(),
                link(),
                label(),
                favourite(),
                None,
                rename(),
                duplicate(),
                move_to(),
                delete("Delete".into()),
            ],
            [File { place: Place { local: false, .. }, .. }] => vec![
                Some(item("cloud-download", "Download and open", Act::Open).keys("⌘O")),
                keep(false),
                None,
                versions(),
                ask(),
                None,
                share(),
                link(),
                to_note(),
                label(),
                None,
                rename(),
                move_to(),
                delete("Delete".into()),
            ],
            [file] => vec![
                Some(item("folder-open", "Open", Act::Open).keys("⌘O")),
                Some(more("external-link", "Open with", 176., vec![
                    Some(item("", "Default app", Act::Nothing)),
                    Some(item("", "Choose an app…", Act::Nothing)),
                ])),
                Some(item("eye", "Quick look", Act::Look).keys("Space")),
                Some(item("pen-line", Self::together_verb(&file.name), Act::Together)),
                None,
                keep(true),
                versions(),
                ask(),
                None,
                share(),
                link(),
                to_note(),
                label(),
                favourite(),
                None,
                rename(),
                duplicate(),
                move_to(),
                delete("Delete".into()),
            ],
            several => vec![
                Some(item("folder-open", format!("Open {} files", several.len()), Act::Open).keys("⌘O")),
                keep(several.iter().all(|f| f.place.local)),
                None,
                share(),
                to_note(),
                label(),
                favourite(),
                None,
                Some(item("folder-plus", "New folder with these", Act::NewFolderWith)),
                move_to(),
                delete(format!("Delete {} files", several.len())),
            ],
        }
    }

    /// The same for real files, with what can be done with those.
    fn disk_items(&self) -> Vec<Entry> {
        let Some(at) = self.open_path_now() else { return Vec::new() };
        let chosen = self.chosen_entries();
        // What isn't here yet can't be changed or opened.
        let here = chosen.iter().all(|entry| entry.here);
        let needs_it = |item: Item| Some(if here { item } else { item.off() });
        let show = |name: &str| Some(item("folder", SHOW, Act::ShowSynced(at.join(name))));
        let rename = || needs_it(item("pencil", "Rename", Act::Rename).keys("↩"));
        let duplicate = || needs_it(item("copy", "Duplicate", Act::Duplicate).keys("⌘D"));
        let move_to = || needs_it(item("folder-input", "Move to…", Act::Move).keys("⇧⌘M"));
        let delete = |label: String| needs_it(item("trash-2", label, Act::Delete).keys("⌘⌫").danger());
        match chosen.as_slice() {
            [folder] if folder.is_folder() => vec![
                Some(item("folder-open", "Open", Act::Open).keys("⌘O")),
                needs_it(item("folder-plus", "New folder inside", Act::NewFolderInside)),
                show(&folder.name),
                None,
                rename(),
                duplicate(),
                move_to(),
                delete("Delete".into()),
            ],
            [file] => vec![
                needs_it(item("folder-open", "Open", Act::Open).keys("⌘O")),
                show(&file.name),
                Some(item("history", "Version history", Act::Versions).keys("⌘Y")),
                None,
                rename(),
                duplicate(),
                move_to(),
                delete("Delete".into()),
            ],
            several => vec![
                needs_it(item("folder-open", format!("Open {} files", several.len()), Act::Open).keys("⌘O")),
                None,
                needs_it(item("folder-plus", "New folder with these", Act::NewFolderWith)),
                move_to(),
                delete(format!("Delete {} files", several.len())),
            ],
        }
    }

    fn view_items(&self) -> Vec<Entry> {
        let view = self.picked("view", "List");
        ["List", "Columns", "Gallery"].map(|v| Some(item("", v, Act::View(v)).check(view == v))).into()
    }

    fn add_to_note_items(&self) -> Vec<Entry> {
        let pages = self.data.notes.iter().filter(|n| n.card.is_none() && n.stages.is_empty()).take(6);
        let mut items: Vec<Entry> = pages.map(|n| Some(self.page_item(&n.id, Act::AddToNote(n.id.clone())))).collect();
        items.push(None);
        items.push(Some(item("plus", "New note…", Act::AddToNewNote).keys("⌥⌘N")));
        items
    }

    /// A page as an item, with its own icon.
    fn page_item(&self, id: &str, act: Act) -> Item {
        let (icon, tone) = self.note_at(id).map_or(("file".into(), "grey".into()), |n| (n.icon.clone(), n.tone.clone()));
        let icon = ICONS.iter().find(|(name, ..)| icon == *name).map_or("file", |(name, ..)| name);
        Item { tint: Some(tone_color(&tone)), ..item(icon, self.note_title(id), act) }
    }

    /// Everywhere a page can go: other pages, and the top of each library.
    fn note_items(&self, id: &SharedString) -> Vec<Entry> {
        let Some(page) = self.note_at(id) else { return Vec::new() };
        let inner = self.with_inner(id);
        let others = self.data.notes.iter().filter(|n| n.card.is_none() && n.stages.is_empty() && !inner.contains(&n.id));
        let others = others.filter(|n| page.parent.as_ref() != Some(&n.id));
        let into = |n: &crate::data::Note| self.page_item(&n.id, Act::MoveNote(id.clone(), Some(n.id.clone()), n.space.clone()));
        let mut to: Vec<Entry> = others.take(6).map(|n| Some(into(n))).collect();
        to.push(None);
        let libraries = self.libraries().map(|at| self.library_at(at).name.clone()).take(3);
        let tops = libraries.chain([PRIVATE.into()]).filter(|space| page.parent.is_some() || page.space != *space);
        to.extend(tops.map(|space| {
            let glyph = if space == PRIVATE { "user" } else { "folder" };
            Some(item(glyph, space.clone(), Act::MoveNote(id.clone(), None, space)))
        }));
        let star = if page.starred { "Remove from favourites" } else { "Add to favourites" };
        vec![
            Some(item("folder-open", "Open", Act::OpenNote(id.clone())).keys("⌘O")),
            Some(item("columns-3", "Open beside this one", Act::OpenBeside(id.clone()))),
            None,
            Some(item("plus", "Add a page inside", Act::NewNote(Some(id.clone()), None))),
            Some(more("palette", "Change icon", 176., self.icon_items(id))),
            Some(item("star", star, Act::StarNote(id.clone()))),
            None,
            Some(item("share", "Share…", Act::ShareNote(id.clone()))),
            Some(item("link", "Copy link", Act::CopyNote(id.clone())).keys("⌥⌘C")),
            Some(item("history", "Page history", Act::Nothing).keys("⌘Y")),
            None,
            Some(item("pencil", "Rename", Act::RenameNote(id.clone()))),
            Some(item("copy", "Duplicate", Act::DuplicateNote(id.clone())).keys("⌘D")),
            Some(more("folder-input", "Move to", 220., to)),
            Some(item("trash-2", "Delete", Act::DeleteNote(id.clone())).keys("⌘⌫").danger()),
        ]
    }

    fn icon_items(&self, id: &SharedString) -> Vec<Entry> {
        let now = self.note_at(id).map(|n| (n.icon.clone(), n.tone.clone()));
        let icons = ICONS.iter().enumerate().map(|(i, &(icon, tone, label))| {
            let on = now.as_ref().is_some_and(|(name, color)| name == icon && color == tone);
            Some(Item { tint: Some(tone_color(tone)), ..item(icon, label, Act::NoteIcon(id.clone(), i)).check(on) })
        });
        icons.collect()
    }

    fn kind_items(&self, sheet: &Sheet, i: usize) -> Vec<Entry> {
        let now = self.blocks(sheet).get(i).map(|b| b.kind);
        let kinds = KINDS.iter().filter(|(kind, ..)| is_text(*kind));
        let into = |kind| Act::Block(sheet.clone(), i, Edit::Into(kind));
        kinds.map(|&(kind, icon, label, _)| Some(item(icon, label, into(kind)).check(now == Some(kind)))).collect()
    }

    fn block_items(&self, sheet: &Sheet, i: usize) -> Vec<Entry> {
        let act = |edit| Act::Block(sheet.clone(), i, edit);
        let Some(block) = self.blocks(sheet).get(i) else { return Vec::new() };
        let mut items = Vec::new();
        if is_text(block.kind) {
            items.push(Some(more("refresh-cw", "Turn into", 200., self.kind_items(sheet, i))));
            items.push(Some(item("file", "Turn into a page", act(Edit::Page))));
            items.push(None);
            let comment = item("message-circle", "Comment", act(Edit::Comment)).keys("⇧⌘C");
            items.push(Some(if block.text.is_empty() { comment.off() } else { comment }));
        } else if block.kind != BlockKind::Table {
            let label = if block.kind == BlockKind::File { "Choose another file" } else { "Choose photos" };
            items.push(Some(more("folder-open", label, 260., self.file_choices(sheet, i))));
            items.push(None);
        }
        let pages = self.data.notes.iter().filter(|n| n.stages.is_empty() && n.card.is_none() && *sheet != Sheet::Note(n.id.clone()));
        let pages = pages.take(8).map(|n| Some(self.page_item(&n.id, act(Edit::MoveTo(n.id.clone()))))).collect();
        items.extend([
            Some(item("link", "Copy link to block", act(Edit::CopyLink))),
            None,
            Some(item("copy", "Duplicate", act(Edit::Duplicate))),
            Some(more("folder-input", "Move to", 220., pages)),
            Some(item("trash-2", "Delete", act(Edit::Delete)).danger()),
        ]);
        items
    }

    /// Files from the libraries for a block: photos, or anything else.
    fn file_choices(&self, sheet: &Sheet, i: usize) -> Vec<Entry> {
        let Some(block) = self.blocks(sheet).get(i) else { return Vec::new() };
        let photos = block.kind == BlockKind::Photos;
        let mut names: Vec<SharedString> = Vec::new();
        for (_, file) in self.everything() {
            let photo = file_type(&file.name, file.folder) == "jpg" && self.picture_of(&file.name).is_some();
            if !file.folder && photo == photos && !names.contains(&file.name) {
                names.push(file.name.clone());
            }
        }
        let choice = |name: SharedString| {
            let on = block.names.contains(&name);
            let icon = file_icon(&name, false);
            Some(item(icon, name.clone(), Act::Block(sheet.clone(), i, Edit::Put(name))).check(on))
        };
        names.into_iter().take(9).map(choice).collect()
    }

    fn card_items(&self, id: &SharedString) -> Vec<Entry> {
        let Some(page) = self.note_at(id) else { return Vec::new() };
        let Some(card) = &page.card else { return Vec::new() };
        let board = page.parent.as_ref().and_then(|b| self.note_at(b));
        let stages = board.map_or(&[][..], |b| &b.stages).iter().map(|s| {
            let entry = item("", s.name.clone(), Act::CardStage(id.clone(), s.name.clone())).check(s.name == card.stage);
            Some(Item { dot: Some(rgb(pill_colors(&s.tone).0)), ..entry })
        });
        let people = self.data.people.iter().map(|p| {
            Some(item("user", p.name.clone(), Act::CardWho(id.clone(), p.id.clone())).check(p.id == card.who))
        });
        let dates = ["", "8 January", "15 January", "22 January", "1 February"].map(|date| {
            let label = if date.is_empty() { "No date" } else { date };
            Some(item("", label, Act::CardDate(id.clone(), date)).check(card.date == date))
        });
        vec![
            Some(item("folder-open", "Open", Act::OpenNote(id.clone()))),
            Some(item("columns-3", "Open beside the board", Act::OpenBeside(id.clone()))),
            None,
            Some(more("circle-dot", "Stage", 176., stages.collect())),
            Some(more("user", "Who's on it", 190., people.collect())),
            Some(more("calendar", "Date", 176., dates.into())),
            Some(more("palette", "Change icon", 176., self.icon_items(id))),
            None,
            Some(item("link", "Copy link", Act::CopyNote(id.clone()))),
            Some(item("copy", "Duplicate", Act::DuplicateNote(id.clone()))),
            Some(item("trash-2", "Delete", Act::DeleteNote(id.clone())).danger()),
        ]
    }

    /// The width of a menu and what's in it.
    fn items(&self, kind: &MenuKind) -> (f32, Vec<Entry>) {
        let entries = match kind {
            MenuKind::Files if self.open_path_now().is_some() => self.disk_items(),
            MenuKind::Files => self.file_items(),
            MenuKind::Empty if let Some(at) = self.open_path_now() => {
                let sorts = self.sort_items().into_iter().filter(|item| item.as_ref().is_none_or(|item| item.label != "Label"));
                vec![
                    Some(item("folder-plus", "New folder", Act::NewFolder).keys("⇧⌘N")),
                    None,
                    Some(more("list", "View as", 176., self.view_items())),
                    Some(more("arrow-down-up", "Sort by", 190., sorts.collect())),
                    None,
                    Some(item("folder", SHOW, Act::ShowSynced(at.into()))),
                ]
            }
            MenuKind::DiskLibrary(at) => {
                let new = item("folder-plus", "New folder", Act::NewFolderAt(at.clone()));
                vec![
                    Some(item("folder-open", "Open", Act::OpenFolder(at.clone()))),
                    Some(if self.is_away(at) { new.off() } else { new }),
                    Some(item("folder", SHOW, Act::ShowSynced(at.clone()))),
                ]
            }
            MenuKind::Empty => {
                let kept = self.library_at(self.library).at(&self.path).map_or(self.library().local, |f| f.place.local);
                return (264., vec![
                    Some(item("folder-plus", "New folder", Act::NewFolder).keys("⇧⌘N")),
                    Some(item("notebook-text", "New note", Act::NewNote(None, Some(self.library().name.clone()))).keys("⌥⌘N")),
                    Some(item("plus", "Add files…", Act::AddFiles).keys("⌘U")),
                    Some(item("copy", "Paste", Act::Nothing).keys("⌘V").off()),
                    None,
                    Some(more("list", "View as", 176., self.view_items())),
                    Some(more("arrow-down-up", "Sort by", 190., self.sort_items())),
                    None,
                    Some(item("laptop", "Keep folder on this computer", Act::KeepFolder).check(kept)),
                    Some(item("share", "Share folder…", Act::ShareFolder)),
                    Some(item("external-link", if MAC { "Show in Finder" } else { "Show in file manager" }, Act::Nothing)),
                ]);
            }
            &MenuKind::Library(at) => {
                let library = self.library_at(at);
                let mine = at.0 == 0;
                let star = if library.starred { "Remove from favourites" } else { "Add to favourites" };
                let leave = if mine { ("trash-2", "Delete library…") } else { ("log-out", "Leave library…") };
                vec![
                    Some(item("folder-open", "Open", Act::OpenLibrary(at))),
                    Some(item("folder-plus", "New folder", Act::NewFolderIn(at))),
                    Some(item("notebook-text", "New note", Act::NewNote(None, Some(library.name.clone())))),
                    Some(item("history", "Library history", Act::LibraryHistory(at))),
                    None,
                    Some(item("laptop", "Keep on this computer", Act::KeepLibrary(at)).check(library.local)),
                    Some(item("share", "Share…", Act::ShareLibrary(at))),
                    Some(item("star", star, Act::StarLibrary(at))),
                    None,
                    Some(item("pencil", "Rename", Act::RenameLibrary(at))),
                    Some(item(leave.0, leave.1, Act::LeaveLibrary(at)).danger()),
                ]
            }
            // The daemon only brings them back to where they were.
            MenuKind::Deleted if self.chose_real() => vec![
                Some(item("undo-2", "Put back", Act::PutBack)),
                None,
                Some(item("eye", "Quick look", Act::Look).keys("Space")),
            ],
            MenuKind::Deleted => vec![
                Some(item("undo-2", "Put back", Act::PutBack)),
                Some(item("folder-input", "Put back in…", Act::PutBackIn)),
                None,
                Some(item("eye", "Quick look", Act::Look).keys("Space")),
                None,
                Some(item("trash-2", "Delete for good…", Act::DeleteForGood).danger()),
            ],
            MenuKind::Synced(at) => {
                vec![
                    Some(item("history", "Version history", Act::HistoryOf(at.clone())).keys("⌘Y")),
                    Some(item("folder", SHOW, Act::ShowSynced(at.clone()))),
                ]
            }
            &MenuKind::Version(i) => {
                let history = if let Screen::Versions(file) = &self.screen { self.data.versions.get(file) } else { None };
                let current = history.is_none_or(|h| h.newest == i);
                let compares = history.is_some_and(|h| !h.compare.is_empty());
                let real = history.is_some_and(|h| h.at.is_some());
                // The server has to have it first.
                let nameable = history.and_then(|h| h.versions.get(i)).is_some_and(|v| v.number > 0);
                let unless = |off: bool, item: Item| Some(if off { item.off() } else { item });
                vec![
                    unless(current || !compares, item("git-merge", "Compare with current", Act::Compare(i))),
                    unless(current, item("undo-2", "Go back to this version…", Act::GoBack(i))),
                    unless(real, item("copy", "Save as a new file", Act::SaveVersion(i))),
                    None,
                    unless(real && !nameable, item("pencil", "Name this version", if real { Act::NameVersion(i) } else { Act::Nothing })),
                    unless(real, item("link", "Copy link", Act::CopyVersion(i))),
                ]
            }
            MenuKind::Person(id) => {
                let role = self.role(self.person(id));
                let roles = self.data.roles.iter().filter(|r| *r != "Owner");
                let roles = roles.map(|r| Some(item("", r.clone(), Act::Access(id.clone(), r.clone())).check(*r == role)));
                let remove = item("trash-2", "Remove from team…", Act::Remove(id.clone())).danger();
                let you = *id == self.data.user;
                let busy = self.doing(self.person(id)).is_some();
                let join = item("external-link", "Open what they're editing", Act::Join(id.clone()));
                vec![
                    (!you).then(|| if busy { join } else { join.off() }),
                    Some(item("history", if you { "See your changes" } else { "See their changes" }, Act::Changes(id.clone()))),
                    Some(item("monitor-smartphone", if you { "See your devices" } else { "See their devices" }, Act::TheirDevices(id.clone()))),
                    (!you).then(|| more("user", "Change access", 176., roles.collect())),
                    Some(item("copy", "Copy email address", Act::CopyEmail(id.clone()))),
                    None,
                    Some(if you { remove.off() } else { remove }),
                ]
            }
            MenuKind::Label => {
                let mut items = self.label_items();
                if self.chosen().iter().any(|f| !f.label.is_empty()) {
                    items.push(Some(item("x", "Remove label", Act::Label(SharedString::default()))));
                }
                return (176., items);
            }
            MenuKind::Account => {
                let pause = if self.data.sync.paused { "Resume syncing" } else { "Pause syncing" };
                vec![
                    Some(item("settings", "Settings", Act::Settings).keys("⌘,")),
                    Some(item("monitor-smartphone", "Devices", Act::Go(Screen::Devices))),
                    Some(item("refresh-cw", pause, Act::Pause)),
                    Some(item("clock", "Appear away", Act::Away).check(self.away)),
                    Some(item("info", "Help", Act::Nothing)),
                    None,
                    Some(item("log-out", "Sign out", Act::SignOut)),
                ]
            }
            MenuKind::Team => vec![
                Some(item("users", self.data.team.name.clone(), Act::Nothing).check(true)),
                Some(item("user", "Personal", Act::Nothing)),
                None,
                Some(item("user-plus", "Invite people…", Act::Invite)),
                Some(item("users", "See who's here", Act::Go(Screen::Team))),
                Some(item("settings", "Team settings", Act::Go(Screen::Team))),
                Some(item("plus", "New team", Act::Nothing)),
            ],
            // Drawn as a card, in `context_menu`.
            MenuKind::Who(_) => Vec::new(),
            MenuKind::OneLabel(name) => {
                let inside = self.outer_label(name).is_some();
                let mut items = vec![
                    Some(item("folder-open", "Open", Act::Go(Screen::Label(name.clone())))),
                    Some(item("pencil", "Edit label…", Act::EditLabel(name.clone()))),
                ];
                if !inside {
                    items.push(Some(item("plus", "New label inside…", Act::NewLabelIn(name.clone()))));
                }
                items.extend([
                    Some(item("list-checks", "New rule…", Act::NewRule(name.clone()))),
                    None,
                    Some(item("trash-2", "Delete label", Act::DeleteLabel(name.clone())).danger()),
                ]);
                return (208., items);
            }
            MenuKind::Labelled(folder, name) => vec![
                Some(item("folder-open", "Show in its folder", Act::ShowFile(folder.clone(), name.clone()))),
                Some(item("eye", "Quick look", Act::Look)),
                None,
                Some(item("share", "Share…", Act::Share)),
                Some(item("link", "Copy link", Act::CopyLink)),
                Some(more("tag", "Label", 176., self.label_items())),
                Some(item("star", if self.chosen().iter().all(|f| f.starred) { "Remove from favourites" } else { "Add to favourites" }, Act::Star)),
                None,
                Some(item("x", "Remove label", Act::Label(SharedString::default()))),
            ],
            MenuKind::Suggest(i) => {
                let mut items = self.label_choices(|label| Act::Suggest(*i, Some(label)), |_| false);
                items.push(None);
                items.push(Some(item("x", "Leave without one", Act::Suggest(*i, None))));
                return (208., items);
            }
            MenuKind::Note(id) => self.note_items(id),
            MenuKind::Icons(id) => return (176., self.icon_items(id)),
            MenuKind::Status(id) => {
                let statuses = STATUSES.iter().map(|&(name, tone)| {
                    Some(Item { dot: Some(rgb(pill_colors(tone).0)), ..item("", name, Act::NoteStatus(id.clone(), name)) })
                });
                return (176., statuses.collect());
            }
            MenuKind::Block(sheet, i) => self.block_items(sheet, *i),
            MenuKind::TurnInto(sheet, i) => return (200., self.kind_items(sheet, *i)),
            MenuKind::Choose(sheet, i) => return (260., self.file_choices(sheet, *i)),
            MenuKind::Card(id) => self.card_items(id),
            MenuKind::NewCard(board) => {
                let stages = self.note_at(board).map_or(&[][..], |b| &b.stages).iter().map(|s| {
                    let entry = item("", format!("New page in {}", s.name), Act::NewCard(board.clone(), s.name.clone()));
                    Some(Item { dot: Some(rgb(pill_colors(&s.tone).0)), ..entry })
                });
                return (200., stages.collect());
            }
            MenuKind::Stage(board, stage) => vec![
                Some(item("plus", format!("New page in {stage}"), Act::NewCard(board.clone(), stage.clone()))),
                Some(more("arrow-down-up", "Sort by", 176., self.board_sorts())),
            ],
            MenuKind::BoardSort => return (176., self.board_sorts()),
            MenuKind::BoardWho => {
                let who = self.picked("board-who", "Anyone");
                let names = std::iter::once("Anyone".into()).chain(self.data.people.iter().map(|p| p.name.clone()));
                let names = names.map(|name: SharedString| Some(item("", name.clone(), Act::Pick("board-who", name.clone())).check(who == name)));
                return (190., names.collect());
            }
            &MenuKind::Thread(i) => {
                let mut items = vec![
                    Some(item("message-circle", "Reply", Act::Reply(i))),
                    Some(item("circle-check", "Mark as done", Act::ThreadDone(i))),
                    None,
                    Some(item("link", "Copy link", Act::ThreadLink)),
                ];
                if self.own_words(i).is_some() {
                    items.push(Some(item("pencil", "Edit", Act::ThreadEdit(i))));
                    items.push(Some(item("trash-2", "Delete", Act::ThreadDelete(i)).danger()));
                }
                return (200., items);
            }
            MenuKind::Zoom => {
                let now = (self.zoom * 100.).round() as u32;
                return (140., ZOOMS.iter().map(|&z| Some(item("", format!("{z}%"), Act::Zoom(z)).check(z == now))).collect());
            }
            &MenuKind::Device(i) => {
                let Some(device) = self.data.devices.get(i) else { return (248., Vec::new()) };
                let paused = if device.this { self.data.sync.paused } else { device.paused };
                let yours = device.owner == self.data.user;
                let mut items = vec![Some(item("refresh-cw", "See what it's syncing", Act::SeeDevice(i)))];
                if yours {
                    let pause = item("cloud-off", if paused { "Resume syncing on it" } else { "Pause syncing on it" }, Act::PauseDevice(i));
                    items.extend([
                        Some(item("folder", "Choose what it keeps", Act::DeviceKeeps(i))),
                        None,
                        Some(item("pencil", "Rename", Act::RenameDevice(i))),
                        Some(if device.connected { pause } else { pause.off() }),
                    ]);
                    // This computer signs out instead.
                    if !device.this {
                        items.push(None);
                        items.push(Some(item("log-out", "Disconnect", Act::Disconnect(i)).danger()));
                    }
                }
                items
            }
        };
        (248., entries)
    }

    fn board_sorts(&self) -> Vec<Entry> {
        let now = self.picked("board-sort", "By hand");
        ["By hand", "Name", "Date"].map(|by| Some(item("", by, Act::Pick("board-sort", by.into())).check(now == by))).into()
    }

    pub fn context_menu(&self, cx: &mut Context<Self>) -> Option<Div> {
        let menu = self.menu.as_ref()?;
        let (width, entries) = self.items(&menu.kind);
        // Near the bottom of the window the menu grows upwards.
        let up = menu.at.y > self.viewport.height * 0.6;
        let anchor = if up { gpui::Anchor::BottomLeft } else { gpui::Anchor::TopLeft };
        let list = match &menu.kind {
            MenuKind::Who(id) => self.who_card(id, cx),
            _ => self.menu_list(width, entries, true, cx),
        };
        let list = enter(list, "context", |list, t| list.opacity(t));
        Some(
            div()
                .absolute()
                .child(deferred(anchored().position(point(px(0.), px(0.))).child(self.backdrop(cx))).with_priority(3))
                .child(
                    deferred(
                        anchored().anchor(anchor).position(menu.at).snap_to_window_with_margin(px(8.)).child(list),
                    )
                    .with_priority(4),
                ),
        )
    }

    fn menu_list(&self, width: f32, entries: Vec<Entry>, top: bool, cx: &mut Context<Self>) -> Div {
        let menu = self.menu.as_ref();
        let sub = menu.and_then(|m| m.sub).filter(|_| top);
        // A menu near the right edge opens the next one to its left.
        let left = menu.is_some_and(|m| m.at.x + px(width + 200.) > self.viewport.width);
        let rows = entries.into_iter().enumerate().map(|(i, entry)| -> AnyElement {
            let Some(item) = entry else {
                return div().h(px(1.)).my(px(4.)).bg(rgb(LINE2)).into_any_element();
            };
            let Item { icon: icon_name, label, keys, then, check, danger, off, dot: color, tint, inner } = item;
            let open = sub == Some(i);
            let ink = if danger { RED } else { INK };
            let line = row()
                .id(SharedString::from(format!("menu {i} {label}")))
                .relative()
                .h(px(28.))
                .px(px(8.))
                .gap(px(10.))
                .rounded(px(6.))
                .text_color(rgb(ink))
                .when(inner, |d| d.pl(px(34.)))
                .children(icon_name.map(|name| icon(name, 16., if danger { RED } else { tint.unwrap_or(MUTE) })))
                .children(color.map(|c| row().w(px(16.)).justify_center().child(dot(c))))
                .child(div().flex_1().truncate().child(label))
                .when(!keys.is_empty(), |d| d.child(text(SMALL, MUTE, keys)))
                .when(check, |d| d.child(icon("check", 14., INK)));
            if off {
                return line.opacity(0.5).into_any_element();
            }
            let line = line.cursor_pointer().when(open, |d| d.bg(rgb(SEGMENT))).hover(|s| s.bg(rgb(SEGMENT)));
            match then {
                Then::Do(act) => line
                    .on_hover(cx.listener(move |this, over: &bool, _, cx| {
                        if let Some(menu) = this.menu.as_mut().filter(|m| *over && top && m.sub.is_some()) {
                            menu.sub = None;
                            cx.notify();
                        }
                    }))
                    .on_click(Self::run(cx, act))
                    .into_any_element(),
                Then::More(wide, entries) => {
                    let list = open.then(|| {
                        let list = self.menu_list(wide, entries, false, cx);
                        let beside = if left { -wide - 2. } else { width - 8. };
                        div().absolute().top(px(-6.)).left(px(beside)).child(
                            deferred(anchored().snap_to_window_with_margin(px(8.)).child(list)).with_priority(5),
                        )
                    });
                    let show = move |this: &mut Self, cx: &mut Context<Self>| {
                        if let Some(menu) = &mut this.menu {
                            menu.sub = Some(i);
                            cx.notify();
                        }
                    };
                    line.child(icon("chevron-right", 14., MUTE))
                        .on_hover(cx.listener(move |this, over: &bool, _, cx| {
                            if *over {
                                show(this, cx);
                            }
                        }))
                        .on_click(cx.listener(move |this, _, _, cx| show(this, cx)))
                        .children(list)
                        .into_any_element()
                }
            }
        });
        let rows: Vec<_> = rows.collect();
        col()
            .relative()
            .occlude()
            .w(px(width))
            .p(px(5.))
            .rounded(px(9.))
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(HOVER))
            .shadow(shadow(8., 24., 0.35))
            .children(rows)
    }

    /// The command a shortcut stands for, where it makes sense right now.
    pub fn shortcut(&self, key: &Keystroke) -> Option<Act> {
        if self.dialog.is_some() || self.command.is_some() || self.naming.is_some() || !self.in_app() {
            return None;
        }
        let Modifiers { shift, alt, .. } = key.modifiers;
        if let Some(act) = self.page_shortcut(key) {
            return Some(act);
        }
        let disk = self.open_path_now().is_some();
        let act = match (command(&key.modifiers), shift, alt, key.key.as_str()) {
            // Those are only for the sample's files.
            (true, false, false, "u") | (false, false, false, "space") | (true, false, true, "c") if disk => return None,
            (true, true, false, "n") => return Some(Act::NewFolder),
            (true, false, true, "n") => {
                let library = self.in_library().then(|| self.library().name.clone());
                return Some(Act::NewNote(None, library));
            }
            (true, false, false, "u") => return Some(Act::AddFiles),
            (false, false, false, "space") => Act::Look,
            (true, false, false, "a") => Act::SelectAll,
            (true, false, false, "o") => Act::Open,
            (true, false, false, "y") => Act::Versions,
            (true, false, false, "d") => Act::Duplicate,
            (true, true, false, "m") => Act::Move,
            (true, false, false, "backspace") => Act::Delete,
            (true, false, true, "c") => Act::CopyLink,
            (false, false, false, "enter") => Act::Rename,
            _ => return None,
        };
        if let Some(Menu { kind: MenuKind::Synced(at), .. }) = &self.menu {
            return (act == Act::Versions).then(|| Act::HistoryOf(at.clone()));
        }
        let deleted = self.screen == Screen::Deleted
            && (matches!(act, Act::Look | Act::SelectAll) || act == Act::Versions && self.chose_real());
        let here = (disk || self.screen == Screen::Library) && (act == Act::SelectAll || !self.selected.is_empty());
        (here || deleted).then_some(act)
    }

    /// Shortcuts for the page of notes that's open.
    fn page_shortcut(&self, key: &Keystroke) -> Option<Act> {
        let Modifiers { shift, alt, .. } = key.modifiers;
        let held = (command(&key.modifiers), shift, alt, key.key.as_str());
        if let Some(writing) = &self.writing
            && let crate::blocks::Line::Block(i) = writing.line
            && held == (true, true, false, "c")
        {
            return Some(Act::Block(writing.sheet.clone(), i, Edit::Comment));
        }
        let Screen::Note(id) = &self.screen else { return None };
        self.note_at(id)?;
        match held {
            (true, false, true, "c") => Some(Act::CopyNote(id.clone())),
            (true, false, false, "d") => Some(Act::DuplicateNote(id.clone())),
            (true, false, false, "backspace") => Some(Act::DeleteNote(id.clone())),
            _ => None,
        }
    }

    /// Opens the folder a file is in and selects the file.
    pub fn show(&mut self, folder: Folder, name: SharedString) {
        self.visit(folder.0, folder.1);
        self.selected = vec![name];
    }

    pub fn copy_text(&mut self, link: String, title: &'static str, cx: &mut App) {
        cx.write_to_clipboard(ClipboardItem::new_string(link));
        self.toast = Some(Toast::new("link", title, ""));
    }

    pub fn act(&mut self, act: Act, _: &mut Window, cx: &mut Context<Self>) {
        self.menu = None;
        self.open_menu = None;
        self.command = None;
        if self.is_real() && self.act_on_disk(&act, cx) {
            return;
        }
        let first = self.selected.first().cloned();
        let folder = |ui: &Self, name: &SharedString| ui.here().iter().any(|f| f.folder && f.name == *name);
        match act {
            Act::Nothing => {}
            // Real folders were dealt with before.
            Act::OpenFolder(_) | Act::NewFolderAt(_) => {}
            Act::Open => match first {
                Some(name) if self.selected.len() == 1 && folder(self, &name) => {
                    let path = [self.path.as_slice(), &[name]].concat();
                    self.visit(self.library, path);
                }
                Some(name) => {
                    // Opening a file from the cloud brings it here first.
                    self.change_chosen(|f| f.place.local = true);
                    self.open(Dialog::Look(name));
                }
                None => {}
            },
            Act::Look => {
                if let Some(name) = first {
                    self.open(Dialog::Look(name));
                }
            }
            Act::Keep => self.keep_chosen(),
            Act::Versions if self.screen == Screen::Deleted => {
                let chosen = first.and_then(|id| self.data.deleted.iter().find(|d| d.id() == id));
                if let Some(at) = chosen.and_then(|d| d.at.clone()) {
                    self.open_history(at, cx);
                }
            }
            Act::Versions => {
                if let Some(name) = first {
                    self.go(Screen::Versions(name));
                }
            }
            Act::Ask => self.go(Screen::Ask),
            Act::Share => {
                let what = match self.selected.as_slice() {
                    [one] => one.clone(),
                    several => format!("{} files", several.len()).into(),
                };
                self.open(Dialog::Share(self.library, what));
            }
            Act::ShareFolder => self.open(Dialog::Share(self.library, self.folder_name(&self.folder()))),
            Act::ShareLibrary(at) => self.open(Dialog::Share(at, self.library_at(at).name.clone())),
            Act::CopyLink => {
                let name = first.unwrap_or_default().replace(' ', "-");
                self.copy_text(format!("https://twofold.example/f/{name}"), "Link copied", cx);
            }
            Act::Label(label) => {
                let (folder, names) = (self.folder(), self.selected.clone());
                self.label_files(&folder, &names, &label);
            }
            Act::Star => {
                let on = !self.chosen().iter().all(|f| f.starred);
                self.change_chosen(|f| f.starred = on);
            }
            Act::Rename => self.rename_chosen(),
            Act::Duplicate => self.duplicate_chosen(),
            Act::Move => {
                if !self.selected.is_empty() {
                    self.adding_to = self.folder();
                    self.open(Dialog::Move { back: false });
                }
            }
            Act::Delete => {
                // Nobody should lose the file they're in without a word.
                match self.selected.iter().any(|name| !self.others_in(name).is_empty()) {
                    true => self.open(Dialog::DeleteInUse),
                    false => self.delete_chosen(),
                }
            }
            Act::NewFolderWith => self.new_folder(true),
            Act::SelectAll => {
                self.selected = match self.screen {
                    Screen::Deleted => self.data.deleted.iter().map(|d| d.file.name.clone()).collect(),
                    _ => self.shown_names(),
                }
            }
            Act::NewFolder => self.new_folder(false),
            Act::NewFolderInside => {
                if let Some(name) = first {
                    let path = [self.path.as_slice(), &[name]].concat();
                    self.visit(self.library, path);
                    self.new_folder(false);
                }
            }
            Act::NewFolderIn(at) => {
                self.visit(at, Vec::new());
                self.new_folder(false);
            }
            Act::AddFiles => {
                self.adding_to = if self.screen == Screen::Library { self.folder() } else { ((0, 0), Vec::new()) };
                self.adding = self.data.adding.clone();
                self.open(Dialog::AddFiles);
            }
            Act::View(view) => {
                self.picks.insert("view".into(), view.into());
            }
            Act::Sort(sort) => self.sort_by(sort),
            Act::KeepFolder => {
                let (g, l) = self.library;
                let path = self.path.clone();
                let library = &mut self.data.groups[g].libraries[l];
                match path.split_last() {
                    None => library.local ^= true,
                    Some((name, parent)) => {
                        let files = library.folder_mut(parent).into_iter().flatten();
                        files.filter(|f| f.name == *name).for_each(|f| f.place.local ^= true);
                    }
                }
            }
            Act::OpenLibrary(at) => self.visit(at, Vec::new()),
            Act::LibraryHistory(at) => self.see_history(at),
            Act::KeepLibrary((g, l)) => self.data.groups[g].libraries[l].local ^= true,
            Act::StarLibrary((g, l)) => self.data.groups[g].libraries[l].starred ^= true,
            Act::RenameLibrary(at) => {
                let name = self.library_at(at).name.clone();
                self.naming = Some(Naming::Library(at));
                self.fill("naming", &name, true);
                // The rail has no names to type over.
                self.peeking = self.has_rail();
            }
            Act::LeaveLibrary(at) => self.open(Dialog::Leave(at)),
            Act::PutBack if self.chose_real() => {
                let chosen = std::mem::take(&mut self.selected);
                let files = self.data.deleted.iter().filter(|d| chosen.contains(&d.id())).cloned().collect();
                self.bring_back(files, cx);
            }
            Act::PutBack => self.put_back(None),
            Act::PutBackIn | Act::DeleteForGood if self.chose_real() => {}
            Act::PutBackIn => {
                if !self.selected.is_empty() {
                    self.adding_to = ((0, 0), Vec::new());
                    self.open(Dialog::Move { back: true });
                }
            }
            Act::DeleteForGood => {
                if !self.selected.is_empty() {
                    self.open(Dialog::DeleteForGood);
                }
            }
            Act::Compare(i) => {
                if let Screen::Versions(file) = self.screen.clone()
                    && let Some(history) = self.data.versions.get(&file)
                {
                    let number = history.versions[i].id.trim_start_matches('v');
                    let wanted = format!("Version {number}");
                    let option = history.compare.iter().find(|c| c.starts_with(&wanted)).cloned();
                    self.version = history.newest;
                    if let Some(option) = option {
                        self.picks.insert(format!("compare-{file}").into(), option);
                    }
                }
            }
            Act::NameVersion(i) => self.name_version(i),
            Act::HistoryOf(at) => self.open_history(at, cx),
            Act::ShowSynced(at) => self.show_file(&at, cx),
            Act::GoBack(i) => {
                if let Screen::Versions(file) = self.screen.clone() {
                    self.open(Dialog::GoBack(file, i));
                }
            }
            Act::SaveVersion(i) => self.save_version(i),
            Act::CopyVersion(i) => self.copy_text(format!("https://twofold.example/v/{i}"), "Link copied", cx),
            Act::Changes(id) => {
                let name = self.person(&id).name.clone();
                self.see_history((0, 0));
                self.picks.insert("history-by".into(), name);
            }
            Act::Access(id, role) => {
                self.picks.insert(format!("role-{id}").into(), role);
            }
            Act::CopyEmail(id) => {
                let email = self.person(&id).email.to_string();
                self.copy_text(email, "Email address copied", cx);
            }
            Act::Remove(id) => self.open(Dialog::Remove(id)),
            Act::Invite => {
                // The email typed on the Team page moves into the dialog.
                let typed = std::mem::take(&mut self.inputs.get_mut("invite").expect("a field").text);
                self.open(Dialog::Invite);
                self.fill("email", &typed, false);
                self.add_invitee();
            }
            Act::Settings => self.open(Dialog::Settings(Tab::Themes)),
            Act::Pause => self.toggle_pause(cx),
            Act::SignOut if self.data.sync.count() == 0 => self.sign_out(cx),
            Act::SignOut => self.open(Dialog::SignOut),
            Act::NewLabel => self.open(Dialog::NewLabel { inside: None, chosen: false }),
            Act::NewLabelFor => self.open(Dialog::NewLabel { inside: None, chosen: true }),
            Act::NewLabelIn(outer) => self.open(Dialog::NewLabel { inside: Some(outer), chosen: false }),
            Act::EditLabel(label) => self.open(Dialog::EditLabel(label)),
            Act::DeleteLabel(label) => self.delete_label(&label),
            Act::Suggest(i, label) => self.settle_suggestion(i, label),
            Act::NewRule(label) => self.open(Dialog::NewRule(Some(label))),
            Act::DeleteRule(i) => self.delete_rule(i),
            Act::ShowFile(folder, name) => self.show(folder, name),
            Act::NewLibrary => self.open(Dialog::NewLibrary),
            Act::Go(screen) => self.go(screen),
            Act::Together => {
                if let Some(name) = first {
                    self.open_together(&name);
                }
            }
            Act::AddToNote(id) => self.add_to_note(id),
            Act::AddToNewNote => {
                let space = self.library().name.clone();
                let id = self.make_note(None, Some(space), SharedString::default());
                if let Some(blocks) = self.blocks_mut(&Sheet::Note(id.clone())) {
                    blocks.clear();
                }
                self.add_to_note(id.clone());
                self.write_at(Sheet::Note(id), crate::blocks::Line::Title, 0);
            }
            Act::Join(id) => self.join(&id),
            Act::TheirDevices(id) => {
                self.go(Screen::Devices);
                self.device = self.data.devices.iter().position(|d| d.owner == id).unwrap_or(0);
            }
            Act::OpenNote(id) => self.go(Screen::Note(id)),
            Act::OpenBeside(id) => self.open_beside(id),
            Act::NewNote(parent, space) => self.new_note(parent, space),
            Act::NewNoteInside => {
                let space = self.library().name.clone();
                self.new_note(None, Some(space));
            }
            Act::NoteIcon(id, i) => {
                if let (Some(note), Some((icon, tone, _))) = (self.note_mut(&id), ICONS.get(i)) {
                    (note.icon, note.tone) = ((*icon).into(), (*tone).into());
                }
            }
            Act::NoteStatus(id, status) => {
                let properties = self.note_mut(&id).map(|n| &mut n.properties);
                for property in properties.into_iter().flatten() {
                    if let crate::data::Value::Status(now) = &mut property.value {
                        *now = status.into();
                    }
                }
            }
            Act::StarNote(id) => {
                if let Some(note) = self.note_mut(&id) {
                    note.starred ^= true;
                }
            }
            Act::ShareNote(id) => self.open(Dialog::ShareNote(id)),
            Act::CopyNote(id) => self.copy_text(format!("https://twofold.example/n/{id}"), "Link copied", cx),
            Act::RenameNote(id) => {
                if self.screen != Screen::Note(id.clone()) {
                    self.go(Screen::Note(id.clone()));
                }
                self.write_after(Sheet::Note(id), crate::blocks::Line::Title);
            }
            Act::DuplicateNote(id) => self.duplicate_note(&id),
            Act::MoveNote(id, to, space) => self.move_note(&id, to, space),
            Act::DeleteNote(id) => self.ask_to_delete(id),
            Act::Block(sheet, i, edit) => self.edit_block(&sheet, i, edit, cx),
            Act::NewCard(board, stage) => self.new_card(&board, stage),
            Act::CardStage(id, stage) => self.move_card(&id, &stage),
            Act::CardWho(id, who) => self.change_card(&id, |c| c.who = who),
            Act::CardDate(id, date) => self.change_card(&id, |c| c.date = date.into()),
            Act::Reply(i) => {
                (self.thread, self.changing) = (i, None);
                self.fill("reply", "", false);
            }
            Act::ThreadDone(i) => self.remove_thread(i, "Marked as done", None),
            Act::ThreadEdit(i) => {
                if let Some((n, words)) = self.own_words(i) {
                    (self.thread, self.changing) = (i, Some(n));
                    self.fill("reply", &words, false);
                }
            }
            Act::ThreadDelete(i) => {
                let own = self.own_words(i).map(|(n, _)| n);
                self.remove_thread(i, "Comment deleted", own);
            }
            Act::ThreadLink => self.copy_text("https://twofold.example/c/1".into(), "Link copied", cx),
            Act::Zoom(percent) => self.zoom = percent as f32 / 100.,
            Act::Pick(id, value) => {
                self.picks.insert(id.into(), value);
            }
            Act::ConnectDevice => self.open(Dialog::Connect),
            Act::SeeDevice(i) => {
                if self.data.devices.get(i).is_some_and(|d| d.this) {
                    self.go(Screen::Syncing);
                } else {
                    self.go(Screen::Devices);
                    self.device = i;
                }
            }
            Act::DeviceKeeps(i) => self.open(Dialog::Keeps(i)),
            Act::RenameDevice(i) => {
                if self.screen != Screen::Devices {
                    self.go(Screen::Devices);
                }
                if let Some(name) = self.data.devices.get(i).map(|d| d.name.clone()) {
                    self.device = i;
                    self.naming = Some(Naming::Device(i));
                    self.fill("naming", &name, true);
                }
            }
            Act::PauseDevice(i) => self.pause_device(i, cx),
            Act::Disconnect(i) => self.open(Dialog::Disconnect(i)),
            Act::Away => self.away ^= true,
        }
    }

    /// Asks first when a page has more in it, or someone is on it.
    fn ask_to_delete(&mut self, id: SharedString) {
        let busy = self.people_in(&Sheet::Note(id.clone())).iter().any(|(p, _)| p.id != self.data.user);
        if busy || self.with_inner(&id).len() > 1 {
            self.open(Dialog::DeleteNote(id));
        } else {
            self.delete_note(&id);
        }
    }

    fn see_history(&mut self, at: At) {
        self.visit_spot(crate::Spot { screen: Screen::History, folder: (at, Vec::new()) });
    }

    /// Saves an old version of the open file next to it.
    fn save_version(&mut self, i: usize) {
        let Screen::Versions(file) = self.screen.clone() else { return };
        let Some(id) = self.data.versions.get(&file).map(|h| h.versions[i].id.clone()) else { return };
        let Some(folder) = self.holder(&file) else { return };
        let undo = self.snapshot();
        let files = self.library_at(folder.0).folder(&folder.1);
        let Some(mut copy) = files.into_iter().flatten().find(|f| f.name == file).cloned() else { return };
        let (stem, extension) = file.rsplit_once('.').unwrap_or((&file, ""));
        copy.name = format!("{stem}, {id}.{extension}").into();
        copy.changed = "Just now".into();
        copy.place = Place { local: true, cloud: true, uploading: None };
        let title = format!("Saved as {}", copy.name);
        self.put(&folder, vec![copy]);
        self.toast = Some(Toast::new("copy", title, "").with_undo(undo));
    }
}
