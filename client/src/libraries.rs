//! Which libraries of the account sync here, and where, both in setup and in Settings.

use std::{
    path::{Path, PathBuf},
    rc::Rc,
};

use gpui::{Context, Div, PathPromptOptions, SharedString, Stateful, div, prelude::*, px};

use crate::{
    Renao, Screen, Toast,
    daemon::{
        Daemon, Error, State,
        sync::{Library, Problem},
    },
    data::SyncFolder,
    dialogs::{Dialog, check_box},
    settings::{Tab, group},
    setup::{folder_name, small_note, step_heading},
    sign_in::{inner_card, wide_button},
    ui::*,
};

pub struct Libraries {
    /// Those in the account. Nothing if that isn't known.
    pub list: Option<Vec<Library>>,
    /// What they were asked for, and which folders synced then.
    of: Option<(bool, Vec<PathBuf>)>,
    asking: bool,
    /// Folders that are about to sync, if it has to be said which library each one is.
    pub queue: Vec<PathBuf>,
    /// What was said about the ones before. Without a library, it's a new one.
    answers: Vec<(PathBuf, Option<Library>)>,
    /// The user's own folder.
    pub home: PathBuf,
}

impl Default for Libraries {
    fn default() -> Self {
        let home = std::env::home_dir().unwrap_or_default();
        Self { list: None, of: None, asking: false, queue: Vec::new(), answers: Vec::new(), home }
    }
}

impl Libraries {
    /// Where the daemon makes a folder for a library.
    fn made_in(&self, name: &str) -> PathBuf {
        self.home.join("Renao").join(name.replace('/', "-"))
    }
}

/// A library in the steps after a first sign-in.
pub struct Wanted {
    pub library: Library,
    /// Where it goes, if not in a folder of its own.
    folder: Option<PathBuf>,
    pub on: bool,
}

/// What couldn't be connected, and why.
type Apart = (String, Result<Problem, Error>);

/// Connects libraries and adds new folders, after those that sync already. Returns where the
/// libraries are now, and the first thing that went wrong, with what it was about.
async fn connect_all(
    daemon: &Daemon,
    libraries: Vec<(Library, Option<PathBuf>)>,
    new: Vec<PathBuf>,
    mut known: Vec<PathBuf>,
) -> (Vec<(String, PathBuf)>, Option<Apart>) {
    let (mut connected, mut failed) = (Vec::new(), None);
    for (library, folder) in libraries {
        match daemon.connect_library(&library.id, folder.as_deref(), false).await {
            Ok(Ok(path)) => {
                known.push(path.clone());
                connected.push((library.id, path));
            }
            Ok(Err(problem)) => failed = failed.or(Some((library.name, Ok(problem)))),
            Err(error) => failed = failed.or(Some((library.name, Err(error)))),
        }
    }
    if !new.is_empty() && failed.is_none() {
        let name = folder_name(&new[0]);
        known.extend(new);
        let mut seen = std::collections::HashSet::new();
        known.retain(|path| seen.insert(path.clone()));
        failed = match daemon.set_folders(&known).await {
            Ok(None) => None,
            Ok(Some(path)) => Some((folder_name(&path), Ok(Problem::CantOpen(path)))),
            Err(error) => Some((name, Err(error))),
        };
    }
    (connected, failed)
}

/// Why a library and a folder can't go together.
pub fn why_apart(problem: Problem) -> String {
    match problem {
        Problem::NotFound => "Its library isn't in your account any more".into(),
        Problem::CantOpen(path) => format!("Renao isn't allowed to open {}", folder_name(&path)),
        Problem::Overlaps(path, other) if path == other => format!("{} syncs with another library", folder_name(&path)),
        Problem::Overlaps(path, other) => format!("{} and {} are in each other", folder_name(&path), folder_name(&other)),
        Problem::AlreadyHere(path) => format!("It's still in {}", path.display()),
        Problem::NeedsFolder => "There's something in its folder already".into(),
        Problem::Other => "Try again in a moment".into(),
    }
}

