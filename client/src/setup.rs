//! The steps after somebody's first sign-in on a computer. Each can be skipped.

use std::{
    path::{Path, PathBuf},
    sync::Arc,
};

use gpui::{Context, Div, DragMoveEvent, ExternalPaths, FontWeight, Image, PathPromptOptions, Stateful, Task, Window, div, img, prelude::*, px};

use crate::{
    MAC, Renao, Screen,
    daemon::{Error, State, User},
    data::SyncFolder,
    libraries::Wanted,
    picture,
    screens::note,
    sign_in::{card_on_dots, inner_card, message, wide_button},
    ui::*,
};

/// The server takes no longer names.
const LONGEST_NAME: usize = 100;

#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub enum Step {
    #[default]
    You,
    Folders,
}

/// What happens to the user's picture.
#[derive(Default)]
enum Picture {
    #[default]
    Kept,
    Removed,
    /// As PNG, and to draw.
    New(Vec<u8>, Arc<Image>),
}

#[derive(Clone, Debug, PartialEq)]
pub enum Problem {
    BadPicture,
    CantOpen(String),
    NotSaved,
}

#[derive(Default)]
pub struct Setup {
    pub step: Step,
    picture: Picture,
    /// New ones, or all if the account has no libraries.
    pub folders: Vec<SyncFolder>,
    pub libraries: Vec<Wanted>,
    pub problem: Option<Problem>,
    /// Names the folder that's held over the window.
    pub over: Option<String>,
    /// What it's busy with. A new task takes its place, and stops it.
    pub busy: Option<Task<()>>,
}

impl Setup {
    fn paths(&self) -> Vec<PathBuf> {
        self.folders.iter().map(SyncFolder::location).collect()
    }
}

// ---- What happens ----

impl Renao {
    pub fn start_setup(&mut self) {
        let known = self.sign_in.folders.as_ref().map_or(&[][..], |folders| &folders.paths);
        let folders = known.iter().map(|path| SyncFolder::at(path)).collect();
        self.setup = Setup { folders, ..Setup::default() };
        let name = self.signed_in_user().map_or_else(String::new, |user| user.name.clone());
        self.fill("your-name", &name, false);
        if !name.is_empty() {
            self.focus_next = None;
        }
        self.go(Screen::Setup);
        self.back.clear();
    }

    /// Whoever the daemon says is signed in.
    fn signed_in_user(&self) -> Option<&User> {
        match &self.sign_in.session.as_ref()?.state {
            State::SignedIn(user) => Some(user),
            _ => None,
        }
    }

    fn go_to_step(&mut self, step: Step) {
        self.setup.step = step;
        self.libraries.queue.clear();
        self.setup.problem = None;
        self.setup.busy = None;
    }

    /// Saves what changed about the user, then goes on.
    pub fn save_profile(&mut self, cx: &mut Context<Self>) {
        let name: String = self.typed("your-name").chars().take(LONGEST_NAME).collect();
        if name.is_empty() || self.setup.busy.is_some() {
            return;
        }
        let Some(daemon) = self.sign_in.daemon.clone() else {
            self.show_profile(&name);
            return self.go_to_step(Step::Folders);
        };
        let new_name = self.signed_in_user().is_none_or(|user| user.name != name).then(|| name.clone());
        let new_picture = match &self.setup.picture {
            Picture::Kept => None,
            Picture::Removed => Some(None),
            Picture::New(png, _) => Some(Some(png.clone())),
        };
        self.setup.problem = None;
        self.setup.busy = Some(cx.spawn(async move |this, cx| {
            let saved = async {
                if let Some(name) = new_name {
                    daemon.set_name(name).await?;
                }
                if let Some(picture) = new_picture {
                    daemon.set_picture(picture).await?;
                }
                Ok::<_, Error>(())
            };
            let saved = saved.await;
            _ = this.update(cx, |this, cx| {
                match saved {
                    Ok(()) => {
                        this.show_profile(&name);
                        this.go_to_step(Step::Folders);
                    }
                    Err(_) => this.setup_failed(Problem::NotSaved),
                }
                cx.notify();
            });
        }));
    }

