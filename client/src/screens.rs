//! One method per screen. Each returns the content of the main panel.

use gpui::{
    AnyElement, Context, Div, FontWeight, MouseButton, SharedString, StyledText, Window, div, img, prelude::*,
    px, rgba,
};

use crate::{
    Renao, Screen,
    data::{Branch, Change, Event, File, FileHistory, Fix, Kind, OfflineFile, Place, Sheet, Stuck, SyncFolder, Transfer},
    dialogs::{Dialog, field},
    libraries::{couldnt_use, warning},
    menus::{Act, MenuKind},
    ui::*,
};

/// Width of the column that holds a file's star.
pub const STAR: f32 = 48.;
pub fn header(title: impl Into<SharedString>, subtitle: Div, actions: Div) -> Div {
    row()
        .h(px(56.))
        .pl(px(24.))
        .pr(px(20.))
        .gap_4()
        .flex_none()
        .justify_between()
        .border_b_1()
        .border_color(rgb(LINE))
        .child(
            col()
                .min_w_0()
                .child(
                    text(TITLE, INK, title).line_height(px(21.)).font_weight(FontWeight::SEMIBOLD),
                )
                .child(subtitle),
        )
        .child(actions.flex_none().gap_2())
}

pub fn note(content: impl Into<SharedString>) -> Div {
    text(NOTE, MUTE, content)
}

pub fn screen(header: Div, content: impl IntoElement) -> AnyElement {
    col().size_full().child(header).child(content).into_any_element()
}

pub fn matches(place: Place, filter: &str) -> bool {
    match filter {
        "On this computer" => place.local,
        "Cloud only" => place.cloud && !place.local,
        "Not backed up" => place.local && !place.cloud,
        _ => true,
    }
}

impl Renao {
    // ---- Files ----