fn pick_folders(cx: &mut Context<Renao>, done: impl FnOnce(&mut Renao, Vec<PathBuf>, &mut Context<Renao>) + 'static) {
    let options = PathPromptOptions { files: false, directories: true, multiple: false, prompt: None };
    let paths = cx.prompt_for_paths(options);
    cx.spawn(async move |this, cx| {
        let Ok(Ok(Some(paths))) = paths.await else { return };
        _ = this.update(cx, |this, cx| {
            done(this, paths, cx);
            cx.notify();
        });
    })
    .detach();
}

// ---- What happens ----

impl Renao {
    fn synced_paths(&self) -> Vec<PathBuf> {
        self.data.settings.folders.iter().map(SyncFolder::location).collect()
    }

    /// Asks which libraries there are, when somebody can choose from them and that may have changed.
    pub fn refresh_libraries(&mut self, cx: &mut Context<Self>) {
        let signed_in = self.sign_in.session.as_ref().is_some_and(|session| matches!(session.state, State::SignedIn(_)));
        let setup = self.screen == Screen::Setup;
        let open = setup || matches!(self.dialog, Some(Dialog::Settings(Tab::Folders) | Dialog::WhichLibrary));
        let of = (open && signed_in && self.sign_in.daemon.is_some()).then(|| (setup, self.synced_paths()));
        if self.libraries.asking || self.libraries.of == of {
            return;
        }
        self.libraries.of = of.clone();
        if of.is_none() {
            return;
        }
        self.libraries.asking = true;
        let done = |this: &mut Self, answer, _: &mut Context<Self>| {
            this.libraries.asking = false;
            // Without an answer, folders are added as if there were none.
            if let Ok(list) = answer {
                this.know_libraries(list);
            }
        };
        self.call_daemon(async move |daemon| daemon.libraries().await, done, cx);
    }

    pub fn know_libraries(&mut self, list: Vec<Library>) {
        for library in &list {
            let listed = self.setup.libraries.iter().any(|wanted| wanted.library.id == library.id);
            if self.screen != Screen::Setup || listed {
                continue;
            }
            self.setup.folders.retain(|folder| Some(folder.location()) != library.folder);
            let (folder, on) = (library.folder.clone(), library.folder.is_some());
            self.setup.libraries.push(Wanted { library: library.clone(), folder, on });
        }
        self.libraries.list = Some(list);
    }

    /// The libraries that don't sync here.
    pub fn elsewhere(&self) -> Vec<Library> {
        self.libraries.list.iter().flatten().filter(|library| library.folder.is_none()).cloned().collect()
    }

    /// Those that a folder could be.
    fn free_libraries(&self) -> Vec<Library> {
        let mut free = match self.screen {
            Screen::Setup => self.setup.libraries.iter().filter(|wanted| !wanted.on).map(|wanted| wanted.library.clone()).collect(),
            _ => self.elsewhere(),
        };
        free.retain(|library| !self.libraries.answers.iter().any(|(_, said)| said.as_ref() == Some(library)));
        free
    }

    /// What the next folder can be: the library with its name first, and a new one last.
    pub fn which_options(&self) -> Vec<(Option<Library>, String, String)> {
        let name = self.libraries.queue.first().map(|path| folder_name(path).to_lowercase());
        let same = |library: &Library| Some(library.name.to_lowercase()) == name;
        let (first, rest): (Vec<_>, Vec<_>) = self.free_libraries().into_iter().partition(same);
        let named = first.into_iter().map(|library| (library, "In your account, with the same name"));
        let libraries = named.chain(rest.into_iter().map(|library| (library, "In your account")));
        let mut options: Vec<_> = libraries.map(|(library, detail)| (Some(library.clone()), library.name, detail.to_string())).collect();
        options.push((None, "A new library".into(), "If it isn't one of these".into()));
        options
    }

