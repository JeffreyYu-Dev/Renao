//! Everything the UI shows. `load` reads the sample `data.json`; adapters can
//! replace it with anything that produces a `Data`.

use std::{
    collections::HashMap,
    path::{Path, PathBuf},
    sync::Arc,
};

use gpui::{Image, SharedString};
use serde::Deserialize;

pub fn load() -> Data {
    serde_json::from_str(include_str!("../data.json")).expect("data.json does not match data.rs")
}

/// Moments that are hard to reach by hand, such as uploads after a crash. Each
/// one replaces parts of the sample data.
pub fn load_moment(name: &str) -> Data {
    let mut moments: HashMap<String, Moment> =
        serde_json::from_str(include_str!("../moments.json")).expect("moments.json does not match data.rs");
    let mut data = load();
    let Some(moment) = moments.remove(name) else { return data };
    if moment.quiet {
        data.sync.conflict = None;
        data.reviews.clear();
        data.unlabelled.clear();
    }
    if let Some(sync) = moment.sync {
        data.sync = sync;
    }
    if let Some(used) = moment.cloud {
        data.storage.cloud.used = used;
    }
    for (name, arriving) in moment.arriving {
        let files = data.groups.iter_mut().flat_map(|g| &mut g.libraries).flat_map(|l| &mut l.files);
        for file in files.filter(|f| f.name == name) {
            file.name = arriving.name.clone();
            file.size = arriving.size.clone();
            file.place.uploading = None;
            file.arriving = Some(arriving.clone());
        }
    }
    data
}

#[derive(Deserialize)]
struct Moment {
    /// Nothing waits for the user.
    #[serde(default)]
    quiet: bool,
    sync: Option<Sync>,
    /// How full the cloud is, in GB.
    cloud: Option<f64>,
    /// New versions still on their way from someone else, by file name.
    #[serde(default)]
    arriving: HashMap<SharedString, Arriving>,
}

#[derive(Deserialize)]
pub struct Data {
    pub online: bool,
    pub team: Team,
    /// `Person::id` of the signed-in user.
    pub user: SharedString,
    pub people: Vec<Person>,
    /// People who can be added in the share dialog.
    pub contacts: Vec<Person>,
    pub roles: Vec<SharedString>,
    pub storage: Storage,
    pub groups: Vec<Group>,
    pub calendar: Calendar,
    /// Version history by file name.
    pub versions: HashMap<SharedString, FileHistory>,
    pub sync: Sync,
    /// Files waiting for someone to approve them.
    pub reviews: Vec<Review>,
    pub offline: Offline,
    pub labels: Vec<Label>,
    pub rules: Vec<Rule>,
    pub unlabelled: Vec<Suggestion>,
    pub shared: Vec<SharedLibrary>,
    pub search: Search,
    pub ask: Ask,
    pub settings: Settings,
    pub home: Home,
    pub deleted: Vec<Deleted>,
    /// What the Add files dialog starts with.
    pub adding: Vec<Adding>,
    pub notes: Vec<Note>,
    /// Files that people edit or mark up together.
    pub papers: Vec<Paper>,
    pub devices: Vec<Device>,
    /// A device on this network that could be connected.
    pub waiting: Option<Device>,
    /// The code that connects a device, and when it stops working.
    pub code: SharedString,
    pub code_until: SharedString,
    /// Pictures of files, by file name.
    pub pictures: HashMap<SharedString, SharedString>,
}

#[derive(Deserialize)]
pub struct Team {
    pub name: SharedString,
    pub company: SharedString,
}

#[derive(Deserialize, Clone)]
pub struct Person {
    /// Their initials, in the sample.
    pub id: SharedString,
    pub name: SharedString,
    pub email: SharedString,
    pub tone: SharedString,
    pub role: SharedString,
    /// What they're doing, or did last, when no file says it.
    pub status: SharedString,
    /// Names the picture of them. Without one, their initials show.
    pub photo: Option<SharedString>,
    /// The user's own picture, from the server.
    #[serde(skip)]
    pub picture: Option<Arc<Image>>,
    #[serde(default)]
    pub here: bool,
    /// "Here since 09:12, on a MacBook"
    #[serde(default)]
    pub about: SharedString,
    pub device: Option<SharedString>,
    /// What they have open, starting with what they're working in.
    #[serde(default)]
    pub open: Vec<Doing>,
}

