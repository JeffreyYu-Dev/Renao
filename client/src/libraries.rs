//! Which libraries of the account sync here, and where, both in setup and in Settings.

use std::{
    collections::HashMap,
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
    sign_in::{inner_card, message, wide_button},
    ui::*,
};

pub struct Libraries {
    /// Those in the account. Nothing if that isn't known.
    pub list: Option<Vec<Library>>,
    /// What they were asked for, and which folders synced then.
    of: Option<(bool, Vec<PathBuf>)>,
    pub asking: bool,
    /// Whether that didn't work.
    pub failed: bool,
    /// Why libraries don't sync, by their id.
    pub apart: HashMap<String, Why>,
    /// Folders that should be somewhere else, with where, and why they aren't.
    pub unmoved: HashMap<PathBuf, (PathBuf, Why)>,
    /// Folders that are about to sync, if it has to be said which library each one is.
    pub queue: Vec<PathBuf>,
    /// They were chosen in Settings, so that's where it goes on.
    from_settings: bool,
    /// What was said about the ones before. Without a library, it's a new one.
    answers: Vec<(PathBuf, Option<Library>)>,
    /// The user's own folder.
    pub home: PathBuf,
}

impl Default for Libraries {
    fn default() -> Self {
        let home = std::env::home_dir().unwrap_or_default();
        Self {
            list: None,
            of: None,
            asking: false,
            failed: false,
            apart: HashMap::new(),
            unmoved: HashMap::new(),
            queue: Vec::new(),
            from_settings: false,
            answers: Vec::new(),
            home,
        }
    }
}