    /// Chooses what's likely for the next folder.
    fn guess_library(&mut self) {
        let options = self.which_options();
        self.choice = if options[0].2.ends_with("same name") { 0 } else { options.len() - 1 };
    }

    /// Syncs folders, and asks which libraries they are if they can be one of several.
    pub fn ask_which(&mut self, folders: Vec<PathBuf>, cx: &mut Context<Self>) {
        self.libraries.queue = folders;
        self.libraries.answers.clear();
        self.ask_next(cx);
    }

    fn ask_next(&mut self, cx: &mut Context<Self>) {
        if !self.libraries.queue.is_empty() && !self.free_libraries().is_empty() {
            if self.screen != Screen::Setup {
                self.open(Dialog::WhichLibrary);
            }
            return self.guess_library();
        }
        let new = std::mem::take(&mut self.libraries.queue).into_iter().map(|path| (path, None));
        let mut answers = std::mem::take(&mut self.libraries.answers);
        answers.extend(new);
        if self.screen != Screen::Setup {
            return self.sync_folders(answers, cx);
        }
        for (path, library) in answers {
            match self.setup.libraries.iter_mut().find(|wanted| Some(&wanted.library) == library.as_ref()) {
                Some(wanted) => (wanted.folder, wanted.on) = (Some(path), true),
                None => self.setup.folders.push(SyncFolder::at(&path)),
            }
        }
    }

    /// The library that was chosen for the next folder.
    pub fn which_chosen(&mut self, cx: &mut Context<Self>) {
        let Some((library, ..)) = self.which_options().into_iter().nth(self.choice) else { return };
        if self.libraries.queue.is_empty() {
            return;
        }
        let path = self.libraries.queue.remove(0);
        self.libraries.answers.push((path, library));
        if self.dialog == Some(Dialog::WhichLibrary) {
            self.open(Dialog::Settings(Tab::Folders));
        }
        self.ask_next(cx);
    }

    /// Adds none of the folders.
    pub fn cancel_which(&mut self) {
        self.libraries.queue.clear();
        self.libraries.answers.clear();
        if self.screen != Screen::Setup {
            self.open(Dialog::Settings(Tab::Folders));
        }
    }

    // ---- In Settings ----

    /// Adds folders in Settings.
    pub fn add_sync_folders(&mut self, new: Vec<PathBuf>, cx: &mut Context<Self>) {
        let known = self.synced_paths();
        let new: Vec<_> = new.into_iter().filter(|path| !known.contains(path)).collect();
        if !new.is_empty() {
            self.ask_which(new, cx);
        }
    }

    fn sync_folders(&mut self, answers: Vec<(PathBuf, Option<Library>)>, cx: &mut Context<Self>) {
        let (mut libraries, mut new, known) = (Vec::new(), Vec::new(), self.synced_paths());
        for (path, library) in answers {
            match library {
                Some(library) => libraries.push((library, Some(path))),
                None => new.push(path),
            }
        }
        if libraries.is_empty() {
            return self.change_folders([known, new].concat(), cx);
        }
        self.connect_libraries(libraries, new, cx);
    }

    fn connect_libraries(&mut self, libraries: Vec<(Library, Option<PathBuf>)>, new: Vec<PathBuf>, cx: &mut Context<Self>) {
        let known = self.synced_paths();
        let call = async move |daemon: Rc<Daemon>| Ok(connect_all(&daemon, libraries, new, known).await.1);
        let done = |this: &mut Self, answer: Result<Option<Apart>, Error>, _: &mut Context<Self>| {
            if let Ok(Some((name, why))) = answer {
                this.say_apart(&name, why);
            }
        };
        self.call_daemon(call, done, cx);
    }

    pub fn say_apart(&mut self, name: &str, why: Result<Problem, Error>) {
        let why = why.map_or_else(|error| error.why().to_string(), why_apart);
        self.toast = Some(Toast::new("triangle-alert", format!("Couldn't connect {name}"), why));
    }