impl Person {
    pub fn first(&self) -> &str {
        self.name.split(' ').next().unwrap_or_default()
    }

    /// From the first and the last name.
    pub fn initials(&self) -> String {
        let mut names = self.name.split_whitespace();
        let ends = [names.next(), names.next_back()];
        ends.into_iter().flatten().filter_map(|name| name.chars().next()).flat_map(char::to_uppercase).collect()
    }
}

/// Something several people can have open at once.
#[derive(Deserialize, Clone, Debug, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum Sheet {
    /// A `Note::id`.
    Note(SharedString),
    /// The name of a file.
    File(SharedString),
}

#[derive(Deserialize, Clone)]
pub struct Doing {
    pub sheet: Sheet,
    /// "Writing in Samples"
    pub what: SharedString,
    #[serde(default)]
    pub since: SharedString,
    /// Where their pointer is on a drawing.
    pub at: Option<(f32, f32)>,
    /// The card their pointer is on, on a board.
    pub card: Option<SharedString>,
}

/// A page of notes. One with stages is a board, and its cards are pages too.
#[derive(Deserialize, Clone)]
pub struct Note {
    pub id: SharedString,
    pub title: SharedString,
    pub icon: SharedString,
    pub tone: SharedString,
    /// The library it belongs to, or "Private".
    pub space: SharedString,
    pub parent: Option<SharedString>,
    /// Shows the pages inside it in the sidebar.
    #[serde(default)]
    pub open: bool,
    /// Names a picture.
    pub cover: Option<SharedString>,
    pub edited: SharedString,
    #[serde(default)]
    pub starred: bool,
    #[serde(default)]
    pub shared_with: Vec<SharedString>,
    #[serde(default)]
    pub properties: Vec<Property>,
    #[serde(default)]
    pub blocks: Vec<Block>,
    #[serde(default)]
    pub threads: Vec<Thread>,
    #[serde(default)]
    pub stages: Vec<Stage>,
    pub card: Option<Card>,
}

#[derive(Deserialize, Clone)]
pub struct Property {
    pub icon: SharedString,
    pub name: SharedString,
    pub value: Value,
}

#[derive(Deserialize, Clone)]
#[serde(rename_all = "lowercase")]
pub enum Value {
    Status(SharedString),
    People(Vec<SharedString>),
    Text(SharedString),
    Files(Vec<SharedString>),
}

#[derive(Deserialize, Clone)]
pub struct Stage {
    pub name: SharedString,
    pub tone: SharedString,
}

/// What a page says about itself on its board.
#[derive(Deserialize, Clone, Default)]
pub struct Card {
    pub stage: SharedString,
    pub amount: SharedString,
    #[serde(default)]
    pub date: SharedString,
    pub who: SharedString,
}

#[derive(Deserialize, Clone, Copy, Debug, Default, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum BlockKind {
    #[default]
    Text,
    Heading,
    Subheading,
    Bullets,
    Todo,
    Toggle,
    Quote,
    Callout,
    Table,
    File,
    Photos,
}

#[derive(Deserialize, Clone, Default)]
pub struct Block {
    #[serde(default)]
    pub kind: BlockKind,
    #[serde(default)]
    pub text: SharedString,
    /// A ticked to-do, or an unfolded toggle.
    #[serde(default)]
    pub on: bool,
    /// What a toggle hides.
    #[serde(default)]
    pub inside: SharedString,
    /// The files or photos it shows.
    #[serde(default)]
    pub names: Vec<SharedString>,
    #[serde(default)]
    pub rows: Vec<Vec<SharedString>>,
    /// Who is writing at the end of it.
    pub writer: Option<SharedString>,
    /// Who suggested it.
    pub by: Option<SharedString>,
    #[serde(default)]
    pub bold: bool,
    #[serde(default)]
    pub italic: bool,
    #[serde(default)]
    pub underline: bool,
}

