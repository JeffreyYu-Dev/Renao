//! The real files in the folders that sync, as the daemon lists them, and what somebody does with
//! them. `disk_browser.rs` draws them. Without a daemon there's only the sample, in `files.rs`.

use std::{
    cmp::Reverse,
    collections::{HashMap, HashSet, VecDeque},
    path::{Path, PathBuf},
    rc::Rc,
    time::Duration,
};

use gpui::{BackgroundExecutor, Context, SharedString};

use crate::{
    Naming, Renao, Screen, Spot, Toast,
    daemon::{
        Daemon, Error,
        files::{Entry, FileState, Kind, Outcome, Totals, Trouble},
        sync::{FolderState, Phase, Reason, Transfer},
    },
    data::SyncFolder,
    dialogs::Dialog,
    files::Sort,
    menus::Act,
    setup::folder_name,
    sync::files,
};

/// News can come often, so the same folder isn't listed more often than this.
const REST: Duration = Duration::from_millis(500);

/// How many folders are looked into for one with a name that was typed.
const MOST_FOLDERS: usize = 2000;

/// How many folders stay in memory that nobody looks at.
const KEPT: usize = 200;

#[derive(Default)]
pub struct Disk {
    folders: HashMap<PathBuf, Listing>,
    asking: bool,
    /// Another one after every change that was made here, because the daemon has no news about those.
    changes: u64,
    /// Libraries whose folders show in the sidebar.
    pub unfolded: HashSet<PathBuf>,
    /// The folder that files are being dragged over.
    pub over: Option<PathBuf>,
    /// The folder that's chosen to move files to.
    pub to: PathBuf,
}

/// What's in a folder, and how things were when it was asked for.
pub struct Listing {
    pub entries: Result<Vec<Entry>, Error>,
    pub totals: Totals,
    /// Which entries show, and in what order.
    pub shown: Vec<usize>,
    /// What `shown` was made for.
    order: Option<(Sort, bool, SharedString)>,
    of: Seen,
    /// It was listed a moment ago.
    rests: bool,
}

#[derive(Clone, Copy, PartialEq)]
struct Seen {
    revision: i64,
    changes: u64,
    phase: Phase,
    to_sync: (u64, u64),
}

/// What the files can be narrowed down to.
pub const FILTERS: [&str; 3] = ["All", "Not backed up", "Not here yet"];

pub fn passes(entry: &Entry, filter: &str) -> bool {
    match filter {
        "Not backed up" => entry.unsent() > 0,
        "Not here yet" => entry.to_come() > 0,
        _ => true,
    }
}

impl Entry {
    pub fn is_folder(&self) -> bool {
        matches!(self.kind, Kind::Folder(_))
    }

    /// How many files the server doesn't have as they are here.
    pub fn unsent(&self) -> u64 {
        match self.kind {
            Kind::Folder(counts) => counts.to_upload,
            // Those wait to come down.
            Kind::File(FileState::Waits(Reason::NoRoom | Reason::Unwritable)) => 0,
            Kind::File(FileState::ToUpload | FileState::TwoEdits | FileState::Waits(_)) => self.here.into(),
            Kind::File(FileState::Synced | FileState::ToDownload) => 0,
        }
    }

    /// How many files aren't here as the server has them.
    pub fn to_come(&self) -> u64 {
        match self.kind {
            Kind::Folder(counts) => counts.to_download,
            Kind::File(state) => (state == FileState::ToDownload || !self.here).into(),
        }
    }

    /// "18 files, 2.1 GB", or the size of a file.
    pub fn about(&self) -> String {
        match self.kind {
            Kind::Folder(counts) => in_all(counts.files, self.size),
            Kind::File(_) => crate::sync::size(self.size),
        }
    }
}

pub fn in_all(count: u64, size: u64) -> String {
    if count == 0 { "Empty".into() } else { format!("{}, {}", files(count as usize), crate::sync::size(size)) }
}

fn order(entries: &[Entry], (sort, turned, filter): &(Sort, bool, SharedString)) -> Vec<usize> {
    let mut shown: Vec<usize> = (0..entries.len()).filter(|&i| passes(&entries[i], filter)).collect();
    shown.sort_by_cached_key(|&i| {
        let entry = &entries[i];
        let rank = match sort {
            Sort::Changed => Reverse(entry.changed.unwrap_or_default()),
            Sort::Size => Reverse(entry.size as i64),
            // What needs somebody comes first, then what's on its way.
            Sort::Status => Reverse(match entry.kind {
                Kind::File(FileState::TwoEdits | FileState::Waits(_)) => 3,
                Kind::Folder(counts) if counts.waiting > 0 => 3,
                _ if entry.unsent() > 0 => 2,
                _ if entry.to_come() > 0 => 1,
                _ => 0,
            }),
            Sort::Name | Sort::Label => Reverse(0),
        };
        (rank, entry.name.to_lowercase())
    });
    if *turned {
        shown.reverse();
    }
    shown.sort_by_key(|&i| !entries[i].is_folder());
    shown
}

// ---- Undoing ----