    /// Syncs a library into a folder of its own.
    pub fn sync_here(&mut self, library: &Library, cx: &mut Context<Self>) {
        self.connect_libraries(vec![(library.clone(), None)], Vec::new(), cx);
    }

    /// Syncs another folder in the place of one.
    pub fn change_folder(&mut self, at: usize, to: PathBuf, cx: &mut Context<Self>) {
        let mut paths = self.synced_paths();
        let Some(was) = paths.get(at).cloned().filter(|was| *was != to) else { return };
        if let Some(away) = self.data.sync.away.iter().find(|folder| folder.location() == was).cloned() {
            return self.folder_found(away, to, cx);
        }
        paths.remove(at);
        let name = folder_name(&was);
        let call = async move |daemon: Rc<Daemon>| {
            if let Some(other) = paths.iter().find(|path| path.starts_with(&to) || to.starts_with(path)) {
                return Ok(Some(Problem::Overlaps(to, other.clone())));
            }
            if !daemon.can_open(&to).await? {
                return Ok(Some(Problem::CantOpen(to)));
            }
            // Connecting needs the server, so it has to be there before anything changes.
            let library = daemon.libraries().await?.into_iter().find(|library| library.folder.as_ref() == Some(&was));
            if library.is_none() {
                paths.insert(at, to.clone());
            }
            if let Some(path) = daemon.set_folders(&paths).await? {
                return Ok(Some(Problem::CantOpen(path)));
            }
            let Some(library) = library else { return Ok(None) };
            let moved = daemon.connect_library(&library.id, Some(&to), false).await;
            if let Ok(Ok(_)) = moved {
                return Ok(None);
            }
            // Back to where it was.
            _ = daemon.connect_library(&library.id, Some(&was), false).await;
            Ok(moved?.err())
        };
        let done = move |this: &mut Self, answer: Result<Option<Problem>, Error>, _: &mut Context<Self>| match answer {
            Ok(None) => {}
            Ok(Some(problem)) => this.say_apart(&name, Ok(problem)),
            Err(error) => this.say_apart(&name, Err(error)),
        };
        self.call_daemon(call, done, cx);
    }

    // ---- In setup ----

    pub fn tick_library(&mut self, i: usize) {
        if let Some(wanted) = self.setup.libraries.get_mut(i) {
            wanted.on ^= true;
        }
    }

    /// Chooses the folder that a library goes in.
    pub fn place_library(&mut self, i: usize, folder: PathBuf) {
        if self.is_wanted(&folder) {
            return;
        }
        if let Some(wanted) = self.setup.libraries.get_mut(i) {
            wanted.folder = Some(folder);
        }
    }

    /// Whether there's something to start with.
    pub fn chose_something(&self) -> bool {
        !self.setup.folders.is_empty() || self.setup.libraries.iter().any(|wanted| wanted.on)
    }

    /// Whether a library goes in this folder already.
    pub fn is_wanted(&self, path: &Path) -> bool {
        self.setup.libraries.iter().any(|wanted| wanted.on && wanted.folder.as_deref() == Some(path))
    }