    pub fn all_files(&self, cx: &mut Context<Self>) -> AnyElement {
        let widths = self.columns([230., 272., 167.]);
        let groups = self.data.groups.iter().enumerate().map(|(g, group)| {
            let rows = group.libraries.iter().enumerate().map(|(l, library)| {
                let detail = format!("{}, {}", library.files_count, library.size);
                table_row(&widths, ROW, vec![
                    self.file_cell(&library.name, true, library.local, detail),
                    library_status(library.syncing, library.local).into_any_element(),
                    note(library.latest.clone()).into_any_element(),
                    div()
                        .pl(px(3.))
                        .child(switch(("keep", g * 100 + l), library.local).on_click(Self::on(
                            cx,
                            move |this| this.data.groups[g].libraries[l].local ^= true,
                        )))
                        .into_any_element(),
                ])
                .id(("library", g * 100 + l))
                .cursor_pointer()
                .hover(|s| s.bg(rgb(SUB)))
                .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Library((g, l)), cx))
                .on_click(Self::on(cx, move |this| this.visit((g, l), Vec::new())))
            });
            section(group.name.clone(), 5.)
                .child(table(
                    Some(table_head(&widths, &["Name", "Status", "Latest change", "On this computer"])),
                    rows.collect::<Vec<_>>(),
                ))
        });
        let groups: Vec<_> = groups.collect();
        screen(
            header(
                "All files",
                note("Choose which libraries to keep on this computer"),
                row().child(button("new-library", Some("plus"), "New library", Style::Solid).on_click(Self::run(cx, Act::NewLibrary))),
            ),
            page().gap(px(28.)).children(groups),
        )
    }

    /// The cells every file table shares. The caller adds the star.
    fn file_row(&self, widths: &[f32; 4], file: &File) -> Div {
        table_row(&widths[..3], ROW, vec![
            self.file_cell(&file.name, file.folder, file.place.local, file.size.clone()),
            self.file_status(file).into_any_element(),
            self.label_tag(&file.label).into_any_element(),
            note(file.changed.clone()).into_any_element(),
        ])
    }

    pub fn favourites(&self, cx: &mut Context<Self>) -> AnyElement {
        let [status, label, changed] = self.columns([230., 146., 157.]);
        let widths = [status, label, changed, STAR];
        let (mut folders, mut files) = (Vec::new(), Vec::new());
        let folder_card = |title: &SharedString, detail: &SharedString, star: Div| {
            card().flex_row().items_center().h(px(52.)).pl_3().pr(px(2.)).gap_3().cursor_pointer().child(type_icon("", true, true, 28.)).child(
                stack(title.clone(), detail.clone()).flex_1(),
            ).child(star)
        };
        for (g, group) in self.data.groups.iter().enumerate() {
            for (l, library) in group.libraries.iter().enumerate() {
                if library.starred {
                    let star = star(("star-library", g * 100 + l), true)
                        .on_click(Self::on(cx, move |this| this.data.groups[g].libraries[l].starred = false));
                    let card = folder_card(&library.name, &library.files_count, div().px(px(10.)).child(star));
                    folders.push(card.id(("favourite", g * 100 + l)).on_click(Self::on(cx, move |this| this.visit((g, l), Vec::new()))));
                }
            }
        }
        for (folder, file) in self.everything().into_iter().filter(|(_, f)| f.starred) {
            let star = self.file_star(folder.clone(), file, cx);
            let (at, name) = (folder, file.name.clone());
            if file.folder {
                let path = [at.1.as_slice(), &[name]].concat();
                let card = folder_card(&file.name, &file.size, star).id(SharedString::from(format!("{at:?}{}", file.name)));
                folders.push(card.on_click(Self::on(cx, move |this| this.visit(at.0, path.clone()))));
            } else {
                let line = self.file_row(&widths, file).child(star).id(SharedString::from(format!("{at:?}{name}")));
                let line = line.cursor_pointer().hover(|s| s.bg(rgb(SUB)));
                files.push(line.on_click(Self::on(cx, move |this| this.show(at.clone(), name.clone()))));
            }
        }
        let keep = self.data.settings.keep_favourites;
        screen(
            header(
                "Favourites",
                note("The files and folders you open most"),
                row().child(note("Keep on this computer")).child(switch("keep-favourites", keep).on_click(
                    Self::on(cx, |this| this.data.settings.keep_favourites ^= true),
                )),
            ),
            page()
                .child(section("Folders", 12.).child(div().grid().grid_cols(3).gap_3().children(folders)))
                .child(
                    section("Files", 4.).child(table(
                        Some(table_head(&widths, &["Name", "Status", "Label", "Changed", ""])),
                        files,
                    )),
                ),
        )
    }

    // ---- Syncing ----

    pub fn syncing(&self, cx: &mut Context<Self>) -> AnyElement {
        let sync = &self.data.sync;
        if sync.stopped {
            let detail = "Start the daemon to go on. Changes wait here until then.";
            let what = col().flex_1().min_w_0().child(name("Syncing isn't running on this computer")).child(note(detail));
            let why = card_row(0, 56.).px(px(14.)).gap_3().child(tile_of("triangle-alert", WARN)).child(what);
            return screen(header("Syncing", note(crate::sync::summary(sync)), row()), page().child(card().flex_none().child(why)));
        }
        let narrow = self.narrow();
        let first = |i: usize, icon_name, color, title: SharedString, detail: SharedString, actions: Div| {
            card().flex_none().child(
                card_row(i, 56.)
                    .gap_3()
                    .child(tile_of(icon_name, color))
                    .child(col().flex_1().min_w_0().child(name(title)).child(note(detail)))
                    .child(actions.flex_none().gap_2()),
            )
        };
        let notice = sync.notice.as_ref().map(|notice| {
            let close = icon_button("notice-close", "x", MUTE)
                .aria_label("Close")
                .on_click(Self::on(cx, |this| this.data.sync.notice = None));
            first(0, "refresh-cw", ACCENT_INK, notice.title.clone(), notice.detail.clone(), row().child(close))
        });
        let conflict = sync.conflict.as_ref().map(|conflict| {
            let actions = conflict.actions.iter().map(|a| {
                let merge = a.starts_with("Merge");
                button(a.clone(), None, a.clone(), Style::Outline).on_click(Self::on(cx, move |this| {
                    if merge {
                        this.open(Dialog::Merge);
                    } else {
                        this.data.sync.conflict = None;
                    }
                }))
            });
            let actions = row().children(actions.collect::<Vec<_>>());
            first(0, "triangle-alert", ORANGE, conflict.title.clone(), conflict.detail.clone(), actions)
        });

        let direction = |t: &Transfer| if t.up { ("arrow-up", "Upload") } else { ("arrow-down", "Download") };
        let widths = self.columns([188., 335., 136.]);
        let transfer = |t: &Transfer, waiting: bool| {
            let (icon_name, verb) = direction(t);
            let doing = match () {
                _ if waiting => status("arrow-up", MUTE, "Up next"),
                _ if sync.paused => status(icon_name, MUTE, "Paused"),
                _ if t.checking => status("search", MUTE, "Checking"),
                _ => row().gap(px(7.)).child(icon(icon_name, 16., ACCENT_INK)).child(note(format!("{verb}ing"))),
            };
            let (before, all) = (t.before as f32 / 100., t.progress as f32 / 100.);
            // A pause keeps what was sent, but nothing moves.
            let color = if sync.paused { MUTE } else { ACCENT };
            let progress = if waiting {
                note(if narrow { "Changed part only, 16 KB" } else { "Only the part you changed, 16 of 88 KB" }).into_any_element()
            } else {
                row()
                    .w_full()
                    .gap_3()
                    .child(bar(6., &[(before, ACCENT_INK), (all - before, color)]).flex_1())
                    .child(text(NOTE, INK, if t.checking { String::new() } else { format!("{}%", t.progress) }).w(px(36.)))
                    .into_any_element()
            };
            table_row(&widths, ROW, vec![
                self.file_cell(&t.name, t.folder, true, t.detail.clone()),
                doing.into_any_element(),
                progress,
                note(t.time.clone()).into_any_element(),
            ])
        };
        let resumed = sync.active.iter().any(|t| t.before > 0);
        let title = if resumed { "Continuing" } else { "In progress" };
        let swatch = |color: Option<Color>, label: &'static str| {
            let mark = div().w(px(12.)).h(px(6.)).rounded(px(2.)).overflow_hidden();
            let mark = match color {
                Some(color) => mark.bg(rgb(color)),
                None => mark.bg(rgb(HOVER)).child(hatch(LINE2).size_full()),
            };
            row().gap(px(6.)).child(mark).child(text(SMALL, MUTE, label))
        };
        let legend = resumed.then(|| {
            row()
                .gap_4()
                .child(swatch(Some(ACCENT_INK), "Sent before it closed"))
                .child(swatch(Some(ACCENT), "Sent since"))
                .child(swatch(None, "Still to send"))
        });
        let active = (!sync.active.is_empty()).then(|| {
            col()
                .flex_none()
                .gap(px(5.))
                .child(row().justify_between().child(heading(title)).children(legend))
                .child(table(
                    Some(table_head(&widths, &["Name", "Direction", "Progress", "Time left"])),
                    sync.active.iter().map(|t| transfer(t, false)),
                ))
        });
        let changed = (!sync.changed.is_empty()).then(|| {
            section("Changed while Renao was closed", 4.)
                .flex_none()
                .child(table(None, sync.changed.iter().map(|t| transfer(t, true))))
        });
        let stuck = (!sync.stuck.is_empty()).then(|| {
            let rows: Vec<_> = sync.stuck.iter().enumerate().map(|(i, s)| self.stuck_row(i, s, cx)).collect();
            let real = sync.stuck.iter().any(|s| s.at.is_some());
            col()
                .flex_none()
                .gap_2()
                .child(
                    row()
                        .justify_between()
                        .child(heading(if real { "Needs a fix" } else { "Couldn't finish" }))
                        .child(note("What's already sent is kept for 30 days")),
                )
                .child(card().children(rows))
        });
        let away = (!sync.away.is_empty()).then(|| {
            let rows: Vec<_> = sync.away.iter().enumerate().map(|(i, folder)| self.away_row(i, folder, cx)).collect();
            col().flex_none().gap_2().child(heading("Not connected")).child(card().children(rows))
        });
        // The state lines up with the direction above it.
        let done = [widths[0] + widths[1], widths[2]];
        let finished = sync.finished.iter().enumerate().map(|(i, t)| {
            let menu = t.at.clone().map(MenuKind::Synced);
            let open = menu.is_some() && self.menu.as_ref().map(|open| &open.kind) == menu.as_ref();
            let row = table_row(&done, ROW, vec![
                self.file_cell(&t.name, t.folder, true, t.detail.clone()),
                status("circle-check", GREEN, format!("{}ed", direction(t).1)).into_any_element(),
                note(t.time.clone()).into_any_element(),
            ]);
            let row = row.id(("finished", i)).when(open, |d| d.bg(rgb(HOVER)));
            match menu {
                Some(menu) => row.on_mouse_down(MouseButton::Right, self.menu_on_click(menu, cx)),
                None => row,
            }
        });
        let finished = (!sync.finished.is_empty())
            .then(|| section("Finished today", 4.).flex_none().child(table(None, finished.collect::<Vec<_>>())));
        let pause = if sync.paused { "Resume syncing" } else { "Pause syncing" };
        let button = button("pause", None, pause, Style::Outline).on_click(Self::run(cx, Act::Pause));
        screen(
            header("Syncing", note(crate::sync::summary(sync)), row().child(button)),
            page()
                .children(notice)
                .children(conflict)
                .children(stuck)
                .children(away)
                .children(active)
                .children(changed)
                .children(finished),
        )
    }

    /// A file that can't go on, with what would get it going.
    fn stuck_row(&self, i: usize, stuck: &Stuck, cx: &mut Context<Self>) -> Div {
        let narrow = self.narrow();
        let sample = stuck.at.is_none();
        let reason = stuck.short.as_ref().filter(|_| narrow).unwrap_or(&stuck.reason);
        let label = stuck.fix.map(|fix| match fix {
            Fix::Space if sample => "Free up space",
            // Nothing in the app can make room for real files yet.
            Fix::Space => "Show storage",
            Fix::Find => "Find it",
            Fix::Retry => "Try now",
            Fix::Choose => "Choose",
            Fix::Rename => "Rename",
            Fix::Show if crate::MAC => "Show in Finder",
            Fix::Show => "Show in file manager",
        });
        let go = label.map(|label| {
            let style = if sample && stuck.fix == Some(Fix::Space) { Style::Solid } else { Style::Outline };
            let stuck = stuck.clone();
            button(("fix", i), None, label, style).on_click(cx.listener(move |this, _, _, cx| {
                cx.stop_propagation();
                this.fix(&stuck, cx);
                cx.notify();
            }))
        });
        let fix = stuck.fix;
        let stop = fix.filter(|_| sample).map(|fix| {
            button(("stop", i), None, "Stop", Style::Outline).on_click(Self::on(cx, move |this| this.unstick(fix, false)))
        });
        let kept = (!stuck.kept.is_empty()).then(|| {
            col()
                .w(px(if narrow { 130. } else { 220. }))
                .flex_none()
                .gap(px(5.))
                .child(bar(6., &[(stuck.progress as f32 / 100., MUTE)]))
                .child(text(SMALL, MUTE, stuck.kept.clone()))
        });
        let picture = if sample {
            self.thumb(&stuck.name, stuck.folder, true)
        } else {
            type_icon(&stuck.name, stuck.folder, true, 28.).into_any_element()
        };
        card_row(i, 56.)
            .px(px(14.))
            .gap_4()
            .child(
                row()
                    .flex_1()
                    .min_w_0()
                    .gap_3()
                    .child(picture)
                    .child(
                        col().min_w_0().child(name(stuck.name.clone()).truncate()).child(
                            row()
                                .gap(px(6.))
                                .child(icon("triangle-alert", 12., WARN))
                                .child(note(reason.clone()).truncate()),
                        ),
                    ),
            )
            .children(kept)
            .child(
                row()
                    .flex_none()
                    // So the bars of all rows line up.
                    .when(!stuck.kept.is_empty(), |d| d.w(px(200.)))
                    .justify_end()
                    .gap_2()
                    .children(stop)
                    .children(go),
            )
    }

    /// A folder that isn't there, such as on a drive.
    fn away_row(&self, i: usize, folder: &SyncFolder, cx: &mut Context<Self>) -> Div {
        let narrow = self.narrow();
        let again = if narrow { "Syncing goes on when it is." } else { "Syncing goes on by itself when it is." };
        let path = (!narrow).then(|| text(SMALL, MUTE, folder.path.clone()).w(px(220.)).flex_none().truncate());
        let away = folder.clone();
        let find = button(("find-folder", i), None, "Find it", Style::Outline).on_click(cx.listener(move |this, _, _, cx| {
            cx.stop_propagation();
            this.find_folder(away.clone(), cx);
        }));
        let about = match self.libraries.unmoved.get(&folder.location()) {
            Some(tried) => warning(NOTE, couldnt_use(tried)),
            None => note(format!("Its drive isn't connected. {again}")).truncate(),
        };
        card_row(i, 56.)
            .px(px(14.))
            .gap_4()
            .child(
                row()
                    .flex_1()
                    .min_w_0()
                    .gap_3()
                    .child(tile("hard-drive", 28.))
                    .child(
                        col()
                            .min_w_0()
                            .child(name(folder.name.clone()).truncate())
                            .child(about),
                    ),
            )
            .children(path)
            .child(row().when(!narrow, |d| d.w(px(200.))).flex_none().justify_end().child(find))
    }

    pub fn offline(&self, cx: &mut Context<Self>) -> AnyElement {
        let offline = &self.data.offline;
        let widths = self.columns([335., 230.]);
        let rows = |files: &[OfflineFile], status: fn() -> Div, last: &mut dyn FnMut(usize, &OfflineFile) -> AnyElement| {
            files
                .iter()
                .enumerate()
                .map(|(i, f)| {
                    let cells = vec![self.file_cell(&f.name, f.folder, true, f.size.clone()), status().into_any_element(), last(i, f)];
                    table_row(&widths, ROW, cells)
                })
                .collect::<Vec<_>>()
        };
        let mut plain = |_: usize, f: &OfflineFile| note(f.note.clone()).into_any_element();
        let waiting = rows(&offline.waiting, || status("arrow-up", MUTE, "Waiting to upload"), &mut plain);
        let ready = rows(&offline.ready, || status("circle-check", GREEN, "On this computer"), &mut plain);
        let missing = rows(&offline.missing, || status("cloud", MUTE, "Cloud only"), &mut |i, f| {
            let label = if f.queued { "Will download" } else { "Download later" };
            let style = if f.queued { Style::Ghost } else { Style::Outline };
            button(("queue", i), None, label, style)
                .on_click(Self::on(cx, move |this| this.data.offline.missing[i].queued ^= true))
                .into_any_element()
        });
        let all = format!("See all {}", offline.total);
        // Nobody knows yet what else can be opened.
        let sample = self.sign_in.daemon.is_none();
        let retry = button("retry", Some("refresh-cw"), "Try again", Style::Outline).on_click(cx.listener(move |this, _, _, cx| {
            cx.stop_propagation();
            if sample {
                this.data.online = true;
            } else {
                this.try_now(None, cx);
            }
            cx.notify();
        }));
        screen(
            header(
                "You're offline",
                note("Keep working. Changes save here and upload when you reconnect."),
                row().child(retry),
            ),
            page()
                .gap(px(20.))
                .when(!waiting.is_empty(), |d| d.child(section("Waiting to upload", 2.).child(table(None, waiting))))
                .when(sample, |d| d.child(
                    col()
                        .child(row().justify_between().child(heading("Ready to open")).child(
                            button("see-all", None, all, Style::Ghost)
                                .on_click(Self::on(cx, |this| this.go(Screen::AllFiles))),
                        ))
                        .children(ready),
                )
                .child(section("Needs a connection", 2.).child(table(None, missing)))),
        )
    }

    // ---- History ----

    pub fn history(&self, cx: &mut Context<Self>) -> AnyElement {
        let library = self.library();
        let calendar = &self.data.calendar;
        let who = self.picked("history-by", "Everyone");
        let by: Vec<&Event> = library
            .history
            .iter()
            .filter(|e| who == "Everyone" || self.person(&e.who).name == who)
            .collect();
        let bars = self.day_bars(&by, self.day, 64., cx, |this, day| {
            this.day = if this.day == Some(day) { None } else { Some(day) };
        });
        let chart = card()
            .flex_none()
            .p_4()
            .pb(px(10.))
            .gap_3()
            .child(col().child(heading(calendar.month.clone())).child(note(format!(
                "{} changes. Pick a day to see only that day.",
                by.len()
            ))))
            .child(bars);

        let shown: Vec<_> = by.iter().filter(|e| self.day.is_none_or(|day| e.day == day)).collect();
        let filtered = shown.len() < library.history.len();
        let events = shown.iter().enumerate().map(|(i, event)| {
            let new_day = i == 0 || shown[i - 1].day != event.day;
            let date = match event.day {
                _ if !new_day => String::new(),
                day if day == calendar.today => "Today".into(),
                day => format!("{day} {}", calendar.short),
            };
            let file = event.file.clone();
            let icon_name = file_icon(&file, !file.contains('.'));
            row()
                .h(px(44.))
                .flex_none()
                .child(note(date).w(px(64.)))
                .child(timeline(Node {
                    height: 44.,
                    at: 22.,
                    side: 24.,
                    first: i == 0,
                    last: i + 1 == shown.len(),
                    // A side branch only makes sense when all of its rows are there.
                    branch: event.branch.filter(|_| !filtered).into_iter().collect(),
                    color: ACCENT,
                    filled: false,
                }))
                .child(avatar(self.person(&event.who)).ml_2())
                .child(name(event.title.clone()).ml_3().flex_1())
                .children(event.tag.clone().map(|t| tag(t, None).mr_3()))
                .children(event.time.clone().map(|t| note(t).mr_3()))
                .child(
                    button(("event", i), Some(icon_name), event.file.clone(), Style::Outline)
                        .on_click(Self::on(cx, move |this| this.go(Screen::Versions(file.clone())))),
                )
        });

        let mut people: Vec<SharedString> = vec!["Everyone".into()];
        people.extend(self.data.people.iter().map(|p| p.name.clone()));
        let body = if shown.is_empty() {
            note("No changes yet").into_any_element()
        } else {
            col().children(events.collect::<Vec<_>>()).into_any_element()
        };
        screen(
            header(
                format!("{} history", library.name),
                note("Every change to this library, newest first"),
                row().child(self.select("history-by", "Everyone", &people, 130., cx)).child(
                    button("open-library", Some("folder"), "Open library", Style::Outline)
                        .on_click(Self::on(cx, |this| this.go(Screen::Library))),
                ),
            ),
            page().gap(px(20.)).child(chart).child(body),
        )
    }

    pub fn versions(&self, file: &SharedString, cx: &mut Context<Self>) -> AnyElement {
        let Some(history) = self.data.versions.get(file) else {
            let subtitle = note("Version history");
            return screen(header(file.clone(), subtitle, row()), page().child(note("No earlier versions yet")));
        };
        let real = history.at.is_some();
        let subtitle = if real {
            // Nobody knows yet what else changed in a real library.
            row().child(note(format!("Version history, in {}", history.library)))
        } else {
            row().child(note("Version history, in ")).child(
                note(format!("{} history", history.library))
                    .id("library-history")
                    .underline()
                    .cursor_pointer()
                    .on_click(Self::on(cx, |this| this.go(Screen::History))),
            )
        };
        let Some(chosen) = history.versions.get(self.version).or(history.versions.first()) else {
            return screen(header(history.name.clone(), subtitle, row()), page().child(note("No earlier versions yet")));
        };
        let narrow = self.narrow();
        let count = history.versions.len();
        // The main line starts and ends at its own versions.
        let on_main = |v: &crate::data::Version| !v.branch.iter().any(|b| matches!(b, Branch::Commit | Branch::Tip | Branch::Root | Branch::Alone));
        let from = history.versions.iter().position(on_main).unwrap_or(0);
        let to = history.versions.iter().rposition(on_main).unwrap_or(0);
        let rows = history.versions.iter().enumerate().map(|(i, version)| {
            let on = i == self.version;
            row()
                .id(("version", i))
                .h(px(68.))
                .flex_none()
                .pl(px(10.))
                .pr(px(12.))
                .rounded(px(8.))
                .cursor_pointer()
                .when(on, |d| d.bg(rgb(TINT)))
                .when(!on, |d| d.hover(|s| s.bg(rgb(SUB))))
                .child(timeline(Node {
                    height: 68.,
                    at: 26.,
                    side: 28.,
                    first: i <= from || i > to,
                    last: i >= to || i < from,
                    branch: version.branch.clone(),
                    color: if on { ACCENT } else { MUTE },
                    filled: on,
                }))
                .child(
                    col()
                        .flex_1()
                        .min_w_0()
                        .h_full()
                        .pl(px(6.))
                        .pt(px(16.))
                        .child(
                            row()
                                .justify_between()
                                .gap_2()
                                .child(name(version.title.clone()))
                                .child(note(version.id.clone()).flex_none()),
                        )
                        .child(
                            row()
                                .mt(px(1.))
                                .justify_between()
                                .gap_2()
                                .child(note(version.detail.clone()).flex_1().min_w_0().truncate())
                                // There's no room for both in a small window.
                                .children(version.tag.clone().filter(|_| !narrow || version.detail.is_empty()).map(|t| tag(t, None).h(px(18.)).px_2().flex_none())),
                        ),
                )
                .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Version(i), cx))
                .on_click(Self::on(cx, move |this| this.version = i))
        });
        let rail = col()
            .id("versions-rail")
            .w(px(if narrow { 250. } else { 316. }))
            .flex_none()
            .px_2()
            .pt_4()
            .overflow_y_scroll()
            .border_r_1()
            .border_color(rgb(LINE))
            .child(
                row()
                    .h(px(30.))
                    .flex_none()
                    .px_3()
                    .items_start()
                    .justify_between()
                    .child(heading("Timeline"))
                    .child(note(crate::sync::versions(count))),
            )
            .children(rows.collect::<Vec<_>>());

        // Only the newest version comes with its changes.
        let current = self.version == history.newest;
        let drawing = history.diff.is_empty();
        let unknown = drawing && history.changes.is_empty();
        let total = |kind| history.diff.iter().filter(|c| c.kind == kind).count();
        let summary = if unknown {
            note(chosen.about.clone())
        } else if !current {
            note("Changes not loaded")
        } else if drawing {
            note(format!("{} changes", history.changes.len()))
        } else {
            row()
                .text_size(px(NOTE))
                .child(text(NOTE, GREEN, format!("{} added", total(Kind::Added))))
                .child(note(", "))
                .child(text(NOTE, RED, format!("{} removed", total(Kind::Removed))))
        };
        let views: &[(&str, Option<usize>)] = if drawing {
            &[("Overlay", None), ("Side by side", None), ("Slider", None)]
        } else {
            &[("Inline", None), ("Side by side", None)]
        };
        let view = if drawing { "drawing-view" } else { "diff-view" };
        // Only the comparing takes a line of its own.
        let toolbar = if narrow && !unknown { col().gap_3() } else { row().justify_between() };
        let rename = (real && chosen.number > 0).then(|| {
            button("name-version", None, "Name this version", Style::Outline).flex_none().on_click(Self::run(cx, Act::NameVersion(self.version)))
        });
        let compare = history.compare.first().filter(|_| !unknown).map(|first| {
            row()
                .gap_2()
                .when(!narrow, |d| d.child(note("Compare with")))
                .child(self.select(format!("compare-{file}"), first, &history.compare, 169., cx).text_size(px(NOTE)))
                .child(self.segments(view, views, cx))
        });
        let toolbar = toolbar.flex_none().child(col().min_w_0().child(heading(chosen.title.clone())).child(summary)).children(compare).children(rename);
        let body = if unknown {
            let why = name("Renao can't show what changed in this kind of file");
            card()
                .flex_none()
                .h(px(if narrow { 200. } else { 240. }))
                .bg(rgb(SUB))
                .items_center()
                .justify_center()
                .child(icon("file", 32., MUTE).mb_1())
                .child(why)
                .child(note(chosen.before.clone()).mt(px(4.)))
        } else if !current {
            div()
        } else if drawing {
            drawing_changes(history)
        } else {
            let split = self.picked(view, "Inline") == "Side by side";
            card().py(px(9.)).child(if split {
                let side = |hide| div().flex_1().min_w_0().child(diff(&history.diff, Some(hide)));
                row().items_start().child(side(Kind::Added)).child(side(Kind::Removed))
            } else {
                diff(&history.diff, None)
            })
        };
        let is_current = status("circle-check", GREEN, "Current version");
        let title = if history.name.is_empty() { file.clone() } else { history.name.clone() };
        screen(
            header(title, subtitle, row().map(|d| {
                if current {
                    return d.when(!history.deleted, |d| d.child(is_current));
                }
                let back = button("go-back", Some("undo-2"), "Go back to this version", Style::Outline);
                d.child(back.on_click(Self::run(cx, Act::GoBack(self.version))))
            })),
            row().flex_1().min_h_0().items_stretch().child(rail).child(
                page().min_w_0().gap_4().child(toolbar).child(body),
            ),
        )
    }

    // ---- Finding and organizing ----

    fn find_tabs(&self, cx: &mut Context<Self>) -> Div {
        let asking = self.screen == Screen::Ask;
        let tab = |id: &'static str, on: bool, to: Screen, cx: &mut Context<Self>| {
            row()
                .id(id)
                .h_full()
                .px(px(10.))
                .rounded(px(5.))
                .border_1()
                .border_color(if on { rgb(LINE2) } else { rgba(0) })
                .when(on, |d| d.bg(rgb(SEGMENT)))
                .cursor_pointer()
                .child(id)
                .on_click(Self::on(cx, move |this| this.go(to.clone())))
        };
        // The header spaces its actions, so the pair sits in a wrapper of its own.
        row().child(
            row()
                .h(px(30.))
                .p(px(3.))
                .gap(px(2.))
                .rounded(px(8.))
                .bg(rgb(HOVER))
                .child(tab("Find files", !asking, Screen::Search, cx))
                .child(tab("Ask a question", asking, Screen::Ask, cx)),
        )
    }

    pub fn search(&self, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let query = self.typed("search").to_string();
        let wanted = query.to_ascii_lowercase();
        let place = self.picked("search-place", "Anywhere");
        let kind = self.picked("search-type", "Any type");
        let label = self.picked("search-label", "All labels");
        let extension = |name: &str| name.rsplit_once('.').map(|(_, e)| SharedString::from(e.to_uppercase()));

        let hits = &self.data.search.hits;
        let mut kinds: Vec<SharedString> = hits.iter().filter_map(|h| extension(&h.name)).collect();
        kinds.sort();
        kinds.dedup();
        kinds.insert(0, "Any type".into());

        let found: Vec<_> = hits
            .iter()
            .filter(|h| [&h.name, &h.text].iter().any(|t| t.to_ascii_lowercase().contains(&wanted)))
            .filter(|h| matches(h.place, &place) && (label == "All labels" || self.is_under(&h.label, &label)))
            .filter(|h| kind == "Any type" || extension(&h.name).as_ref() == Some(&kind))
            .collect();
        let widths = self.columns([209., 146., 125.]);
        let rows = found.iter().map(|hit| {
            let line = |content| marked(content, &query, LINE2, false);
            table_row(&widths, 48., vec![
                row()
                    .gap_3()
                    .min_w_0()
                    .child(self.thumb(&hit.name, false, hit.place.local))
                    .child(
                        col()
                            .min_w_0()
                            .child(div().font_weight(FontWeight::MEDIUM).truncate().child(line(&hit.name)))
                            .child(div().text_size(px(SMALL)).text_color(rgb(MUTE)).truncate().child(line(&hit.text))),
                    )
                    .into_any_element(),
                place_status(hit.place).into_any_element(),
                self.label_tag(&hit.label).into_any_element(),
                note(hit.changed.clone()).into_any_element(),
            ])
        });
        let places = ["Anywhere", "On this computer", "Cloud only"].map(SharedString::from);
        let results = if found.len() == 1 { "1 result".into() } else { format!("{} results", found.len()) };
        screen(
            header("Search", note("File names and the words inside them"), self.find_tabs(cx)),
            page()
                .gap(px(14.))
                .child(
                    field(38.)
                        .gap(px(10.))
                        .child(icon("search", 16., MUTE))
                        .child(self.input("search", "Search files", window, cx)),
                )
                .child(
                    row()
                        .gap_2()
                        .child(self.select("search-place", "Anywhere", &places, 159., cx))
                        .child(self.select("search-type", "Any type", &kinds, 121., cx))
                        .child(self.select("search-label", "All labels", &self.label_options(), 105., cx))
                        .child(div().flex_1())
                        .child(note(results)),
                )
                .child(
                    table(Some(table_head(&widths, &["Name", "Status", "Label", "Changed"])), rows),
                ),
        )
    }

    pub fn ask(&self, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let ask = &self.data.ask;
        let cite = |n: usize| tag(n.to_string(), None).h(px(20.)).px(px(7.));
        let answer = ask.answer.iter().map(|paragraph| {
            // Laid out word by word so citations can sit inline.
            let words = paragraph.text.split(' ').map(|w| div().mr(px(4.)).child(w.to_string()));
            row()
                .flex_wrap()
                .text_size(px(14.))
                .line_height(px(22.))
                .children(words)
                .children(paragraph.cites.iter().map(|&n| cite(n).mr_1()))
        });
        let link = |id, icon_name, link: &crate::data::FileLink, cx: &mut Context<Self>| {
            let (file, version) = (link.file.clone(), link.version);
            button(id, icon_name, link.label.clone(), Style::Outline)
                .on_click(Self::on(cx, move |this| {
                    this.go(Screen::Versions(file.clone()));
                    this.version = version;
                }))
        };
        let everywhere = self.picked("ask-place", "Everywhere") == "Everywhere";
        let scope = if everywhere {
            "Looks on this computer and in the cloud."
        } else {
            "Looks only on this computer."
        };
        let conversation = col()
            .flex_1()
            .min_w_0()
            .gap_4()
            .child(
                row()
                    .gap_3()
                    .child(avatar(self.person(&self.data.user)))
                    .child(name(ask.question.clone()).text_size(px(14.))),
            )
            .child(
                col().pl(px(36.)).gap(px(12.)).children(answer).child(
                    row()
                        .gap_2()
                        .child(link("ask-open", Some("file"), &ask.open, cx))
                        .child(link("ask-compare", None, &ask.compare, cx)),
                ),
            )
            .child(div().flex_1())
            .child(
                field(38.)
                    .pr(px(4.))
                    .child(self.input("ask", "Ask a follow-up", window, cx))
                    .child(button("ask-send", None, "Ask", Style::Solid)),
            )
            .child(
                row()
                    .justify_between()
                    .child(self.segments("ask-place", &[("Everywhere", None), ("This computer only", None)], cx))
                    .when(!self.narrow(), |d| d.child(note(scope))),
            );
        let sources = ask.sources.iter().enumerate().map(|(i, source)| {
            card_row(i, 0.)
                .h_auto()
                .py(px(12.))
                .gap_3()
                .items_start()
                .child(cite(i + 1))
                .child(
                    col()
                        .flex_1()
                        .min_w_0()
                        .gap(px(3.))
                        .child(name(source.name.clone()))
                        .child(div().text_size(px(NOTE)).text_color(rgb(MUTE)).child(source.text.clone()))
                        .child(text(SMALL, MUTE, source.place.clone())),
                )
        });
        screen(
            header("Ask", note("Answers from your own files, with sources"), self.find_tabs(cx)),
            row()
                .flex_1()
                .min_h_0()
                .items_stretch()
                .px(px(24.))
                .py(px(20.))
                .gap(px(28.))
                .child(conversation)
                .child(section("Sources", 12.).w(px(if self.narrow() { 260. } else { 400. })).flex_none().child(card().children(sources))),
        )
    }

    // ---- Team and sharing ----

    pub fn role(&self, person: &crate::data::Person) -> SharedString {
        self.picked(&format!("role-{}", person.id), &person.role)
    }

    pub fn role_select(&self, person: &crate::data::Person, cx: &mut Context<Self>) -> Div {
        self.select(format!("role-{}", person.id), &person.role, &self.data.roles, 107., cx)
    }

    pub fn team(&self, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let here = self.data.people.iter().filter(|p| self.is_here(p)).count();
        let mut ids: Vec<SharedString> = self.data.people.iter().map(|p| p.id.clone()).collect();
        ids.sort_by_key(|id| !self.is_here(self.person(id)));

        // A card for each file someone else is in.
        let mut files: Vec<SharedString> = Vec::new();
        for person in &self.data.people {
            if let Some(Sheet::File(file)) = self.doing(person).map(|d| &d.sheet)
                && person.id != self.data.user
                && !files.contains(file)
            {
                files.push(file.clone());
            }
        }
        let most = if self.narrow() { 1 } else { 2 };
        let cards: Vec<_> = files.iter().take(most).filter_map(|file| self.open_card(file, cx)).collect();

        let [working, device] = if self.narrow() { [195., 190.] } else { [310., 295.] };
        // The dropdown doesn't shrink.
        let widths = [working, device, 127.];
        let people = self.data.people.iter().map(|person| {
            let you = person.id == self.data.user;
            let here = self.is_here(person);
            let working = match person.open.first().filter(|_| here && !you).map(|d| &d.sheet) {
                Some(Sheet::File(file)) => row()
                    .gap(px(10.))
                    .min_w_0()
                    .child(type_icon(file, false, true, 16.))
                    .child(div().min_w_0().truncate().child(file.clone())),
                _ => text(BODY, MUTE, person.status.clone()),
            };
            let device = match person.device.as_ref().filter(|_| here) {
                Some(name) => {
                    let known = self.data.devices.iter().find(|d| d.owner == person.id && d.connected);
                    let glyph = known.map_or("laptop", |d| crate::devices::device_icon(d.kind));
                    row().gap(px(10.)).child(icon(glyph, 16., MUTE)).child(text(BODY, MUTE, name.clone()))
                }
                None if you => text(BODY, MUTE, "Appears away"),
                None => text(BODY, MUTE, person.about.clone()),
            };
            let label = format!("{}{}", person.name, if you { " (you)" } else { "" });
            table_row(&widths, 48., vec![
                row()
                    .gap(px(10.))
                    .min_w_0()
                    .child(self.face(person, 24., PANEL))
                    .child(name(label).text_color(rgb(if here { INK } else { MUTE })))
                    .into_any_element(),
                working.into_any_element(),
                device.into_any_element(),
                self.role_select(person, cx).into_any_element(),
            ])
            .id(SharedString::from(format!("person {}", person.id)))
            .when(!you, |d| {
                let id = person.id.clone();
                d.cursor_pointer().hover(|s| s.bg(rgb(SUB))).on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                    cx.stop_propagation();
                    this.open_menu_at(MenuKind::Who(id.clone()), e.position().x.into(), f32::from(e.position().y) + 12.);
                    cx.notify();
                }))
            })
            .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Person(person.id.clone()), cx))
        });
        let people: Vec<_> = people.collect();

        let library_widths = self.columns([310., 122., 300.]);
        let libraries = self.data.shared.iter().map(|library| {
            let known = self.libraries().find(|at| self.library_at(*at).name == library.name);
            let inside = self.data.people.iter().filter(|p| p.id != self.data.user).filter(|p| match self.doing(p).map(|d| &d.sheet) {
                Some(Sheet::File(file)) => self.holder(file).map(|f| f.0) == known,
                Some(Sheet::Note(id)) => self.note_at(id).is_some_and(|n| n.space == library.name),
                None => false,
            });
            let inside: Vec<SharedString> = inside.map(|p| p.id.clone()).collect();
            let now = match inside.len() {
                0 => text(BODY, MUTE, "Nobody"),
                1 => row().gap_2().child(self.faces(&inside, 24., 3, PANEL)).child(text(BODY, MUTE, "1 person")),
                n => row().gap_2().child(self.faces(&inside, 24., 3, PANEL)).child(text(BODY, MUTE, format!("{n} people"))),
            };
            table_row(&library_widths, ROW, vec![
                self.file_cell(&library.name, true, library.local, library.files.clone()),
                text(BODY, INK, library.access.clone()).into_any_element(),
                now.into_any_element(),
                text(BODY, MUTE, library.latest.clone()).into_any_element(),
            ])
        });
        let count = self.data.people.len();
        screen(
            header(
                "Team",
                note(format!("{count} people, {here} here now")),
                row()
                    .when(!self.narrow(), |d| d.child(self.faces(&ids, 28., 3, PANEL).mr(px(12.))))
                    .child(field(30.).w(px(230.)).child(self.input("invite", "name@company.com", window, cx)))
                    .child(button("invite-send", None, "Send invite", Style::Solid).on_click(Self::run(cx, Act::Invite))),
            ),
            page()
                .when(!cards.is_empty(), |d| {
                    d.child(section("Open right now", 12.).flex_none().child(div().flex().gap_3().children(cards)))
                })
                .child(section("People", 4.).flex_none().child(table(
                    Some(table_head(&widths, &["Name", "Working on", "Device", "Access"])),
                    people,
                )))
                .child(
                    section("Shared libraries", 4.).flex_none().child(table(
                        Some(table_head(&library_widths, &["Name", "Who can open it", "In it now", "Latest change"])),
                        libraries,
                    )),
                ),
        )
    }

    /// A file that's open, with a look at it and who is there.
    fn open_card(&self, file: &SharedString, cx: &mut Context<Self>) -> Option<AnyElement> {
        let people = self.working_in(file);
        let (person, doing) = *people.first()?;
        let place = self.holder(file).map_or(SharedString::default(), |f| self.library_at(f.0).name.clone());
        let to = file.clone();
        let verb = Self::together_verb(file);
        let go = button(SharedString::from(format!("join {file}")), None, verb, Style::Outline)
            .on_click(Self::on(cx, move |this| this.open_together(&to)));
        let since = (!doing.since.is_empty()).then(|| text(BODY, MUTE, format!("Since {}", doing.since)));
        let card = card()
            .flex_1()
            .min_w_0()
            .h(px(176.))
            .flex_row()
            .rounded(px(12.))
            .overflow_hidden()
            .child(
                div()
                    .relative()
                    .w(px(225.))
                    .h_full()
                    .flex_none()
                    .overflow_hidden()
                    .rounded_l(px(11.))
                    .bg(rgb(SUB))
                    .border_r_1()
                    .border_color(rgb(LINE))
                    .child(self.glimpse(file, person)),
            )
            .child(
                col()
                    .flex_1()
                    .min_w_0()
                    .p_4()
                    .justify_between()
                    .child(
                        row()
                            .gap_3()
                            .child(type_icon(file, false, true, 28.))
                            .child(stack(file.clone(), place).flex_1()),
                    )
                    .child(
                        row()
                            .gap(px(10.))
                            .child(self.face(person, 24., PANEL))
                            .child(stack(person.name.clone(), doing.what.clone()).flex_1()),
                    )
                    .child(row().justify_between().child(div().children(since)).child(go)),
            );
        Some(card.into_any_element())
    }
}

