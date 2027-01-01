//! Files and folders that wait for the user: two edits, a name that's taken, and a folder
//! that isn't where it was.

use std::{path::{Path, PathBuf}, sync::Arc};

use gpui::{Context, Div, Image, ObjectFit, PathPromptOptions, SharedString, Window, div, img, prelude::*, px};
use jiff::Zoned;

use crate::{
    Renao, Toast,
    daemon::{
        Error,
        sync::{Choice, Problem, Settled, Version, Why},
    },
    data::{Fix, Stuck, SyncFolder},
    dialogs::{Dialog, labelled, quiet_stack},
    picture,
    screens::note,
    settings::Tab,
    setup::folder_name,
    sync::{HERE, HERE_FIRST, day_and_time, files, size},
    ui::*,
};

/// A file that was changed in two places.
pub struct Edits {
    pub at: PathBuf,
    /// The one here first.
    pub sides: Vec<Side>,
}

#[derive(Clone, Default)]
pub struct Side {
    /// 0 if that isn't known yet.
    pub version: i64,
    /// Where it was made, if that's not here.
    pub computer: Option<SharedString>,
    /// "Today, 14:20, 4.1 MB"
    pub detail: SharedString,
    pub picture: Option<Arc<Image>>,
    /// What it's called if all of them are kept, and it isn't the one that keeps its name.
    pub beside: Option<String>,
}

impl Side {
    fn new(version: Version, file: &Path, here: bool, now: &Zoned) -> Self {
        Self {
            version: version.number,
            detail: format!("{}, {}", day_and_time(version.at, now), size(version.size)).into(),
            picture: None,
            beside: version.other_edit.then(|| beside(file, &version.computer)),
            computer: (!here).then(|| version.computer.into()),
        }
    }

    /// "this Mac" or "iMac"
    fn place(&self) -> SharedString {
        self.computer.clone().unwrap_or(HERE.into())
    }
}

/// "Avenue (MacBook Pro).jpg", as the server names it.
fn beside(file: &Path, computer: &str) -> String {
    numbered(file, &format!("({computer})"))
}

fn numbered(file: &Path, added: &str) -> String {
    let stem = file.file_stem().unwrap_or_default().to_string_lossy();
    match file.extension() {
        Some(ending) => format!("{stem} {added}.{}", ending.to_string_lossy()),
        None => format!("{stem} {added}"),
    }
}

/// A name that nothing else in its folder has: "photo 2.jpg".
fn free_beside(file: &Path) -> String {
    (2..).map(|n: u32| numbered(file, &n.to_string())).find(|name| file.with_file_name(name).symlink_metadata().is_err()).unwrap_or_default()
}

fn named(path: &Path) -> SharedString {
    folder_name(path).into()
}

