//! Labels: the list in the sidebar, the page that shows them all, and the page
//! of files that have one.

use gpui::{AnyElement, Context, Div, FontWeight, MouseButton, Rgba, SharedString, Stateful, div, prelude::*, px, relative};

use crate::{
    Renao, Screen, Toast,
    data::{File, Label, Rule, when},
    dialogs::Dialog,
    drop::Dragged,
    files::{Folder, counted},
    menus::{Act, MenuKind},
    screens::{STAR, header, note, screen},
    sidebar::nav_row,
    ui::*,
};

/// How tall the pictures on a label's card are.
const PICTURES: f32 = 148.;

/// What a rule can look at. The last one picks a library, the others take words.
pub const RULE_KINDS: [&str; 3] = ["Its name contains", "It has the words", "It's added to"];

impl Renao {
    // ---- What has which label ----

    fn label_at(&self, name: &str) -> Option<&Label> {
        self.data.labels.iter().find(|l| l.name == name)
    }

    /// The label this one is inside. Those without a colour belong to the last
    /// one with a colour before them.
    pub fn outer_label(&self, name: &str) -> Option<&Label> {
        let at = self.data.labels.iter().position(|l| l.name == name)?;
        match self.data.labels[at].color {
            Some(_) => None,
            None => self.data.labels[..at].iter().rfind(|l| l.color.is_some()),
        }
    }

    /// Labels that aren't inside another one.
    pub fn top_labels(&self) -> impl Iterator<Item = &Label> {
        self.data.labels.iter().filter(|l| l.color.is_some())
    }

    pub fn labels_in(&self, name: &str) -> Vec<&Label> {
        let labels = self.data.labels.iter().skip_while(|l| l.name != name).skip(1);
        labels.take_while(|l| l.color.is_none()).collect()
    }

    pub fn label_color(&self, name: &str) -> Rgba {
        let label = self.outer_label(name).or_else(|| self.label_at(name));
        let color = label.and_then(|l| l.color.as_deref()).and_then(|c| Rgba::try_from(c).ok());
        color.unwrap_or(rgb(MUTE))
    }

    pub fn label_tag(&self, name: &SharedString) -> Div {
        if name.is_empty() { note("No label") } else { tag(name.clone(), Some(self.label_color(name))) }
    }

    pub fn label_options(&self) -> Vec<SharedString> {
        std::iter::once("All labels".into()).chain(self.top_labels().map(|l| l.name.clone())).collect()
    }

    /// Whether a file with the label `has` belongs under `wanted`, which may be
    /// the one around it.
    pub fn is_under(&self, has: &str, wanted: &str) -> bool {
        has == wanted || self.outer_label(has).is_some_and(|l| l.name == wanted)
    }

    /// The files with a label, the latest first.
    pub fn labelled(&self, label: &str) -> Vec<(Folder, &File)> {
        let mut files = self.everything();
        files.retain(|(_, f)| !f.folder && self.is_under(&f.label, label));
        files.sort_by_key(|(_, f)| std::cmp::Reverse(when(&f.changed)));
        files
    }

    /// "Harbour Park, Money and 2 more"
    fn label_places(&self, label: &str) -> Vec<SharedString> {
        let mut places: Vec<SharedString> = Vec::new();
        for ((at, _), _) in self.labelled(label) {
            let place = &self.library_at(at).name;
            if !places.contains(place) {
                places.push(place.clone());
            }
        }
        places
    }

    // ---- Changing them ----

    fn label_count(&mut self, label: &str, by: i64) {
        let outer = self.outer_label(label).map(|l| l.name.clone());
        for known in self.data.labels.iter_mut().filter(|l| l.name == label || Some(&l.name) == outer.as_ref()) {
            known.files = (i64::from(known.files) + by).max(0) as u32;
        }
    }

    /// Gives some files in a folder this label, or none.
    pub fn label_files(&mut self, folder: &Folder, names: &[SharedString], label: &SharedString) {
        for name in names {
            let mut had = label.clone();
            self.change_file(folder, name, |f| had = std::mem::replace(&mut f.label, label.clone()));
            if had != *label {
                self.label_count(&had, -1);
                self.label_count(label, 1);
            }
        }
    }