impl Libraries {
    /// Where the daemon makes a folder for a library.
    pub fn made_in(&self, name: &str) -> PathBuf {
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

/// Why something couldn't be connected.
pub type Why = Result<Problem, Error>;

/// What couldn't be connected, and why.
type Apart = (String, Why);

/// The same below the library or the folder that it's about.
pub fn reason(why: &Why) -> String {
    match why {
        Ok(Problem::NeedsFolder) => "Its folder has files in it already".into(),
        Ok(Problem::CantOpen(_)) => "Renao isn't allowed to open it".into(),
        Ok(Problem::Overlaps(path, other)) if path == other => "Another library is in that folder".into(),
        Ok(Problem::Overlaps(path, other)) if path.starts_with(other) => format!("It's inside {}", folder_name(other)),
        Ok(Problem::Overlaps(_, other)) => format!("{} is inside it", folder_name(other)),
        Ok(Problem::AlreadyHere(path)) => format!("It syncs in {} already", folder_name(path)),
        Ok(Problem::NotFound) => "It isn't in your account any more".into(),
        Err(Error::NotNow) => "Can't reach the server".into(),
        Ok(Problem::Other) | Err(_) => "That didn't work. Try again".into(),
    }
}

/// Why a folder that was chosen for one that isn't there can't be it.
pub fn couldnt_use((chosen, why): &(PathBuf, Why)) -> String {
    format!("Couldn't use {}. {}", folder_name(chosen), reason(why))
}

/// What went wrong, with a warning before it.
pub fn warning(size: f32, content: impl Into<SharedString>) -> Div {
    row().min_w_0().gap(px(6.)).child(icon("triangle-alert", 12., WARN)).child(text(size, MUTE, content).min_w_0())
}

/// Takes the place of a row's detail.
pub fn warned(title: impl Into<SharedString>, content: impl Into<SharedString>) -> Div {
    col().flex_1().min_w_0().child(name(title).line_height(px(18.))).child(warning(NOTE, content).line_height(px(16.)))
}

/// What came of connecting several.
#[derive(Default)]
struct Connected {
    /// Where the libraries are now, by their id.
    here: Vec<(String, PathBuf)>,
    /// The others, by their id and name.
    apart: Vec<(String, Apart)>,
    /// The first new folder that can't sync.
    new: Option<Apart>,
}

/// Connects libraries and adds new folders, after those that sync already.
async fn connect_all(
    daemon: &Daemon,
    libraries: Vec<(Library, Option<PathBuf>)>,
    new: Vec<PathBuf>,
    mut known: Vec<PathBuf>,
) -> Connected {
    let mut done = Connected::default();
    for (library, folder) in libraries {
        match daemon.connect_library(&library.id, folder.as_deref(), false).await {
            Ok(Ok(path)) => {
                known.push(path.clone());
                done.here.push((library.id, path));
            }
            Ok(Err(problem)) => done.apart.push((library.id, (library.name, Ok(problem)))),
            Err(error) => done.apart.push((library.id, (library.name, Err(error)))),
        }
    }
    let Some(name) = new.first().map(|path| folder_name(path)) else { return done };
    // A library may have been connected without an answer. The list would leave it out.
    if let Some(error) = done.apart.iter().find_map(|(_, (_, why))| why.as_ref().err()) {
        done.new = Some((name, Err(*error)));
        return done;
    }
    known.extend(new);
    let mut seen = std::collections::HashSet::new();
    known.retain(|path| seen.insert(path.clone()));
    done.new = match daemon.set_folders(&known).await {
        Ok(None) => None,
        Ok(Some(path)) => Some((folder_name(&path), Ok(Problem::CantOpen(path)))),
        Err(error) => Some((name, Err(error))),
    };
    done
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

pub fn pick_folders(cx: &mut Context<Renao>, done: impl FnOnce(&mut Renao, Vec<PathBuf>, &mut Context<Renao>) + 'static) {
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
        let open = setup || self.screen == Screen::AllFiles || matches!(self.dialog, Some(Dialog::Settings(Tab::Folders) | Dialog::WhichLibrary));
        let of = (open && signed_in && self.sign_in.daemon.is_some()).then(|| (setup, self.synced_paths()));
        if self.libraries.asking || self.libraries.of == of {
            return;
        }
        self.libraries.of = of.clone();
        if of.is_none() {
            // Nobody sees it now, and it may be different the next time.
            self.libraries.apart.clear();
            self.libraries.unmoved.retain(|was, _| self.data.sync.away.iter().any(|away| away.location() == *was));
            return;
        }
        self.libraries.asking = true;
        let done = |this: &mut Self, answer, _: &mut Context<Self>| {
            this.libraries.asking = false;
            match answer {
                Ok(list) => this.know_libraries(list),
                Err(_) => this.libraries.failed = true,
            }
        };
        self.call_daemon(async move |daemon| daemon.libraries().await, done, cx);
    }

    /// Asks for them once more. It happens when the window is drawn.
    pub fn load_libraries_again(&mut self) {
        (self.libraries.of, self.libraries.failed) = (None, false);
    }

    /// Whether folders can be added. Without the list, one could get a second library.
    pub fn libraries_known(&self) -> bool {
        self.libraries.list.is_some() || !(self.libraries.asking || self.libraries.failed)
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
        (self.libraries.list, self.libraries.failed) = (Some(list), false);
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
            self.close_which();
        }
        self.ask_next(cx);
    }

    /// Adds none of the folders.
    pub fn cancel_which(&mut self) {
        self.libraries.queue.clear();
        self.libraries.answers.clear();
        if self.screen != Screen::Setup {
            self.close_which();
        }
    }

    /// Back to where the folders were chosen.
    fn close_which(&mut self) {
        match self.libraries.from_settings {
            true => self.open(Dialog::Settings(Tab::Folders)),
            false => self.dialog = None,
        }
    }

    // ---- In Settings and on All files ----

    /// Adds folders that sync.
    pub fn add_sync_folders(&mut self, new: Vec<PathBuf>, cx: &mut Context<Self>) {
        let known = self.synced_paths();
        let new: Vec<_> = new.into_iter().filter(|path| !known.contains(path)).collect();
        if !new.is_empty() && self.libraries_known() {
            self.libraries.from_settings = self.shows_folders();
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
        libraries.iter().for_each(|(library, _)| _ = self.libraries.apart.remove(&library.id));
        let call = async move |daemon: Rc<Daemon>| Ok(connect_all(&daemon, libraries, new, known).await);
        let done = |this: &mut Self, answer: Result<Connected, Error>, _: &mut Context<Self>| {
            let Ok(Connected { apart, new, .. }) = answer else { return };
            for (id, (name, why)) in apart {
                this.library_apart(id, &name, why);
            }
            if let Some((name, why)) = new {
                this.say_apart(&name, why);
            }
        };
        self.call_daemon(call, done, cx);
    }

    fn shows_folders(&self) -> bool {
        self.dialog == Some(Dialog::Settings(Tab::Folders))
    }

    /// Says why a library doesn't sync: below it, if it can be seen.
    fn library_apart(&mut self, id: String, name: &str, why: Why) {
        if self.shows_folders() || self.screen == Screen::AllFiles && self.dialog.is_none() {
            self.libraries.apart.insert(id, why);
        } else {
            self.say_apart(name, why);
        }
    }

    pub fn say_apart(&mut self, name: &str, why: Why) {
        let why = why.map_or_else(|error| error.why().to_string(), why_apart);
        self.toast = Some(Toast::new("triangle-alert", format!("Couldn't connect {name}"), why));
    }

    /// Syncs a library into a folder of its own.
    pub fn sync_here(&mut self, library: &Library, cx: &mut Context<Self>) {
        self.connect_libraries(vec![(library.clone(), None)], Vec::new(), cx);
    }

    /// Syncs a library with this folder.
    pub fn sync_in(&mut self, library: Library, folder: PathBuf, cx: &mut Context<Self>) {
        self.connect_libraries(vec![(library, Some(folder))], Vec::new(), cx);
    }

    /// Syncs another folder in the place of one.
    pub fn change_folder(&mut self, at: usize, to: PathBuf, cx: &mut Context<Self>) {
        let mut paths = self.synced_paths();
        let Some(was) = paths.get(at).cloned().filter(|was| *was != to) else { return };
        if let Some(away) = self.data.sync.away.iter().find(|folder| folder.location() == was).cloned() {
            return self.folder_found(away, to, cx);
        }
        paths.remove(at);
        self.libraries.unmoved.remove(&was);
        let (name, from, wanted) = (folder_name(&was), was.clone(), to.clone());
        let call = async move |daemon: Rc<Daemon>| {
            if let Some(other) = paths.iter().find(|path| path.starts_with(&to) || to.starts_with(path)) {
                return Ok(Some((Ok(Problem::Overlaps(to, other.clone())), None)));
            }
            if !daemon.can_open(&to).await? {
                return Ok(Some((Ok(Problem::CantOpen(to)), None)));
            }
            // Connecting needs the server, so it has to be there before anything changes.
            let library = daemon.libraries().await?.into_iter().find(|library| library.folder.as_ref() == Some(&was));
            if library.is_none() {
                paths.insert(at, to.clone());
            }
            if let Some(path) = daemon.set_folders(&paths).await? {
                return Ok(Some((Ok(Problem::CantOpen(path)), None)));
            }
            let Some(library) = library else { return Ok(None) };
            let why = match daemon.connect_library(&library.id, Some(&to), false).await {
                Ok(Ok(_)) => return Ok(None),
                Ok(Err(problem)) => Ok(problem),
                Err(error) => Err(error),
            };
            // Back to where it was.
            let back = daemon.connect_library(&library.id, Some(&was), false).await;
            let nowhere = (!matches!(back, Ok(Ok(_)))).then_some(library.id);
            Ok(Some((why, nowhere)))
        };
        let done = move |this: &mut Self, answer: Result<Option<(Why, Option<String>)>, Error>, _: &mut Context<Self>| {
            let (why, nowhere) = match answer {
                Ok(None) => return,
                Ok(Some((why, nowhere))) => (why, nowhere),
                Err(error) => (Err(error), None),
            };
            match nowhere {
                // It's in the other list then.
                Some(id) => {
                    // The daemon can't say so without the server.
                    let list = this.libraries.list.iter_mut().flatten();
                    list.filter(|library| library.id == id).for_each(|library| library.folder = None);
                    this.library_apart(id, &name, why);
                }
                None if this.shows_folders() => _ = this.libraries.unmoved.insert(from, (wanted, why)),
                None => this.say_apart(&name, why),
            }
        };
        self.call_daemon(call, done, cx);
    }

    // ---- In setup ----

    pub fn tick_library(&mut self, i: usize) {
        if let Some(wanted) = self.setup.libraries.get_mut(i) {
            wanted.on ^= true;
            self.libraries.apart.remove(&wanted.library.id);
        }
    }

    /// Chooses the folder that a library goes in.
    pub fn place_library(&mut self, i: usize, folder: PathBuf) {
        if self.is_wanted(&folder) {
            return;
        }
        if let Some(wanted) = self.setup.libraries.get_mut(i) {
            wanted.folder = Some(folder);
            self.libraries.apart.remove(&wanted.library.id);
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
        self.libraries.apart.clear();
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
            let done = connect_all(&daemon, to_do, new, here).await;
            _ = this.update(cx, |this, cx| {
                for wanted in &mut this.setup.libraries {
                    wanted.library.folder.take_if(|folder| leave && !stay.contains(folder));
                }
                for (id, path) in done.here {
                    if let Some(wanted) = this.setup.libraries.iter_mut().find(|wanted| wanted.library.id == id) {
                        (wanted.folder, wanted.library.folder) = (Some(path.clone()), Some(path));
                    }
                }
                this.setup.busy = None;
                this.libraries.apart = done.apart.into_iter().map(|(id, (_, why))| (id, why)).collect();
                match done.new {
                    None if this.libraries.apart.is_empty() => this.enter_app(),
                    // It's said below each library.
                    None => {}
                    Some((_, Ok(Problem::CantOpen(path)))) => this.setup_failed(Said::CantOpen(folder_name(&path))),
                    Some(_) if this.libraries.apart.is_empty() => this.setup_failed(Said::NotSaved),
                    Some(_) => {}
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
        let line = |id: (&'static str, usize), on: bool, title: SharedString, detail: Div| {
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
                        .child(detail),
                )
        };
        let mut rows: Vec<Stateful<Div>> = Vec::new();
        for (i, wanted) in self.setup.libraries.iter().enumerate() {
            let Library { name, .. } = &wanted.library;
            let detail = match self.libraries.apart.get(&wanted.library.id) {
                Some(why) => warning(NOTE, reason(why)).line_height(px(17.)),
                None if wanted.on => {
                    small_note(wanted.folder.clone().unwrap_or_else(|| self.libraries.made_in(name)).display().to_string()).truncate()
                }
                None => small_note(format!("Not on {}", if crate::MAC { "this computer" } else { crate::sync::HERE })).truncate(),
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
            rows.push(line(("new-folder", i), true, folder.name.clone(), small_note(folder.path.to_string()).truncate()).on_click(remove));
        }
        let rows = rows.into_iter().enumerate().map(|(i, row)| row.when(i > 0, |d| d.h(px(52.)).border_t_1().border_color(rgb(LINE))));
        // Three fit in the smallest window.
        let rows = col().id("libraries").max_h(px(155.)).overflow_y_scroll().children(rows);
        card().child(rows).child(self.add_folder_row("Add another folder, or drop one here", cx))
    }

    /// What's there in setup while the libraries aren't known.
    pub fn no_libraries_yet(&self) -> Div {
        if self.libraries.failed {
            return message(icon("triangle-alert", 16., WARN), "Can't load your libraries", "Check your internet connection.");
        }
        let looking = col().h(px(97.)).items_center().justify_center().rounded(px(10.)).border_1().border_color(rgb(LINE)).bg(rgb(SUB));
        looking.child(small_note("Looking for your libraries"))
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
            let about = match self.libraries.unmoved.get(&folder.location()) {
                Some(tried) if away => warned(folder.name.clone(), couldnt_use(tried)),
                Some((to, why)) => warned(folder.name.clone(), format!("Couldn't move to {}. {}", folder_name(to), reason(why))),
                None => stack(folder.name.clone(), folder.path.clone()).flex_1().min_w_0(),
            };
            card_row(i, 52.)
                .gap_3()
                .child(about)
                .children(away.then(|| status("hard-drive", MUTE, "Not connected").flex_none()))
                .child(change)
        });
        let folders: Vec<_> = folders.collect();
        let elsewhere = self.elsewhere().into_iter().enumerate().map(|(i, library)| {
            let (title, own) = (library.name.clone(), self.libraries.made_in(&library.name));
            let why = self.libraries.apart.get(&library.id);
            let about = match why {
                Some(why @ Ok(Problem::NeedsFolder)) => warned(title, format!("{}: {}", reason(why), own.display())),
                Some(why) => warned(title, reason(why)),
                None => stack(title, format!("Goes in {}", own.display())).flex_1().min_w_0(),
            };
            // Another folder can help, unless it's about the library or the server.
            let button = if matches!(why, None | Some(Ok(Problem::NotFound | Problem::Other) | Err(_))) {
                button(("sync-here", i), None, "Sync here", Style::Outline).on_click(cx.listener(move |this, _, _, cx| {
                    this.sync_here(&library, cx);
                    cx.notify();
                }))
            } else {
                button(("choose-folder", i), None, "Choose a folder", Style::Outline).on_click(cx.listener(move |_, _, _, cx| {
                    let library = library.clone();
                    pick_folders(cx, |this, paths, cx| {
                        if let Some(path) = paths.into_iter().next() {
                            this.sync_in(library, path, cx);
                        }
                    });
                }))
            };
            card_row(i, 52.).gap_3().child(about).child(button)
        });
        let elsewhere: Vec<_> = elsewhere.collect();
        let mut groups = vec![group("Folders to sync", card().children(folders).child(add))];
        if self.libraries.failed && self.libraries.list.is_none() {
            let again = button("load-again", None, "Try again", Style::Outline).on_click(Self::on(cx, Self::load_libraries_again));
            let failed = warned("Can't load your libraries", "You can add folders once they've loaded");
            groups.push(group("In your account, not on this computer", card().child(card_row(0, 52.).gap_3().child(failed).child(again))));
        } else if !elsewhere.is_empty() {
            groups.push(group("In your account, not on this computer", card().children(elsewhere)));
        }
        groups
    }

    pub fn pick_new_folder(cx: &mut Context<Self>) {
        pick_folders(cx, |this, paths, cx| if this.screen == Screen::Setup { this.add_folders(paths, cx) } else { this.add_sync_folders(paths, cx) });
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn says_why_a_library_doesnt_sync() {
        let overlaps = |path: &str, other: &str| Ok(Problem::Overlaps(path.into(), other.into()));
        for (why, words) in [
            (Ok(Problem::NeedsFolder), "Its folder has files in it already"),
            (Ok(Problem::CantOpen("/a/Drawings".into())), "Renao isn't allowed to open it"),
            (overlaps("/a/Projects/Drawings", "/a/Projects"), "It's inside Projects"),
            (overlaps("/a", "/a/Projects"), "Projects is inside it"),
            (overlaps("/a/Projects", "/a/Projects"), "Another library is in that folder"),
            (Ok(Problem::AlreadyHere("/a/Documents".into())), "It syncs in Documents already"),
            (Ok(Problem::NotFound), "It isn't in your account any more"),
            (Err(Error::NotNow), "Can't reach the server"),
            (Ok(Problem::Other), "That didn't work. Try again"),
            (Err(Error::Failed), "That didn't work. Try again"),
        ] {
            assert_eq!(reason(&why), words);
        }
    }
}