/// How to undo something that was done to files: by doing the opposite.
#[derive(Debug)]
pub enum Back {
    /// Where each one is now, and where it was.
    Move(Vec<(PathBuf, PathBuf)>),
    /// These are only copies.
    Delete(Vec<PathBuf>),
    Restore(Gone),
}

/// Files and folders that were deleted.
#[derive(Debug)]
pub struct Gone {
    paths: Vec<PathBuf>,
    /// How many files that should be.
    files: u64,
    /// Folders without files. The server doesn't know about those.
    empty: Vec<PathBuf>,
    /// What was deleted there earlier, and when. That stays deleted.
    before: HashSet<(PathBuf, i64)>,
}

/// What would be lost by deleting it: a file, or some of the files in a folder.
#[derive(Clone, Debug, PartialEq)]
pub struct Unsent {
    pub name: String,
    pub folder: bool,
    pub files: u64,
}

/// The title, the detail and the button of the question before something is deleted for good.
pub fn lost_words(paths: &[PathBuf], unsent: &[Unsent]) -> (String, String, String) {
    let count: u64 = unsent.iter().map(|one| one.files).sum();
    let others = paths.len() - unsent.len().min(paths.len());
    let (lost, more) = match (unsent, paths.len()) {
        ([one], n) if !one.folder => {
            let what = if n == 1 { "It" } else { one.name.as_str() };
            (format!("{what} isn't backed up yet, so nobody can bring it back."), others)
        }
        ([one], n) => {
            let place = if n == 1 { "it" } else { one.name.as_str() };
            let (are, them) = if count == 1 { ("isn't", "it") } else { ("aren't", "them") };
            (format!("{} in {place} {are} backed up yet, so nobody can bring {them} back.", files(count as usize)), others)
        }
        _ if others == 0 && unsent.iter().all(|one| !one.folder) => {
            ("They aren't backed up yet, so nobody can bring them back.".into(), 0)
        }
        _ => (format!("{} of them aren't backed up yet, so nobody can bring those back.", files(count as usize)), others),
    };
    let rest = match more {
        0 => String::new(),
        1 => " You can put the other one back for 30 days.".into(),
        n => format!(" You can put the other {n} back for 30 days."),
    };
    let label = match (paths, unsent) {
        ([_], [one]) if one.folder => "Delete folder".into(),
        ([_], _) => "Delete file".into(),
        (several, _) => format!("Delete {} files", several.len()),
    };
    (format!("Delete {}?", called(paths)), format!("{lost}{rest}"), label)
}

/// "Soil report.docx", or "3 files"
fn called(paths: &[PathBuf]) -> String {
    match paths {
        [one] => folder_name(one),
        several => files(several.len()),
    }
}

fn it_or_them(paths: &[PathBuf]) -> &'static str {
    if paths.len() == 1 { "it" } else { "them" }
}

/// Why something didn't happen to these files.
fn why_not(trouble: Trouble, paths: &[PathBuf]) -> &'static str {
    match trouble {
        Trouble::NotThere if paths.len() == 1 => "It isn't there any more",
        Trouble::NotThere => "They aren't there any more",
        Trouble::NotAllowed => "The disk doesn't allow it",
        Trouble::IntoItself => "A folder can't go into itself",
        Trouble::NoRoom => "There isn't enough space on that drive",
        Trouble::NotSent(_) => "Not everything is backed up yet",
        Trouble::Changed if paths.len() == 1 => "It was changed just now",
        Trouble::Changed => "They were changed just now",
    }
}

/// The same if nothing could happen at all.
fn why_not_at_all(error: Error) -> &'static str {
    match error {
        Error::NotFound => "The folder isn't there any more",
        Error::NotNow => "Its drive isn't connected",
        Error::NotAllowed => "The disk doesn't allow it",
        Error::NoRoom => "There isn't enough space on that drive",
        Error::BadName => "It can't be called that",
        _ => error.why(),
    }
}

fn split(outcomes: Vec<Outcome>) -> (Vec<(PathBuf, PathBuf)>, Vec<(PathBuf, Trouble)>) {
    let (mut done, mut not) = (Vec::new(), Vec::new());
    for Outcome { path, now } in outcomes {
        match now {
            Ok(now) => done.push((path, now)),
            Err(trouble) => not.push((path, trouble)),
        }
    }
    (done, not)
}

/// Moves files back to where they were, with the names they had.
async fn move_back(daemon: &Daemon, files: &[(PathBuf, PathBuf)]) -> Result<(), &'static str> {
    for (now, was) in files {
        let Some(folder) = was.parent() else { continue };
        let paths = std::slice::from_ref(now);
        let outcomes = daemon.move_files(paths, folder).await.map_err(why_not_at_all)?;
        let (done, not) = split(outcomes);
        if let Some((_, trouble)) = not.first() {
            return Err(why_not(*trouble, paths));
        }
        for (_, back) in done.iter().filter(|(_, back)| back != was) {
            // It got a number where it went. If its name is taken by now, it keeps that.
            _ = daemon.rename(back, folder_name(was)).await;
        }
    }
    Ok(())
}

/// How long to wait for the server to hear that something was deleted, and for the rest of it.
const LONGEST: u32 = 60;
const NO_MORE: u32 = 6;