    /// Connects what was ticked, and syncs the new folders.
    pub fn start_with_libraries(&mut self, daemon: Rc<Daemon>, cx: &mut Context<Self>) {
        use crate::setup::Problem as Said;
        let chosen = self.setup.libraries.iter().filter(|wanted| wanted.on);
        // Those that were connected before something went wrong are done.
        let (here, to_do): (Vec<_>, Vec<_>) = chosen.partition(|wanted| wanted.folder.is_some() && wanted.folder == wanted.library.folder);
        let mut here: Vec<_> = here.into_iter().filter_map(|wanted| wanted.folder.clone()).collect();
        let to_do = to_do.into_iter().map(|wanted| (wanted.library.clone(), wanted.folder.clone())).collect();
        // Those that sync already stay in the list all the time, or they'd start anew.
        let mut known = self.synced_paths();
        known.extend(self.setup.libraries.iter().filter_map(|wanted| wanted.library.folder.clone()));
        let (stay, new): (Vec<_>, Vec<_>) = self.setup.folders.iter().map(SyncFolder::location).partition(|path| known.contains(path));
        here.extend(stay);
        let leave = known.iter().any(|path| !here.contains(path));
        self.setup.problem = None;
        self.setup.busy = Some(cx.spawn(async move |this, cx| {
            // First, because a library can't be in two places.
            let left = if leave { daemon.set_folders(&here).await } else { Ok(None) };
            if !matches!(left, Ok(None)) {
                _ = this.update(cx, |this, cx| {
                    this.setup_failed(Said::NotSaved);
                    cx.notify();
                });
                return;
            }
            let stay = here.clone();
            let (connected, failed) = connect_all(&daemon, to_do, new, here).await;
            _ = this.update(cx, |this, cx| {
                for wanted in &mut this.setup.libraries {
                    wanted.library.folder.take_if(|folder| leave && !stay.contains(folder));
                }
                for (id, path) in connected {
                    if let Some(wanted) = this.setup.libraries.iter_mut().find(|wanted| wanted.library.id == id) {
                        (wanted.folder, wanted.library.folder) = (Some(path.clone()), Some(path));
                    }
                }
                match failed {
                    None => {
                        this.setup.busy = None;
                        this.enter_app();
                    }
                    Some((_, Ok(Problem::CantOpen(path)))) => this.setup_failed(Said::CantOpen(folder_name(&path))),
                    Some(_) => this.setup_failed(Said::NotSaved),
                }
                cx.notify();
            });
        }));
    }
}

// ---- How it looks ----

impl Renao {
    /// The libraries to tick, in setup.
    pub fn libraries_to_sync(&self, cx: &mut Context<Self>) -> Div {
        let line = |id: (&'static str, usize), on: bool, title: SharedString, detail: String| {
            row()
                .id(id)
                .h(px(51.))
                .flex_none()
                .px(px(14.))
                .gap_3()
                .cursor_pointer()
                .hover(|s| s.bg(rgb(SUB)))
                .child(check_box(on))
                .child(
                    col()
                        .flex_1()
                        .min_w_0()
                        .child(name(title).line_height(px(18.)))
                        .child(small_note(detail).truncate()),
                )
        };
        let mut rows: Vec<Stateful<Div>> = Vec::new();
        for (i, wanted) in self.setup.libraries.iter().enumerate() {
            let Library { name, .. } = &wanted.library;
            let detail = if wanted.on {
                wanted.folder.clone().unwrap_or_else(|| self.libraries.made_in(name)).display().to_string()
            } else {
                format!("Not on {}", if crate::MAC { "this computer" } else { crate::sync::HERE })
            };
            let change = wanted.on.then(|| {
                small_note("Change").id(("change-library", i)).flex_none().cursor_pointer().on_click(cx.listener(move |_, _, _, cx| {
                    cx.stop_propagation();
                    pick_folders(cx, move |this, paths, _| {
                        if let Some(path) = paths.into_iter().next() {
                            this.place_library(i, path);
                        }
                    });
                }))
            });
            rows.push(line(("library", i), wanted.on, name.clone().into(), detail).children(change).on_click(Self::on(cx, move |this| this.tick_library(i))));
        }
        for (i, folder) in self.setup.folders.iter().enumerate() {
            let remove = Self::on(cx, move |this| _ = this.setup.folders.remove(i));
            rows.push(line(("new-folder", i), true, folder.name.clone(), folder.path.to_string()).on_click(remove));
        }
        let rows = rows.into_iter().enumerate().map(|(i, row)| row.when(i > 0, |d| d.h(px(52.)).border_t_1().border_color(rgb(LINE))));
        // Three fit in the smallest window.
        let rows = col().id("libraries").max_h(px(155.)).overflow_y_scroll().children(rows);
        card().child(rows).child(self.add_folder_row("Add another folder, or drop one here", cx))
    }