    /// Files let go over a label in the sidebar or on its card.
    fn label_dropped(&mut self, dragged: &Dragged, label: &SharedString) {
        let undo = self.label_snapshot();
        self.label_files(&dragged.from, &dragged.names, label);
        let what = if let [one] = dragged.names.as_slice() { one.to_string() } else { counted(dragged.names.len() as u32) };
        self.toast = Some(Toast::new("tag", format!("{what} labelled {label}"), "").with_undo(undo));
    }

    fn label_snapshot(&self) -> crate::Snapshot {
        let labels = (self.data.labels.clone(), self.data.rules.clone(), self.data.unlabelled.clone());
        crate::Snapshot { labels: Some(labels), ..self.snapshot() }
    }

    /// Answers a suggestion with a label, or leaves the file without one.
    pub fn settle_suggestion(&mut self, i: usize, label: Option<SharedString>) {
        if i >= self.data.unlabelled.len() {
            return;
        }
        let undo = self.label_snapshot();
        let file = self.data.unlabelled.remove(i);
        let title = match &label {
            Some(label) => format!("{} labelled {label}", file.name),
            None => format!("{} stays without a label", file.name),
        };
        if let Some(label) = label {
            self.label_count(&label, 1);
        }
        self.toast = Some(Toast::new("tag", title, "").with_undo(undo));
    }

    fn take_suggestions(&mut self) {
        let undo = self.label_snapshot();
        let files = std::mem::take(&mut self.data.unlabelled);
        for file in &files {
            self.label_count(&file.label, 1);
        }
        self.toast = Some(Toast::new("tag", format!("{} labelled", counted(files.len() as u32)), "").with_undo(undo));
    }

    /// Puts a new label after the others, or after those inside the same one.
    pub fn add_label(&mut self, name: SharedString, color: Option<SharedString>, inside: Option<&SharedString>) {
        let at = inside.and_then(|outer| {
            let at = self.data.labels.iter().position(|l| l.name == *outer)?;
            Some(at + 1 + self.labels_in(outer).len())
        });
        let label = Label { name, color, files: 0 };
        self.data.labels.insert(at.unwrap_or(self.data.labels.len()), label);
    }

    pub fn change_label(&mut self, old: &SharedString, new: SharedString, color: Option<SharedString>) {
        for label in self.data.labels.iter_mut().filter(|l| l.name == *old) {
            label.name = new.clone();
            // Those inside another one go by its colour.
            if label.color.is_some() {
                label.color = color.clone();
            }
        }
        self.swap_label(old, &new);
        for rule in self.data.rules.iter_mut().filter(|r| r.label == *old) {
            rule.then = rule.then.replace(old.as_ref(), &new).into();
            rule.label = new.clone();
        }
        for name in self.data.unlabelled.iter_mut().map(|s| &mut s.label).filter(|l| *l == old) {
            *name = new.clone();
        }
        let spots = self.back.iter_mut().chain(&mut self.forward).map(|s| &mut s.screen);
        for screen in spots.chain([&mut self.screen]).filter(|s| **s == Screen::Label(old.clone())) {
            *screen = Screen::Label(new.clone());
        }
    }

    /// Every file with one label gets another, wherever it is.
    fn swap_label(&mut self, old: &SharedString, new: &SharedString) {
        fn walk(files: &mut [File], old: &SharedString, new: &SharedString) {
            for file in files {
                if file.label == *old {
                    file.label = new.clone();
                }
                walk(&mut file.files, old, new);
            }
        }
        for library in self.data.groups.iter_mut().flat_map(|g| &mut g.libraries) {
            walk(&mut library.files, old, new);
        }
        self.data.search.hits.iter_mut().filter(|h| h.label == *old).for_each(|h| h.label = new.clone());
    }