    /// Shows the change right away. The daemon says the same in a moment.
    fn show_profile(&mut self, name: &str) {
        let picture = std::mem::take(&mut self.setup.picture);
        let you = self.you();
        you.name = name.to_string().into();
        match picture {
            Picture::Kept => {}
            Picture::Removed => (you.photo, you.picture) = (None, None),
            Picture::New(_, image) => you.picture = Some(image),
        }
    }

    pub fn setup_failed(&mut self, problem: Problem) {
        self.setup.busy = None;
        self.setup.problem = Some(problem);
    }

    fn pick_picture(cx: &mut Context<Self>) {
        let options = PathPromptOptions { files: true, directories: false, multiple: false, prompt: None };
        let paths = cx.prompt_for_paths(options);
        cx.spawn(async move |this, cx| {
            let Ok(Ok(Some(paths))) = paths.await else { return };
            _ = this.update(cx, |this, cx| this.use_picture(paths.into_iter().next(), cx));
        })
        .detach();
    }

    pub fn use_picture(&mut self, path: Option<PathBuf>, cx: &mut Context<Self>) {
        let Some(path) = path.filter(|_| self.setup.step == Step::You) else { return };
        self.setup.busy = Some(cx.spawn(async move |this, cx| {
            let small = cx.background_executor().spawn(async move {
                picture::read(&path).map(|png| {
                    let image = picture::image(&png);
                    (png, image)
                })
            });
            let small = small.await;
            _ = this.update(cx, |this, cx| {
                match small {
                    Some((png, image)) => {
                        this.setup.picture = Picture::New(png, image);
                        this.setup.problem = None;
                        this.setup.busy = None;
                    }
                    None => this.setup_failed(Problem::BadPicture),
                }
                cx.notify();
            });
        }));
        cx.notify();
    }

    /// Adds folders to the list, if the daemon can open them. Nothing syncs yet.
    pub fn add_folders(&mut self, paths: Vec<PathBuf>, cx: &mut Context<Self>) {
        let listed = self.setup.paths();
        let new: Vec<_> = paths.into_iter().filter(|path| path.is_dir() && !listed.contains(path) && !self.is_wanted(path)).collect();
        if new.is_empty() || self.setup.step != Step::Folders || !self.libraries_known() {
            return;
        }
        self.setup.problem = None;
        let daemon = self.sign_in.daemon.clone();
        self.setup.busy = Some(cx.spawn(async move |this, cx| {
            let (mut problem, mut fine) = (None, Vec::new());
            for path in new {
                let can_open = match &daemon {
                    Some(daemon) => daemon.can_open(&path).await,
                    None => Ok(true),
                };
                match can_open {
                    Ok(true) => fine.push(path),
                    Ok(false) => problem = Some(Problem::CantOpen(folder_name(&path))),
                    Err(_) => problem = Some(Problem::NotSaved),
                }
            }
            _ = this.update(cx, |this, cx| {
                this.setup.busy = None;
                this.setup.problem = problem;
                this.ask_which(fine, cx);
                cx.notify();
            });
        }));
        cx.notify();
    }

    pub fn start_syncing(&mut self, cx: &mut Context<Self>) {
        if !self.chose_something() || self.setup.busy.is_some() {
            return;
        }
        let paths = self.setup.paths();
        let Some(daemon) = self.sign_in.daemon.clone() else {
            self.data.settings.folders = std::mem::take(&mut self.setup.folders);
            return self.enter_app();
        };
        if !self.setup.libraries.is_empty() {
            return self.start_with_libraries(daemon, cx);
        }
        self.setup.problem = None;
        self.setup.busy = Some(cx.spawn(async move |this, cx| {
            let set = daemon.set_folders(&paths).await;
            _ = this.update(cx, |this, cx| {
                match set {
                    Ok(None) => {
                        this.setup.busy = None;
                        this.enter_app();
                    }
                    Ok(Some(path)) => {
                        this.setup.folders.retain(|folder| folder.location() != path);
                        this.setup_failed(Problem::CantOpen(folder_name(&path)));
                    }
                    Err(_) => this.setup_failed(Problem::NotSaved),
                }
                cx.notify();
            });
        }));
    }