impl Block {
    pub fn new(kind: BlockKind, text: impl Into<SharedString>) -> Self {
        let rows = if kind == BlockKind::Table { vec![vec![SharedString::default(); 3]; 3] } else { Vec::new() };
        Self { kind, text: text.into(), rows, ..Self::default() }
    }
}

/// A file while people work in it: text for a document, or a drawing.
#[derive(Deserialize, Clone)]
pub struct Paper {
    pub file: SharedString,
    pub about: SharedString,
    pub title: SharedString,
    pub subtitle: SharedString,
    #[serde(default)]
    pub blocks: Vec<Block>,
    #[serde(default)]
    pub threads: Vec<Thread>,
    /// The program that opens it.
    pub program: Option<SharedString>,
    pub foot: SharedString,
}

/// A comment and its answers, on some words or on a place in a drawing.
#[derive(Deserialize, Clone)]
pub struct Thread {
    #[serde(default)]
    pub on: SharedString,
    pub says: Vec<Say>,
    pub mark: Option<Mark>,
}

#[derive(Deserialize, Clone)]
pub struct Say {
    pub who: SharedString,
    pub time: SharedString,
    pub text: SharedString,
}

/// Something drawn on a drawing, in its own coordinates.
#[derive(Deserialize, Clone, Debug, PartialEq)]
pub struct Mark {
    pub shape: Shape,
    /// Where its number sits.
    pub at: (f32, f32),
    #[serde(default)]
    pub points: Vec<(f32, f32)>,
    #[serde(default)]
    pub label: SharedString,
    #[serde(default)]
    pub label_at: (f32, f32),
}

#[derive(Deserialize, Clone, Copy, Debug, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum Shape {
    Pin,
    Pen,
    Loop,
    Arrow,
    Length,
    /// The comment itself, written on the drawing.
    Words,
}

#[derive(Deserialize, Clone, Copy, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum DeviceKind {
    Laptop,
    Desktop,
    Tower,
    Phone,
}

#[derive(Deserialize, Clone)]
pub struct Device {
    pub name: SharedString,
    pub kind: DeviceKind,
    pub system: SharedString,
    pub owner: SharedString,
    /// The one this is running on.
    #[serde(default)]
    pub this: bool,
    #[serde(default)]
    pub connected: bool,
    #[serde(default)]
    pub paused: bool,
    pub detail: SharedString,
    pub synced: SharedString,
    #[serde(default)]
    pub network: SharedString,
    #[serde(default)]
    pub since: SharedString,
    #[serde(default)]
    pub added: SharedString,
    #[serde(default)]
    pub latest: Vec<Synced>,
    /// Names of the libraries kept on it.
    #[serde(default)]
    pub keeps: Vec<SharedString>,
    /// What's on its screen.
    pub picture: Option<SharedString>,
}

#[derive(Deserialize, Clone)]
pub struct Synced {
    pub name: SharedString,
    #[serde(default)]
    pub folder: bool,
    pub time: SharedString,
}

#[derive(Deserialize)]
pub struct Storage {
    pub computer: Space,
    pub cloud: Cloud,
}

/// The same for the account, which can have little in it.
#[derive(Deserialize, Clone, Copy)]
pub struct Cloud {
    pub used: f64,
    pub total: f64,
}

/// "214", or "0.3" if it's little.
pub fn gb(amount: f64) -> String {
    let short = if amount < 9.95 { format!("{amount:.1}") } else { format!("{amount:.0}") };
    short.strip_suffix(".0").map(str::to_string).unwrap_or(short)
}

/// Storage in GB.
#[derive(Deserialize, Clone, Copy)]
pub struct Space {
    pub used: u32,
}

#[derive(Deserialize, Clone)]
pub struct Group {
    pub name: SharedString,
    #[serde(default)]
    pub open: bool,
    pub libraries: Vec<Library>,
}