fn tile_of(icon_name: &str, color: Color) -> Div {
    row()
        .size(px(28.))
        .flex_none()
        .justify_center()
        .rounded(px(7.))
        .border_1()
        .border_color(rgb(LINE))
        .bg(rgb(SUB))
        .child(icon(icon_name, 16., color))
}

/// A line diff. `hide` drops one kind of change, for one half of a split view.
fn diff(lines: &[Change], hide: Option<Kind>) -> Div {
    let (mut old, mut new) = (0, 0);
    let mut rows = Vec::new();
    for line in lines {
        let (in_old, in_new) = (line.kind != Kind::Added, line.kind != Kind::Removed);
        old += in_old as u32;
        new += in_new as u32;
        if hide == Some(line.kind) {
            continue;
        }
        let (bg, mark, sign, ink) = match line.kind {
            Kind::Added => (rgb(ADDED), ADDED_MARK, "+", GREEN),
            Kind::Removed => (rgb(REMOVED), REMOVED_MARK, "−", RED),
            _ => (rgba(0), PANEL, "", INK),
        };
        let number = |show: bool, n: u32| {
            let label = if show { n.to_string() } else { String::new() };
            row().w(px(36.)).justify_end().child(note(label))
        };
        let title = line.kind == Kind::Heading;
        let content: AnyElement = match &line.mark {
            Some(m) => marked(&line.text, m, mark, line.kind == Kind::Removed).into_any_element(),
            None => StyledText::new(line.text.clone()).into_any_element(),
        };
        rows.push(
            row()
                .min_h(px(if title { 36. } else { 30. }))
                .when(title, |d| d.pt(px(7.)).font_weight(FontWeight::SEMIBOLD))
                .bg(bg)
                .when(hide != Some(Kind::Removed), |d| d.child(number(in_old, old)))
                .when(hide != Some(Kind::Added), |d| d.child(number(in_new, new)))
                .child(div().w(px(34.)).pl(px(11.)).flex_none().text_color(rgb(ink)).child(sign))
                .child(div().flex_1().min_w_0().py(px(6.)).pr_4().child(content)),
        );
    }
    col().children(rows)
}

fn drawing_changes(history: &FileHistory) -> Div {
    let preview = row().h(px(454.)).justify_center().bg(rgb(SUB)).child(match &history.preview {
        Some(path) => img(path.clone()).size_full().into_any_element(),
        None => icon("file-image", 30., MUTE).into_any_element(),
    });
    let changes = history.changes.iter().enumerate().map(|(i, change)| {
        let (sign, color, verb) = match change.kind {
            Kind::Removed => ("−", RED, "Removed"),
            _ => ("+", GREEN, "Added"),
        };
        card_row(i, 42.)
            .child(div().w(px(21.)).text_color(rgb(color)).child(sign))
            .child(div().flex_1().child(change.text.clone()))
            .child(note(verb))
    });
    col().gap_4().child(card().child(preview)).child(card().children(changes))
}