/// Brings deleted files back. Until the server knows that they were deleted, there's nothing to
/// bring back, so this waits for that.
async fn restore(daemon: &Daemon, clock: &BackgroundExecutor, gone: &Gone) -> Result<(), &'static str> {
    for folder in &gone.empty {
        let Some(place) = folder.parent() else { continue };
        daemon.make_folder(place, folder_name(folder)).await.map_err(why_not_at_all)?;
    }
    let (mut back, mut quiet) = (HashSet::new(), 0);
    while (back.len() as u64) < gone.files {
        let had = back.len();
        for file in daemon.deleted().await.map_err(Error::why)? {
            let at = file.folder.join(&file.path);
            let ours = gone.paths.iter().any(|path| at.starts_with(path)) && !gone.before.contains(&(at.clone(), file.at));
            if !ours || back.contains(&at) {
                continue;
            }
            match daemon.restore(&at, 0).await {
                Ok(()) => _ = back.insert(at),
                Err(Error::NotNow) => {}
                Err(Error::Taken) => return Err("Another file has its name now"),
                Err(error) => return Err(error.why()),
            }
        }
        quiet = if back.len() > had { 0 } else { quiet + 1 };
        // Some may have been older versions that the server never had.
        if quiet >= if back.is_empty() { LONGEST } else { NO_MORE } {
            break;
        }
        clock.timer(REST).await;
    }
    if back.is_empty() && gone.files > 0 { Err("It's still syncing. Try again in a moment") } else { Ok(()) }
}

// ---- What there is ----

impl Renao {
    /// Whether the files are real ones, and not the sample's.
    pub fn is_real(&self) -> bool {
        self.sign_in.daemon.is_some()
    }

    /// The folder that syncs and that this is in.
    pub fn disk_library(&self, at: &Path) -> Option<&SyncFolder> {
        let folders = self.data.settings.folders.iter().filter(|folder| at.starts_with(folder.path.as_ref()));
        folders.max_by_key(|folder| folder.path.len())
    }

    /// How a folder that syncs is doing.
    pub fn disk_state(&self, library: &Path) -> Option<&FolderState> {
        self.news.how.as_ref()?.folders.iter().find(|folder| folder.path == library)
    }

    /// Whether the library at a path isn't there, such as on a drive that isn't connected.
    pub fn is_away(&self, at: &Path) -> bool {
        let library = self.disk_library(at).map(SyncFolder::location);
        library.and_then(|library| self.disk_state(&library)).is_some_and(|state| state.phase == Phase::Away)
    }

    pub fn listing(&self, at: &Path) -> Option<&Listing> {
        self.disk.folders.get(at)
    }

    /// What's in a folder, as far as that's known.
    pub fn entries(&self, at: &Path) -> &[Entry] {
        self.listing(at).and_then(|listing| listing.entries.as_deref().ok()).unwrap_or_default()
    }

    /// The same in the order that it shows.
    pub fn shown_entries(&self, at: &Path) -> impl ExactSizeIterator<Item = &Entry> {
        let entries = self.entries(at);
        let shown = self.listing(at).map_or(&[][..], |listing| &listing.shown);
        shown.iter().map(|&i| &entries[i])
    }

    /// The folder that's open.
    pub fn open_path_now(&self) -> Option<&Path> {
        if let Screen::Folder(at) = &self.screen { Some(at) } else { None }
    }

    pub fn chosen_entries(&self) -> Vec<&Entry> {
        let Some(at) = self.open_path_now().filter(|_| !self.selected.is_empty()) else { return Vec::new() };
        let names: HashSet<&str> = self.selected.iter().map(|name| name.as_ref()).collect();
        self.shown_entries(at).filter(|entry| names.contains(entry.name.as_str())).collect()
    }

    /// The file's upload or download, if that's on its way.
    pub fn transfer_of(&self, file: &Path) -> Option<&Transfer> {
        let transfers = &self.news.how.as_ref()?.transfers;
        transfers.iter().find(|one| file.strip_prefix(&one.folder).is_ok_and(|inside| inside == Path::new(&one.path)))
    }

    /// "~/Renao/Harbour Park"
    pub fn short_path(&self, at: &Path) -> String {
        match at.strip_prefix(&self.libraries.home) {
            Ok(inside) if !self.libraries.home.as_os_str().is_empty() => Path::new("~").join(inside).display().to_string(),
            _ => at.display().to_string(),
        }
    }

    /// The folder's name and those around it, from its library down.
    pub fn way_to(&self, at: &Path) -> Vec<PathBuf> {
        let Some(library) = self.disk_library(at).map(SyncFolder::location) else { return vec![at.into()] };
        let mut way: Vec<_> = at.ancestors().take_while(|path| path.starts_with(&library)).map(Path::to_path_buf).collect();
        way.reverse();
        way
    }

    /// "Harbour Park / Drawings"
    pub fn way_in_words(&self, at: &Path) -> String {
        self.way_to(at).iter().map(|path| folder_name(path)).collect::<Vec<_>>().join(" / ")
    }

    // ---- Listing ----

    /// Lists everything again that shows.
    pub fn list_again(&mut self) {
        self.disk.changes += 1;
    }