    pub fn delete_label(&mut self, name: &SharedString) {
        let undo = self.label_snapshot();
        let outer = self.outer_label(name).map(|l| l.name.clone());
        let mut gone: Vec<SharedString> = self.labels_in(name).iter().map(|l| l.name.clone()).collect();
        if outer.is_some() {
            gone.clear();
        }
        gone.push(name.clone());
        for label in &gone {
            // Files of an inner label go back to the one around it.
            self.swap_label(label, &outer.clone().unwrap_or_default());
        }
        self.data.labels.retain(|l| !gone.contains(&l.name));
        self.data.rules.retain(|r| !gone.contains(&r.label));
        self.data.unlabelled.retain(|s| !gone.contains(&s.label));
        if matches!(&self.screen, Screen::Label(on) if gone.contains(on)) {
            self.go(outer.map_or(Screen::Labels, Screen::Label));
        }
        self.toast = Some(Toast::new("tag", format!("{name} deleted"), "The files stay where they are").with_undo(undo));
    }

    /// Adds the rule that the New rule dialog describes.
    pub fn create_rule(&mut self) {
        let Some((when, then, label)) = self.rule_words() else { return };
        self.data.rules.push(Rule { when, then, label, on: true });
        self.dialog = None;
        self.toast = Some(Toast::new("tag", "Rule added", "It applies to files from now on"));
    }

    /// What the New rule dialog says so far, once it says enough.
    pub fn rule_words(&self) -> Option<(SharedString, SharedString, SharedString)> {
        let kind = self.picked("rule-when", RULE_KINDS[0]);
        let words = self.typed("rule").trim();
        let when = if kind == RULE_KINDS[2] {
            format!("When a file is added to {}", self.rule_place())
        } else if words.is_empty() {
            return None;
        } else if kind == RULE_KINDS[1] {
            format!("When a file contains \"{words}\"")
        } else {
            format!("When a file name contains \"{words}\"")
        };
        let label = self.rule_label()?;
        Some((when.into(), format!("Label it {label}").into(), label))
    }

    pub fn rule_place(&self) -> SharedString {
        let first = self.libraries().next().map(|at| self.library_at(at).name.clone()).unwrap_or_default();
        self.picked("rule-place", &first)
    }

    pub fn rule_label(&self) -> Option<SharedString> {
        let first = self.data.labels.first()?.name.clone();
        Some(self.picked("rule-label", &first))
    }

    // ---- In the sidebar ----

    /// Lets files be dropped on a label to give it to them.
    fn takes_files(&self, item: Stateful<Div>, label: &SharedString, cx: &mut Context<Self>) -> Stateful<Div> {
        let label = label.clone();
        item.drag_over::<Dragged>(|s, _, _, _| s.bg(rgb(TINT)).border_color(rgb(ACCENT))).on_drop(cx.listener(
            move |this, dragged: &Dragged, _, cx| {
                this.label_dropped(dragged, &label);
                cx.notify();
            },
        ))
    }