    fn which_note(&self) -> Div {
        let note = "Files that are only on one side are copied to the other. If a file differs, you choose which one to keep.";
        div().text_size(px(NOTE)).text_color(rgb(MUTE)).line_height(px(17.)).child(note)
    }

    fn which_list(&self, cx: &mut Context<Self>) -> Div {
        self.options(self.which_options().into_iter().map(|(_, title, detail)| (title, detail)).collect(), cx)
    }

    fn next_folder(&self) -> String {
        self.libraries.queue.first().map(|path| path.display().to_string()).unwrap_or_default()
    }

    /// Asks in setup which library a folder is.
    pub fn which_in_setup(&self, cx: &mut Context<Self>) -> Div {
        let cancel = wide_button("skip", "Cancel", Style::Outline).on_click(Self::on(cx, Self::cancel_which));
        let add = wide_button("continue", "Add folder", Style::Solid).on_click(cx.listener(|this, _, _, cx| {
            this.which_chosen(cx);
            cx.notify();
        }));
        // All of them may not fit.
        let list = div().id("which-library").max_h(px(217.)).overflow_y_scroll().child(self.which_list(cx));
        inner_card()
            .child(step_heading("2 of 2", "Which library is this?", self.next_folder()))
            .child(list)
            .child(self.which_note())
            .child(row().gap_2().child(cancel.flex_1()).child(add.flex_1()))
    }

    /// The same in Settings.
    pub fn which_dialog(&self, cx: &mut Context<Self>) -> Div {
        let body = col().child(self.which_list(cx)).child(self.which_note());
        let cancel = button("cancel", None, "Cancel", Style::Outline).on_click(Self::on(cx, Self::cancel_which));
        let go = button("sync-folder", None, "Sync folder", Style::Solid).on_click(cx.listener(|this, _, _, cx| {
            this.which_chosen(cx);
            cx.notify();
        }));
        self.dialog_frame(480., "folder-plus", "Which library is this?", self.next_folder(), body, None, vec![cancel, go], cx)
    }

    /// The folders that sync, in Settings, and the libraries that don't.
    pub fn folder_groups(&self, add: impl IntoElement, cx: &mut Context<Self>) -> Vec<Div> {
        let folders = self.data.settings.folders.iter().enumerate().map(|(i, folder)| {
            let away = self.data.sync.away.iter().any(|away| away.path == folder.path);
            let change = button(("change-folder", i), None, "Change", Style::Outline).on_click(cx.listener(move |_, _, _, cx| {
                pick_folders(cx, move |this, paths, cx| {
                    if let Some(path) = paths.into_iter().next() {
                        this.change_folder(i, path, cx);
                    }
                });
            }));
            card_row(i, 52.)
                .gap_3()
                .child(stack(folder.name.clone(), folder.path.clone()).flex_1().min_w_0())
                .children(away.then(|| status("hard-drive", MUTE, "Not connected").flex_none()))
                .child(change)
        });
        let folders: Vec<_> = folders.collect();
        let elsewhere = self.elsewhere().into_iter().enumerate().map(|(i, library)| {
            let detail = format!("Goes in {}", self.libraries.made_in(&library.name).display());
            let title = library.name.clone();
            let here = button(("sync-here", i), None, "Sync here", Style::Outline).on_click(cx.listener(move |this, _, _, cx| {
                this.sync_here(&library, cx);
                cx.notify();
            }));
            card_row(i, 52.).gap_3().child(stack(title, detail).flex_1().min_w_0()).child(here)
        });
        let elsewhere: Vec<_> = elsewhere.collect();
        let mut groups = vec![group("Folders to sync", card().children(folders).child(add))];
        if !elsewhere.is_empty() {
            groups.push(group("In your account, not on this computer", card().children(elsewhere)));
        }
        groups
    }

    pub fn pick_new_folder(cx: &mut Context<Self>) {
        pick_folders(cx, |this, paths, cx| if this.screen == Screen::Setup { this.add_folders(paths, cx) } else { this.add_sync_folders(paths, cx) });
    }
}