    fn seen(&self, at: &Path) -> Option<Seen> {
        let revision = self.news.how.as_ref()?.revision;
        let state = self.disk_state(&self.disk_library(at)?.location())?;
        Some(Seen { revision, changes: self.disk.changes, phase: state.phase, to_sync: (state.changes, state.to_download) })
    }

    /// The folders that something shows of, the most urgent first, and whether that has to be fresh.
    fn wanted_folders(&self) -> Vec<(PathBuf, bool)> {
        let mut wanted = Vec::new();
        if let Some(at) = self.open_path_now() {
            let columns = if self.picked("view", "List") == "Columns" { 3 } else { 1 };
            wanted.extend(self.way_to(at).into_iter().rev().take(columns));
        }
        if self.dialog == Some(Dialog::MoveOnDisk) {
            wanted.extend(self.way_to(&self.disk.to));
        }
        wanted.extend(self.data.settings.folders.iter().map(SyncFolder::location));
        let mut wanted: Vec<_> = wanted.into_iter().map(|path| (path, true)).collect();
        if self.dialog == Some(Dialog::MoveOnDisk) && !self.typed("find-folder").is_empty() {
            // The one with that name can be anywhere, so the closest ones are looked into first.
            let mut next: VecDeque<_> = self.data.settings.folders.iter().map(SyncFolder::location).collect();
            while let Some(at) = next.pop_front().filter(|_| wanted.len() < MOST_FOLDERS) {
                next.extend(self.entries(&at).iter().filter(|entry| entry.is_folder()).map(|entry| at.join(&entry.name)));
                wanted.push((at, false));
            }
        }
        wanted.retain(|(path, _)| !self.is_away(path) && self.seen(path).is_some());
        wanted
    }

    /// Lists the folders that show, one at a time, if something in them may be new.
    pub fn refresh_folders(&mut self, cx: &mut Context<Self>) {
        if !self.is_real() || !self.in_app() {
            return;
        }
        if self.open_path_now().is_some_and(|at| self.disk_library(at).is_none()) {
            // It doesn't sync any more.
            self.arrive(Spot { screen: Screen::AllFiles, folder: self.folder() });
        }
        let wanted = self.wanted_folders();
        let (sort, turned) = self.sort;
        let order_now = (sort, turned, self.picked("on-disk", FILTERS[0]));
        for (path, _) in wanted.iter().filter(|(_, fresh)| *fresh) {
            let Some(listing) = self.disk.folders.get_mut(path) else { continue };
            if let Ok(entries) = &listing.entries && listing.order.as_ref() != Some(&order_now) {
                (listing.shown, listing.order) = (order(entries, &order_now), Some(order_now.clone()));
            }
        }
        if self.disk.asking {
            return;
        }
        let is_old = |(path, fresh): &&(PathBuf, bool)| match self.disk.folders.get(path) {
            None => true,
            Some(listing) => {
                *fresh && (listing.of.changes != self.disk.changes || !listing.rests && Some(listing.of) != self.seen(path))
            }
        };
        let Some((path, _)) = wanted.iter().find(is_old).cloned() else {
            if self.disk.folders.len() > KEPT && self.dialog != Some(Dialog::MoveOnDisk) {
                self.disk.folders.retain(|path, _| wanted.iter().any(|(wanted, _)| wanted == path));
            }
            return;
        };
        let Some(of) = self.seen(&path) else { return };
        self.disk.asking = true;
        let at = path.clone();
        let call = async move |daemon: Rc<Daemon>| {
            let entries = daemon.list_folder(&path).await?;
            Ok((entries, daemon.totals(&path).await?))
        };
        let done = move |this: &mut Self, answer, cx: &mut Context<Self>| this.folder_listed(at, of, answer, cx);
        self.call_daemon(call, done, cx);
    }

    fn folder_listed(&mut self, at: PathBuf, of: Seen, answer: Result<(Vec<Entry>, Totals), Error>, cx: &mut Context<Self>) {
        let (entries, totals) = match answer {
            Ok((entries, totals)) => (Ok(entries), totals),
            Err(error @ (Error::NotAllowed | Error::NotNow | Error::NotFound)) => (Err(error), Totals::default()),
            Err(_) => {
                // That says nothing about the folder. Ask once more in a moment.
                return self.later(cx, |this| this.disk.asking = false);
            }
        };
        self.disk.asking = false;
        if entries == Err(Error::NotFound) && self.open_path_now() == Some(&at) {
            // Somebody moved, renamed or deleted it. What it was in may still be there.
            let library = self.disk_library(&at).is_some_and(|library| library.location() == at);
            let screen = match at.parent().filter(|_| !library) {
                Some(parent) => Screen::Folder(parent.into()),
                None => Screen::AllFiles,
            };
            self.arrive(Spot { screen, folder: self.folder() });
        }
        let path = at.clone();
        self.disk.folders.insert(at, Listing { entries, totals, shown: Vec::new(), order: None, of, rests: true });
        self.later(cx, move |this| {
            if let Some(listing) = this.disk.folders.get_mut(&path) {
                listing.rests = false;
            }
        });
    }

    fn later(&self, cx: &mut Context<Self>, then: impl FnOnce(&mut Self) + 'static) {
        cx.spawn(async move |this, cx| {
            cx.background_executor().timer(REST).await;
            _ = this.update(cx, |this, cx| {
                then(this);
                cx.notify();
            });
        })
        .detach();
    }

