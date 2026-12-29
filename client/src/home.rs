//! The home screen: what needs a decision, where the user left off, and what
//! others did in the meantime.

use gpui::{AnyElement, Context, Div, MouseButton, SharedString, div, prelude::*, px};

use crate::{
    Renao, Screen,
    data::{Event, Pinned},
    dialogs::Dialog,
    drop::Dragged,
    menus::Act,
    screens::{header, note, screen},
    ui::*,
};

impl Renao {
    pub fn home(&self, cx: &mut Context<Self>) -> AnyElement {
        let narrow = self.narrow();
        let away = (!self.seen).then(|| self.away(cx));
        let body = page().gap(px(if narrow { 16. } else { 20. }));
        let body = body.child(self.needs_you(cx)).child(self.left_off(cx));
        let body = if narrow {
            body.children(away)
        } else {
            let left = away.unwrap_or_else(|| {
                titled("While you were away", None::<Div>).child(note("You've seen everything"))
            });
            let side = col().w(px(312.)).flex_none().gap(px(20.)).child(self.pinned(cx)).child(self.sync_card(cx));
            body.child(row().flex_none().items_start().gap(px(20.)).child(left.flex_1().min_w_0()).child(side))
        };
        let add = button("add-files", Some("plus"), "Add files", Style::Solid).on_click(Self::run(cx, Act::AddFiles));
        screen(header("Home", note(self.data.calendar.date.clone()), row().child(add)), body)
    }

    /// Opens the folder a file is in, wherever that is.
    fn find_file(&mut self, name: &SharedString) {
        match self.holder(name) {
            Some(folder) => self.show(folder, name.clone()),
            None => self.go(Screen::Versions(name.clone())),
        }
    }