    /// Leaves the folders as they are, and doesn't ask again on this computer.
    pub fn skip_folders(&mut self, cx: &mut Context<Self>) {
        self.setup.busy = None;
        if let Some(daemon) = self.sign_in.daemon.clone() {
            let paths = self.sign_in.folders.as_ref().map_or_else(Vec::new, |folders| folders.paths.clone());
            // If this fails, it asks again next time.
            cx.spawn(async move |_, _| _ = daemon.set_folders(&paths).await).detach();
        }
        self.enter_app();
    }

    fn folders_over(&mut self, e: &DragMoveEvent<ExternalPaths>, cx: &mut Context<Self>) {
        let inside = e.bounds.contains(&e.event.position);
        if !inside && self.setup.over.is_none() {
            return;
        }
        let paths = e.drag(cx).paths();
        let mut folders = paths.iter().filter(|path| path.is_dir());
        self.setup.over = match (folders.next().filter(|_| inside), folders.count()) {
            (None, _) => None,
            (Some(folder), 0) => Some(folder_name(folder)),
            (Some(_), more) => Some(format!("{} folders", more + 1)),
        };
        cx.notify();
    }
}

pub fn folder_name(path: &Path) -> String {
    path.file_name().unwrap_or(path.as_os_str()).to_string_lossy().into_owned()
}

// ---- How it looks ----

impl Renao {
    pub fn setup_screen(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let inner = match self.setup.step {
            Step::You => self.your_name_and_picture(window, cx),
            Step::Folders if !self.libraries.queue.is_empty() => self.which_in_setup(cx),
            Step::Folders => self.folders_to_sync(cx),
        };
        self.on_dots(card_on_dots(inner.pb(px(29.))), cx)
    }

    fn problem(&self) -> Option<Div> {
        let (title, detail) = match self.setup.problem.as_ref()? {
            Problem::BadPicture => ("Can't use that picture".to_string(), "Choose a PNG or JPEG."),
            Problem::CantOpen(folder) if MAC => {
                (format!("Can't open {folder}"), "Allow it in System Settings, or pick another.")
            }
            Problem::CantOpen(folder) => (format!("Can't open {folder}"), "Check who can open it, or pick another."),
            Problem::NotSaved => ("That didn't work".to_string(), "Try again in a moment."),
        };
        Some(message(icon("triangle-alert", 16., WARN), title, detail))
    }

