//! Everything that opens over the window and asks for something.

use std::path::PathBuf;

use gpui::{
    AnyElement, ClipboardItem, Context, Div, ElementId, ExternalPaths, FontWeight, MouseButton, ObjectFit,
    PathBuilder, PathPromptOptions, SharedString, Stateful, Window, canvas, div, img, point, prelude::*, px,
    relative, rgba,
};

use crate::{
    Renao, Screen, Toast,
    data::{self, Library, Person, Sheet},
    disk::{Unsent, lost_words},
    drop::{adding_summary, dropped, landing_zone},
    files::Folder,
    labels::RULE_KINDS,
    menus::Act,
    screens::note,
    settings::Tab,
    shade,
    ui::*,
};

#[derive(Clone, Debug, PartialEq)]
pub enum Dialog {
    /// The library to share from, and what is being shared.
    Share((usize, usize), SharedString),
    AddFiles,
    SameName,
    NoSpace,
    NewLibrary,
    Invite,
    /// Inside another label, or for the selected files.
    NewLabel { inside: Option<SharedString>, chosen: bool },
    EditLabel(SharedString),
    /// Starting with this label, when it's known.
    NewRule(Option<SharedString>),
    Merge,
    /// Moves the selection, or puts deleted files back somewhere else.
    Move { back: bool },
    /// Moves the selected real files.
    MoveOnDisk,
    /// Deletes real files, some of which the server doesn't have.
    DeleteOnDisk { paths: Vec<PathBuf>, unsent: Vec<Unsent> },
    Find,
    CloudFull,
    /// Another file has its name.
    Rename(data::Stuck),
    /// Which of two edits stays.
    Edits,
    /// Which library the next folder is that's about to sync.
    WhichLibrary,
    GoBack(SharedString, usize),
    /// The file, and the version's number.
    NameVersion(SharedString, i64),
    Leave((usize, usize)),
    Remove(SharedString),
    SignOut,
    DeleteForGood,
    Settings(Tab),
    NewTheme,
    /// A closer look at a file.
    Look(SharedString),
    ShareNote(SharedString),
    DeleteNote(SharedString),
    /// The selection has a file in it that others have open.
    DeleteInUse,
    Connect,
    Disconnect(usize),
    /// Which libraries a device keeps.
    Keeps(usize),
}

/// A folder to choose from, in a tree of them. At its end is something about it.
pub fn tree_line(id: String, depth: usize, open: bool, leaf: bool, on: bool, title: impl Into<SharedString>, about: Div) -> Stateful<Div> {
    row()
        .id(SharedString::from(id))
        .h(px(32.))
        .pl(px(10. + 20. * depth as f32))
        .pr_3()
        .gap_2()
        .cursor_pointer()
        .when(on, |d| d.bg(rgb(TINT)))
        .when(!on, |d| d.hover(|s| s.bg(rgb(SUB))))
        .child(if leaf {
            div().size(px(14.)).flex_none().into_any_element()
        } else {
            icon(if open { "chevron-down" } else { "chevron-right" }, 14., MUTE).into_any_element()
        })
        .child(icon("folder", 16., if on { ACCENT_INK } else { MUTE }))
        .child(div().flex_1().truncate().child(title.into()))
        .child(about.flex_none())
}

/// The colours a new label can have.
const SWATCHES: [u32; 8] = [0xe8893a, 0xd9a441, 0x35a36f, 0x3f9fc6, 0x4a83f0, 0xc96b8f, 0xd9574a, 0x8b8d98];

/// The box around a text field.
pub fn field(height: f32) -> Div {
    row()
        .h(px(height))
        .px(px(12.))
        .flex_none()
        .rounded(px(if height > 38. { 10. } else { 8. }))
        .border_1()
        .border_color(rgb(LINE2))
        .bg(rgb(PANEL))
}

/// A setting or a field with its name above it.
pub fn labelled(label: impl Into<SharedString>, content: impl IntoElement) -> Div {
    col().flex_none().gap(px(6.)).child(note(label)).child(content)
}

fn round_button(id: impl Into<ElementId>, on: bool) -> Stateful<Div> {
    row()
        .id(id)
        .size(px(16.))
        .flex_none()
        .justify_center()
        .rounded_full()
        .map(|d| {
            if on {
                d.bg(rgb(ACCENT)).child(div().size(px(6.)).rounded_full().bg(rgb(0xffffff)))
            } else {
                d.border_1().border_color(rgb(LINE2))
            }
        })
}

pub fn check_box(on: bool) -> Div {
    row()
        .size(px(16.))
        .flex_none()
        .justify_center()
        .rounded(px(5.))
        .map(|d| if on { d.bg(rgb(ACCENT)).child(icon("check", 12., 0xffffff.into())) } else { d.border_1().border_color(rgb(LINE2)) })
}

fn ok_line(content: impl Into<SharedString>) -> Div {
    row().gap_2().flex_none().child(icon("circle-check", 15., GREEN)).child(note(content))
}

/// A choice above a muted line about it, or a choice alone.
pub fn quiet_stack(title: impl Into<SharedString>, detail: impl Into<SharedString>) -> Div {
    let detail = detail.into();
    col()
        .min_w_0()
        .child(text(BODY, INK, title).line_height(px(18.)))
        .when(!detail.is_empty(), |d| d.child(note(detail).line_height(px(17.))))
}

/// "Lena, Marcus and Dana"
fn listed(names: &[impl AsRef<str>]) -> String {
    let names: Vec<&str> = names.iter().map(|n| n.as_ref()).collect();
    match names.as_slice() {
        [rest @ .., last] if !rest.is_empty() => format!("{} and {last}", rest.join(", ")),
        [one] => one.to_string(),
        _ => String::new(),
    }
}

/// "MB" amounts for people: whole gigabytes.
fn gigabytes(files: &[data::Adding]) -> u32 {
    (files.iter().map(|a| data::megabytes(&a.detail)).sum::<f64>() / 1000.).ceil() as u32
}

impl Renao {
    pub fn open(&mut self, dialog: Dialog) {
        (self.choice, self.ticks) = match &dialog {
            Dialog::SameName => (1, vec![false]),
            // Keeping both can't lose anything.
            Dialog::Edits => (self.edits.as_ref().map_or(0, |edits| edits.sides.len()), vec![false]),
            Dialog::AddFiles => (0, vec![true]),
            Dialog::Invite => (0, vec![true, true, false, false]),
            Dialog::CloudFull => (0, vec![true, false, false]),
            // A colour no other label has, the most distinct ones first.
            Dialog::NewLabel { .. } => {
                let free = |i: &usize| !self.top_labels().any(|l| self.label_color(&l.name) == rgb(SWATCHES[*i]));
                ([4, 5, 3, 6, 2, 0, 1, 7].into_iter().find(free).unwrap_or(0), Vec::new())
            }
            Dialog::EditLabel(label) => {
                let now = self.label_color(label);
                (SWATCHES.iter().position(|&c| rgb(c) == now).unwrap_or(SWATCHES.len()), Vec::new())
            }
            _ => (0, Vec::new()),
        };
        if let Dialog::Keeps(i) = &dialog {
            let keeps = self.data.devices.get(*i).map_or(&[][..], |d| &d.keeps);
            self.ticks = self.libraries().map(|at| keeps.contains(&self.library_at(at).name)).collect();
        }
        self.menu = None;
        self.open_menu = None;
        self.command = None;
        self.peeking = false;
        match &dialog {
            Dialog::NewLibrary | Dialog::Invite => self.invitees.clear(),
            Dialog::Share(..) | Dialog::ShareNote(_) => self.fill("share", "", false),
            Dialog::AddFiles => {
                // Last time's choices were for other files.
                self.picks.remove("add-to");
                self.picks.remove("add-label");
            }
            Dialog::Move { .. } | Dialog::MoveOnDisk => self.fill("find-folder", "", false),
            Dialog::NewTheme => {
                let base = self.look.theme(self.look.is_dark(self.system_is_dark)).clone();
                self.fill("background", &format!("{:06X}", base.colors.get(Token::Bg)), false);
                self.fill("text", &format!("{:06X}", base.colors.get(Token::Ink)), false);
                self.fill("accent", &format!("{:06X}", base.colors.get(Token::Accent)), false);
                self.picks.insert("theme-base".into(), base.name);
                self.fill("theme", "My theme", true);
            }
            _ => {}
        }
        match &dialog {
            Dialog::NewLibrary => self.fill("library", "", false),
            Dialog::NewLabel { .. } => self.fill("label", "", false),
            Dialog::EditLabel(label) => self.fill("label", label, true),
            Dialog::NewRule(label) => {
                for pick in ["rule-when", "rule-place", "rule-label"] {
                    self.picks.remove(pick);
                }
                if let Some(label) = label {
                    self.picks.insert("rule-label".into(), label.clone());
                }
                self.fill("rule", "", false);
            }
            _ => {}
        }
        self.dialog = Some(dialog);
    }

    /// Closes the open dialog. Those that came from the settings go back there.
    pub fn close_dialog(&mut self) -> bool {
        let Some(dialog) = self.dialog.take() else { return false };
        if dialog == Dialog::NewTheme {
            self.dialog = Some(Dialog::Settings(Tab::Themes));
        }
        if dialog == Dialog::WhichLibrary {
            self.cancel_which();
        }
        if matches!(dialog, Dialog::AddFiles | Dialog::SameName | Dialog::NoSpace | Dialog::NewLibrary) {
            self.adding.clear();
        }
        true
    }