/// "iMac" or "iMac and Studio PC"
fn all_of(places: &[SharedString]) -> String {
    match places {
        [one] => one.to_string(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
        [] => String::new(),
    }
}

impl Edits {
    /// What there is to choose from, each with what it does and the button for it.
    pub fn choices(&self) -> Vec<(String, String, String)> {
        let two = self.sides.len() == 2;
        let mut choices: Vec<_> = (0..self.sides.len())
            .map(|i| {
                let keep = format!("Keep {}'s", self.sides[i].place());
                let others: Vec<_> = self.sides.iter().enumerate().filter(|(j, _)| *j != i).map(|(_, side)| side.place()).collect();
                let one = if two { "one" } else { "ones" };
                (keep.clone(), format!("It replaces the {one} on {}", all_of(&others)), keep)
            })
            .collect();
        let new: Vec<_> = self.sides.iter().filter_map(|side| side.beside.as_deref()).collect();
        let (all, becomes) = if two { ("both", "One becomes") } else { ("all", "The others become") };
        let detail = if new.is_empty() { String::new() } else { format!("{becomes} {}", new.join(", ")) };
        choices.push((format!("Keep {all} as separate files"), detail, format!("Keep {all}")));
        choices
    }

    /// The same as the daemon says it. Anything after the sides is all of them.
    fn choice(&self, i: usize) -> Choice {
        match self.sides.get(i) {
            Some(Side { computer: None, .. }) => Choice::Mine,
            Some(Side { computer: Some(computer), .. }) => Choice::Theirs(Some(computer.to_string())),
            None => Choice::Both,
        }
    }
}

/// What to say about files that still have two edits.
fn left_over(left: &[(PathBuf, Why)]) -> Option<(String, &'static str)> {
    let again = "Try again in a moment";
    Some(match left {
        [] => return None,
        [(file, why)] => {
            let name = named(file);
            match why {
                Why::StillSyncing => (format!("{name} is still syncing"), again),
                Why::JustChanged => (format!("{name} was changed just now"), "Look at it again"),
                Why::Which => (format!("{name} has more than two edits"), "Choose for it alone"),
            }
        }
        more => (format!("{} still have two edits", files(more.len())), again),
    })
}

impl Renao {
    /// The button next to a file that waits.
    pub fn fix(&mut self, stuck: &Stuck, cx: &mut Context<Self>) {
        let Some(fix) = stuck.fix else { return };
        match (fix, stuck.at.clone()) {
            (Fix::Space, None) => self.open(Dialog::CloudFull),
            (Fix::Space, Some(_)) => self.open(Dialog::Settings(Tab::Account)),
            (Fix::Find, _) => self.open(Dialog::Find),
            (Fix::Retry, None) => self.unstick(fix, true),
            (Fix::Retry, at) => self.try_now(at, cx),
            (Fix::Choose, Some(at)) => self.choose_edit(at, &stuck.computers, cx),
            (Fix::Rename, Some(at)) => {
                self.name_problem = None;
                self.open(Dialog::Rename(stuck.clone()));
                self.fill("new-name", &free_beside(&at), false);
            }
            (Fix::Show, Some(at)) => self.show_file(&at, cx),
            (Fix::Choose | Fix::Rename | Fix::Show, None) => {}
        }
    }

    /// Shows a file in the Finder, or its folder if it isn't there yet.
    fn show_file(&mut self, at: &Path, cx: &mut Context<Self>) {
        let Some(there) = at.ancestors().find(|path| path.symlink_metadata().is_ok()) else { return };
        #[cfg(test)]
        self.opened.push(there.into());
        #[cfg(not(test))]
        cx.reveal_path(there);
        cx.notify();
    }

    /// Opens a file in its own app.
    fn open_path(&mut self, at: &Path, cx: &mut Context<Self>) {
        #[cfg(test)]
        self.opened.push(at.into());
        #[cfg(not(test))]
        cx.open_with_system(at);
        cx.notify();
    }

    // ---- Another name ----

    pub fn rename_dialog(&self, stuck: &Stuck, window: &Window, cx: &mut Context<Self>) -> Div {
        let folder = stuck.at.as_deref().and_then(Path::parent).map(folder_name).unwrap_or_default();
        let other = stuck.other.rsplit('/').next().filter(|name| !name.is_empty()).unwrap_or(&stuck.name);
        let below = self.name_problem.clone().unwrap_or("It uploads once it's renamed.".into());
        let body = col().child(labelled("New name", self.text_field("new-name", "Name", window, cx)).child(note(below)));
        let go = button("rename-go", None, "Rename", Style::Solid).on_click(cx.listener(|this, _, _, cx| {
            this.rename_stuck(cx);
            cx.notify();
        }));
        let (title, detail) = (format!("{} needs another name", stuck.name), format!("{folder} already has a file called {other}"));
        self.dialog_frame(480., "pencil", title, detail, body, None, vec![self.cancel(cx), go], cx)
    }

    pub fn rename_stuck(&mut self, cx: &mut Context<Self>) {
        let Some(Dialog::Rename(Stuck { name, at: Some(at), .. })) = self.dialog.clone() else { return };
        let new = self.typed("new-name").to_string();
        if new.is_empty() {
            return;
        }
        let asked = self.dialog.clone();
        let wanted = new.clone();
        let done = move |this: &mut Self, answer, _: &mut Context<Self>| {
            let problem = match answer {
                Ok(()) => None,
                Err(Error::Taken) => Some(format!("There's a file called {new} already.")),
                Err(Error::BadName) => Some("A file can't be called that.".into()),
                Err(error) => {
                    // What can't be done on a disk isn't the server's fault.
                    let why = if error == Error::NotNow { "Its disk doesn't allow it" } else { error.why() };
                    this.toast = Some(Toast::new("triangle-alert", format!("Couldn't rename {name}"), why));
                    None
                }
            };
            if this.dialog == asked {
                this.name_problem = problem.map(SharedString::from);
                if this.name_problem.is_none() {
                    this.close_dialog();
                }
            }
        };
        self.call_daemon(async move |daemon| daemon.rename(&at, wanted).await, done, cx);
    }

    // ---- Two edits ----

    fn choose_edit(&mut self, at: PathBuf, computers: &[SharedString], cx: &mut Context<Self>) {
        let others = computers.iter().map(|computer| Side { computer: Some(computer.clone()), ..Side::default() });
        let sides = std::iter::once(Side::default()).chain(others).collect();
        self.edits = Some(Edits { at: at.clone(), sides });
        self.open(Dialog::Edits);
        let file = at.clone();
        let done = move |this: &mut Self, answer, cx: &mut Context<Self>| match answer {
            Ok(versions) => this.edits_listed(&at, versions, cx),
            Err(error) => {
                if this.chooses_for(&at) {
                    this.close_dialog();
                }
                this.say_failed(format!("Couldn't get both edits of {}", named(&at)), error);
            }
        };
        self.call_daemon(async move |daemon| daemon.edits(&file).await, done, cx);
    }

    /// Whether the dialog is still open for this file.
    fn chooses_for(&self, at: &Path) -> bool {
        self.dialog == Some(Dialog::Edits) && self.edits.as_ref().is_some_and(|edits| edits.at == at)
    }

    fn edits_listed(&mut self, at: &Path, versions: Vec<Version>, cx: &mut Context<Self>) {
        if !self.chooses_for(at) {
            return;
        }
        // Somebody was faster.
        if versions.len() < 2 {
            self.close_dialog();
            return;
        }
        let now = Zoned::now();
        for (i, version) in versions.iter().enumerate() {
            if picture::shows(&folder_name(at), version.size) {
                self.show_side(at.into(), version.number, i == 0, cx);
            }
        }
        let sides: Vec<_> = versions.into_iter().enumerate().map(|(i, version)| Side::new(version, at, i == 0, &now)).collect();
        if let Some(edits) = &mut self.edits {
            // Keeping all of them comes after the sides.
            if self.choice >= edits.sides.len() {
                self.choice = sides.len();
            }
            edits.sides = sides;
        }
    }

    /// Gets the picture of one of the edits.
    fn show_side(&mut self, at: PathBuf, version: i64, here: bool, cx: &mut Context<Self>) {
        let file = at.clone();
        let background = cx.background_executor().clone();
        let call = async move |daemon: std::rc::Rc<crate::daemon::Daemon>| {
            let path = if here { file } else { daemon.open_version(&file, version).await? };
            Ok(background.spawn(async move { picture::look(&path) }).await)
        };
        let done = move |this: &mut Self, answer: Result<_, Error>, _: &mut Context<Self>| {
            // Without one, there's the icon.
            let (Ok(picture), Some(edits)) = (answer, &mut this.edits) else { return };
            let side = edits.sides.iter_mut().find(|side| side.version == version && side.computer.is_none() == here);
            if let Some(side) = side.filter(|_| edits.at == at) {
                side.picture = picture;
            }
        };
        self.call_daemon(call, done, cx);
    }

    /// Opens one of the edits in its own app.
    fn open_side(&mut self, i: usize, cx: &mut Context<Self>) {
        let Some(edits) = &self.edits else { return };
        let (at, Some(side)) = (edits.at.clone(), edits.sides.get(i)) else { return };
        if side.computer.is_none() {
            return self.open_path(&at, cx);
        }
        // It isn't known yet which one it is.
        if side.version == 0 {
            return;
        }
        let (version, place, name) = (side.version, side.place(), named(&at));
        let done = move |this: &mut Self, answer: Result<PathBuf, Error>, cx: &mut Context<Self>| match answer {
            Ok(path) => this.open_path(&path, cx),
            Err(error) => {
                if this.chooses_for(&at) {
                    this.close_dialog();
                }
                this.say_failed(format!("Couldn't open {name} from {place}"), error);
            }
        };
        let file = self.edits.as_ref().map(|edits| edits.at.clone()).unwrap_or_default();
        self.call_daemon(async move |daemon| daemon.open_version(&file, version).await, done, cx);
    }

    /// The other files with two edits that the same choice would do for.
    fn same_for(&self) -> Vec<&Path> {
        let Some(edits) = &self.edits else { return Vec::new() };
        let from = edits.sides.get(self.choice).and_then(|side| side.computer.as_ref());
        let others = self.data.sync.stuck.iter().filter(|s| s.fix == Some(Fix::Choose) && from.is_none_or(|from| s.computers.contains(from)));
        others.filter_map(|s| s.at.as_deref()).filter(|at| *at != edits.at).collect()
    }

    pub fn edits_dialog(&self, cx: &mut Context<Self>) -> Div {
        let Some(edits) = &self.edits else { return div() };
        let name = named(&edits.at);
        let cards: Vec<_> = edits.sides.iter().enumerate().map(|(i, side)| {
            let top = match &side.picture {
                Some(picture) => img(picture.clone()).size_full().object_fit(ObjectFit::Cover).rounded_t(px(9.)).into_any_element(),
                None => self.preview(&name, false, true, (9., 0.)),
            };
            let (glyph, place) = match &side.computer {
                Some(computer) => (computer_icon(computer), computer.clone()),
                None => ("laptop", HERE_FIRST.into()),
            };
            let open = text(NOTE, ACCENT_INK, "Open").id(("open-side", i)).flex_none().cursor_pointer().on_click(cx.listener(move |this, _, _, cx| {
                cx.stop_propagation();
                this.open_side(i, cx);
            }));
            card()
                .flex_1()
                .min_w_0()
                .child(row().h(px(120.)).justify_center().bg(rgb(SUB)).border_b_1().border_color(rgb(LINE)).child(top))
                .child(
                    row().h(px(51.)).px(px(10.)).gap_2()
                        .child(icon(glyph, 16., MUTE))
                        .child(quiet_stack(place, side.detail.clone()).flex_1())
                        .child(open),
                )
        }).collect();
        let choices = edits.choices();
        let label = choices.get(self.choice).or(choices.last()).map(|(_, _, button)| button.clone()).unwrap_or_default();
        let more = match self.same_for().len() {
            0 => None,
            1 => Some("1 more file".to_string()),
            n => Some(format!("{n} more files")),
        };
        let more = more.map(|files| self.tick(0, cx).flex_none().child(format!("Do the same for {files}")));
        let body = col()
            .child(row().flex_none().gap_3().children(cards))
            .child(self.options(choices.into_iter().map(|(title, detail, _)| (title, detail)).collect(), cx))
            .children(more);
        let go = button("keep", None, label, Style::Solid).on_click(cx.listener(|this, _, _, cx| {
            this.settle_edits(cx);
            cx.notify();
        }));
        let places = match edits.sides.len() {
            2 => "two".to_string(),
            n => n.to_string(),
        };
        let title = format!("{name} was changed in {places} places");
        let detail = format!("Choose which one to keep. {} stay in its history.", if edits.sides.len() == 2 { "Both" } else { "All" });
        self.dialog_frame(520., "git-merge", title, detail, body, None, vec![self.cancel(cx), go], cx)
    }

    pub fn settle_edits(&mut self, cx: &mut Context<Self>) {
        let all = self.ticks.first() == Some(&true);
        let others: Vec<PathBuf> = if all { self.same_for().into_iter().map(Path::to_path_buf).collect() } else { Vec::new() };
        let Some(edits) = self.edits.take() else { return };
        self.dialog = None;
        let (choice, name) = (edits.choice(self.choice), named(&edits.at));
        // A whole folder at once has all of them, even those that aren't listed.
        let mut paths = vec![edits.at];
        if !others.is_empty() {
            paths.extend(others);
            let folders = self.news.how.iter().flat_map(|how| &how.folders).map(|folder| &folder.path);
            paths = folders.filter(|folder| paths.iter().any(|at| at.starts_with(folder))).cloned().collect();
        }
        let call = async move |daemon: std::rc::Rc<crate::daemon::Daemon>| {
            let mut settled = Settled::default();
            for path in paths {
                let more = daemon.settle(&path, choice.clone()).await?;
                settled.settled += more.settled;
                settled.left.extend(more.left);
            }
            Ok(settled)
        };
        let done = move |this: &mut Self, answer, _: &mut Context<Self>| match answer {
            Ok(Settled { mut left, .. }) => {
                // Those from other computers weren't meant.
                left.retain(|(_, why)| !all || *why != Why::Which);
                if let Some((title, detail)) = left_over(&left) {
                    this.toast = Some(Toast::new("triangle-alert", title, detail));
                }
            }
            Err(error) => this.say_failed(format!("Couldn't choose for {name}"), error),
        };
        self.call_daemon(call, done, cx);
    }

    // ---- A folder that isn't there ----

    /// Asks where a folder is now.
    pub fn find_folder(&mut self, away: SyncFolder, cx: &mut Context<Self>) {
        let options = PathPromptOptions { files: false, directories: true, multiple: false, prompt: None };
        let paths = cx.prompt_for_paths(options);
        cx.spawn(async move |this, cx| {
            let Ok(Ok(Some(paths))) = paths.await else { return };
            let Some(path) = paths.into_iter().next() else { return };
            _ = this.update(cx, |this, cx| this.folder_found(away, path, cx));
        })
        .detach();
    }

    pub fn folder_found(&mut self, away: SyncFolder, path: PathBuf, cx: &mut Context<Self>) {
        let was = away.location();
        let call = async move |daemon: std::rc::Rc<crate::daemon::Daemon>| {
            let libraries = daemon.libraries().await?;
            match libraries.into_iter().find(|library| library.folder.as_ref() == Some(&was)) {
                Some(library) => daemon.connect_library(&library.id, Some(&path), true).await,
                None => Ok(Err(Problem::NotFound)),
            }
        };
        let failed = format!("Couldn't connect {}", away.name);
        let done = move |this: &mut Self, answer: Result<_, _>, _: &mut Context<Self>| {
            let Err(problem) = answer else { return };
            let why = match problem {
                Problem::NotFound => "Its library isn't in your account any more".into(),
                Problem::CantOpen(path) => format!("Renao isn't allowed to open {}", folder_name(&path)),
                Problem::Overlaps(path, other) if path == other => format!("{} syncs with another library", folder_name(&path)),
                Problem::Overlaps(path, other) => format!("{} and {} are in each other", folder_name(&path), folder_name(&other)),
                Problem::AlreadyHere(path) => format!("It's still in {}", path.display()),
                Problem::NeedsFolder | Problem::Other => "Try again in a moment".into(),
            };
            this.toast = Some(Toast::new("triangle-alert", failed, why));
        };
        self.ask_daemon(format!("Couldn't connect {}", away.name), call, done, cx);
    }
}

/// An icon for a computer that only its name is known of.
fn computer_icon(name: &str) -> &'static str {
    let name = name.to_lowercase();
    let on_a_desk = ["imac", "mac mini", "mac studio", "mac pro", "desktop", "tower", "pc", "workstation"];
    if on_a_desk.iter().any(|kind| name.contains(kind)) { "monitor" } else { "laptop" }
}