    // ---- What happens ----

    pub fn open_folder(&mut self, at: PathBuf) {
        if let Some(library) = self.disk_library(&at).map(SyncFolder::location).filter(|library| *library != at) {
            self.disk.unfolded.insert(library);
        }
        self.visit_spot(Spot { screen: Screen::Folder(at), folder: self.folder() });
    }

    /// Does what a command means for real files, and returns whether it's about those.
    pub fn act_on_disk(&mut self, act: &Act, cx: &mut Context<Self>) -> bool {
        match act {
            Act::OpenFolder(at) => {
                self.open_folder(at.clone());
                return true;
            }
            Act::NewFolderAt(at) => {
                self.open_folder(at.clone());
                self.start_naming(Naming::Folder { with_chosen: false }, "Untitled folder");
                return true;
            }
            _ => {}
        }
        let Some(at) = self.open_path_now().map(Path::to_path_buf) else { return false };
        let chosen: Vec<Entry> = self.chosen_entries().into_iter().cloned().collect();
        let paths: Vec<PathBuf> = chosen.iter().map(|entry| at.join(&entry.name)).collect();
        // Nothing can be done yet with what isn't here.
        let needs_it = matches!(act, Act::Rename | Act::Duplicate | Act::Move | Act::Delete | Act::NewFolderWith)
            || *act == Act::Open && !matches!(chosen.as_slice(), [one] if one.is_folder());
        if let Some(missing) = chosen.iter().find(|entry| needs_it && !entry.here) {
            self.say_still_syncing(&missing.name);
            return true;
        }
        match act {
            Act::Open => match chosen.as_slice() {
                [one] if one.is_folder() => self.open_folder(at.join(&one.name)),
                several => {
                    for file in several.iter().filter(|entry| !entry.is_folder()) {
                        self.open_path(&at.join(&file.name), cx);
                    }
                }
            },
            Act::Versions => {
                if let [one] = chosen.as_slice() && !one.is_folder() {
                    self.open_history(at.join(&one.name), cx);
                }
            }
            Act::Rename => {
                if let [one] = chosen.as_slice() {
                    self.start_naming(Naming::File(one.name.clone().into()), &one.name);
                }
            }
            Act::Duplicate if !paths.is_empty() => self.duplicate_on_disk(paths, at, cx),
            Act::Move if !paths.is_empty() => {
                self.disk.to = at;
                self.open(Dialog::MoveOnDisk);
            }
            Act::Delete if !paths.is_empty() => {
                let unsent = |entry: &&Entry| entry.unsent() > 0;
                let unsent = chosen.iter().filter(unsent).map(|entry| Unsent { name: entry.name.clone(), folder: entry.is_folder(), files: entry.unsent() });
                let unsent: Vec<_> = unsent.collect();
                match unsent.is_empty() {
                    true => self.delete_on_disk(paths, Vec::new(), cx),
                    false => self.open(Dialog::DeleteOnDisk { paths, unsent }),
                }
            }
            Act::NewFolderWith => self.start_naming(Naming::Folder { with_chosen: true }, "Untitled folder"),
            Act::NewFolder if self.can_change(&at) => self.start_naming(Naming::Folder { with_chosen: false }, "Untitled folder"),
            Act::NewFolderInside => {
                if let [one] = chosen.as_slice() && one.is_folder() && one.here {
                    self.open_folder(at.join(&one.name));
                    self.start_naming(Naming::Folder { with_chosen: false }, "Untitled folder");
                }
            }
            Act::SelectAll => self.selected = self.shown_entries(&at).map(|entry| entry.name.clone().into()).collect(),
            // Those belong to the sample, or there was nothing chosen.
            Act::Look | Act::Keep | Act::Share | Act::CopyLink | Act::Label(_) | Act::Star => {}
            Act::Duplicate | Act::Move | Act::Delete | Act::NewFolder => {}
            _ => return false,
        }
        true
    }

    /// Whether the files of a folder can be seen, so that something can be added.
    pub fn can_change(&self, at: &Path) -> bool {
        !self.is_away(at) && self.listing(at).is_some_and(|listing| listing.entries.is_ok())
    }

    fn start_naming(&mut self, naming: Naming, name: &str) {
        self.naming = Some(naming);
        self.fill("naming", name, true);
    }

    fn say_still_syncing(&mut self, name: &str) {
        self.toast = Some(Toast::new("triangle-alert", format!("{name} is still syncing"), "Try again in a moment"));
    }

    fn say_could_not(&mut self, what: &str, paths: &[PathBuf], why: &'static str) {
        self.toast = Some(Toast::new("triangle-alert", format!("Couldn't {what} {}", called(paths)), why));
    }