    pub fn open_dialog(&self, window: &Window, cx: &mut Context<Self>) -> Option<AnyElement> {
        let content = match self.dialog.clone()? {
            Dialog::Share(_, what) => self.share_dialog(what, window, cx),
            Dialog::ShareNote(id) => self.share_dialog(self.note_title(&id), window, cx),
            Dialog::Connect => self.connect_dialog(cx),
            Dialog::Keeps(i) => self.keeps_dialog(i, cx),
            Dialog::AddFiles => self.add_dialog(cx),
            Dialog::SameName => self.same_name_dialog(cx),
            Dialog::NoSpace => self.no_space_dialog(cx),
            Dialog::NewLibrary => self.library_dialog(window, cx),
            Dialog::Invite => self.invite_dialog(window, cx),
            Dialog::NewLabel { .. } | Dialog::EditLabel(_) => self.label_dialog(window, cx),
            Dialog::NewRule(_) => self.rule_dialog(window, cx),
            Dialog::Merge => self.merge_dialog(cx),
            Dialog::Move { back } => self.move_dialog(back, window, cx),
            Dialog::MoveOnDisk => self.move_on_disk_dialog(window, cx),
            Dialog::Find => self.find_dialog(cx),
            Dialog::CloudFull => self.cloud_dialog(cx),
            Dialog::NameVersion(file, number) => self.name_version_dialog(&file, number, window, cx),
            Dialog::Rename(stuck) => self.rename_dialog(&stuck, window, cx),
            Dialog::Edits => self.edits_dialog(cx),
            Dialog::WhichLibrary => self.which_dialog(cx),
            Dialog::Look(file) => self.look_dialog(&file, cx),
            Dialog::Settings(tab) => self.settings(tab, cx),
            Dialog::NewTheme => self.new_theme(window, cx),
            Dialog::GoBack(..)
            | Dialog::Leave(_)
            | Dialog::Remove(_)
            | Dialog::SignOut
            | Dialog::DeleteForGood
            | Dialog::DeleteOnDisk { .. }
            | Dialog::DeleteNote(_)
            | Dialog::DeleteInUse
            | Dialog::Disconnect(_) => self.question(cx),
        };
        let cover = div()
            .absolute()
            .inset_0()
            .occlude()
            .flex()
            .items_center()
            .justify_center()
            .bg(shade(1.))
            .on_mouse_down(MouseButton::Left, cx.listener(|this, _, _, cx| {
                this.close_dialog();
                cx.notify();
            }));
        let content = content.on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation());
        let cover = cover.child(enter(content, "rise", |frame, t| frame.top(px(12. * (1. - t)))));
        Some(cover.into_any_element())
    }

    /// The frame every dialog shares: a title, a body that scrolls when the
    /// window is too short, and buttons.
    #[allow(clippy::too_many_arguments)]
    pub fn dialog_frame(
        &self,
        width: f32,
        icon_name: &str,
        title: impl Into<SharedString>,
        detail: impl Into<SharedString>,
        body: Div,
        left: Option<Stateful<Div>>,
        right: Vec<Stateful<Div>>,
        cx: &mut Context<Self>,
    ) -> Div {
        let head = row()
            .gap_3()
            .flex_none()
            .child(tile(icon_name, 28.))
            .child(
                col()
                    .flex_1()
                    .min_w_0()
                    .child(heading(title).line_height(px(18.)))
                    .child(note(detail).line_height(px(17.))),
            )
            .child(self.close_button(cx).mr(px(-6.)));
        let actions = row().gap_2().flex_none().children(left).child(div().flex_1()).children(right);
        self.outer(width).child(
            card()
                .min_h_0()
                .rounded(px(12.))
                .p(px(20.))
                .gap_4()
                .child(head)
                .child(body.id("dialog-body").min_h_0().overflow_y_scroll().gap_4())
                .child(actions),
        )
    }

    pub fn outer(&self, width: f32) -> Div {
        col()
            .relative()
            .w(px(width))
            .max_h(self.viewport.height - px(2. * 21.))
            .p(px(5.))
            .rounded(px(17.))
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(BG))
            .shadow(shadow(16., 48., 0.45))
    }

    pub fn close_button(&self, cx: &mut Context<Self>) -> Stateful<Div> {
        icon_button("dialog-close", "x", MUTE).aria_label("Close").on_click(Self::on(cx, |this| {
            this.close_dialog();
        }))
    }

    pub fn cancel(&self, cx: &mut Context<Self>) -> Stateful<Div> {
        button("dialog-cancel", None, "Cancel", Style::Outline).on_click(Self::on(cx, |this| {
            this.close_dialog();
        }))
    }

    /// Options to pick one of.
    pub fn options(&self, options: Vec<(String, String)>, cx: &mut Context<Self>) -> Div {
        let rows = options.into_iter().enumerate().map(|(i, (title, detail))| {
            let on = i == self.choice;
            row()
                .id(("option", i))
                .px(px(14.))
                .py(px(9.))
                .gap_3()
                .cursor_pointer()
                .when(i > 0, |d| d.border_t_1().border_color(rgb(LINE)))
                .when(on, |d| d.bg(rgb(TINT)))
                .when(!on, |d| d.hover(|s| s.bg(rgb(SUB))))
                .child(round_button(("option-dot", i), on))
                .child(quiet_stack(title, detail).flex_1())
                .on_click(Self::on(cx, move |this| this.choice = i))
        });
        card().flex_none().children(rows.collect::<Vec<_>>())
    }

    /// A box to tick, by its place in `ticks`.
    pub fn tick(&self, i: usize, cx: &mut Context<Self>) -> Stateful<Div> {
        let on = self.ticks.get(i).copied().unwrap_or(false);
        row().id(("tick", i)).gap_3().cursor_pointer().child(check_box(on)).on_click(Self::on(cx, move |this| {
            if let Some(tick) = this.ticks.get_mut(i) {
                *tick = !*tick;
            }
        }))
    }

    /// "Lena and Marcus can open Drawings, so they'll see these files."
    fn who_sees(&self, to: &Folder) -> String {
        let place = self.folder_name(to);
        match self.shared_names(to.0) {
            Some(who) => format!("{who} can open {place}, so they'll see these files."),
            None => format!("Only you can open {place}."),
        }
    }

    // ---- Adding files ----

    /// The libraries and the first folders in them, to pick from a list.
    fn folder_options(&self) -> Vec<(SharedString, Folder)> {
        let mut options = Vec::new();
        for at in self.libraries() {
            let library = self.library_at(at);
            options.push((library.name.clone(), (at, Vec::new())));
            for folder in library.files.iter().filter(|f| f.folder) {
                options.push((format!("{} / {}", library.name, folder.name).into(), (at, vec![folder.name.clone()])));
            }
        }
        options
    }

    fn add_dialog(&self, cx: &mut Context<Self>) -> Div {
        let keep = self.ticks.first().copied().unwrap_or(true);
        let choose = row()
            .id("choose-files")
            .text_color(rgb(ACCENT_INK))
            .cursor_pointer()
            .hover(|s| s.underline())
            .child("choose files")
            .on_click(cx.listener(|_, _, _, cx| Self::pick_files(false, cx)));
        let count = self.adding.len();
        // As tall as the window has room for, next to a few files.
        let tall = (f32::from(self.viewport.height) - 560.).clamp(152., 300.);
        let zone = landing_zone(false).id("add-zone").h(px(tall)).flex_none().child(
            col()
                .relative()
                .items_center()
                .gap(px(12.))
                .px(px(20.))
                .py(px(16.))
                .rounded(px(12.))
                .bg(rgb(PANEL))
                .child(tile("upload", 40.))
                .child(
                    col()
                        .items_center()
                        .gap(px(2.))
                        .child(name(if count == 0 { "Drop files here" } else { "Drop more files here" }).line_height(px(18.)))
                        .child(row().gap_1().text_size(px(NOTE)).child(note("or")).child(choose)),
                ),
        );
        let zone = zone.drag_over::<ExternalPaths>(|s, _, _, _| s.bg(rgb(TINT)).border_color(rgb(ACCENT))).on_drop(
            cx.listener(|this, paths: &ExternalPaths, _, cx| {
                this.adding.extend(dropped(paths.paths()));
                cx.notify();
            }),
        );
        let rows = self.adding.iter().enumerate().map(|(i, item)| {
            row()
                .h(px(38.))
                .px_3()
                .gap(px(10.))
                .when(i > 0, |d| d.border_t_1().border_color(rgb(LINE)))
                .child(type_icon(&item.name, item.folder, true, 16.))
                .child(div().flex_1().truncate().child(item.name.clone()))
                .child(note(item.detail.clone()).flex_none())
                .child(icon_button(("add-remove", i), "x", MUTE).size(px(22.)).mr(px(-4.)).on_click(Self::on(cx, move |this| {
                    this.adding.remove(i);
                })))
        });
        let rows: Vec<_> = rows.collect();
        let options = self.folder_options();
        let current = self.trail(&self.adding_to);
        let mut names: Vec<SharedString> = options.iter().map(|(name, _)| name.clone()).collect();
        if !names.contains(&SharedString::from(current.clone())) {
            names.insert(0, current.clone().into());
        }
        let line = |label: &'static str, control: AnyElement| {
            row().h(px(30.)).justify_between().child(div().child(label)).child(control)
        };
        let mut labels: Vec<SharedString> = vec!["None".into()];
        labels.extend(self.data.labels.iter().map(|l| l.name.clone()));
        let settings = col()
            .flex_none()
            .gap_2()
            .child(line("Put them in", self.select("add-to", &current, &names, 200., cx).into_any_element()))
            .child(line("Label", self.select("add-label", "None", &labels, 200., cx).into_any_element()))
            .child(line(
                "Keep on this computer too",
                switch("add-keep", keep).on_click(Self::on(cx, |this| this.ticks = vec![!this.ticks[0]])).into_any_element(),
            ));
        let to = self.adding_target();
        let add = match count {
            0 => "Add files".into(),
            1 => "Add 1 item".into(),
            _ => format!("Add {count} items"),
        };
        let ready = count > 0;
        let add = button("add", None, add, Style::Solid).when(!ready, |d| d.opacity(0.5)).on_click(Self::on(cx, move |this| {
            if ready {
                this.adding_to = this.adding_target();
                this.picks.remove("add-to");
                this.add_files();
            }
        }));
        let body = col()
            .child(zone)
            .when(ready, |d| d.child(card().flex_none().children(rows)))
            .child(settings)
            .child(note(self.who_sees(&to)).flex_none());
        let summary = if ready { adding_summary(&self.adding) } else { "Nothing picked yet".into() };
        self.dialog_frame(480., "upload", "Add files", summary, body, None, vec![self.cancel(cx), add], cx)
    }

    /// Where the Add files dialog points right now.
    fn adding_target(&self) -> Folder {
        let picked = self.picks.get("add-to");
        let options = self.folder_options();
        options.into_iter().find(|(name, _)| Some(name) == picked).map_or(self.adding_to.clone(), |(_, to)| to)
    }

    /// Asks the system for files or a folder, and lists them in Add files.
    pub fn pick_files(folders: bool, cx: &mut Context<Self>) {
        let options = PathPromptOptions { files: !folders, directories: folders, multiple: true, prompt: None };
        let paths = cx.prompt_for_paths(options);
        cx.spawn(async move |this, cx| {
            let Ok(Ok(Some(paths))) = paths.await else { return };
            let _ = this.update(cx, |this, cx| {
                if this.dialog != Some(Dialog::AddFiles) {
                    this.adding.clear();
                    this.adding_to = this.folder();
                    this.open(Dialog::AddFiles);
                }
                this.adding.extend(dropped(&paths));
                cx.notify();
            });
        })
        .detach();
    }

    fn same_name_dialog(&self, cx: &mut Context<Self>) -> Div {
        let Some(new) = self.adding.first() else { return div() };
        let old = self.library_at(self.adding_to.0).folder(&self.adding_to.1);
        let Some(old) = old.into_iter().flatten().find(|f| f.name == new.name) else { return div() };
        let theirs = old.added_by != self.data.user;
        let owner = self.person(&old.added_by);
        let first = owner.name.split(' ').next().unwrap_or_default();
        let side = |title: &'static str, detail: String, person: &Person| {
            card()
                .flex_1()
                .min_w_0()
                .child(
                    row()
                        .h(px(120.))
                        .justify_center()
                        .bg(rgb(SUB))
                        .border_b_1()
                        .border_color(rgb(LINE))
                        .child(self.preview(&new.name, new.folder, true, (9., 0.))),
                )
                .child(row().h(px(51.)).px(px(10.)).gap_2().child(avatar_of(person, 22.)).child(quiet_stack(title, detail).flex_1()))
        };
        let both = crate::files::free_name(
            self.library_at(self.adding_to.0).folder(&self.adding_to.1).map_or(&[], |f| f.as_slice()),
            &new.name,
        );
        let stays = if theirs { format!("{first}'s stays on top") } else { "the current one stays on top".into() };
        let options = vec![
            ("Add it as an earlier version".into(), format!("It goes in the history by date, and {stays}")),
            ("Keep both".into(), format!("Yours becomes {both}")),
            ("Skip this file".into(), String::new()),
        ];
        let rest = self.adding.len() - 1;
        let more = (rest > 0).then(|| {
            let files = if rest == 1 { "1 more file".into() } else { format!("{rest} more files") };
            self.tick(0, cx).flex_none().child(format!("Do the same for {files}"))
        });
        let body = col()
            .child(
                row()
                    .flex_none()
                    .gap_3()
                    .child(side("Already there", format!("{}, {}", old.changed, old.size), owner))
                    .child(side("You're adding", format!("Today, {}", new.detail), self.person(&self.data.user))),
            )
            .child(self.options(options, cx))
            .children(more);
        let label = ["Add as earlier version", "Keep both", "Skip"][self.choice.min(2)];
        let go = button("settle", None, label, Style::Solid).on_click(Self::on(cx, |this| {
            let all = this.ticks.first().copied().unwrap_or(false);
            this.settle(this.choice, all);
        }));
        let title = format!("{} is already in {}", new.name, self.folder_name(&self.adding_to));
        let detail = "Choose what to do with the one you're adding";
        self.dialog_frame(520., "copy", title, detail, body, None, vec![self.cancel(cx), go], cx)
    }

    fn no_space_dialog(&self, cx: &mut Context<Self>) -> Div {
        let (used, limit) = (self.data.storage.computer.used, self.data.settings.limit);
        let need = gigabytes(&self.adding);
        let fits = limit.saturating_sub(used);
        let over = need.saturating_sub(fits);
        let total = (used + fits + over).max(1) as f32;
        let part = |gb: u32| relative(gb as f32 / total);
        let shape = row()
            .relative()
            .h(px(12.))
            .flex_none()
            .rounded(px(6.))
            .overflow_hidden()
            .child(div().h_full().w(part(used)).rounded_l(px(6.)).bg(rgb(ACCENT)))
            .child(div().relative().h_full().w(part(fits)).bg(rgb(TINT)).child(hatch(ACCENT).absolute().inset_0()))
            .child(div().h_full().w(part(over)).rounded_r(px(6.)).bg(rgb(RED)));
        let legend = |color, label: String| row().gap(px(6.)).child(dot(rgb(color))).child(note(label));
        let raised = (used + need).div_ceil(20) * 20;
        let names = match self.adding.as_slice() {
            [one] => one.name.to_string(),
            several => format!("{} items", several.len()),
        };
        let one = self.adding.len() == 1;
        let body = col()
            .child(
                col().flex_none().gap(px(10.)).child(shape).child(
                    row()
                        .gap_4()
                        .child(legend(ACCENT, format!("{used} GB used")))
                        .child(legend(ACCENT_INK, format!("{fits} GB fits")))
                        .child(legend(RED, format!("{over} GB too much"))),
                ),
            )
            .child(self.options(
                vec![
                    ("Keep it in the cloud only".into(), "Open any file and it downloads then".into()),
                    (format!("Raise the limit to {raised} GB"), "This Mac has 212 GB free".into()),
                    ("Choose which folders to keep here".into(), String::new()),
                ],
                cx,
            ));
        let label = ["Add to cloud only", "Raise and add", "Open settings"][self.choice.min(2)];
        let go = button("no-space", None, label, Style::Solid).on_click(Self::on(cx, move |this| match this.choice {
            0 => {
                this.ticks = vec![false];
                this.add_files();
            }
            1 => {
                this.data.settings.limit = raised;
                this.ticks = vec![true];
                this.add_files();
            }
            _ => {
                this.adding.clear();
                this.open(Dialog::Settings(Tab::Folders));
            }
        }));
        let title = format!("{names} won't fit on this computer");
        let detail = format!("{} {need} GB, and you have {fits} GB left before your limit", if one { "It's" } else { "They're" });
        self.dialog_frame(480., "triangle-alert", title, detail, body, None, vec![self.cancel(cx), go], cx)
    }

    // ---- Libraries, people and labels ----

    fn library_dialog(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let people = self.invitees.iter().enumerate().map(|(i, id)| {
            let person = self.person(id);
            card_row(i, 48.)
                .px_3()
                .gap(px(10.))
                .child(avatar(person))
                .child(quiet_stack(person.name.clone(), self.role(person)).flex_1())
                .child(icon_button(("library-person", i), "x", MUTE).size(px(22.)).on_click(Self::on(cx, move |this| {
                    this.invitees.remove(i);
                })))
        });
        let people: Vec<_> = people.collect();
        let adding = self.picked("library-people", "closed") == "open";
        let toggle = row()
            .id("library-add")
            .h(px(40.))
            .px_3()
            .gap(px(10.))
            .cursor_pointer()
            .hover(|s| s.bg(rgb(SUB)))
            .when(!people.is_empty(), |d| d.border_t_1().border_color(rgb(LINE)))
            .child(row().w(px(24.)).justify_center().child(icon("user-plus", 16., MUTE)))
            .child(div().text_color(rgb(MUTE)).child("Add people"))
            .on_click(Self::on(cx, move |this| {
                this.picks.insert("library-people".into(), if adding { "closed" } else { "open" }.into());
            }));
        let others = self.data.people.iter().chain(&self.data.contacts);
        let others = others.filter(|p| adding && p.id != self.data.user && !self.invitees.contains(&p.id));
        let others = others.map(|person| {
            let id = person.id.clone();
            row()
                .id(SharedString::from(format!("add {id}")))
                .h(px(40.))
                .px_3()
                .gap(px(10.))
                .border_t_1()
                .border_color(rgb(LINE))
                .cursor_pointer()
                .hover(|s| s.bg(rgb(SUB)))
                .child(avatar(person))
                .child(div().child(person.name.clone()))
                .child(note(person.email.clone()).flex_1())
                .child(icon("plus", 14., MUTE))
                .on_click(Self::on(cx, move |this| this.invitees.push(id.clone())))
        });
        let others: Vec<_> = others.collect();
        let body = col()
            .child(labelled("Name", self.text_field("library", "Riverside Walk", window, cx)))
            .child(labelled(
                "Where to keep it",
                self.options(
                    vec![
                        ("This computer and the cloud".into(), "Opens when you're offline".into()),
                        ("Cloud only".into(), "Takes no space here".into()),
                    ],
                    cx,
                ),
            ))
            .child(labelled("Who can open it", card().children(people).child(toggle).children(others)));
        let ready = !self.typed("library").is_empty();
        let go = button("create-library", None, "Create library", Style::Solid)
            .when(!ready, |d| d.opacity(0.5))
            .on_click(Self::on(cx, Self::create_library));
        let detail = match self.adding.len() {
            0 => "A place for one project or subject".to_string(),
            _ => format!("Made from what you dropped: {}", adding_summary(&self.adding)),
        };
        self.dialog_frame(480., "folder-plus", "New library", detail, body, None, vec![self.cancel(cx), go], cx)
    }

    /// A field with a border that shows when it's in use.
    pub fn text_field(&self, id: &'static str, placeholder: &'static str, window: &Window, cx: &mut Context<Self>) -> Div {
        let on = self.inputs[id].focus.is_focused(window);
        field(36.).when(on, |d| d.border_color(rgb(ACCENT))).child(self.input(id, placeholder, window, cx))
    }

    pub fn create_library(&mut self) {
        let name = SharedString::from(self.typed("library").to_string());
        if name.is_empty() {
            return;
        }
        let local = self.choice == 0;
        let library = Library {
            name,
            files_count: "No files".into(),
            size: "nothing here yet".into(),
            latest: "You, just now".into(),
            syncing: 0,
            local,
            starred: false,
            shared_with: std::mem::take(&mut self.invitees),
            files: Vec::new(),
            more: 0,
            history: Vec::new(),
        };
        self.dialog = None;
        self.picks.remove("library-people");
        self.data.groups[0].libraries.push(library);
        let at = (0, self.data.groups[0].libraries.len() - 1);
        self.visit(at, Vec::new());
        if !self.adding.is_empty() {
            self.adding_to = (at, Vec::new());
            self.ticks = vec![local];
            self.add_files();
        }
    }

    /// Turns the typed address into a chip.
    pub fn add_invitee(&mut self) {
        let email = self.typed("email").to_string();
        if email.contains('@') {
            self.invitees.push(email.into());
            self.fill("email", "", false);
        }
    }

    fn invite_dialog(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let chips = self.invitees.iter().enumerate().map(|(i, email)| {
            row()
                .h(px(24.))
                .pl(px(8.))
                .pr(px(4.))
                .gap_1()
                .flex_none()
                .max_w(px(260.))
                .rounded(px(6.))
                .bg(rgb(HOVER))
                .text_size(px(NOTE))
                .child(div().truncate().child(email.clone()))
                .child(
                    row()
                        .id(("chip", i))
                        .size(px(16.))
                        .flex_none()
                        .justify_center()
                        .cursor_pointer()
                        .child(icon("x", 12., MUTE))
                        .on_click(Self::on(cx, move |this| {
                            this.invitees.remove(i);
                        })),
                )
        });
        let chips: Vec<_> = chips.collect();
        let on = self.inputs["email"].focus.is_focused(window);
        let hint = if chips.is_empty() { "name@company.com" } else { "" };
        let emails = field(36.)
            .h_auto()
            .min_h(px(36.))
            .flex_wrap()
            .gap(px(6.))
            .px(px(6.))
            .py(px(5.))
            .when(on, |d| d.border_color(rgb(ACCENT)))
            .children(chips)
            .child(row().h(px(24.)).min_w(px(140.)).flex_1().px(px(6.)).child(self.input("email", hint, window, cx)));
        let roles: Vec<SharedString> = self.data.roles.iter().filter(|r| *r != "Owner").cloned().collect();
        let libraries = self.data.shared.iter().enumerate().map(|(i, library)| {
            card_row(i, 40.)
                .px_3()
                .child(self.tick(i, cx).h_full().flex_1().child(div().flex_1().child(library.name.clone())))
                .child(note(library.files.clone()))
        });
        let libraries: Vec<_> = libraries.collect();
        let role = self.select("invite-role", "Can edit", &roles, 200., cx);
        let body = col()
            .child(labelled("Email", emails))
            .child(row().flex_none().justify_between().child("What they can do").child(role))
            .child(labelled("Libraries they can open", card().children(libraries)));
        let ready = !self.invitees.is_empty() || self.typed("email").contains('@');
        let send = button("send-invite", None, "Send invite", Style::Solid)
            .when(!ready, |d| d.opacity(0.5))
            .on_click(Self::on(cx, Self::send_invites));
        let link = button("invite-link", Some("link"), "Copy link", Style::Ghost).on_click(cx.listener(|this, _, _, cx| {
            cx.write_to_clipboard(ClipboardItem::new_string("https://twofold.example/join".into()));
            this.toast = Some(Toast::new("link", "Invite link copied", ""));
            cx.notify();
        }));
        let title = format!("Invite to {}", self.data.team.name);
        let detail = "They get an email with a link to join";
        self.dialog_frame(480., "user-plus", title, detail, body, Some(link), vec![self.cancel(cx), send], cx)
    }

    fn send_invites(&mut self) {
        self.add_invitee();
        if self.invitees.is_empty() {
            return;
        }
        let role = self.picked("invite-role", "Can edit");
        let libraries: Vec<SharedString> =
            self.data.shared.iter().zip(&self.ticks).filter(|(_, on)| **on).map(|(l, _)| l.name.clone()).collect();
        let emails = std::mem::take(&mut self.invitees);
        for email in &emails {
            if self.data.people.iter().any(|p| p.email == *email) {
                continue;
            }
            let known = self.data.contacts.iter().position(|p| p.email == *email);
            let mut person = match known {
                Some(i) => self.data.contacts.remove(i),
                None => {
                    let id = email.chars().take(2).collect::<String>().to_uppercase();
                    Person {
                        id: id.into(),
                        name: email.clone(),
                        email: email.clone(),
                        tone: "blue".into(),
                        role: role.clone(),
                        status: SharedString::default(),
                        photo: None,
                        picture: None,
                        here: false,
                        about: SharedString::default(),
                        device: None,
                        open: Vec::new(),
                    }
                }
            };
            person.role = role.clone();
            person.status = "Hasn't opened a file yet".into();
            person.about = "Invited just now".into();
            for library in self.data.groups.iter_mut().flat_map(|g| &mut g.libraries) {
                if libraries.contains(&library.name) && !library.shared_with.contains(&person.id) {
                    library.shared_with.push(person.id.clone());
                }
            }
            self.data.people.push(person);
        }
        let title = match emails.as_slice() {
            [one] => format!("Invite sent to {one}"),
            several => format!("{} invites sent", several.len()),
        };
        self.dialog = None;
        self.toast = Some(Toast::new("user-plus", title, ""));
    }

    /// Makes a label, or changes one.
    fn label_dialog(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let (old, inside) = match &self.dialog {
            Some(Dialog::EditLabel(label)) => (Some(label.clone()), self.outer_label(label).map(|l| l.name.clone())),
            Some(Dialog::NewLabel { inside, .. }) => (None, inside.clone()),
            _ => (None, None),
        };
        let swatches = SWATCHES.iter().enumerate().map(|(i, &color)| {
            let on = i == self.choice;
            row()
                .id(("swatch", i))
                .size(px(28.))
                .justify_center()
                .rounded_full()
                .border(px(1.5))
                .border_color(if on { rgb(INK) } else { rgba(0) })
                .cursor_pointer()
                .child(div().size(px(20.)).rounded_full().bg(rgb(color)))
                .on_click(Self::on(cx, move |this| this.choice = i))
        });
        let swatches: Vec<_> = swatches.collect();
        let example = if inside.is_some() { "Sent out" } else { "Planting" };
        let typed = self.typed("label").trim().to_string();
        let shown = if typed.is_empty() { example.to_string() } else { typed.clone() };
        let color = match (&inside, SWATCHES.get(self.choice), &old) {
            (Some(outer), ..) => self.label_color(outer),
            (None, Some(&color), _) => rgb(color),
            (None, None, old) => self.label_color(old.as_deref().unwrap_or_default()),
        };
        let file = "Planting plan v7.dwg";
        let sample = card().child(
            row()
                .h(px(44.))
                .px_3()
                .gap_3()
                .child(self.thumb(file, false, true))
                .child(div().flex_1().child(file))
                .child(tag(shown, Some(color))),
        );
        let body = col()
            .child(labelled("Name", self.text_field("label", example, window, cx)))
            // A label inside another one goes by its colour.
            .when(inside.is_none(), |d| d.child(labelled("Colour", row().ml(px(-4.)).gap(px(2.)).children(swatches))))
            .child(labelled("How it looks", sample));
        let taken = self.label_taken(&typed, old.as_ref());
        let go = button("create-label", None, if old.is_some() { "Save" } else { "Create label" }, Style::Solid)
            .when(typed.is_empty() || taken, |d| d.opacity(0.5))
            .on_click(Self::on(cx, Self::create_label));
        let title = match (&old, &inside) {
            (Some(old), _) => format!("Edit {old}"),
            (None, Some(outer)) => format!("New label inside {outer}"),
            _ => "New label".into(),
        };
        let detail = match (taken, &old) {
            (true, _) => format!("There is already a label called {typed}"),
            (_, Some(_)) => "It changes on every file that has it".into(),
            _ => format!("Everyone in {} can use it", self.data.team.name),
        };
        self.dialog_frame(420., "tag", title, detail, body, None, vec![self.cancel(cx), go], cx)
    }

    /// Whether another label than `old` has this name.
    fn label_taken(&self, name: &str, old: Option<&SharedString>) -> bool {
        self.data.labels.iter().any(|l| l.name.eq_ignore_ascii_case(name) && Some(&l.name) != old)
    }

    /// Makes the label the dialog describes, or saves the changes to it.
    pub fn create_label(&mut self) {
        let name = SharedString::from(self.typed("label").trim().to_string());
        let color = SWATCHES.get(self.choice).map(|color| SharedString::from(format!("#{color:06x}")));
        match self.dialog.clone() {
            Some(Dialog::EditLabel(old)) => {
                if name.is_empty() || self.label_taken(&name, Some(&old)) {
                    return;
                }
                // Without a swatch it keeps the colour it had.
                let had = self.data.labels.iter().find(|l| l.name == old).and_then(|l| l.color.clone());
                self.change_label(&old, name, color.or(had));
                self.dialog = None;
            }
            Some(Dialog::NewLabel { inside, chosen }) => {
                if name.is_empty() || self.label_taken(&name, None) {
                    return;
                }
                let color = if inside.is_some() { None } else { color.or(Some("#e8893a".into())) };
                self.add_label(name.clone(), color, inside.as_ref());
                if chosen {
                    let (folder, files) = (self.folder(), self.selected.clone());
                    self.label_files(&folder, &files, &name);
                }
                self.dialog = None;
                self.toast = Some(Toast::new("tag", format!("{name} is ready to use"), ""));
            }
            _ => {}
        }
    }

    /// A rule that labels files by itself.
    fn rule_dialog(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let kinds = RULE_KINDS.map(SharedString::from);
        let kind = self.picked("rule-when", RULE_KINDS[0]);
        let places: Vec<SharedString> = self.libraries().map(|at| self.library_at(at).name.clone()).collect();
        let what = if kind == RULE_KINDS[2] {
            self.select("rule-place", &self.rule_place(), &places, 210., cx)
        } else {
            let hint = if kind == RULE_KINDS[1] { "purchase order" } else { "drawing" };
            div().flex_1().min_w_0().child(self.text_field("rule", hint, window, cx).h(px(30.)))
        };
        let labels: Vec<SharedString> = self.data.labels.iter().map(|l| l.name.clone()).collect();
        let label = self.rule_label().unwrap_or_default();
        let body = col()
            .child(labelled("When a file comes in", row().gap_2().child(self.select("rule-when", RULE_KINDS[0], &kinds, 170., cx)).child(what)))
            .child(labelled("Label it", self.select("rule-label", &label, &labels, 170., cx)));
        let ready = self.rule_words().is_some();
        let go = button("create-rule", None, "Add rule", Style::Solid)
            .when(!ready, |d| d.opacity(0.5))
            .on_click(Self::on(cx, Self::create_rule));
        self.dialog_frame(440., "list-checks", "New rule", "Labels new files by itself", body, None, vec![self.cancel(cx), go], cx)
    }

    /// Who can open what's being shared: a library, or one page.
    fn allowed(&self) -> &[SharedString] {
        match &self.dialog {
            Some(Dialog::Share(at, _)) => &self.library_at(*at).shared_with,
            Some(Dialog::ShareNote(id)) => self.note_at(id).map_or(&[], |n| &n.shared_with),
            _ => &[],
        }
    }

    fn allow(&mut self, person: SharedString) {
        match self.dialog.clone() {
            Some(Dialog::Share(at, _)) => self.data.groups[at.0].libraries[at.1].shared_with.push(person),
            Some(Dialog::ShareNote(id)) => {
                if let Some(note) = self.note_mut(&id) {
                    note.shared_with.push(person);
                }
            }
            _ => {}
        }
    }

    fn share_dialog(&self, what: SharedString, window: &Window, cx: &mut Context<Self>) -> Div {
        let page = match &self.dialog {
            Some(Dialog::ShareNote(id)) => self.note_at(id),
            _ => None,
        };
        let allowed = self.allowed();
        let query = self.typed("share").to_ascii_lowercase();
        let everyone = self.data.contacts.iter().chain(&self.data.people);
        let found = everyone.filter(|p| {
            !query.is_empty()
                && p.id != self.data.user
                && !allowed.contains(&p.id)
                && (p.name.to_ascii_lowercase().contains(&query) || p.email.contains(&query))
        });
        let found = found.map(|person| {
            let id = person.id.clone();
            field(42.)
                .id(person.id.clone())
                .gap_3()
                .cursor_pointer()
                .hover(|s| s.bg(rgb(HOVER)))
                .child(avatar(person))
                .child(row().flex_1().gap_1().child(name(person.name.clone())).child(note(person.email.clone())))
                .child(icon("plus", 16., MUTE))
                .on_click(Self::on(cx, move |this| {
                    this.allow(id.clone());
                    this.fill("share", "", false);
                }))
        });
        let found: Vec<_> = found.collect();
        let roles = ["Can edit", "Can comment", "Can view"].map(SharedString::from);
        let people = allowed.iter().map(|id| {
            let person = self.person(id);
            let role = match page {
                Some(page) => self.select(format!("page-role-{}-{id}", page.id), &person.role, &roles, 137., cx),
                None => self.role_select(person, cx),
            };
            row()
                .h(px(48.))
                .gap_3()
                .child(avatar(person))
                .child(stack(person.name.clone(), person.email.clone()).flex_1())
                .child(role)
        });
        let people: Vec<_> = people.collect();
        let nobody = people.is_empty().then(|| note("Only you can open it").py_2());
        let mut access: Vec<SharedString> = vec!["Only people added below".into(), "Anyone with the link".into()];
        // Everyone in a library can open the pages in it.
        if let Some(page) = page.filter(|p| p.space != crate::notes::PRIVATE) {
            access.insert(0, format!("Everyone in {}", page.space).into());
        }
        let which = if page.is_some() { "page-access" } else { "link-access" };
        let copy = button("copy-link", None, "Copy link", Style::Outline).on_click(cx.listener(|this, _, _, cx| {
            cx.write_to_clipboard(ClipboardItem::new_string("https://twofold.example/share".into()));
            this.toast = Some(Toast::new("link", "Link copied", ""));
            cx.notify();
        }));
        let body = col()
            .child(
                field(48.)
                    .gap_3()
                    .border_color(rgb(LINE))
                    .bg(rgb(SUB))
                    .child(icon("link", 16., MUTE))
                    .child(self.select(which, &access[0], &access, 230., cx))
                    .child(div().flex_1())
                    .child(copy),
            )
            .child(dashed_line().flex_none())
            .child(
                col()
                    .flex_none()
                    .gap_2()
                    .child(heading("People with access"))
                    .child(
                        field(38.)
                            .gap(px(10.))
                            .child(icon("search", 16., MUTE))
                            .child(self.input("share", "Add people by name or email", window, cx)),
                    )
                    .children(found)
                    .children(people)
                    .children(nobody),
            );
        let done = button("share-done", None, "Done", Style::Solid).on_click(Self::on(cx, |this| this.dialog = None));
        let title = format!("Share {what}");
        let detail = if page.is_some() { "Anyone who can edit writes in it with you" } else { "Anyone you add sees changes as they sync" };
        self.dialog_frame(480., "share", title, detail, body, None, vec![done], cx)
    }

    // ---- Devices ----

    fn connect_dialog(&self, cx: &mut Context<Self>) -> Div {
        let digits = self.data.code.chars().enumerate().map(|(i, digit)| {
            row()
                .w(px(52.))
                .h(px(60.))
                .when(i == 3, |d| d.ml(px(16.)))
                .justify_center()
                .rounded(px(10.))
                .border_1()
                .border_color(rgb(LINE2))
                .bg(rgb(SUB))
                .text_size(px(28.))
                .font_weight(FontWeight::MEDIUM)
                .child(digit.to_string())
        });
        let digits: Vec<_> = digits.collect();
        let code = col()
            .flex_none()
            .items_center()
            .gap_3()
            .child(row().gap_2().children(digits))
            .child(note(format!("Works once, until {}", self.data.code_until)));
        let waiting = self.data.waiting.as_ref().map(|device| {
            let connect = button("connect-waiting", None, "Connect", Style::Outline).on_click(Self::on(cx, Self::connect_waiting));
            labelled("Waiting on your network", card().rounded(px(10.)).child(
                row()
                    .h(px(52.))
                    .pl(px(14.))
                    .pr(px(10.))
                    .gap_3()
                    .child(icon(crate::devices::device_icon(device.kind), 18., MUTE))
                    .child(stack(device.name.clone(), format!("{}, signed in as you", device.system)).flex_1())
                    .child(connect),
            ))
        });
        let copy = button("copy-code", None, "Copy code", Style::Solid).on_click(cx.listener(|this, _, _, cx| {
            this.copy_text(this.data.code.to_string(), "Code copied", cx);
            cx.notify();
        }));
        let detail = "Open Renao on it, choose Connect, and enter this code";
        let body = col().child(code.pt_1()).children(waiting);
        self.dialog_frame(480., "monitor-smartphone", "Connect a device", detail, body, None, vec![self.cancel(cx), copy], cx)
    }

    fn keeps_dialog(&self, i: usize, cx: &mut Context<Self>) -> Div {
        let Some(device) = self.data.devices.get(i) else { return div() };
        let rows = self.libraries().enumerate().map(|(n, at)| {
            let library = self.library_at(at);
            card_row(n, 40.)
                .px(px(14.))
                .child(self.tick(n, cx).h_full().flex_1().child(div().flex_1().child(library.name.clone())))
                .child(note(library.files_count.clone()))
        });
        let rows: Vec<_> = rows.collect();
        let save = button("save-keeps", None, "Save", Style::Solid).on_click(Self::on(cx, move |this| {
            let names = this.libraries().map(|at| this.library_at(at).name.clone());
            let keeps = names.zip(&this.ticks).filter(|(_, on)| **on).map(|(name, _)| name).collect();
            if let Some(device) = this.data.devices.get_mut(i) {
                device.keeps = keeps;
                let title = format!("{} is changing what it keeps", device.name);
                this.toast = Some(Toast::new("monitor-smartphone", title, ""));
            }
            this.dialog = None;
        }));
        let body = col().child(labelled("Libraries to keep on it", card().children(rows)));
        let title = format!("What {} keeps", device.name);
        let detail = "Anything not ticked stays in the cloud and opens from there";
        self.dialog_frame(480., crate::devices::device_icon(device.kind), title, detail, body, None, vec![self.cancel(cx), save], cx)
    }

    // ---- Moving ----

    fn move_dialog(&self, back: bool, window: &Window, cx: &mut Context<Self>) -> Div {
        let wanted = self.typed("find-folder").to_lowercase();
        let here = (!back).then(|| self.folder());
        let mut rows: Vec<AnyElement> = Vec::new();
        for at in self.libraries() {
            let top: Folder = (at, Vec::new());
            let open = !wanted.is_empty() || self.unfolded.contains(&at) || self.adding_to.0 == at;
            let mut inner = Vec::new();
            self.tree_rows(&top, &wanted, &here, back, &mut inner, cx);
            let matches = self.library_at(at).name.to_lowercase().contains(&wanted);
            if matches || !inner.is_empty() {
                rows.push(self.tree_row(top, 0, open, !self.library_at(at).files.iter().any(|f| f.folder), &here, cx));
                if open {
                    rows.extend(inner);
                }
            }
        }
        let count = self.selected.len();
        let what = if let [one] = self.selected.as_slice() { one.to_string() } else { format!("{count} files") };
        let to = self.adding_to.clone();
        let place = self.folder_name(&to);
        let who = match self.shared_names(to.0) {
            Some(who) => format!("{who} can already open {place}."),
            None => format!("Only you can open {place}."),
        };
        let nothing = rows.is_empty().then(|| note("No folder has that name").px_4().py_3());
        let tree = card().flex_none().py_1().children(rows).children(nothing);
        let body = col()
            .child(
                field(36.)
                    .gap(px(10.))
                    .child(icon("search", 16., MUTE))
                    .child(self.input("find-folder", "Find a folder", window, cx)),
            )
            .child(tree)
            .child(note(who).flex_none());
        let ready = here.as_ref() != Some(&to);
        let label = if back { "Put back here" } else { "Move here" };
        let go = button("move-here", None, label, Style::Solid).when(!ready, |d| d.opacity(0.5)).on_click(Self::on(
            cx,
            move |this| {
                if !ready {
                    return;
                }
                this.dialog = None;
                if back {
                    this.put_back(Some(to.clone()));
                } else {
                    let (from, names) = (this.folder(), this.selected.clone());
                    this.move_files(&from, &names, &to, false);
                }
            },
        ));
        let new = button("move-new", Some("folder-plus"), "New folder", Style::Ghost).on_click(Self::on(cx, |this| {
            let typed = this.typed("find-folder").to_string();
            let folder = this.empty_folder(if typed.is_empty() { "Untitled folder" } else { &typed });
            let to = this.adding_to.clone();
            let made = this.put(&to, vec![folder]);
            this.adding_to = (to.0, [to.1.as_slice(), &made].concat());
            this.fill("find-folder", "", false);
        }));
        let (title, detail) = if back {
            (format!("Put back {what}"), "Choose where it goes".to_string())
        } else {
            (format!("Move {what}"), format!("From {}", self.folder_name(&self.folder())))
        };
        self.dialog_frame(480., "folder-input", title, detail, body, Some(new), vec![self.cancel(cx), go], cx)
    }

    fn tree_rows(&self, parent: &Folder, wanted: &str, here: &Option<Folder>, back: bool, out: &mut Vec<AnyElement>, cx: &mut Context<Self>) {
        let files = self.library_at(parent.0).folder(&parent.1);
        for folder in files.into_iter().flatten().filter(|f| f.folder) {
            // A folder can't move into itself.
            if !back && Some(parent) == here.as_ref() && self.selected.contains(&folder.name) {
                continue;
            }
            let at: Folder = (parent.0, [parent.1.as_slice(), std::slice::from_ref(&folder.name)].concat());
            let mut inner = Vec::new();
            self.tree_rows(&at, wanted, here, back, &mut inner, cx);
            let open = !wanted.is_empty() || (self.adding_to.0 == at.0 && self.adding_to.1.starts_with(&at.1));
            if folder.name.to_lowercase().contains(wanted) || !inner.is_empty() {
                let depth = at.1.len();
                out.push(self.tree_row(at, depth, open, !folder.files.iter().any(|f| f.folder), here, cx));
                if open {
                    out.extend(inner);
                }
            }
        }
    }

    fn tree_row(&self, at: Folder, depth: usize, open: bool, leaf: bool, here: &Option<Folder>, cx: &mut Context<Self>) -> AnyElement {
        let on = self.adding_to == at;
        let library = self.library_at(at.0);
        let folder = library.at(&at.1);
        let cloud = !folder.map_or(library.local, |f| f.place.local);
        let about = match folder {
            Some(f) => f.size.split(", ").next().unwrap_or_default().to_string(),
            None => library.files_count.to_string(),
        };
        let (label, ink) = match () {
            _ if here.as_ref() == Some(&at) => ("They're here now".to_string(), MUTE),
            _ if on => (about, ACCENT_INK),
            _ if cloud => ("Cloud only".into(), MUTE),
            _ => (about, MUTE),
        };
        let to = at.clone();
        tree_line(format!("tree {at:?}"), depth, open, leaf, on, self.folder_name(&at), text(SMALL, ink, label))
            .on_click(Self::on(cx, move |this| this.adding_to = to.clone()))
            .into_any_element()
    }

    // ---- Uploads that need help ----

    fn find_dialog(&self, cx: &mut Context<Self>) -> Div {
        let title = "Night lighting sketch.psd isn't where it was";
        let found = self.choice == 0;
        let first = row()
            .id("found")
            .p(px(10.))
            .pl(px(14.))
            .gap_3()
            .cursor_pointer()
            .when(found, |d| d.bg(rgb(TINT)))
            .child(round_button("found-dot", found))
            .child(self.picture_of("Night lighting v2.psd").map_or(div(), |path| {
                div().w(px(66.)).h(px(40.)).flex_none().child(
                    img(path).size_full().rounded(px(5.)).object_fit(ObjectFit::Cover),
                )
            }))
            .child(quiet_stack("Night lighting v2.psd, on your Desktop", "Same contents, so the upload continues at 43%").flex_1())
            .on_click(Self::on(cx, |this| this.choice = 0));
        let rest = [
            ("Choose another file", "If it's different, it uploads from the start"),
            ("Stop uploading it", "The 41 MB already sent is removed"),
        ];
        let rest = rest.iter().enumerate().map(|(i, (title, detail))| {
            let i = i + 1;
            let on = self.choice == i;
            row()
                .id(("find", i))
                .px(px(14.))
                .py(px(9.))
                .gap_3()
                .border_t_1()
                .border_color(rgb(LINE))
                .cursor_pointer()
                .when(on, |d| d.bg(rgb(TINT)))
                .child(round_button(("find-dot", i), on))
                .child(quiet_stack(*title, *detail).flex_1())
                .on_click(Self::on(cx, move |this| this.choice = i))
        });
        let rest: Vec<_> = rest.collect();
        let body = col().child(card().flex_none().child(first).children(rest));
        let label = ["Use this file", "Choose a file", "Stop uploading"][self.choice.min(2)];
        let go = button("find-go", None, label, Style::Solid).on_click(Self::on(cx, |this| match this.choice {
            2 => this.unstick(data::Fix::Find, false),
            _ => this.unstick(data::Fix::Find, true),
        }));
        let detail = "The upload stopped at 43%, 41 of 96 MB";
        self.dialog_frame(480., "search", title, detail, body, None, vec![self.cancel(cx), go], cx)
    }

    /// Lets a stuck upload go on, or drops it.
    pub fn unstick(&mut self, fix: data::Fix, go_on: bool) {
        self.dialog = None;
        let sync = &mut self.data.sync;
        let Some(i) = sync.stuck.iter().position(|s| s.fix == Some(fix)) else { return };
        let stuck = sync.stuck.remove(i);
        if go_on {
            sync.active.push(data::Transfer {
                name: stuck.name,
                folder: stuck.folder,
                up: true,
                detail: stuck.kept.replace(" kept", "").into(),
                progress: stuck.progress,
                before: stuck.progress,
                checking: false,
                time: "Starting".into(),
                at: None,
            });
        }
    }

    fn cloud_dialog(&self, cx: &mut Context<Self>) -> Div {
        const CHOICES: [(&str, &str, u32); 3] = [
            ("Recently deleted", "Goes for good, for everyone", 26),
            ("Versions older than a year", "The latest version of each file stays", 14),
            ("Old projects", "2,310 files, not opened since March", 88),
        ];
        let rows = CHOICES.iter().enumerate().map(|(i, (title, detail, size))| {
            card_row(i, 48.)
                .px(px(14.))
                .child(self.tick(i, cx).h_full().flex_1().child(quiet_stack(*title, *detail)))
                .child(note(format!("{size} GB")))
        });
        let rows: Vec<_> = rows.collect();
        let freed: u32 = CHOICES.iter().zip(&self.ticks).filter(|(_, on)| **on).map(|((.., size), _)| size).sum();
        let enough = freed >= 16;
        let result = if enough {
            "That leaves room for Time-lapse video, and its upload continues at 7%.".to_string()
        } else {
            format!("Time-lapse video needs {} GB more than that.", 16 - freed)
        };
        let body = col()
            .child(
                col()
                    .flex_none()
                    .gap_2()
                    .child(bar(10., &[(498. / 500., ACCENT)]))
                    .child(note(format!("498 of 500 GB used by {}", self.data.team.name))),
            )
            .child(card().flex_none().children(rows))
            .child(note(result).flex_none());
        let go = button("free-up", None, format!("Free up {freed} GB"), Style::Solid)
            .when(!enough, |d| d.opacity(0.5))
            .on_click(Self::on(cx, move |this| {
                if enough {
                    if this.ticks[0] {
                        this.data.deleted.clear();
                    }
                    this.unstick(data::Fix::Space, true);
                }
            }));
        let detail = "Time-lapse video needs 17.2 GB more, and 2 GB is left";
        self.dialog_frame(480., "cloud", "There isn't enough cloud space", detail, body, None, vec![self.cancel(cx), go], cx)
    }

    // ---- Merging ----

    fn merge_dialog(&self, cx: &mut Context<Self>) -> Div {
        const WET: &str = "The north border stays wet for two days after rain.";
        const CLAY: &str = "Clay starts 40 cm down.";
        const COMPOST: &str = "Work 5 cm of compost into the top 20 cm before planting.";
        const YOURS: u32 = 0x4a83f0;
        const THEIRS: u32 = 0xe8893a;
        let line = |words: &'static str, mark: Option<u32>| {
            div()
                .px_2()
                .py(px(3.))
                .rounded(px(3.))
                .text_size(px(NOTE))
                .line_height(px(17.))
                .text_color(rgb(if mark.is_some() { 0x17181b } else { 0x5a5d66 }))
                .when_some(mark, |d, color| d.bg(alpha(color, 0.24)).border_l_2().border_color(rgb(color)))
                .child(words)
        };
        let sheet = || col().rounded(px(8.)).p(px(14.)).gap_2().bg(rgb(0xe4e5e8));
        let side = |id: &str, title: &'static str, when: &'static str, page: Div| {
            col()
                .flex_1()
                .min_w_0()
                .gap_2()
                .child(
                    row()
                        .gap_2()
                        .child(avatar_of(self.person(id), 22.))
                        .child(div().flex_1().child(title))
                        .child(note(when)),
                )
                .child(page.flex_1())
        };
        let joining = canvas(
            |_, _, _| (),
            |bounds, _, window, _| {
                let (w, h) = (f32::from(bounds.size.width), f32::from(bounds.size.height));
                let p = |x: f32, y: f32| bounds.origin + point(px(x), px(y));
                for (x, color) in [(w * 0.25, YOURS), (w * 0.75, THEIRS)] {
                    let mut path = PathBuilder::stroke(px(1.5));
                    path.move_to(p(x, 0.));
                    path.cubic_bezier_to(p(w / 2., h), p(x, h * 0.7), p(w / 2., h * 0.3));
                    if let Ok(path) = path.build() {
                        window.paint_path(path, rgb(color));
                    }
                }
            },
        );
        let joining = div()
            .relative()
            .h(px(44.))
            .flex_none()
            .child(joining.absolute().size_full())
            .child(row().absolute().bottom(px(-4.)).w_full().justify_center().child(div().size(px(9.)).rounded_full().border(px(1.5)).border_color(rgb(INK)).bg(rgb(PANEL))));
        let body = col().child(
            col()
                .flex_none()
                .child(
                    div()
                        .flex()
                        .gap(px(20.))
                        .child(side("PN", "Your edit", "13:40", sheet().child(line(WET, Some(YOURS))).child(line(CLAY, None))))
                        .child(side("MO", "Marcus's edit", "13:52", sheet().child(line(CLAY, None)).child(line(COMPOST, Some(THEIRS))))),
                )
                .child(joining)
                .child(
                    sheet()
                        .mt(px(4.))
                        .child(line(WET, Some(YOURS)))
                        .child(line(CLAY, None))
                        .child(line(COMPOST, Some(THEIRS))),
                ),
        );
        let body = body.child(ok_line("The edits are in different paragraphs, so nothing gets lost"));
        let settle = |this: &mut Self, title: &'static str| {
            this.data.sync.conflict = None;
            this.dialog = None;
            this.toast = Some(Toast::new("git-merge", title, ""));
        };
        let both = button("merge-separate", Some("copy"), "Keep both as separate files", Style::Ghost)
            .on_click(Self::on(cx, move |this| settle(this, "Both edits are kept as separate files")));
        let go = button("merge", None, "Merge both", Style::Solid)
            .on_click(Self::on(cx, move |this| settle(this, "Both edits are in Soil report.docx")));
        let detail = "You both changed it before it synced";
        self.dialog_frame(680., "git-merge", "Merge two edits of Soil report.docx", detail, body, Some(both), vec![self.cancel(cx), go], cx)
    }

    // ---- Questions ----

    fn question(&self, cx: &mut Context<Self>) -> Div {
        let first = |id: &str| self.person(id).name.split(' ').next().unwrap_or_default().to_string();
        let (title, detail, label, danger): (String, String, String, bool) = match self.dialog.as_ref() {
            Some(Dialog::GoBack(file, i)) => {
                let history = self.data.versions.get(file);
                let number = |i: usize| history.and_then(|h| h.versions.get(i)).map(|v| v.id.trim_start_matches('v').to_string()).unwrap_or_default();
                let (old, now) = (number(*i), number(history.map_or(0, |h| h.newest)));
                let file = history.map(|h| &h.name).filter(|name| !name.is_empty()).unwrap_or(file);
                (
                    format!("Go back to version {old}?"),
                    format!("{file} will look the way it did then. Version {now} stays in the history, so you can return to it."),
                    format!("Go back to version {old}"),
                    false,
                )
            }
            Some(&Dialog::Leave(at)) => {
                let library = self.library_at(at);
                let who = self.shared_names(at);
                if at.0 == 0 {
                    let others = who.map_or("You can't undo this.".into(), |who| format!("{who} lose it too, and you can't undo this."));
                    let title = format!("Delete {}?", library.name);
                    (title, format!("{} and their past versions go for good. {others}", library.files_count), "Delete library".into(), true)
                } else {
                    let who = who.unwrap_or("the others".into());
                    (
                        format!("Leave {}?", library.name),
                        format!("Its {} go from this computer. Nothing changes for {who}, and any of them can add you back.", library.files_count),
                        "Leave library".into(),
                        true,
                    )
                }
            }
            Some(Dialog::Remove(id)) => {
                let who = first(id);
                let count = self.libraries().filter(|at| self.library_at(*at).shared_with.contains(id)).count();
                let libraries = if count == 1 { "the shared library".into() } else { format!("the {count} shared libraries") };
                (
                    format!("Remove {who} from {}?", self.data.team.name),
                    format!("{who} won't be able to open {libraries}. The files {who} added stay where they are."),
                    format!("Remove {who}"),
                    true,
                )
            }
            Some(Dialog::DeleteNote(id)) => {
                let inner = self.with_inner(id);
                // Cards belong to their board, so only pages are worth naming.
                let pages: Vec<_> = inner.iter().filter(|i| *i == id || self.note_at(i).is_some_and(|n| n.card.is_none())).collect();
                let inside = match pages.as_slice() {
                    [_] | [] => String::new(),
                    [_, one] => format!("{} is inside it and goes too. ", self.note_title(one)),
                    [_, rest @ ..] => format!("The {} pages inside it go too. ", rest.len()),
                };
                let busy = self.data.people.iter().filter(|p| p.id != self.data.user && self.is_here(p));
                let busy: Vec<&str> =
                    busy.filter(|p| p.open.iter().any(|d| matches!(&d.sheet, Sheet::Note(n) if inner.contains(n)))).map(Person::first).collect();
                let busy = match busy.as_slice() {
                    [] => String::new(),
                    [one] => format!("{one} is in it now. "),
                    several => format!("{} are in it now. ", listed(several)),
                };
                let back = if inner.len() > 1 { "You can put them back from Recently deleted." } else { "You can put it back from Recently deleted." };
                (format!("Delete {}?", self.note_title(id)), format!("{inside}{busy}{back}"), "Delete note".into(), true)
            }
            Some(Dialog::DeleteInUse) => {
                let used: Vec<&SharedString> = self.selected.iter().filter(|f| !self.others_in(f).is_empty()).collect();
                let mut who: Vec<String> = used.iter().flat_map(|f| self.others_in(f)).collect();
                who.sort();
                who.dedup();
                let who = format!("{} {}", listed(&who), if who.len() == 1 { "has" } else { "have" });
                let count = self.selected.len();
                let title = match self.selected.as_slice() {
                    [one] => format!("Delete {one} while people are in it?"),
                    _ => format!("Delete {count} files while people are in them?"),
                };
                let (what, closes, it) = match used.as_slice() {
                    [_] if count == 1 => ("it".to_string(), "the file closes", "it"),
                    [one] => (one.to_string(), "the file closes", "them"),
                    several => (format!("{} of them", several.len()), "the files close", "them"),
                };
                let detail = format!("{who} {what} open. Their changes are saved as a last version, then {closes}. You can put {it} back from Recently deleted.");
                (title, detail, if count == 1 { "Delete file".into() } else { format!("Delete {count} files") }, true)
            }
            Some(&Dialog::Disconnect(i)) => {
                let name = self.data.devices.get(i).map(|d| d.name.clone()).unwrap_or_default();
                let detail = "It stops getting changes. The files already on it stay there, and everything stays in the cloud. You can connect it again with a code.";
                (format!("Disconnect {name}?"), detail.into(), "Disconnect".into(), true)
            }
            Some(Dialog::DeleteOnDisk { paths, unsent }) => {
                let (title, detail, label) = lost_words(paths, unsent);
                (title, detail, label, true)
            }
            Some(Dialog::DeleteForGood) => {
                let count = self.selected.len();
                let (it, whose) = if count == 1 { ("it", "its") } else { ("them", "their") };
                let what = match self.selected.as_slice() {
                    [one] => one.to_string(),
                    [one, two] => format!("{one} and {two}"),
                    _ => format!("{count} files"),
                };
                (
                    format!("Delete {} for good?", if count == 1 { what.clone() } else { format!("{count} files") }),
                    format!("{what} will go from every computer and the cloud, along with {whose} past versions. You can't undo this or get {it} back."),
                    "Delete for good".into(),
                    true,
                )
            }
            _ => (
                "Sign out while files are syncing?".into(),
                format!(
                    "{} haven't finished. They pick up where they stopped when you sign in again. Files on this computer stay here.",
                    crate::sync::files(self.data.sync.count())
                ),
                "Sign out".into(),
                false,
            ),
        };
        let go = button("answer", None, label, if danger { Style::Danger } else { Style::Solid })
            .on_click(cx.listener(|this, _, _, cx| {
                this.answer(cx);
                cx.notify();
            }));
        self.outer(420.).child(
            card()
                .rounded(px(12.))
                .p(px(20.))
                .gap(px(20.))
                .child(
                    col()
                        .gap(px(6.))
                        .child(div().font_weight(FontWeight::SEMIBOLD).child(title))
                        .child(div().text_color(rgb(MUTE)).line_height(px(18.)).child(detail)),
                )
                .child(row().gap_2().justify_end().child(self.cancel(cx)).child(go)),
        )
    }

    /// Yes to the open question.
    pub fn answer(&mut self, cx: &mut Context<Self>) {
        let Some(dialog) = self.dialog.take() else { return };
        match dialog {
            Dialog::GoBack(file, i) => {
                let real = self.data.versions.get(&file).and_then(|h| Some((h.at.clone()?, h.versions.get(i)?.number)));
                if let Some((at, number)) = real {
                    return self.go_back_to(at, number, cx);
                }
                let id = self.data.versions.get(&file).map(|h| h.versions[i].id.trim_start_matches('v').to_string());
                let title = format!("{file} is back at version {}", id.unwrap_or_default());
                self.toast = Some(Toast::new("undo-2", title, ""));
            }
            Dialog::Leave((g, l)) => {
                let library = self.data.groups[g].libraries.remove(l);
                // Every place kept by its number may now mean another library.
                self.unfolded.clear();
                self.back.clear();
                self.forward.clear();
                self.path.clear();
                let first = self.libraries().next();
                self.library = first.unwrap_or((0, 0));
                self.data.shared.retain(|s| s.name != library.name);
                self.data.notes.retain(|n| n.space != library.name);
                self.data.home.pinned.retain(|p| p.path.first() != Some(&library.name));
                self.go(Screen::AllFiles);
                self.back.clear();
                let verb = if g == 0 { "deleted" } else { "is off your list" };
                self.toast = Some(Toast::new("folder", format!("{} {verb}", library.name), ""));
            }
            Dialog::Remove(id) => {
                for library in self.data.groups.iter_mut().flat_map(|g| &mut g.libraries) {
                    library.shared_with.retain(|p| *p != id);
                }
                let at = self.data.people.iter().position(|p| p.id == id);
                if let Some(person) = at.map(|at| self.data.people.remove(at)) {
                    self.toast = Some(Toast::new("users", format!("{} is off the team", person.name), ""));
                    // Their name is still needed next to their changes.
                    self.data.contacts.push(person);
                }
            }
            Dialog::DeleteForGood => {
                let names = std::mem::take(&mut self.selected);
                self.data.deleted.retain(|d| !names.contains(&d.file.name));
                let what = if let [one] = names.as_slice() { one.to_string() } else { format!("{} files", names.len()) };
                self.toast = Some(Toast::new("trash-2", format!("{what} deleted for good"), ""));
            }
            Dialog::DeleteOnDisk { paths, unsent } => self.delete_on_disk(paths, unsent, cx),
            Dialog::DeleteNote(id) => self.delete_note(&id),
            Dialog::DeleteInUse => self.delete_chosen(),
            Dialog::Disconnect(i) => self.disconnect(i),
            _ => self.sign_out(cx),
        }
    }

    fn look_dialog(&self, file: &SharedString, cx: &mut Context<Self>) -> Div {
        let found = self.here().iter().find(|f| f.name == *file && self.screen != Screen::Deleted);
        let found = found.or_else(|| self.data.deleted.iter().find(|d| d.id() == *file).map(|d| &d.file));
        let real = self.data.deleted.iter().find(|d| d.at.is_some() && d.id() == *file);
        let detail = found.map_or(String::new(), |f| match &f.about {
            Some(about) => format!("{}, {about}", f.size),
            None if real.is_some() => f.size.to_string(),
            None => format!("{}, changed {}", f.size, f.changed),
        });
        let file = real.map_or(file, |d| &d.file.name);
        let folder = found.is_some_and(|f| f.folder);
        let tall = (f32::from(self.viewport.height) - 260.).min(440.);
        let body = col().child(
            row()
                .h(px(tall))
                .flex_none()
                .justify_center()
                .rounded(px(8.))
                .overflow_hidden()
                .bg(rgb(SUB))
                .child(match self.picture_of(file) {
                    Some(path) => img(path).size_full().object_fit(ObjectFit::Contain).into_any_element(),
                    None => type_icon(file, folder, true, 56.).into_any_element(),
                }),
        );
        let file_name = file.clone();
        let versions = button("look-versions", Some("history"), "Version history", Style::Outline).on_click(Self::on(cx, move |this| {
            this.dialog = None;
            this.go(Screen::Versions(file_name.clone()));
        }));
        let done = button("look-done", None, "Done", Style::Solid).on_click(Self::on(cx, |this| this.dialog = None));
        let mut right = vec![done];
        if self.screen == Screen::Library && !folder {
            right.insert(0, versions);
        }
        let share = (self.screen == Screen::Library)
            .then(|| button("look-share", Some("share"), "Share", Style::Ghost).on_click(Self::run(cx, Act::Share)));
        self.dialog_frame(680., "eye", file.clone(), detail, body, share, right, cx)
    }
}