#[derive(Deserialize, Clone)]
pub struct Library {
    pub name: SharedString,
    pub files_count: SharedString,
    pub size: SharedString,
    pub latest: SharedString,
    #[serde(default)]
    pub syncing: u32,
    #[serde(default)]
    pub local: bool,
    #[serde(default)]
    pub starred: bool,
    #[serde(default)]
    pub shared_with: Vec<SharedString>,
    #[serde(default)]
    pub files: Vec<File>,
    /// Files the sample leaves out. They count as cloud only.
    #[serde(default)]
    pub more: u32,
    #[serde(default)]
    pub history: Vec<Event>,
}

impl Library {
    /// The files in a folder, by the names that lead to it.
    pub fn folder(&self, path: &[SharedString]) -> Option<&Vec<File>> {
        path.iter().try_fold(&self.files, |files, name| {
            files.iter().find(|f| f.folder && f.name == *name).map(|f| &f.files)
        })
    }

    pub fn folder_mut(&mut self, path: &[SharedString]) -> Option<&mut Vec<File>> {
        path.iter().try_fold(&mut self.files, |files, name| {
            files.iter_mut().find(|f| f.folder && f.name == *name).map(|f| &mut f.files)
        })
    }

    /// The folder itself, or nothing for the library's top level.
    pub fn at(&self, path: &[SharedString]) -> Option<&File> {
        let (name, parent) = path.split_last()?;
        self.folder(parent)?.iter().find(|f| f.name == *name)
    }
}

/// Where a file is stored and how its upload is going.
#[derive(Deserialize, Clone, Copy)]
pub struct Place {
    #[serde(default)]
    pub local: bool,
    #[serde(default)]
    pub cloud: bool,
    /// Upload progress in percent.
    pub uploading: Option<u8>,
}

#[derive(Deserialize, Clone)]
pub struct File {
    pub name: SharedString,
    #[serde(default)]
    pub folder: bool,
    pub size: SharedString,
    pub label: SharedString,
    pub changed: SharedString,
    pub added_by: SharedString,
    #[serde(flatten)]
    pub place: Place,
    #[serde(default)]
    pub starred: bool,
    /// What a folder holds, and how much of it the sample leaves out.
    #[serde(default)]
    pub files: Vec<File>,
    #[serde(default)]
    pub more: u32,
    /// Shown after the size, such as a photo's dimensions.
    pub about: Option<SharedString>,
    pub arriving: Option<Arriving>,
}

/// A new version someone else hasn't finished uploading.
#[derive(Deserialize, Clone)]
pub struct Arriving {
    /// The version everyone else has until then.
    pub name: SharedString,
    pub size: SharedString,
    pub title: SharedString,
    pub detail: SharedString,
    pub progress: u8,
}

#[derive(Deserialize, Clone)]
pub struct Deleted {
    pub file: File,
    /// Library name, then folders.
    pub from: Vec<SharedString>,
    pub when: SharedString,
    pub days: u32,
    /// The pages, when this was a note.
    #[serde(skip)]
    pub notes: Vec<Note>,
    /// Where it was, if it's a real one.
    #[serde(skip)]
    pub at: Option<std::path::PathBuf>,
}

impl Deleted {
    /// What it's chosen by. Real ones can have the same name.
    pub fn id(&self) -> SharedString {
        self.at.as_ref().map_or(self.file.name.clone(), |at| at.to_string_lossy().into_owned().into())
    }
}

#[derive(Deserialize, Clone)]
pub struct Adding {
    pub name: SharedString,
    #[serde(default)]
    pub folder: bool,
    pub detail: SharedString,
}

#[derive(Deserialize)]
pub struct Home {
    pub left_off: Vec<LeftOff>,
    pub away: Vec<Away>,
    pub pinned: Vec<Pinned>,
}

/// A file the user was working on.
#[derive(Deserialize)]
pub struct LeftOff {
    pub file: SharedString,
    /// Whoever changed it last, unless nobody else has it yet.
    pub who: Option<SharedString>,
    pub what: SharedString,
}

