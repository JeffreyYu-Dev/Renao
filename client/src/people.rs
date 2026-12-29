//! Who is here, what they have open, and going along with them.

use gpui::{AnyElement, Context, Div, FontWeight, SharedString, Stateful, div, prelude::*, px};

use crate::{
    Renao, Screen,
    data::{Doing, Person, Sheet},
    menus::Act,
    screens::note,
    ui::*,
};

/// The colour of someone's pointer and marks, and of text on it.
pub fn person_color(tone: &str) -> (u32, u32) {
    match tone {
        "green" => (0x4cb782, 0x0b1f15),
        "orange" => (0xd9853b, 0x241204),
        "yellow" => (0xe0b03c, 0x2a1f00),
        "grey" => (0x9a9da6, 0x17181b),
        _ => (0x4a83f0, 0xffffff),
    }
}

/// A name on its person's colour, next to what they point at or write.
pub fn name_flag(person: &Person) -> Div {
    let (color, ink) = person_color(&person.tone);
    row()
        .h(px(18.))
        .px(px(6.))
        .flex_none()
        .rounded(px(4.))
        .bg(rgb(color))
        .text_size(px(SMALL))
        .line_height(px(14.))
        .font_weight(FontWeight::MEDIUM)
        .text_color(rgb(ink))
        .child(person.first().to_string())
}

/// Someone's pointer. Its tip is at the top left.
pub fn pointer(person: &Person) -> Div {
    let (color, _) = person_color(&person.tone);
    div()
        .relative()
        .child(icon("pointer", 18., color.into()).absolute().top(px(-3.)).left(px(-3.)))
        .child(div().absolute().left(px(12.)).top(px(13.)).child(name_flag(person)))
}

impl Renao {
    pub fn is_here(&self, person: &Person) -> bool {
        let you = person.id == self.data.user;
        self.data.online && person.here && !(you && (self.away || !self.data.settings.show_here))
    }

    /// Someone's picture with a dot when they're here, on a background of `under`.
    pub fn face(&self, person: &Person, size: f32, under: Color) -> Div {
        let here = self.is_here(person);
        let (dot, out) = if size > 26. { (12., 3.) } else { (10., 2.) };
        let dot = div()
            .absolute()
            .right(px(-out))
            .bottom(px(-out))
            .size(px(dot))
            .rounded_full()
            .border_2()
            .border_color(rgb(under))
            .bg(rgb(GREEN));
        div()
            .relative()
            .flex_none()
            .child(avatar_of(person, size).when(!here && person.photo.is_some(), |d| d.opacity(0.55)))
            .when(here, |d| d.child(dot))
    }

    /// Faces that overlap, and how many more there are.
    pub fn faces(&self, people: &[SharedString], size: f32, most: usize, under: Color) -> Div {
        let ring = |i: usize| {
            div().flex_none().rounded_full().border_2().border_color(rgb(under)).bg(rgb(under)).when(i > 0, |d| d.ml(px(-size * 0.36)))
        };
        let more = people.len().saturating_sub(most);
        let faces = people.iter().take(most).enumerate().map(|(i, id)| ring(i).child(avatar_of(self.person(id), size)));
        let rest = (more > 0).then(|| {
            ring(1).child(
                row()
                    .size(px(size))
                    .justify_center()
                    .rounded_full()
                    .bg(rgb(SEGMENT))
                    .text_size(px(SMALL))
                    .font_weight(FontWeight::MEDIUM)
                    .text_color(rgb(MUTE))
                    .child(format!("+{more}")),
            )
        });
        row().flex_none().children(faces.collect::<Vec<_>>()).children(rest)
    }

    // ---- What they have open ----

    /// The page or file in front of the user, if others can be in it too.
    pub fn viewing(&self) -> Option<Sheet> {
        match &self.screen {
            Screen::Note(id) => Some(Sheet::Note(id.clone())),
            Screen::Together(file) => Some(Sheet::File(file.clone())),
            _ => None,
        }
    }