    pub fn label_list(&self, cx: &mut Context<Self>) -> Div {
        // The label that's open shows what is inside it.
        let on = match &self.screen {
            Screen::Label(name) => Some(name.clone()),
            _ => None,
        };
        let open = on.as_ref().map(|name| self.outer_label(name).map_or(name, |l| &l.name).clone());
        let mut rows = Vec::new();
        for label in &self.data.labels {
            let outer = self.outer_label(&label.name).map(|l| &l.name);
            if outer.is_some() && outer != open.as_ref() {
                continue;
            }
            let here = on.as_ref() == Some(&label.name);
            let lead = row().w(px(16.)).flex_none().justify_center();
            let lead = if outer.is_some() { lead } else { lead.child(dot(self.label_color(&label.name)).size(px(8.))) };
            let row = nav_row(SharedString::from(format!("label {}", label.name)), here)
                .px(px(8.))
                .gap(px(10.))
                .text_color(rgb(if here { INK } else { MUTE }))
                .child(lead)
                .child(div().flex_1().truncate().child(label.name.clone()))
                .child(text(SMALL, MUTE, label.files.to_string()))
                .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::OneLabel(label.name.clone()), cx))
                .on_click(Self::run(cx, Act::Go(Screen::Label(label.name.clone()))));
            rows.push(self.takes_files(row, &label.name, cx));
        }
        let all = self.screen == Screen::Labels;
        let color = if all { INK } else { MUTE };
        let all = nav_row("all labels", all)
            .px(px(8.))
            .gap(px(10.))
            .text_color(rgb(color))
            .child(icon("tag", 16., color))
            .child(div().flex_1().child("All labels"))
            .when(!self.data.unlabelled.is_empty(), |d| d.child(text(SMALL, MUTE, format!("{} to label", self.data.unlabelled.len()))))
            .on_click(Self::run(cx, Act::Go(Screen::Labels)));
        col()
            .flex_none()
            .gap(px(2.))
            .child(
                row()
                    .h(px(20.))
                    .mt(px(16.))
                    .mb(px(2.))
                    .pl(px(8.))
                    .pr(px(4.))
                    .justify_between()
                    .child(text(SMALL, MUTE, "Labels").font_weight(FontWeight::MEDIUM))
                    .child(
                        icon_button("sidebar-new-label", "plus", MUTE)
                            .size(px(20.))
                            .rounded(px(5.))
                            .aria_label("New label")
                            .tooltip(crate::tip("New label"))
                            .on_click(Self::run(cx, Act::NewLabel)),
                    ),
            )
            .children(rows)
            .child(all)
    }

    // ---- Every label ----

    pub fn labels(&self, cx: &mut Context<Self>) -> AnyElement {
        let cards: Vec<_> = self.top_labels().map(|label| self.label_card(label, cx)).collect();
        let columns = if self.main_width() < 640. { 2 } else { 3 };
        let waiting = section_with("Needs a label", self.data.unlabelled.len() > 1, "suggest-all", "Add all", cx, Self::take_suggestions);
        let waiting = waiting.child(self.suggestions(cx));
        let rules = section_with("Rules", true, "new-rule", "New rule", cx, |this| this.open(Dialog::NewRule(None)));
        let rules = rules.child(self.rules(cx));
        let narrow = self.narrow();
        let below = div().flex().flex_none().gap(px(28.)).map(|d| if narrow { d.flex_col() } else { d.items_start() });
        let half = |d: Div| if narrow { d.flex_none() } else { d.flex_1().min_w_0() };
        let top = self.top_labels().count();
        screen(
            header(
                "Labels",
                note(format!("{top} labels, across every library")),
                row().child(button("new-label", Some("plus"), "New label", Style::Solid).on_click(Self::run(cx, Act::NewLabel))),
            ),
            page()
                .gap(px(28.))
                .child(div().grid().grid_cols(columns).flex_none().gap_4().children(cards))
                .child(below.child(half(waiting)).child(half(rules))),
        )
    }

    /// A label with a look at its latest files.
    fn label_card(&self, label: &Label, cx: &mut Context<Self>) -> AnyElement {
        let name = &label.name;
        let inner = self.labels_in(name);
        let about = if inner.is_empty() {
            match self.label_places(name).as_slice() {
                [] => "Nothing has it yet".to_string(),
                [one] => format!("In {one}"),
                [one, two] => format!("In {one} and {two}"),
                [one, rest @ ..] => format!("In {one} and {} more libraries", rest.len()),
            }
        } else {
            inner.iter().map(|l| format!("{} {}", l.name, l.files)).collect::<Vec<_>>().join(", ")
        };
        let card = card()
            .id(SharedString::from(format!("label card {name}")))
            .min_w_0()
            .rounded(px(12.))
            .cursor_pointer()
            .hover(|s| s.border_color(rgb(LINE2)).bg(rgb(SUB)))
            .child(self.label_pictures(name))
            .child(
                col()
                    .px_4()
                    .py(px(12.))
                    .gap(px(2.))
                    .border_t_1()
                    .border_color(rgb(LINE))
                    .child(
                        row()
                            .gap(px(8.))
                            .child(dot(self.label_color(name)).size(px(8.)))
                            .child(heading(name.clone()).flex_1())
                            .child(note(if label.files == 0 { "No files".into() } else { counted(label.files) }).flex_none()),
                    )
                    .child(note(about).pl(px(16.))),
            )
            .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::OneLabel(name.clone()), cx))
            .on_click(Self::run(cx, Act::Go(Screen::Label(name.clone()))));
        self.takes_files(card, name, cx).into_any_element()
    }

    /// Up to three of a label's files, one large and the others beside it.
    fn label_pictures(&self, label: &str) -> Div {
        let files = self.labelled(label);
        let mut seen: Vec<String> = Vec::new();
        // Files with a picture say more, and the same picture twice says less.
        let (mut shown, mut plain): (Vec<&File>, Vec<&File>) = (Vec::new(), Vec::new());
        for (_, file) in files {
            match self.picture_of(&file.name) {
                Some(path) if !seen.contains(&path) => {
                    seen.push(path);
                    shown.push(file);
                }
                Some(_) => {}
                None => plain.push(file),
            }
        }
        shown.extend(plain);
        shown.truncate(3);
        let tile = |file: &File, first: bool, last: bool| match self.picture_of(&file.name) {
            Some(path) => filled(path, |i| i.when(first, |i| i.rounded_tl(px(11.))).when(last, |i| i.rounded_tr(px(11.)))),
            None => row()
                .justify_center()
                .bg(rgb(SUB))
                .when(first, |d| d.rounded_tl(px(11.)))
                .when(last, |d| d.rounded_tr(px(11.)))
                .child(type_icon(&file.name, false, true, if first { 56. } else { 40. })),
        };
        let strip = div().flex().h(px(PICTURES)).flex_none().gap(px(1.));
        match shown.as_slice() {
            [] => strip.relative().items_center().justify_center().child(hatch(LINE).absolute().inset_0().rounded_t(px(11.))).child(
                row().relative().size(px(36.)).justify_center().rounded(px(9.)).bg(rgb(PANEL)).child(icon("tag", 18., MUTE)),
            ),
            [one] => strip.child(tile(one, true, true).size_full()),
            [one, two] => strip.child(tile(one, true, false).h_full().w(relative(0.62))).child(tile(two, false, true).h_full().flex_1()),
            [one, two, three, ..] => strip.child(tile(one, true, false).h_full().w(relative(0.62))).child(
                col()
                    .h_full()
                    .flex_1()
                    .min_w_0()
                    .gap(px(1.))
                    .child(tile(two, false, true).w_full().h(px(PICTURES / 2. - 0.5)).flex_none())
                    .child(tile(three, false, false).w_full().h(px(PICTURES / 2. - 0.5)).flex_none()),
            ),
        }
    }

    /// Files without a label, each with a guess.
    fn suggestions(&self, cx: &mut Context<Self>) -> Div {
        let rows = self.data.unlabelled.iter().enumerate().map(|(i, file)| {
            let label = file.label.clone();
            card_row(i, 52.)
                .gap_3()
                .child(self.thumb(&file.name, file.folder, true))
                .child(stack(file.name.clone(), file.place.clone()).flex_1())
                .child(
                    row()
                        .flex_none()
                        .gap(px(2.))
                        .child(
                            button(("suggest", i), None, "", Style::Outline)
                                .gap(px(8.))
                                .child(dot(self.label_color(&label)))
                                .child(format!("Add {label}"))
                                .on_click(Self::run(cx, Act::Suggest(i, Some(label)))),
                        )
                        .child(
                            icon_button(("suggest-other", i), "chevron-down", MUTE)
                                .mr(px(-6.))
                                .aria_label("Pick another label")
                                .tooltip(crate::tip("Pick another label"))
                                .on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                                    cx.stop_propagation();
                                    this.open_menu_at(MenuKind::Suggest(i), f32::from(e.position().x) - 190., f32::from(e.position().y) + 14.);
                                    cx.notify();
                                })),
                        ),
                )
        });
        let rows: Vec<_> = rows.collect();
        if rows.is_empty() {
            return card().child(card_row(0, 52.).gap_3().child(icon("circle-check", 16., GREEN)).child(note("Every file has a label")));
        }
        card().children(rows)
    }

    fn rules(&self, cx: &mut Context<Self>) -> Div {
        let rows = self.data.rules.iter().enumerate().map(|(i, rule)| {
            card_row(i, 52.)
                .id(("rule-row", i))
                .group("rule")
                .gap_3()
                .child(
                    col()
                        .flex_1()
                        .min_w_0()
                        .when(!rule.on, |d| d.opacity(0.6))
                        .child(name(rule.when.clone()).line_height(px(18.)))
                        .child(
                            row()
                                .gap(px(6.))
                                .child(dot(self.label_color(&rule.label)))
                                .child(text(SMALL, MUTE, rule.then.clone()).line_height(px(16.))),
                        ),
                )
                .child(
                    div().invisible().group_hover("rule", |s| s.visible()).child(
                        icon_button(("rule-delete", i), "trash-2", MUTE)
                            .aria_label("Delete rule")
                            .tooltip(crate::tip("Delete rule"))
                            .on_click(Self::run(cx, Act::DeleteRule(i))),
                    ),
                )
                .child(switch(("rule", i), rule.on).on_click(Self::on(cx, move |this| this.data.rules[i].on ^= true)))
        });
        let rows: Vec<_> = rows.collect();
        if rows.is_empty() {
            return card().child(card_row(0, 52.).child(note("Rules label new files for you")));
        }
        card().children(rows)
    }

    pub fn delete_rule(&mut self, i: usize) {
        let undo = self.label_snapshot();
        if i < self.data.rules.len() {
            self.data.rules.remove(i);
            self.toast = Some(Toast::new("trash-2", "Rule deleted", "").with_undo(undo));
        }
    }

    // ---- The files of one label ----

    pub fn label_page(&self, name: &SharedString, cx: &mut Context<Self>) -> AnyElement {
        let Some(label) = self.label_at(name) else { return self.labels(cx) };
        let narrow = self.narrow();
        let top = self.outer_label(name).unwrap_or(label);
        let places = self.label_places(name);
        let place = self.picked("label-in", "Any library");

        let menu = name.clone();
        let more = icon_button("label-more", "ellipsis", MUTE)
            .size(px(30.))
            .aria_label("More")
            .tooltip(crate::tip("More"))
            .on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                cx.stop_propagation();
                this.open_menu_at(MenuKind::OneLabel(menu.clone()), f32::from(e.position().x) - 190., f32::from(e.position().y) + 18.);
                cx.notify();
            }));
        let within = match places.len() {
            0 if label.files == 0 => "No files yet".into(),
            0 => counted(label.files),
            1 => format!("{} in {}", counted(label.files), places[0]),
            n => format!("{} in {n} libraries", counted(label.files)),
        };
        let below = row().gap(px(6.)).child(dot(self.label_color(name))).child(note(within));
        let actions = row().child(more).child(
            button("label-rule", None, "New rule", Style::Outline).on_click(Self::run(cx, Act::NewRule(name.clone()))),
        );
        let header = self.browser_header(top.name.clone(), below, actions, cx);

        // The labels inside it work like filters.
        let inner = self.labels_in(&top.name);
        let parts = std::iter::once(("All".into(), top)).chain(inner.iter().map(|l| (l.name.clone(), *l)));
        let parts = parts.map(|(title, part): (SharedString, &Label)| {
            segment(SharedString::from(format!("part {}", part.name)), title, Some(part.files as usize), part.name == *name)
                .on_click(Self::run(cx, Act::Go(Screen::Label(part.name.clone()))))
        });
        let parts: Vec<_> = parts.collect();
        let options: Vec<SharedString> = std::iter::once("Any library".into()).chain(places.iter().cloned()).collect();
        let pad = if narrow { 16. } else { 24. };
        let toolbar = row()
            .flex_none()
            .px(px(pad))
            .pt(px(if narrow { 12. } else { 20. }))
            .pb(px(14.))
            .justify_between()
            .child(if inner.is_empty() { div() } else { segment_box().children(parts) })
            .when(places.len() > 1, |d| d.child(self.select("label-in", "Any library", &options, 150., cx)));

        let files: Vec<_> = self.labelled(name);
        let files: Vec<_> = files.into_iter().filter(|((at, _), _)| place == "Any library" || self.library_at(*at).name == place).collect();
        let shown = files.len();
        let [status, tagged, changed] = self.columns([230., 130., 130.]);
        let widths = [status, tagged, changed, STAR];
        let rows = files.into_iter().map(|(folder, file)| {
            let (at, menu) = ((folder.clone(), file.name.clone()), MenuKind::Labelled(folder.clone(), file.name.clone()));
            let id = SharedString::from(format!("{folder:?}{}", file.name));
            table_row(&widths[..3], ROW, vec![
                self.file_cell(&file.name, false, file.place.local, self.trail(&folder)),
                self.file_status(file).into_any_element(),
                self.label_tag(&file.label).into_any_element(),
                note(file.changed.clone()).into_any_element(),
            ])
            .child(self.file_star(folder, file, cx))
            .id(id)
            .cursor_pointer()
            .hover(|s| s.bg(rgb(SUB)))
            .on_mouse_down(MouseButton::Right, self.menu_on_click(menu, cx))
            .on_click(Self::on(cx, move |this| this.show(at.0.clone(), at.1.clone())))
        });
        let rows: Vec<_> = rows.collect();
        let list = if rows.is_empty() {
            self.no_labelled(name, cx).into_any_element()
        } else {
            table(Some(table_head(&widths, &["Name", "Status", "Label", "Changed", ""])), rows).into_any_element()
        };

        let rules = self.data.rules.iter().filter(|r| r.on && self.is_under(&r.label, name)).count();
        let rules = match rules {
            0 => "No rules add it".to_string(),
            1 => "1 rule uses it".to_string(),
            n => format!("{n} rules use it"),
        };
        let total = if place == "Any library" { label.files.max(shown as u32) } else { shown as u32 };
        let amount = if total as usize > shown { format!("Showing {shown} of {}", counted(total)) } else if shown == 0 { "No files".into() } else { counted(total) };
        let footer = row()
            .h(px(36.))
            .px(px(pad))
            .flex_none()
            .justify_between()
            .border_t_1()
            .border_color(rgb(LINE))
            .child(note(amount))
            .child(note(rules).id("label-rules").cursor_pointer().hover(|s| s.text_color(rgb(INK))).on_click(Self::run(cx, Act::Go(Screen::Labels))));
        let list = col().id("labelled").flex_1().min_h_0().overflow_y_scroll().px(px(pad)).pb(px(14.)).child(list);
        screen(header, col().flex_1().min_h_0().child(toolbar).child(list).child(footer))
    }

    fn no_labelled(&self, name: &SharedString, cx: &mut Context<Self>) -> Div {
        col()
            .items_center()
            .pt(px(96.))
            .gap(px(14.))
            .child(tile("tag", 40.))
            .child(
                col()
                    .items_center()
                    .gap(px(2.))
                    .child(heading(format!("Nothing is labelled {name} yet")))
                    .child(note("Right-click a file and pick Label, or let a rule do it")),
            )
            .child(button("label-first-rule", None, "New rule", Style::Outline).on_click(Self::run(cx, Act::NewRule(name.clone()))))
    }
}

/// A heading with a quiet button at the end of its line.
fn section_with(
    title: &'static str,
    show: bool,
    id: &'static str,
    label: &'static str,
    cx: &mut Context<Renao>,
    act: impl Fn(&mut Renao) + 'static,
) -> Div {
    col().gap(px(10.)).child(row().h(px(28.)).justify_between().child(heading(title)).when(show, |d| {
        d.child(button(id, None, label, Style::Ghost).h(px(28.)).mr(px(-8.)).on_click(Renao::on(cx, act)))
    }))
}