/// A file others changed since the user last looked.
#[derive(Deserialize)]
pub struct Away {
    pub file: SharedString,
    pub what: SharedString,
    pub edits: SharedString,
    pub who: SharedString,
    pub when: SharedString,
    #[serde(default)]
    pub cloud_only: bool,
}

/// A folder kept on Home, as the names that lead to it.
#[derive(Deserialize, Clone, PartialEq)]
pub struct Pinned {
    pub path: Vec<SharedString>,
    pub detail: SharedString,
}

#[derive(Deserialize)]
pub struct Calendar {
    /// Today, written out.
    pub date: SharedString,
    pub month: SharedString,
    pub short: SharedString,
    pub today: u32,
    /// How many days the month has.
    pub days: u32,
    /// The weekday the month starts on, counting from Monday as 0.
    pub first_weekday: u32,
}

impl Calendar {
    pub fn is_weekend(&self, day: u32) -> bool {
        (self.first_weekday + day - 1) % 7 >= 5
    }
}

/// A row's part in a side branch of a timeline.
#[derive(Deserialize, Clone, Copy, Debug, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum Branch {
    /// The branch merges back in at this row.
    Start,
    Through,
    /// This row's change was made on the branch.
    Commit,
    /// The branch leaves the main line below this row's change.
    End,
    /// The branch leaves the main line at this row's change.
    Join,
    /// The last change on a branch that isn't merged.
    Tip,
    /// The first change on a branch that never left the main line.
    Root,
    /// Both of these.
    Alone,
}

#[derive(Deserialize, Clone)]
pub struct Event {
    pub day: u32,
    /// Only known for today's changes.
    pub time: Option<SharedString>,
    pub who: SharedString,
    pub title: SharedString,
    pub file: SharedString,
    pub tag: Option<SharedString>,
    pub branch: Option<Branch>,
}

#[derive(Default, Deserialize)]
#[serde(default)]
pub struct FileHistory {
    pub library: SharedString,
    pub versions: Vec<Version>,
    pub compare: Vec<SharedString>,
    /// Empty if it's what the history is listed under.
    pub name: SharedString,
    /// Which of the versions the file is now. Another edit can be newer.
    pub newest: usize,
    /// Where the file is, if it's a real one.
    #[serde(skip)]
    pub at: Option<std::path::PathBuf>,
    #[serde(skip)]
    pub deleted: bool,
    /// Line changes, for documents.
    pub diff: Vec<Change>,
    /// Described changes, for drawings. Other kinds of files have neither.
    pub changes: Vec<Change>,
    /// Path to an image of the drawing.
    pub preview: Option<std::path::PathBuf>,
}

#[derive(Default, Deserialize)]
#[serde(default)]
pub struct Version {
    pub id: SharedString,
    pub number: i64,
    pub title: SharedString,
    /// "Today, 14:20"
    pub when: SharedString,
    /// "MacBook Pro, 31 MB"
    pub detail: SharedString,
    /// "31 MB, from MacBook Pro"
    pub about: SharedString,
    /// "It was 29 MB before"
    pub before: SharedString,
    pub tag: Option<SharedString>,
    pub branch: Vec<Branch>,
}

#[derive(Deserialize, Clone, Copy, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum Kind {
    Heading,
    Same,
    Added,
    Removed,
}

#[derive(Deserialize)]
pub struct Change {
    pub kind: Kind,
    pub text: SharedString,
    /// The part of `text` that changed.
    pub mark: Option<SharedString>,
}

#[derive(Default, Deserialize)]
#[serde(default)]
pub struct Sync {
    pub eta: SharedString,
    pub eta_long: SharedString,
    pub paused: bool,
    /// Nothing syncs, because the daemon isn't there.
    pub stopped: bool,
    /// Finding out what there is to do.
    pub looking: bool,
    pub conflict: Option<Conflict>,
    /// Said once, after the app closed unexpectedly.
    pub notice: Option<Notice>,
    pub active: Vec<Transfer>,
    /// How many files are on their way or about to be, if those in `active` aren't all.
    pub waiting: usize,
    /// Edits made while the app was closed.
    pub changed: Vec<Transfer>,
    pub stuck: Vec<Stuck>,
    /// How many are stuck that `stuck` doesn't have.
    pub more_stuck: usize,
    /// Folders that aren't there, such as on a drive.
    pub away: Vec<SyncFolder>,
    pub finished: Vec<Transfer>,
    /// When something last went up or down.
    pub last: SharedString,
}