    fn your_name_and_picture(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let typed = self.typed("your-name");
        let mut you = self.person(&self.data.user).clone();
        you.name = typed.to_string().into();
        match &self.setup.picture {
            Picture::Kept => {}
            Picture::Removed => (you.photo, you.picture) = (None, None),
            Picture::New(_, image) => you.picture = Some(image.clone()),
        }
        let has_picture = you.photo.is_some() || you.picture.is_some();
        let from_provider = matches!(self.setup.picture, Picture::Kept)
            && self.signed_in_user().is_none_or(|user| !user.own_picture);
        let hint = match self.sign_in.signed_in_with {
            Some(provider) if has_picture && from_provider => format!("From your {} account", provider.name()),
            _ if has_picture || typed.is_empty() => "Or drop one here".into(),
            _ => "People see your initials without one".into(),
        };
        let avatar = if has_picture || !typed.is_empty() {
            avatar_of(&you, 64.)
        } else {
            row()
                .size(px(64.))
                .flex_none()
                .justify_center()
                .rounded_full()
                .border_1()
                .border_dashed()
                .border_color(rgb(LINE2))
                .bg(rgb(SUB))
                .child(icon("user", 24., MUTE))
        };
        let choose = if has_picture { "Change" } else { "Choose a picture" };
        let choose = button("choose-picture", None, choose, Style::Outline)
            .on_click(cx.listener(|_, _, _, cx| Self::pick_picture(cx)));
        let remove = has_picture.then(|| {
            button("remove-picture", None, "Remove", Style::Outline)
                .on_click(Self::on(cx, |this| this.setup.picture = Picture::Removed))
        });
        let picture = row()
            .id("picture")
            .gap_4()
            .child(avatar)
            .child(col().gap_2().child(row().gap_2().child(choose).children(remove)).child(small_note(hint)))
            .on_drop(cx.listener(|this, paths: &ExternalPaths, _, cx| {
                this.use_picture(paths.paths().first().cloned(), cx);
            }));
        let name = col()
            .gap(px(6.))
            .child(small_note("Name"))
            .child(self.text_field("your-name", "Your name", window, cx))
            .child(small_note("Without a name, people see your email."));
        let ready = !typed.is_empty() && self.setup.busy.is_none();
        let skip = wide_button("skip", "Skip", Style::Outline).on_click(Self::on(cx, |this| this.go_to_step(Step::Folders)));
        let go_on = wide_button("continue", "Continue", Style::Solid).when(!ready, |d| d.opacity(0.5)).on_click(
            cx.listener(|this, _, _, cx| {
                this.save_profile(cx);
                cx.notify();
            }),
        );
        inner_card()
            .child(step_heading("1 of 2", "Your name and picture", "People see these when you share files with them."))
            .children(self.problem())
            .child(picture)
            .child(name)
            .child(row().gap_2().child(skip.flex_1()).child(go_on.flex_1()))
    }

    fn folders_to_sync(&self, cx: &mut Context<Self>) -> Div {
        let ready = self.chose_something() && self.setup.busy.is_none();
        let back = button("back", Some("arrow-left"), "", Style::Outline)
            .size(px(40.))
            .px_0()
            .rounded(px(8.))
            .aria_label("Back")
            .on_click(Self::on(cx, |this| this.go_to_step(Step::You)));
        let skip = wide_button("skip", "Skip", Style::Outline).on_click(cx.listener(|this, _, _, cx| {
            this.skip_folders(cx);
            cx.notify();
        }));
        let start = wide_button("start-syncing", "Start syncing", Style::Solid)
            .when(!ready, |d| d.opacity(0.5))
            .on_click(cx.listener(|this, _, _, cx| {
                this.start_syncing(cx);
                cx.notify();
            }));
        let start = if self.libraries.failed && self.libraries.list.is_none() {
            wide_button("load-again", "Try again", Style::Solid).on_click(Self::on(cx, Self::load_libraries_again))
        } else {
            start
        };
        let some = !self.setup.libraries.is_empty();
        let known = some || self.libraries_known();
        let (title, detail) = if !known {
            ("Choose what to sync", "Pick from the libraries in your account.")
        } else if some {
            ("Choose what to sync", "These libraries are in your account.")
        } else {
            ("Choose a folder to sync", "Files in it stay up to date on all your devices.")
        };
        let folders = match () {
            _ if !known => self.no_libraries_yet(),
            _ if some => self.libraries_to_sync(cx),
            _ if self.setup.folders.is_empty() => self.no_folder(cx),
            _ => self.chosen_folders(cx),
        };
        let folders = div()
            .id("folders")
            .child(folders)
            .on_drag_move(cx.listener(|this, e: &DragMoveEvent<ExternalPaths>, _, cx| this.folders_over(e, cx)))
            .on_drop(cx.listener(|this, paths: &ExternalPaths, _, cx| {
                this.setup.over = None;
                this.add_folders(paths.paths().to_vec(), cx);
            }));
        inner_card()
            .child(step_heading("2 of 2", title, detail))
            .children(self.problem())
            .child(folders)
            .child(small_note(if known { "You can change this later in Settings." } else { "You can skip this, and choose later in Settings." }))
            .child(row().gap_2().child(back).child(skip.flex_1()).child(start.flex_1()))
    }