    /// Decisions only the user can make, listed like open pull requests.
    fn needs_you(&self, cx: &mut Context<Self>) -> Div {
        let mut rows: Vec<Div> = Vec::new();
        let line = |i: usize, icon_name, color, title: SharedString, detail: SharedString, who: &[SharedString], actions: Div| {
            card_row(i, 52.)
                .pr_3()
                .gap_3()
                .child(icon(icon_name, 16., color))
                .child(stack(title, detail).flex_1())
                .child(self.faces(who, 24., 3, PANEL))
                .child(actions.flex_none().gap_2())
        };
        let compare = |id: &'static str, label: SharedString, file: SharedString, version, cx: &mut Context<Self>| {
            button(id, None, label, Style::Outline).h(px(28.)).text_size(px(NOTE)).on_click(Self::on(
                cx,
                move |this| {
                    this.go(Screen::Versions(file.clone()));
                    this.version = version;
                },
            ))
        };
        if let Some(conflict) = &self.data.sync.conflict {
            let merge = button("home-merge", None, "Merge both", Style::Solid)
                .h(px(28.))
                .text_size(px(NOTE))
                .on_click(Self::on(cx, |this| this.open(Dialog::Merge)));
            let actions = row()
                .child(compare("home-conflict", "Compare".into(), conflict.file.clone(), 0, cx))
                .child(merge);
            let title = conflict.title.clone();
            rows.push(line(rows.len(), "git-merge", ORANGE, title, conflict.when.clone(), &conflict.who, actions));
        }
        for review in &self.data.reviews {
            let link = &review.compare;
            let actions =
                row().child(compare("home-review", link.label.clone(), link.file.clone(), link.version, cx));
            let (title, detail) = (review.title.clone(), review.detail.clone());
            rows.push(line(rows.len(), "history", ACCENT_INK, title, detail, &review.who, actions));
        }
        if let [first, rest @ ..] = self.data.unlabelled.as_slice() {
            let (title, detail) = match rest {
                [] => ("1 file needs a label".into(), first.name.to_string()),
                [second] => ("2 files need a label".into(), format!("{} and {}", first.name, second.name)),
                [second, more @ ..] => (
                    format!("{} files need a label", rest.len() + 1),
                    format!("{}, {} and {} more", first.name, second.name, more.len()),
                ),
            };
            let actions = row().child(
                button("home-labels", None, "Add labels", Style::Outline)
                    .h(px(28.))
                    .text_size(px(NOTE))
                    .on_click(Self::on(cx, |this| this.go(Screen::Labels))),
            );
            rows.push(line(rows.len(), "tag", MUTE, title.into(), detail.into(), &[], actions));
        }
        let count = match rows.len() {
            0 => {
                let quiet = row()
                    .h(px(44.))
                    .px_4()
                    .gap_3()
                    .child(icon("circle-check", 16., GREEN))
                    .child(div().text_color(rgb(MUTE)).child("Nothing needs you"));
                return card().flex_none().child(quiet);
            }
            1 => "1 thing".to_string(),
            n => format!("{n} things"),
        };
        titled("Needs you", Some(note(count))).child(card().children(rows))
    }

    /// The files the user had open last, with a look inside.
    fn left_off(&self, cx: &mut Context<Self>) -> Div {
        let narrow = self.narrow();
        let quiet = self.data.sync.conflict.is_none() && self.data.reviews.is_empty();
        let tall = match (narrow, quiet) {
            (true, _) => 112.,
            (_, true) => 200.,
            _ => 148.,
        };
        let cards = self.data.home.left_off.iter().take(if narrow { 3 } else { 4 }).enumerate().map(|(i, item)| {
            let who = match &item.who {
                Some(id) => avatar_of(self.person(id), 16.).into_any_element(),
                None => icon("laptop", 14., MUTE).into_any_element(),
            };
            let file = item.file.clone();
            card()
                .id(("left-off", i))
                .flex_1()
                .min_w_0()
                .cursor_pointer()
                .hover(|s| s.border_color(rgb(LINE2)))
                .child(
                    row()
                        .h(px(tall))
                        .justify_center()
                        .rounded_t(px(9.))
                        .overflow_hidden()
                        .bg(rgb(SUB))
                        .child(self.preview(&item.file, false, true, (9., 0.))),
                )
                .child(
                    col()
                        .px_3()
                        .pt(px(10.))
                        .pb(px(11.))
                        .gap_1()
                        .border_t_1()
                        .border_color(rgb(LINE))
                        .child(
                            row()
                                .gap_2()
                                .child(type_icon(&item.file, false, true, 16.))
                                .child(name(item.file.clone()).flex_1()),
                        )
                        .child(
                            row()
                                .h(px(16.))
                                .gap(px(6.))
                                .child(row().w(px(16.)).flex_none().justify_center().child(who))
                                .child(text(SMALL, MUTE, item.what.clone()).flex_1()),
                        ),
                )
                .on_click(Self::on(cx, move |this| this.find_file(&file)))
        });
        let cards: Vec<_> = cards.collect();
        titled("Pick up where you left off", None::<Div>).child(row().items_stretch().gap_3().children(cards))
    }

    /// What others changed since the user last looked.
    fn away(&self, cx: &mut Context<Self>) -> Div {
        let conflict = self.data.sync.conflict.as_ref().map(|c| &c.file);
        let rows = self.data.home.away.iter().enumerate().map(|(i, change)| {
            let file = change.file.clone();
            let twice = (conflict == Some(&change.file)).then(|| {
                row().gap(px(6.)).flex_none().child(icon("git-merge", 14., ORANGE)).child(note("In two places"))
            });
            card_row(i, 52.)
                .id(("away", i))
                .pl_3()
                .gap_3()
                .cursor_pointer()
                .hover(|s| s.bg(rgb(SUB)))
                .child(self.thumb(&change.file, false, !change.cloud_only))
                .child(stack(change.file.clone(), change.what.clone()).flex_1())
                .children(twice)
                .child(row().w(px(48.)).flex_none().justify_end().child(note(change.edits.clone())))
                .child(avatar_of(self.person(&change.who), 22.))
                .child(note(change.when.clone()).w(px(44.)).flex_none())
                .on_click(Self::on(cx, move |this| {
                    // Files with a history open at what changed.
                    if this.data.versions.contains_key(&file) {
                        this.go(Screen::Versions(file.clone()));
                    } else {
                        this.find_file(&file);
                    }
                }))
        });
        let rows: Vec<_> = rows.collect();
        let seen = note("Mark all as seen")
            .id("seen")
            .cursor_pointer()
            .hover(|s| s.text_color(rgb(INK)))
            .on_click(Self::on(cx, |this| this.seen = true));
        titled("While you were away", Some(seen)).child(card().children(rows))
    }

    /// Folders kept at hand. More can be dropped in from the sidebar.
    fn pinned(&self, cx: &mut Context<Self>) -> Div {
        let rows = self.data.home.pinned.iter().enumerate().map(|(i, pin)| {
            let path = pin.path.clone();
            card_row(i, 48.)
                .id(("pinned", i))
                .group("pin")
                .relative()
                .gap_3()
                .cursor_pointer()
                .hover(|s| s.bg(rgb(SUB)))
                .child(icon("folder", 16., MUTE))
                .child(name(pin.path.last().cloned().unwrap_or_default()).flex_1())
                .child(note(pin.detail.clone()))
                .child(
                    icon_button(("unpin", i), "x", MUTE)
                        .absolute()
                        .right(px(10.))
                        .bg(rgb(HOVER))
                        .invisible()
                        .group_hover("pin", |s| s.visible())
                        .aria_label("Unpin")
                        .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                        .on_click(Self::on(cx, move |this| {
                            this.data.home.pinned.remove(i);
                        })),
                )
                .on_click(Self::on(cx, move |this| {
                    if let Some((at, path)) = this.locate(&path) {
                        this.visit(at, path);
                    }
                }))
        });
        let rows: Vec<_> = rows.collect();
        let rows_empty = rows.is_empty();
        let space = row()
            .id("pin-here")
            .relative()
            .h(px(48.))
            .justify_center()
            .when(!rows.is_empty(), |d| d.border_t_1().border_color(rgb(LINE)))
            .child(hatch(LINE).absolute().inset_0().rounded_b(px(9.)).when(rows_empty, |d| d.rounded(px(9.))))
            .child(note("Drop a folder here to pin it").relative().px(px(10.)).py(px(3.)).rounded_full().bg(rgb(PANEL)))
            .drag_over::<Dragged>(|s, _, _, _| s.bg(rgb(TINT)))
            .on_drop(cx.listener(|this, dragged: &Dragged, _, cx| {
                this.pin(dragged);
                cx.notify();
            }));
        titled("Pinned", None::<Div>).child(card().children(rows).child(space))
    }

    pub fn pin(&mut self, dragged: &Dragged) {
        let library = self.library_at(dragged.from.0);
        let files = library.folder(&dragged.from.1).into_iter().flatten();
        let folders = files.filter(|f| f.folder && dragged.names.contains(&f.name)).map(|folder| {
            let mut path = vec![library.name.clone()];
            path.extend(dragged.from.1.iter().cloned());
            path.push(folder.name.clone());
            let detail = folder.size.split(", ").next().unwrap_or_default().to_string();
            Pinned { path, detail: detail.into() }
        });
        let folders: Vec<_> = folders.collect();
        for folder in folders {
            if self.data.home.pinned.iter().all(|p| p.path != folder.path) {
                self.data.home.pinned.push(folder);
            }
        }
    }

    fn sync_card(&self, cx: &mut Context<Self>) -> Div {
        let sync = &self.data.sync;
        let (icon_name, color, title, detail) = match sync.active.len() {
            _ if !self.data.online => ("cloud-off", MUTE, "You're offline".to_string(), "Waiting".into()),
            _ if !sync.stuck.is_empty() => {
                ("triangle-alert", WARN, format!("{} files need a fix", sync.stuck.len()), SharedString::default())
            }
            0 => {
                let last = sync.finished.first().map(|t| t.time.clone()).unwrap_or_default();
                ("circle-check", GREEN, "Everything is synced".into(), last)
            }
            n => {
                let left = if sync.paused { "Paused".into() } else { format!("{} left", sync.eta).into() };
                let files = if n == 1 { "1 file".into() } else { format!("{n} files") };
                ("refresh-cw", ACCENT_INK, format!("Syncing {files}"), left)
            }
        };
        let line = row()
            .id("home-syncing")
            .h(px(44.))
            .px_4()
            .gap_3()
            .cursor_pointer()
            .hover(|s| s.bg(rgb(SUB)))
            .child(icon(icon_name, 16., color))
            .child(name(title).flex_1())
            .child(note(detail).flex_none())
            .on_click(Self::on(cx, |this| this.go(Screen::Syncing)));
        card().flex_none().child(line)
    }

    /// A bar for every day of the month. Weekends and days ahead are hatched.
    pub fn day_bars(
        &self,
        changes: &[&Event],
        marked: Option<u32>,
        height: f32,
        cx: &mut Context<Self>,
        pick: impl Fn(&mut Self, u32) + Clone + 'static,
    ) -> Div {
        let calendar = &self.data.calendar;
        let on_day = |day| changes.iter().filter(|e| e.day == day).count();
        let busiest = (1..=calendar.today).map(on_day).max().unwrap_or(0).max(2);
        let days = (1..=calendar.days).map(|day| {
            let ahead = day > calendar.today;
            let count = on_day(day);
            let on = marked == Some(day);
            let tall = match count {
                0 => 2.,
                n => 20. + (height - 24.) * (n - 1) as f32 / (busiest - 1) as f32,
            };
            let color = match (on, count) {
                (true, _) => ACCENT,
                (_, 0) => LINE,
                _ => BAR,
            };
            let well = col()
                .relative()
                .w_full()
                .h(px(height))
                .justify_end()
                .rounded(px(3.))
                .overflow_hidden()
                .when(ahead || calendar.is_weekend(day), |d| {
                    d.child(hatch(LINE).absolute().inset_0())
                })
                .when(!ahead, |d| {
                    let round = px(if count == 0 { 1. } else { 3. });
                    d.child(div().relative().w_full().h(px(tall)).rounded(round).bg(rgb(color)))
                });
            let pick = pick.clone();
            col()
                .id(("day", day))
                .flex_1()
                .min_w_0()
                .items_center()
                .gap_1()
                .child(well)
                .child(text(10., if on { INK } else { MUTE }, day.to_string()).line_height(px(14.)))
                .when(!ahead, |d| {
                    d.cursor_pointer().on_click(Self::on(cx, move |this| pick(this, day)))
                })
        });
        row().gap_1().children(days.collect::<Vec<_>>())
    }
}

/// A section with something small on the right of its title.
fn titled(title: &'static str, detail: Option<impl IntoElement>) -> Div {
    col()
        .flex_none()
        .gap_2()
        .child(row().justify_between().child(heading(title)).children(detail))
}