impl Sync {
    /// How many files are on their way or about to be.
    pub fn count(&self) -> usize {
        self.active.len().max(self.waiting)
    }

    pub fn stuck_count(&self) -> usize {
        self.stuck.len() + self.more_stuck
    }
}

#[derive(Deserialize)]
pub struct Notice {
    pub title: SharedString,
    pub detail: SharedString,
}

/// A file that can't go on without the user, or a folder that can't be read.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
pub struct Stuck {
    pub name: SharedString,
    #[serde(default)]
    pub folder: bool,
    pub reason: SharedString,
    pub short: Option<SharedString>,
    /// How much of it is there already, and in percent.
    #[serde(default)]
    pub kept: SharedString,
    #[serde(default)]
    pub progress: u8,
    pub fix: Option<Fix>,
    /// Where it is on this computer. Only the sample's uploads can be stopped, and they have none.
    pub at: Option<PathBuf>,
    /// The file that has its name.
    #[serde(default)]
    pub other: SharedString,
    /// Where the other edits were made.
    #[serde(default)]
    pub computers: Vec<SharedString>,
}

#[derive(Deserialize, Clone, Copy, Debug, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum Fix {
    Space,
    Find,
    Retry,
    /// One of two edits.
    Choose,
    Rename,
    /// In the Finder, where the user can change who may open it.
    Show,
}

#[derive(Deserialize)]
pub struct Conflict {
    pub file: SharedString,
    pub who: Vec<SharedString>,
    /// When each person made their edit.
    pub when: SharedString,
    pub title: SharedString,
    pub detail: SharedString,
    pub actions: Vec<SharedString>,
}

#[derive(Deserialize)]
pub struct Review {
    pub title: SharedString,
    pub detail: SharedString,
    pub who: Vec<SharedString>,
    pub compare: FileLink,
}

#[derive(Deserialize)]
pub struct Transfer {
    pub name: SharedString,
    #[serde(default)]
    pub folder: bool,
    #[serde(default)]
    pub up: bool,
    pub detail: SharedString,
    pub progress: u8,
    /// How much of `progress` was sent before an interruption.
    #[serde(default)]
    pub before: u8,
    /// Working out what's left to send.
    #[serde(default)]
    pub checking: bool,
    pub time: SharedString,
    /// Where it is, if it's a real one that finished.
    #[serde(default)]
    pub at: Option<PathBuf>,
}

#[derive(Deserialize)]
pub struct Offline {
    pub total: SharedString,
    pub waiting: Vec<OfflineFile>,
    pub ready: Vec<OfflineFile>,
    pub missing: Vec<OfflineFile>,
}

#[derive(Deserialize)]
pub struct OfflineFile {
    pub name: SharedString,
    #[serde(default)]
    pub folder: bool,
    pub size: SharedString,
    #[serde(default)]
    pub note: SharedString,
    /// Download once back online.
    #[serde(default)]
    pub queued: bool,
}

#[derive(Deserialize, Clone)]
pub struct Label {
    pub name: SharedString,
    /// Labels without a colour are nested under the one before them.
    pub color: Option<SharedString>,
    pub files: u32,
}

#[derive(Deserialize, Clone)]
pub struct Rule {
    pub when: SharedString,
    pub then: SharedString,
    /// The label it gives, or looks for.
    pub label: SharedString,
    #[serde(default)]
    pub on: bool,
}

#[derive(Deserialize, Clone)]
pub struct Suggestion {
    pub name: SharedString,
    /// The library it's in.
    pub place: SharedString,
    #[serde(default)]
    pub folder: bool,
    pub label: SharedString,
}

#[derive(Deserialize)]
pub struct SharedLibrary {
    pub name: SharedString,
    pub files: SharedString,
    #[serde(default)]
    pub local: bool,
    pub access: SharedString,
    pub latest: SharedString,
}