    /// What someone is doing: here, if they're on this page too, and otherwise
    /// where they're working.
    pub fn doing<'a>(&self, person: &'a Person) -> Option<&'a Doing> {
        let viewing = self.viewing();
        let same = person.open.iter().find(|d| Some(&d.sheet) == viewing.as_ref());
        same.or(person.open.first()).filter(|_| self.is_here(person))
    }

    /// Everyone who has something open, with what they're doing in it.
    pub fn people_in(&self, sheet: &Sheet) -> Vec<(&Person, &Doing)> {
        let here = self.data.people.iter().filter(|p| self.is_here(p));
        here.filter_map(|p| p.open.iter().find(|d| d.sheet == *sheet).map(|d| (p, d))).collect()
    }

    /// The people working in a file right now, as opposed to having it open.
    pub fn working_in(&self, file: &str) -> Vec<(&Person, &Doing)> {
        let others = self.data.people.iter().filter(|p| p.id != self.data.user && self.is_here(p));
        others.filter_map(|p| p.open.first().filter(|d| d.sheet == Sheet::File(file.to_string().into())).map(|d| (p, d))).collect()
    }

    /// First names of the others who have a file open.
    pub fn others_in(&self, file: &str) -> Vec<String> {
        let people = self.people_in(&Sheet::File(file.to_string().into())).into_iter();
        people.filter(|(p, _)| p.id != self.data.user).map(|(p, _)| p.first().to_string()).collect()
    }

    /// Whoever is on this page, you first.
    pub fn everyone_in(&self, sheet: &Sheet) -> Vec<SharedString> {
        let mut ids = vec![self.data.user.clone()];
        ids.extend(self.people_in(sheet).into_iter().map(|(p, _)| p.id.clone()).filter(|id| *id != self.data.user));
        ids
    }

    /// "Soil report", without the end of the file name.
    pub fn sheet_name(&self, sheet: &Sheet) -> SharedString {
        match sheet {
            Sheet::File(file) => file.rsplit_once('.').map_or(file.clone(), |(stem, _)| stem.to_string().into()),
            Sheet::Note(id) => self.note_title(id),
        }
    }

    pub fn sheet_screen(sheet: &Sheet) -> Screen {
        match sheet {
            Sheet::File(file) => Screen::Together(file.clone()),
            Sheet::Note(id) => Screen::Note(id.clone()),
        }
    }

    /// What people do together with a file.
    pub fn together_verb(file: &str) -> &'static str {
        if matches!(file_type(file, false), "dwg" | "skp" | "pdf" | "jpg" | "psd") { "Mark up together" } else { "Edit together" }
    }

    // ---- Going along ----

    /// Goes where someone is and stays with them, or lets go of them.
    pub fn follow(&mut self, id: SharedString) {
        if self.following.as_ref() == Some(&id) {
            self.following = None;
            return;
        }
        let to = self.doing(self.person(&id)).map(|d| Self::sheet_screen(&d.sheet));
        if let Some(to) = to {
            if self.screen != to {
                self.go(to);
            }
            self.following = Some(id);
        }
    }

    /// Opens what someone is working in.
    pub fn join(&mut self, id: &SharedString) {
        if let Some(to) = self.doing(self.person(id)).map(|d| Self::sheet_screen(&d.sheet)) {
            self.go(to);
        }
    }

    pub fn follow_button(&self, person: &Person, cx: &mut Context<Self>) -> Stateful<Div> {
        let on = self.following.as_ref() == Some(&person.id);
        let id = person.id.clone();
        button(SharedString::from(format!("follow {id}")), None, if on { "Stop" } else { "Follow" }, Style::Outline)
            .h(px(26.))
            .px(px(9.))
            .on_click(Self::on(cx, move |this| this.follow(id.clone())))
    }

    /// The edge of the page while the user goes along with someone.
    pub fn follow_frame(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let person = self.person(self.following.as_ref()?);
        let doing = self.doing(person)?;
        if Some(&doing.sheet) != self.viewing().as_ref() {
            return None;
        }
        let (color, ink) = person_color(&person.tone);
        let stop = row()
            .id("stop-following")
            .absolute()
            .top_0()
            .left(gpui::relative(0.5))
            .ml(px(-90.))
            .w(px(180.))
            .h(px(24.))
            .justify_center()
            .gap(px(6.))
            .rounded_b(px(7.))
            .bg(rgb(color))
            .text_size(px(NOTE))
            .font_weight(FontWeight::MEDIUM)
            .text_color(rgb(ink))
            .cursor_pointer()
            .child(format!("Following {}", person.first()))
            .child(icon("x", 12., ink.into()))
            .aria_label("Stop following")
            .on_click(Self::on(cx, |this| this.following = None));
        let frame = div().absolute().inset_0().rounded(px(9.)).border_2().border_color(rgb(color)).child(stop);
        Some(frame.into_any_element())
    }

    /// What opens when someone on the Team page is clicked.
    pub fn who_card(&self, id: &SharedString, cx: &mut Context<Self>) -> Div {
        let person = self.person(id);
        let doing = self.doing(person);
        let about = if self.is_here(person) || !person.here { person.about.clone() } else { "Appears away".into() };
        let about = if about.is_empty() { person.status.clone() } else { about };
        let (follow, join, changes) = (id.clone(), id.clone(), id.clone());
        let following = self.following.as_ref() == Some(id);
        let sheet = doing.map(|doing| {
            let (glyph, title) = match &doing.sheet {
                Sheet::File(file) => (type_icon(file, false, true, 16.).into_any_element(), file.clone()),
                Sheet::Note(note) => (self.note_icon(note, 16.).into_any_element(), self.note_title(note)),
            };
            card().rounded(px(8.)).child(
                row().h(px(56.)).px(px(12.)).gap(px(10.)).child(glyph).child(stack(title, doing.what.clone()).flex_1()),
            )
        });
        let join_label = match doing.map(|d| &d.sheet) {
            Some(Sheet::Note(_)) => "Join on page",
            _ => "Join in file",
        };
        let actions = if doing.is_some() {
            row()
                .gap_2()
                .child(
                    button("who-follow", None, if following { "Stop following" } else { "Follow" }, Style::Outline)
                        .flex_1()
                        .on_click(Self::on(cx, move |this| {
                            this.menu = None;
                            this.follow(follow.clone());
                        })),
                )
                .child(button("who-join", None, join_label, Style::Solid).flex_1().on_click(Self::on(cx, move |this| {
                    this.menu = None;
                    this.join(&join);
                })))
        } else {
            row().child(
                button("who-changes", None, "See their changes", Style::Outline)
                    .flex_1()
                    .on_click(Self::run(cx, Act::Changes(changes))),
            )
        };
        let last = doing.is_none().then(|| note(person.status.clone())).filter(|_| !person.about.is_empty());
        col()
            .occlude()
            .w(px(300.))
            .p(px(14.))
            .gap(px(14.))
            .rounded(px(12.))
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(HOVER))
            .shadow(shadow(8., 24., 0.35))
            .child(
                row()
                    .gap_3()
                    .child(self.face(person, 32., HOVER))
                    .child(col().min_w_0().child(heading(person.name.clone()).line_height(px(18.))).child(note(about).line_height(px(17.)))),
            )
            .children(sheet)
            .children(last)
            .child(actions)
    }
}