    fn no_folder(&self, cx: &mut Context<Self>) -> Div {
        let zone = col().h(px(97.)).items_center().justify_center().rounded(px(10.)).border_1();
        match &self.setup.over {
            Some(over) => zone
                .gap_2()
                .border_color(rgb(ACCENT))
                .bg(rgb(TINT))
                .child(icon("folder-plus", 20., ACCENT_INK))
                .child(
                    col()
                        .items_center()
                        .gap(px(2.))
                        .child(name(format!("Drop to add {over}")).line_height(px(19.)))
                        .child(text(NOTE, ACCENT_INK, "Nothing syncs until you start it").line_height(px(17.))),
                ),
            None => zone
                .gap(px(10.))
                .border_dashed()
                .border_color(rgb(LINE2))
                .bg(rgb(SUB))
                .child(
                    button("choose-folder", Some("folder-plus"), "Choose a folder", Style::Outline)
                        .on_click(cx.listener(|_, _, _, cx| Self::pick_new_folder(cx))),
                )
                .child(small_note("Or drop one here")),
        }
    }

    fn chosen_folders(&self, cx: &mut Context<Self>) -> Div {
        let rows = self.setup.folders.iter().enumerate().map(|(i, folder)| {
            let remove = row()
                .id(("remove-folder", i))
                .size(px(28.))
                .mr(px(-7.))
                .flex_none()
                .justify_center()
                .rounded(px(6.))
                .cursor_pointer()
                .hover(|s| s.bg(rgb(HOVER)))
                .child(icon("x", 14., MUTE))
                .aria_label("Remove")
                .on_click(Self::on(cx, move |this| _ = this.setup.folders.remove(i)));
            row()
                .h(px(51.))
                .flex_none()
                .px(px(14.))
                .gap_3()
                .when(i > 0, |d| d.border_t_1().border_color(rgb(LINE)))
                .child(icon("folder", 16., MUTE))
                .child(
                    col()
                        .flex_1()
                        .min_w_0()
                        .child(name(folder.name.clone()).line_height(px(18.)))
                        .child(small_note(folder.path.clone())),
                )
                .child(remove)
        });
        let rows: Vec<_> = rows.collect();
        // Three fit in the smallest window.
        card().child(col().id("chosen-folders").max_h(px(153.)).overflow_y_scroll().children(rows)).child(self.add_folder_row("Add another, or drop one here", cx))
    }

    pub fn add_folder_row(&self, label: &'static str, cx: &mut Context<Self>) -> Stateful<Div> {
        row()
            .id("add-folder")
            .h(px(44.))
            .px(px(14.))
            .gap_3()
            .border_t_1()
            .border_color(rgb(LINE))
            .cursor_pointer()
            .hover(|s| s.bg(rgb(SUB)))
            .when(self.setup.over.is_some(), |d| d.bg(rgb(TINT)))
            .child(icon("folder-plus", 16., MUTE))
            .child(text(BODY, MUTE, label))
            .on_click(cx.listener(|_, _, _, cx| Self::pick_new_folder(cx)))
    }
}

/// Which step it is, and what it's for.
pub fn step_heading(step: &'static str, title: &'static str, detail: impl Into<gpui::SharedString>) -> Div {
    col()
        .gap(px(14.))
        .child(row().justify_between().child(img("icons/logo.svg").size(px(40.))).child(small_note(step)))
        .child(
            col()
                .gap(px(2.))
                .child(text(20., INK, title).line_height(px(26.)).font_weight(FontWeight::SEMIBOLD))
                .child(text(BODY, MUTE, detail).line_height(px(19.)).truncate()),
        )
}

pub fn small_note(content: impl Into<gpui::SharedString>) -> Div {
    note(content).line_height(px(17.))
}