    /// Makes the folder or changes the name that was typed.
    pub fn finish_naming_on_disk(&mut self, cx: &mut Context<Self>) {
        let (Some(naming), Some(at)) = (self.naming.take(), self.open_path_now().map(Path::to_path_buf)) else { return };
        let name = self.typed("naming").to_string();
        if name.is_empty() {
            return;
        }
        match naming {
            Naming::Folder { with_chosen } => {
                let inside = self.chosen_entries().into_iter().filter(|_| with_chosen).map(|entry| at.join(&entry.name)).collect();
                self.make_folder_on_disk(at, name, inside, cx);
            }
            Naming::File(old) | Naming::Details(old) if old != name => {
                let (from, to) = (at.join(old.as_ref()), name.clone());
                let done = move |this: &mut Self, answer, _: &mut Context<Self>| {
                    this.list_again();
                    match answer {
                        Ok(()) => this.select_in(&at, vec![name]),
                        Err(error) => {
                            let why = match error {
                                Error::Taken => "Something else has that name already",
                                Error::NotFound => "It isn't there any more",
                                // That's what a disk says too if it doesn't allow it.
                                Error::NotNow if !this.is_away(&at) => "The disk doesn't allow it",
                                error => why_not_at_all(error),
                            };
                            this.toast = Some(Toast::new("triangle-alert", format!("Couldn't rename {old}"), why));
                        }
                    }
                };
                self.call_daemon(async move |daemon| daemon.rename(&from, to).await, done, cx);
            }
            _ => {}
        }
    }

    /// Selects files, if their folder is still the one that's open.
    fn select_in(&mut self, at: &Path, names: Vec<String>) {
        if self.open_path_now() == Some(at) {
            self.selected = names.into_iter().map(SharedString::from).collect();
        }
    }

    fn make_folder_on_disk(&mut self, at: PathBuf, name: String, inside: Vec<PathBuf>, cx: &mut Context<Self>) {
        let (place, wanted) = (at.clone(), name.clone());
        let done = move |this: &mut Self, answer: Result<PathBuf, Error>, cx: &mut Context<Self>| {
            this.list_again();
            match answer {
                Ok(made) => {
                    this.select_in(&at, vec![folder_name(&made)]);
                    if !inside.is_empty() {
                        this.move_on_disk(inside, made, false, cx);
                    }
                }
                Err(error) => this.toast = Some(Toast::new("triangle-alert", format!("Couldn't make {name}"), why_not_at_all(error))),
            }
        };
        self.call_daemon(async move |daemon| daemon.make_folder(&place, wanted).await, done, cx);
    }

    /// Makes a folder in the one that's chosen in the dialog, and chooses that.
    pub fn make_folder_to_move_to(&mut self, cx: &mut Context<Self>) {
        let typed = self.typed("find-folder").to_string();
        let name = if typed.is_empty() { "Untitled folder".to_string() } else { typed };
        let (at, wanted) = (self.disk.to.clone(), name.clone());
        let done = move |this: &mut Self, answer: Result<PathBuf, Error>, _: &mut Context<Self>| {
            this.list_again();
            match answer {
                Ok(made) if this.dialog == Some(Dialog::MoveOnDisk) => {
                    this.disk.to = made;
                    this.fill("find-folder", "", false);
                }
                Ok(_) => {}
                Err(error) => this.toast = Some(Toast::new("triangle-alert", format!("Couldn't make {name}"), why_not_at_all(error))),
            }
        };
        self.call_daemon(async move |daemon| daemon.make_folder(&at, wanted).await, done, cx);
    }

    fn duplicate_on_disk(&mut self, paths: Vec<PathBuf>, at: PathBuf, cx: &mut Context<Self>) {
        let (from, to) = (paths.clone(), at.clone());
        let done = move |this: &mut Self, answer: Result<Vec<Outcome>, Error>, _: &mut Context<Self>| {
            this.list_again();
            match answer.map(split) {
                Ok((done, not)) => {
                    this.select_in(&at, done.iter().map(|(_, now)| folder_name(now)).collect());
                    this.say_what_didnt("duplicate", not);
                }
                Err(error) => this.say_could_not("duplicate", &paths, why_not_at_all(error)),
            }
        };
        self.call_daemon(async move |daemon| daemon.copy_files(&from, &to).await, done, cx);
    }

    fn say_what_didnt(&mut self, what: &str, not: Vec<(PathBuf, Trouble)>) {
        let Some(&(_, trouble)) = not.first() else { return };
        let paths: Vec<_> = not.into_iter().map(|(path, _)| path).collect();
        self.say_could_not(what, &paths, why_not(trouble, &paths));
    }

    /// Moves files to a folder, or copies them, and offers to undo it.
    pub fn move_on_disk(&mut self, paths: Vec<PathBuf>, to: PathBuf, copy: bool, cx: &mut Context<Self>) {
        // A folder can't go into itself, and moving to the same place does nothing.
        let inside = paths.iter().any(|path| to.starts_with(path));
        let stays = !copy && paths.iter().all(|path| path.parent() == Some(&to));
        if paths.is_empty() || inside || stays {
            return;
        }
        let (from, place) = (paths.clone(), to.clone());
        let call = async move |daemon: Rc<Daemon>| {
            if copy { daemon.copy_files(&from, &place).await } else { daemon.move_files(&from, &place).await }
        };
        let (verb, past, icon) = if copy { ("copy", "copied", "copy") } else { ("move", "moved", "folder-input") };
        let done = move |this: &mut Self, answer: Result<Vec<Outcome>, Error>, _: &mut Context<Self>| {
            this.list_again();
            let (done, not) = match answer.map(split) {
                Ok(both) => both,
                Err(error) => return this.say_could_not(verb, &paths, why_not_at_all(error)),
            };
            if !copy {
                this.selected.retain(|name| !done.iter().any(|(was, _)| folder_name(was) == name.as_ref()));
            }
            if !not.is_empty() {
                return this.say_what_didnt(verb, not);
            }
            let title = format!("{} {past} to {}", called(&paths), folder_name(&to));
            let back = match copy {
                true => Back::Delete(done.into_iter().map(|(_, now)| now).collect()),
                false => Back::Move(done.into_iter().map(|(was, now)| (now, was)).collect()),
            };
            this.toast = Some(Toast::new(icon, title, "").with_undo(back));
        };
        self.call_daemon(call, done, cx);
    }