#[derive(Deserialize)]
pub struct Search {
    pub query: String,
    pub hits: Vec<Hit>,
}

#[derive(Deserialize)]
pub struct Hit {
    pub name: SharedString,
    /// The matching text, or where the file is.
    pub text: SharedString,
    #[serde(flatten)]
    pub place: Place,
    pub label: SharedString,
    pub changed: SharedString,
}

#[derive(Deserialize)]
pub struct Ask {
    pub question: SharedString,
    pub answer: Vec<Paragraph>,
    pub open: FileLink,
    pub compare: FileLink,
    pub sources: Vec<Source>,
}

#[derive(Deserialize)]
pub struct Paragraph {
    pub text: SharedString,
    pub cites: Vec<usize>,
}

#[derive(Deserialize)]
pub struct FileLink {
    pub label: SharedString,
    pub file: SharedString,
    /// Which version to select, counting from the newest.
    #[serde(default)]
    pub version: usize,
}

#[derive(Deserialize)]
pub struct Source {
    pub name: SharedString,
    pub text: SharedString,
    pub place: SharedString,
}

#[derive(Deserialize)]
pub struct Settings {
    pub folders: Vec<SyncFolder>,
    /// The most space to use on this computer, in GB.
    pub limit: u32,
    pub keep_favourites: bool,
    pub start: bool,
    pub metered: bool,
    pub speeds: Vec<SharedString>,
    pub answers: bool,
    pub only_here: bool,
    /// Ask before a new device connects, and show the team this one.
    pub ask_devices: bool,
    pub show_devices: bool,
    /// The team sees when the user is here.
    pub show_here: bool,
}

#[derive(Clone, Deserialize, PartialEq)]
pub struct SyncFolder {
    pub name: SharedString,
    pub path: SharedString,
}

impl SyncFolder {
    pub fn at(path: &Path) -> Self {
        Self {
            name: crate::setup::folder_name(path).into(),
            path: path.to_string_lossy().into_owned().into(),
        }
    }

    pub fn location(&self) -> PathBuf {
        PathBuf::from(self.path.as_ref())
    }
}

/// The size at the end of a detail such as "18 files, 2.1 GB", in MB.
pub fn megabytes(detail: &str) -> f64 {
    let size = detail.rsplit(", ").next().unwrap_or_default();
    let mut parts = size.split(' ');
    let number = parts.next().and_then(|n| n.replace(',', "").parse::<f64>().ok()).unwrap_or(0.);
    match parts.next() {
        Some("KB") => number / 1000.,
        Some("GB") => number * 1000.,
        Some("MB") => number,
        _ => 0.,
    }
}

pub fn size_label(megabytes: f64) -> String {
    let short = |n: f64| if n < 9.95 { format!("{n:.1}") } else { format!("{n:.0}") };
    let trim = |s: String| s.strip_suffix(".0").map(str::to_string).unwrap_or(s);
    match megabytes {
        m if m >= 1000. => format!("{} GB", trim(short(m / 1000.))),
        m if m >= 1. => format!("{} MB", trim(short(m))),
        m => format!("{:.0} KB", m * 1000.),
    }
}

/// Orders dates such as "Today, 14:20", "Yesterday" and "18 Dec", newest highest.
pub fn when(date: &str) -> (u32, u32) {
    const MONTHS: [&str; 12] =
        ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
    if date == "Just now" {
        return (1000, 9999);
    }
    let minutes = date.rsplit(", ").next().and_then(|t| t.replace(':', "").parse().ok());
    if date.starts_with("Today") {
        return (999, minutes.unwrap_or(0));
    }
    if date.starts_with("Yesterday") {
        return (998, 0);
    }
    let mut parts = date.split(' ');
    let day: u32 = parts.next().and_then(|d| d.parse().ok()).unwrap_or(0);
    let month = parts.next().and_then(|m| MONTHS.iter().position(|name| m.starts_with(name)));
    (month.map_or(0, |m| m as u32 * 31 + day), 0)
}