    /// Deletes files. Those in `lost` aren't on the server, and the user knows that.
    pub fn delete_on_disk(&mut self, paths: Vec<PathBuf>, lost: Vec<Unsent>, cx: &mut Context<Self>) {
        // What of it can be brought back.
        let (mut back, mut empty, mut count) = (Vec::new(), Vec::new(), 0);
        for path in &paths {
            let entry = path.parent().map(|at| self.entries(at)).into_iter().flatten().find(|entry| path.ends_with(&entry.name));
            // The daemon may have said that more would be lost than the list did.
            let said = lost.iter().find(|one| path.ends_with(&one.name)).map_or(0, |one| one.files);
            match entry.map(|entry| (entry.kind, entry.unsent().max(said))) {
                Some((Kind::Folder(counts), _)) if counts.files == 0 => empty.push(path.clone()),
                Some((Kind::Folder(counts), unsent)) if counts.files > unsent => {
                    back.push(path.clone());
                    count += counts.files - unsent;
                }
                Some((Kind::File(_), 0)) => {
                    back.push(path.clone());
                    count += 1;
                }
                _ => {}
            }
        }
        // Until this computer talks to the server again, nothing can be brought back.
        let can_undo = self.data.online && !self.data.sync.paused;
        let (wanted, for_good) = (paths.clone(), !lost.is_empty());
        let has_files = can_undo && !back.is_empty();
        let call = async move |daemon: Rc<Daemon>| {
            let before = if has_files { daemon.deleted().await.ok() } else { Some(Vec::new()) };
            Ok((before, daemon.delete_files(&wanted, for_good).await?))
        };
        let done = move |this: &mut Self, answer: Result<(Option<Vec<_>>, Vec<Outcome>), Error>, _: &mut Context<Self>| {
            this.list_again();
            let (before, (done, not)) = match answer {
                Ok((before, outcomes)) => (before, split(outcomes)),
                Err(error) => return this.say_could_not("delete", &paths, why_not_at_all(error)),
            };
            this.selected.retain(|name| !done.iter().any(|(was, _)| folder_name(was) == name.as_ref()));
            let (unsent, not): (Vec<_>, Vec<_>) = not.into_iter().partition(|(_, trouble)| matches!(trouble, Trouble::NotSent(_)));
            if !unsent.is_empty() {
                // They changed since they were listed.
                return this.ask_about_unsent(unsent);
            }
            if !not.is_empty() {
                return this.say_what_didnt("delete", not);
            }
            let some = back.len() + empty.len() < paths.len();
            let which = if some { format!("{} of them", back.len()) } else { it_or_them(&paths).into() };
            let detail = match back.as_slice() {
                [] => String::new(),
                _ if !this.data.online => format!("You can put {which} back once you're online"),
                _ => format!("You can put {which} back for 30 days"),
            };
            let toast = Toast::new("trash-2", format!("{} deleted", called(&paths)), detail);
            let before = before.map(|files| files.into_iter().map(|file: crate::daemon::sync::Deleted| (file.folder.join(&file.path), file.at)).collect());
            this.toast = Some(match before.filter(|_| can_undo && !(back.is_empty() && empty.is_empty())) {
                Some(before) => toast.with_undo(Back::Restore(Gone { paths: back, files: count, empty, before })),
                None => toast,
            });
        };
        self.call_daemon(call, done, cx);
    }

    fn ask_about_unsent(&mut self, unsent: Vec<(PathBuf, Trouble)>) {
        let about = |(path, trouble): &(PathBuf, Trouble)| {
            let entries = path.parent().map(|at| self.entries(at)).unwrap_or_default();
            Unsent {
                name: folder_name(path),
                folder: entries.iter().any(|entry| entry.is_folder() && path.ends_with(&entry.name)),
                files: if let Trouble::NotSent(files) = trouble { *files } else { 1 },
            }
        };
        let (about, paths) = (unsent.iter().map(about).collect(), unsent.iter().map(|(path, _)| path.clone()).collect());
        self.open(Dialog::DeleteOnDisk { paths, unsent: about });
    }

    /// Does the opposite of what was done.
    pub fn undo_on_disk(&mut self, back: Back, cx: &mut Context<Self>) {
        let clock = cx.background_executor().clone();
        let (what, paths): (_, Vec<PathBuf>) = match &back {
            Back::Move(files) => ("move back", files.iter().map(|(_, was)| was.clone()).collect()),
            Back::Delete(copies) => ("delete", copies.clone()),
            Back::Restore(gone) => ("put back", gone.paths.iter().chain(&gone.empty).cloned().collect()),
        };
        let restores = matches!(back, Back::Restore(_));
        let call = async move |daemon: Rc<Daemon>| {
            Ok(match &back {
                Back::Move(files) => move_back(&daemon, files).await,
                // They were made a moment ago, so the server can't have them yet.
                Back::Delete(copies) => match daemon.delete_files(copies, true).await.map(split) {
                    Ok((_, not)) => not.first().map_or(Ok(()), |(_, trouble)| Err(why_not(*trouble, copies))),
                    Err(error) => Err(why_not_at_all(error)),
                },
                Back::Restore(gone) => restore(&daemon, &clock, gone).await,
            })
        };
        let done = move |this: &mut Self, answer: Result<Result<(), &'static str>, Error>, _: &mut Context<Self>| {
            this.list_again();
            this.page_again();
            match answer.unwrap_or_else(|error| Err(error.why())) {
                Ok(()) if restores => {
                    let title = match paths.as_slice() {
                        [one] => format!("{} is back in {}", folder_name(one), one.parent().map(folder_name).unwrap_or_default()),
                        several => format!("{} put back", files(several.len())),
                    };
                    this.toast = Some(Toast::new("undo-2", title, ""));
                }
                Ok(()) => {}
                Err(why) => this.say_could_not(what, &paths, why),
            }
        };
        self.call_daemon(call, done, cx);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::daemon::files::Counts;

    fn entry(name: &str, size: u64, here: bool, kind: Kind) -> Entry {
        Entry { name: name.into(), size, changed: Some(size as i64), here, kind }
    }

    #[test]
    fn sorts_and_narrows_down() {
        let folder = |name: &str, counts| entry(name, 50, true, Kind::Folder(counts));
        let file = |name: &str, size, here, state| entry(name, size, here, Kind::File(state));
        let entries = [
            file("b", 3, true, FileState::ToUpload),
            file("A", 1, true, FileState::Synced),
            folder("z", Counts { files: 2, to_upload: 1, ..Counts::default() }),
            file("c", 2, false, FileState::ToDownload),
            folder("Y", Counts { files: 2, to_download: 1, ..Counts::default() }),
            file("d", 9, true, FileState::TwoEdits),
            // It waits to come down, so the server has it.
            file("e", 8, true, FileState::Waits(Reason::NoRoom)),
            file("f", 7, true, FileState::Waits(Reason::TooLarge)),
            file("g", 6, false, FileState::Waits(Reason::Failing)),
        ];
        let names = |sort, turned, filter: &str| {
            let shown = order(&entries, &(sort, turned, SharedString::from(filter.to_string())));
            shown.into_iter().map(|i| entries[i].name.as_str()).collect::<Vec<_>>().join("")
        };
        for (sort, turned, filter, want) in [
            (Sort::Name, false, "All", "YzAbcdefg"),
            (Sort::Name, true, "All", "zYgfedcbA"),
            (Sort::Label, false, "All", "YzAbcdefg"),
            (Sort::Size, false, "All", "YzdefgbcA"),
            (Sort::Changed, true, "All", "zYAcbgfed"),
            (Sort::Status, false, "All", "zYdefgbcA"),
            (Sort::Name, false, "Not backed up", "zbdf"),
            (Sort::Name, false, "Not here yet", "Ycg"),
        ] {
            assert_eq!(names(sort, turned, filter), want, "{sort:?} {turned} {filter}");
        }
    }

    #[test]
    fn says_what_would_be_lost() {
        let one = |name: &str, folder, files| Unsent { name: name.into(), folder, files };
        for (paths, unsent, title, detail, label) in [
            (1, vec![one("a", false, 1)], "Delete a?", "It isn't backed up yet, so nobody can bring it back.", "Delete file"),
            (1, vec![one("a", true, 1)], "Delete a?", "1 file in it isn't backed up yet, so nobody can bring it back.", "Delete folder"),
            (1, vec![one("a", true, 4)], "Delete a?", "4 files in it aren't backed up yet, so nobody can bring them back.", "Delete folder"),
            (2, vec![one("b", false, 1)], "Delete 2 files?", "b isn't backed up yet, so nobody can bring it back. You can put the other one back for 30 days.", "Delete 2 files"),
            (3, vec![one("b", false, 1)], "Delete 3 files?", "b isn't backed up yet, so nobody can bring it back. You can put the other 2 back for 30 days.", "Delete 3 files"),
            (2, vec![one("a", false, 1), one("b", false, 1)], "Delete 2 files?", "They aren't backed up yet, so nobody can bring them back.", "Delete 2 files"),
            (3, vec![one("a", false, 1), one("b", true, 5)], "Delete 3 files?", "6 files of them aren't backed up yet, so nobody can bring those back. You can put the other one back for 30 days.", "Delete 3 files"),
        ] {
            let paths: Vec<_> = ["/x/a", "/x/b", "/x/c"][..paths].iter().map(PathBuf::from).collect();
            assert_eq!(lost_words(&paths, &unsent), (title.into(), detail.into(), label.into()));
        }
    }
}
