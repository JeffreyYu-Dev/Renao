//! The folder browser: a library's files as a list, columns or pictures.

use gpui::{
    AnyElement, ClickEvent, Context, Div, FontWeight, MouseButton, MouseDownEvent, ObjectFit, SharedString,
    Stateful, Window, div, img, prelude::*, px,
};

use crate::{
    MAC, Naming, Renao, Screen,
    data::{Arriving, Deleted, File, Place},
    dialogs::Dialog,
    drop::{Dragged, Preview, landing_zone},
    files::{Folder, Sort},
    menus::{Act, MenuKind, command},
    screens::{STAR, matches, note, screen},
    tip,
    ui::*,
};

/// Status, label, date and star, next to the side panel.
const COLUMNS: [f32; 4] = [166., 105., 112., 56.];

fn is_picture(file: &File) -> bool {
    file_type(&file.name, file.folder) == "jpg"
}

impl Renao {
    // ---- Pictures ----

    pub fn picture_of(&self, file: &str) -> Option<String> {
        self.data.pictures.get(file).map(|name| format!("pictures/{name}.png"))
    }

    /// A file's icon in a list, or a small picture for photos and artwork.
    pub fn thumb(&self, file: &str, folder: bool, here: bool) -> AnyElement {
        let shows = matches!(file_type(file, folder), "jpg" | "psd");
        match self.picture_of(file).filter(|_| shows) {
            Some(path) => div()
                .size(px(28.))
                .flex_none()
                .when(!here, |d| d.opacity(0.55))
                .child(img(path).size_full().rounded(px(5.)).object_fit(ObjectFit::Cover))
                .into_any_element(),
            None => type_icon(file, folder, here, 28.).into_any_element(),
        }
    }

    /// Fills its box with a picture of the file, or shows a large icon. The
    /// picture gets the corners of the box it's in: this round at the top, and
    /// at the bottom.
    pub fn preview(&self, file: &str, folder: bool, here: bool, (top, bottom): (f32, f32)) -> AnyElement {
        match self.picture_of(file) {
            Some(path) => {
                // Folder pictures are cut out, so they need the space around them.
                let fit = if folder { ObjectFit::Contain } else { ObjectFit::Cover };
                img(path)
                    .size_full()
                    .object_fit(fit)
                    .rounded_t(px(top))
                    .rounded_b(px(bottom))
                    .when(!here, |d| d.opacity(0.7))
                    .into_any_element()
            }
            None => type_icon(file, folder, here, 56.).into_any_element(),
        }
    }

    pub fn file_cell(&self, file: &SharedString, folder: bool, here: bool, detail: impl Into<SharedString>) -> AnyElement {
        row()
            .gap_3()
            .min_w_0()
            .child(self.thumb(file, folder, here))
            .child(stack(file.clone(), detail))
            .into_any_element()
    }

    // ---- What's shown ----

    fn passes(&self, file: &File) -> bool {
        let label = self.picked("label", "All labels");
        matches(file.place, &self.picked("place", "All")) && (label == "All labels" || self.is_under(&file.label, &label))
    }

    fn shown(&self) -> Vec<&File> {
        self.sorted(self.here()).into_iter().filter(|f| self.passes(f)).collect()
    }

    pub fn shown_names(&self) -> Vec<SharedString> {
        self.shown().iter().map(|f| f.name.clone()).collect()
    }

    /// Changes one file, wherever it is.
    pub fn change_file(&mut self, (at, path): &Folder, name: &str, change: impl FnOnce(&mut File)) {
        let files = self.data.groups[at.0].libraries[at.1].folder_mut(path);
        if let Some(file) = files.into_iter().flatten().find(|f| f.name == name) {
            change(file);
        }
    }

    // ---- The page ----

    fn step_buttons(&self, cx: &mut Context<Self>) -> Div {
        let step = |id: &'static str, icon_name, label, on: bool| {
            let color = if on { INK } else { BAR };
            icon_button(id, icon_name, color).aria_label(label).tooltip(tip(label))
        };
        row()
            .gap(px(2.))
            .flex_none()
            .child(step("back", "arrow-left", "Back", !self.back.is_empty()).on_click(Self::on(cx, Self::step_back)))
            .child(
                step("forward", "arrow-right", "Forward", !self.forward.is_empty())
                    .on_click(Self::on(cx, Self::step_forward)),
            )
    }

    pub fn browser_header(&self, title: SharedString, below: Div, actions: Div, cx: &mut Context<Self>) -> Div {
        row()
            .h(px(56.))
            .pl(px(18.))
            .pr(px(20.))
            .gap_3()
            .flex_none()
            .border_b_1()
            .border_color(rgb(LINE))
            .child(self.step_buttons(cx))
            .child(
                col()
                    .flex_1()
                    .min_w_0()
                    .child(text(TITLE, INK, title).line_height(px(21.)).font_weight(FontWeight::SEMIBOLD))
                    .child(below),
            )
            .child(actions.flex_none().gap_2())
    }

    /// The way here, each step a link: "My libraries / Harbour Park".
    fn crumbs(&self, cx: &mut Context<Self>) -> Div {
        let at = self.library;
        let group = self.data.groups[at.0].name.clone();
        let link = |id: usize, label: SharedString| {
            note(label).id(("crumb", id)).flex_none().cursor_pointer().hover(|s| s.text_color(rgb(INK)))
        };
        let first = link(0, group).on_click(Self::on(cx, |this| this.go(Screen::AllFiles)));
        if self.path.is_empty() {
            let who = match self.shared_names(at) {
                Some(who) => format!(", shared with {who}"),
                None => ", only you can open it".into(),
            };
            return row().child(first).child(note(who));
        }
        let parents = (0..self.path.len()).map(|depth| {
            let path = self.path[..depth].to_vec();
            let label = path.last().cloned().unwrap_or_else(|| self.library().name.clone());
            let to = self.drop_target(link(depth + 1, label), (at, path.clone()), cx);
            row().flex_none().child(note("/").px(px(5.))).child(to.on_click(Self::on(cx, move |this| this.visit(at, path.clone()))))
        });
        let parents: Vec<_> = parents.collect();
        row().child(first).children(parents)
    }

    pub fn files(&self, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let narrow = self.narrow();
        let title = self.folder_name(&self.folder());
        let empty = self.here().is_empty() && self.naming.is_none();
        let what = title.clone();
        let actions = row()
            .when(!narrow, |d| {
                d.child(button("new-folder", None, "New folder", Style::Ghost).on_click(Self::run(cx, Act::NewFolder)))
            })
            .child(button("share", Some("share"), "Share", Style::Outline).on_click(Self::on(cx, move |this| {
                this.open(Dialog::Share(this.library, what.clone()));
            })))
            .child(button("add-files", Some("plus"), "Add files", Style::Solid).on_click(Self::run(cx, Act::AddFiles)));
        let header = self.browser_header(title, self.crumbs(cx), actions, cx);
        if empty {
            return screen(header, self.empty_library(cx));
        }

        let shown = self.shown();
        let view = self.picked("view", "List");
        let list = match view.as_ref() {
            "Columns" => self.columns_view(window, cx),
            _ if shown.is_empty() && self.naming.is_none() => note("No files here match").into_any_element(),
            "Gallery" => self.gallery(&shown, window, cx),
            _ => self.list(&shown, window, cx),
        };
        let pad = if narrow { 16. } else { 24. };
        let page = col()
            .id("files")
            .flex_1()
            .min_w_0()
            .min_h_0()
            .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Empty, cx))
            .on_mouse_down(MouseButton::Left, cx.listener(|this, _: &MouseDownEvent, _, cx| {
                // A click beside the files lets go of them, and saves a new name.
                if this.naming.is_some() {
                    this.finish_naming();
                } else {
                    this.selected.clear();
                }
                cx.notify();
            }));
        let toolbar = self.toolbar(cx).flex_none().px(px(pad)).pt(px(if narrow { 12. } else { 20. })).pb(px(14.));
        let page = page.child(toolbar).child(if view == "Columns" {
            div().flex_1().min_h_0().child(list).into_any_element()
        } else {
            // Scrolls under the toolbar.
            col().id("list").flex_1().min_h_0().overflow_y_scroll().px(px(pad)).pb(px(14.)).child(list).into_any_element()
        });
        let page = page.child(self.footer(shown.len(), pad));
        let chosen = self.chosen();
        let content = if narrow {
            col().child(page).children((!chosen.is_empty()).then(|| self.file_bar(&chosen, cx)))
        } else {
            row().items_stretch().child(page).children((!chosen.is_empty()).then(|| self.side_panel(&chosen, window, cx)))
        };
        screen(header, content.flex_1().min_h_0())
    }

    /// Switches between the list, the columns and the cards.
    pub fn view_buttons(&self, cx: &mut Context<Self>) -> Div {
        let view = self.picked("view", "List");
        let views = [("list", "List"), ("columns-3", "Columns"), ("layout-grid", "Gallery")].map(|(icon_name, label)| {
            let on = view == label;
            row()
                .id(label)
                .w(px(32.))
                .h_full()
                .justify_center()
                .rounded(px(5.))
                .border_1()
                .border_color(if on { rgb(LINE2) } else { gpui::rgba(0) })
                .when(on, |d| d.bg(rgb(SEGMENT)))
                .cursor_pointer()
                .aria_label(label)
                .tooltip(tip(label))
                .child(icon(icon_name, 15., if on { INK } else { MUTE }))
                .on_click(Self::run(cx, Act::View(label)))
        });
        row().h(px(30.)).p(px(3.)).gap(px(2.)).rounded(px(8.)).bg(rgb(HOVER)).children(views)
    }

    fn toolbar(&self, cx: &mut Context<Self>) -> Div {
        let count = |filter| {
            let found = self.here().iter().filter(|f| matches(f.place, filter)).count();
            let more = if matches!(filter, "All" | "Cloud only") { self.unlisted() } else { 0 };
            (filter, Some(found + more))
        };
        let places = ["All", "On this computer", "Cloud only", "Not backed up"].map(count);
        row()
            .justify_between()
            .gap_2()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .child(self.segments("place", &places, cx))
            .child(
                row().flex_none().gap_2().child(self.view_buttons(cx)).child(self.select("label", "All labels", &self.label_options(), 105., cx)),
            )
    }

    /// How many files of the open folder the sample leaves out.
    fn unlisted(&self) -> usize {
        self.library().at(&self.path).map_or(self.library().more, |f| f.more) as usize
    }

    fn footer(&self, shown: usize, pad: f32) -> Div {
        let size = match self.library().at(&self.path) {
            Some(folder) => format!("{} in this folder", folder.size),
            None => format!("{} in this library", self.library().size),
        };
        let items = match (shown, self.unlisted()) {
            (1, 0) => "1 item".into(),
            (_, 0) => format!("{shown} items"),
            (_, more) => format!("Showing {shown} of {} items", self.here().len() + more),
        };
        let (left, right) = match (&self.over, self.naming.is_some()) {
            (Some(to), _) => {
                let hold = if MAC { "Hold ⌥ to copy instead" } else { "Hold Alt to copy instead" };
                (format!("Drop to move into {}", self.folder_name(to)), hold.to_string())
            }
            (_, true) => ("Press Return to save the name, or Escape to cancel".into(), String::new()),
            _ if self.selected.is_empty() => (items, size),
            _ => (format!("{items}, {} selected", self.selected.len()), size),
        };
        self.footer_bar(left, right, pad)
    }

    /// The line below the files.
    pub fn footer_bar(&self, left: String, right: String, pad: f32) -> Div {
        row()
            .h(px(36.))
            .px(px(pad))
            .gap_4()
            .flex_none()
            .justify_between()
            .border_t_1()
            .border_color(rgb(LINE))
            .child(note(left))
            .child(note(right).flex_none())
    }

    /// The field a new name is typed into.
    pub fn name_field(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        row()
            .w(px(220.))
            .h(px(28.))
            .min_w_0()
            .px_2()
            .rounded(px(6.))
            .border_1()
            .border_color(rgb(ACCENT))
            .bg(rgb(BG))
            .text_color(rgb(INK))
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .child(self.input("naming", "Name", window, cx))
    }

    /// Selecting, opening, dragging and the menu, for a file in any view.
    /// Folders also take what's dropped on them.
    fn handles(&self, item: Stateful<Div>, folder: Folder, file: &File, cx: &mut Context<Self>) -> Stateful<Div> {
        let name = file.name.clone();
        let here = folder == self.folder();
        let names = if here && self.selected.contains(&name) { self.selected.clone() } else { vec![name.clone()] };
        let dragged = Dragged { from: folder.clone(), names, folder: file.folder };
        let into = [folder.1.as_slice(), std::slice::from_ref(&name)].concat();
        let item = if file.folder { self.drop_target(item, (folder.0, into.clone()), cx) } else { item };
        let (clicked, pressed) = (name.clone(), name);
        let (at, is_folder, right) = (folder.clone(), file.folder, folder);
        let in_columns = self.picked("view", "List") == "Columns";
        item.cursor_pointer()
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_drag(dragged, Preview::new)
            .on_click(cx.listener(move |this, e: &ClickEvent, window, cx| {
                cx.stop_propagation();
                let more = command(&e.modifiers());
                let run = e.modifiers().shift;
                if this.naming.is_some() {
                    this.finish_naming();
                }
                if is_folder && !more && !run && (in_columns || e.click_count() == 2) {
                    this.visit(at.0, into.clone());
                    if in_columns {
                        // The folder's own column shows what's in it.
                        this.selected.clear();
                    }
                } else {
                    if this.folder() != at {
                        this.visit(at.0, at.1.clone());
                    }
                    let shown = this.shown_names();
                    this.choose(clicked.clone(), more, run, &shown);
                    if e.click_count() == 2 {
                        this.act(Act::Open, window, cx);
                    }
                }
                cx.notify();
            }))
            .on_mouse_down(MouseButton::Right, cx.listener(move |this, e: &MouseDownEvent, _, cx| {
                cx.stop_propagation();
                if this.folder() != right {
                    this.visit(right.0, right.1.clone());
                }
                this.choose_for_menu(pressed.clone());
                this.open_menu_at(MenuKind::Files, e.position.x.into(), e.position.y.into());
                cx.notify();
            }))
    }

    // ---- List ----

    fn list(&self, shown: &[&File], window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let narrow = self.narrow();
        let height = if narrow { 40. } else { ROW };
        let widths = if narrow { [150., 92., 98., 48.] } else { COLUMNS };
        let mut title = |label: &'static str, sort: Sort| {
            let on = self.sort.0 == sort;
            let arrow = if self.sort.1 { "chevron-down" } else { "chevron-up" };
            row()
                .id(label)
                .gap_1()
                .cursor_pointer()
                .child(text(SMALL, if on { INK } else { MUTE }, label).font_weight(FontWeight::MEDIUM))
                .when(on, |d| d.child(icon(arrow, 12., MUTE)))
                .on_click(Self::on(cx, move |this| this.sort_by(sort)))
                .into_any_element()
        };
        let head = table_row(&widths, HEAD, vec![
            title("Name", Sort::Name),
            title("Status", Sort::Status),
            title("Label", Sort::Label),
            title("Changed", Sort::Changed),
            div().into_any_element(),
        ]);
        let head = head.flex_none().on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation());
        let naming = matches!(self.naming, Some(Naming::Folder { .. })).then(|| {
            table_row(&widths, height, vec![
                row()
                    .gap_3()
                    .child(type_icon("", true, true, 28.))
                    .child(self.name_field(window, cx))
                    .into_any_element(),
                note("Not synced yet").into_any_element(),
                div().into_any_element(),
                note("Just now").into_any_element(),
                div().into_any_element(),
            ])
            .flex_none()
            .bg(rgb(TINT))
        });
        let folder = self.folder();
        let rows = shown.iter().enumerate().map(|(i, file)| {
            let on = self.selected.contains(&file.name);
            let first = if self.naming == Some(Naming::File(file.name.clone())) {
                row()
                    .gap_3()
                    .child(self.thumb(&file.name, file.folder, file.place.local))
                    .child(self.name_field(window, cx))
                    .into_any_element()
            } else {
                let cell = self.file_cell(&file.name, file.folder, file.place.local, file.size.clone());
                let people = self.working_in(&file.name);
                if people.is_empty() {
                    cell
                } else {
                    let under = if on { TINT } else { PANEL };
                    let faces = people.into_iter().take(2).map(|(person, _)| self.face(person, 22., under));
                    row().gap_2().pr_3().child(div().flex_1().min_w_0().child(cell)).children(faces).into_any_element()
                }
            };
            let (at, name) = (folder.clone(), file.name.clone());
            let star = star(("star", i), file.starred).on_click(Self::on(cx, move |this| {
                this.change_file(&at, &name, |f| f.starred ^= true);
            }));
            let line = table_row(&widths, height, vec![
                first,
                self.file_status(file).into_any_element(),
                self.label_tag(&file.label).into_any_element(),
                note(file.changed.clone()).into_any_element(),
                star.into_any_element(),
            ]);
            let line = line.id(("file", i)).flex_none();
            let line = line.when(on, |d| d.bg(rgb(TINT))).when(!on, |d| d.hover(|s| s.bg(rgb(SUB))));
            self.handles(line, folder.clone(), file, cx)
        });
        let rows: Vec<_> = rows.collect();
        table(Some(head), Vec::<Div>::new()).children(naming).children(rows).into_any_element()
    }

    pub fn file_status(&self, file: &File) -> Div {
        match &file.arriving {
            Some(a) => status("arrow-down", ACCENT_INK, format!("Arriving {}%", a.progress)),
            None => place_status(file.place),
        }
    }

    // ---- Columns ----

    fn columns_view(&self, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let depth = self.path.len();
        // The last three folders, with the open one as far left as it can be.
        let first = (depth + 1).saturating_sub(3);
        let columns = (first..first + 3).map(|level| {
            let column = col()
                .id(("column", level))
                .flex_1()
                .min_w_0()
                .h_full()
                .overflow_y_scroll()
                .pt(px(6.))
                .px_2()
                .pb_2()
                .gap(px(1.))
                .when(level < first + 2, |d| d.border_r_1().border_color(rgb(LINE)));
            if level > depth {
                return column;
            }
            let folder: Folder = (self.library, self.path[..level].to_vec());
            let files = self.library().folder(&folder.1).map_or(&[][..], |f| f.as_slice());
            let files: Vec<_> = self.sorted(files).into_iter().filter(|f| self.passes(f)).collect();
            let head = row()
                .h(px(28.))
                .px_2()
                .flex_none()
                .child(text(SMALL, MUTE, self.folder_name(&folder)).flex_1().font_weight(FontWeight::MEDIUM))
                .child(text(SMALL, MUTE, files.len().to_string()));
            let naming = (level == depth && matches!(self.naming, Some(Naming::Folder { .. }))).then(|| {
                row()
                    .h(px(30.))
                    .px_2()
                    .gap_2()
                    .flex_none()
                    .child(type_icon("", true, true, 16.))
                    .child(self.name_field(window, cx).w_full().flex_1())
            });
            let rows = files.into_iter().enumerate().map(|(i, file)| {
                let on_path = self.path.get(level) == Some(&file.name);
                let on = level == depth && self.selected.contains(&file.name);
                let renaming = on && self.naming == Some(Naming::File(file.name.clone()));
                let small = self.picture_of(&file.name).filter(|_| is_picture(file));
                let small = match small {
                    Some(path) => div()
                        .size(px(16.))
                        .flex_none()
                        .child(img(path).size_full().rounded(px(3.)).object_fit(ObjectFit::Cover))
                        .into_any_element(),
                    None => type_icon(&file.name, file.folder, file.place.local, 16.).into_any_element(),
                };
                let label = if renaming {
                    self.name_field(window, cx).w_full().flex_1().into_any_element()
                } else {
                    let weight = if on_path { FontWeight::MEDIUM } else { FontWeight::NORMAL };
                    div().flex_1().truncate().font_weight(weight).child(file.name.clone()).into_any_element()
                };
                let line = row()
                    .id(("item", level * 1000 + i))
                    .h(px(30.))
                    .px_2()
                    .gap_2()
                    .flex_none()
                    .rounded(px(6.))
                    .when(on_path, |d| d.bg(rgb(SELECTED)))
                    .when(on, |d| d.bg(rgb(TINT)))
                    .when(!on && !on_path, |d| d.hover(|s| s.bg(rgb(HOVER))))
                    .child(small)
                    .child(label)
                    .when(!file.place.local, |d| d.child(icon("cloud", 14., MUTE)))
                    .when(file.folder, |d| d.child(icon("chevron-right", 14., MUTE)));
                self.handles(line, folder.clone(), file, cx)
            });
            let rows: Vec<_> = rows.collect();
            column.child(head).children(naming).children(rows)
        });
        let columns: Vec<_> = columns.collect();
        row().size_full().items_stretch().border_t_1().border_color(rgb(LINE)).children(columns).into_any_element()
    }

    // ---- Gallery ----

    fn gallery(&self, shown: &[&File], window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let folder = self.folder();
        let photos = shown.iter().filter(|f| is_picture(f)).count() * 2 > shown.len();
        let naming = matches!(self.naming, Some(Naming::Folder { .. }))
            .then(|| card().p_3().gap_3().child(type_icon("", true, true, 56.)).child(self.name_field(window, cx).w_full()));
        let cards = shown.iter().enumerate().map(|(i, file)| {
            let on = self.selected.contains(&file.name);
            let renaming = self.naming == Some(Naming::File(file.name.clone()));
            let mut label = |plain: Div| if renaming { self.name_field(window, cx).w_full() } else { plain };
            let picture = row().relative().justify_center().overflow_hidden().bg(rgb(SUB));
            let card = if photos {
                let away = row()
                    .absolute()
                    .bottom(px(6.))
                    .right(px(6.))
                    .size(px(22.))
                    .justify_center()
                    .rounded(px(7.))
                    .bg(rgb(PANEL))
                    .child(icon("cloud", 14., MUTE));
                col()
                    .id(("card", i))
                    .gap(px(6.))
                    .child(
                        picture
                            .h(px(126.))
                            .rounded(px(8.))
                            .map(|d| if on { d.border_2().border_color(rgb(ACCENT)) } else { d.border_1().border_color(rgb(LINE)) })
                            .child(self.preview(&file.name, file.folder, true, (6., 6.)))
                            .when(!file.place.local, |d| d.child(away)),
                    )
                    .child(label(text(NOTE, if on { INK } else { MUTE }, file.name.clone())))
            } else {
                card()
                    .id(("card", i))
                    .h(px(202.))
                    .border_color(rgb(if on { ACCENT } else { LINE }))
                    .child(
                        picture
                            .h(px(142.))
                            .flex_none()
                            .rounded_t(px(9.))
                            .border_b_1()
                            .border_color(rgb(LINE))
                            // Hatched when the file isn't on this computer.
                            .when(!file.place.local, |d| d.child(hatch(LINE).absolute().inset_0().rounded_t(px(9.))))
                            .when(on, |d| d.bg(rgb(TINT)))
                            .child(self.preview(&file.name, file.folder, file.place.local, (9., 0.))),
                    )
                    .child(
                        col()
                            .px_3()
                            .pt(px(9.))
                            .gap(px(3.))
                            .child(
                                row()
                                    .gap_2()
                                    .child(type_icon(&file.name, file.folder, file.place.local, 16.))
                                    .child(label(name(file.name.clone())).flex_1()),
                            )
                            .child(self.file_status(file)),
                    )
            };
            self.handles(card, folder.clone(), file, cx)
        });
        let cards: Vec<_> = cards.collect();
        let across = if photos && !self.narrow() { 4 } else { 3 };
        div().grid().grid_cols(across).gap_3().children(naming).children(cards).into_any_element()
    }

    // ---- The selection ----

    /// Turns one of the places files are kept in on or off. A file has to stay in
    /// at least one, so the last switch won't turn off.
    fn place_switch(&self, computer: bool, on: bool, cx: &mut Context<Self>) -> Stateful<Div> {
        switch(if computer { "on-computer" } else { "on-cloud" }, on).on_click(Self::on(cx, move |this| {
            this.change_chosen(|file| {
                let place = &mut file.place;
                let (here, other) =
                    if computer { (&mut place.local, place.cloud) } else { (&mut place.cloud, place.local) };
                *here = !on || !other;
                if !place.cloud {
                    place.uploading = None;
                }
            });
        }))
    }

    /// The selection in a narrow window, below the list.
    fn file_bar(&self, chosen: &[&File], cx: &mut Context<Self>) -> Div {
        let place = |icon_name, label: &'static str, switch| {
            row().gap(px(6.)).child(icon(icon_name, 14., MUTE)).child(note(label)).child(switch)
        };
        let local = chosen.iter().all(|f| f.place.local);
        let cloud = chosen.iter().all(|f| f.place.cloud);
        let bar = row().h(px(52.)).flex_none().px_4().gap_4().border_t_1().border_color(rgb(LINE));
        let bar = match chosen {
            [file] => bar.child(stack(file.name.clone(), file.size.clone()).flex_1()),
            _ => bar.child(name(format!("{} files", chosen.len())).flex_1()),
        };
        let act = |id: &'static str, icon_name, label, act, cx: &mut Context<Self>| {
            button(id, Some(icon_name), label, Style::Outline).on_click(Self::run(cx, act))
        };
        let actions = if chosen.len() == 1 {
            row()
                .child(act("versions", "history", "Versions", Act::Versions, cx))
                .child(act("ask-file", "message-circle", "Ask", Act::Ask, cx))
        } else {
            row()
                .child(act("move-files", "folder-input", "Move to…", Act::Move, cx))
                .child(act("delete-files", "trash-2", "Delete", Act::Delete, cx))
        };
        bar.child(place("laptop", "This computer", self.place_switch(true, local, cx)))
            .child(place("cloud", "Cloud", self.place_switch(false, cloud, cx)))
            .child(actions.flex_none().gap_2())
    }

    fn side_panel(&self, chosen: &[&File], window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let panel = col()
            .id("side-panel")
            .w(px(292.))
            .flex_none()
            .overflow_y_scroll()
            .p(px(20.))
            .gap(px(20.))
            .border_l_1()
            .border_color(rgb(LINE))
            // A click beside the name field saves the name, as it does in the list.
            .on_mouse_down(MouseButton::Left, cx.listener(|this, _: &MouseDownEvent, _, cx| {
                if this.naming.is_some() {
                    this.finish_naming();
                    cx.notify();
                }
            }));
        match chosen {
            [file] => self.one_file(panel, file, window, cx),
            _ => self.several_files(panel, chosen, cx),
        }
    }

    fn available_on(&self, chosen: &[&File], cx: &mut Context<Self>) -> Div {
        let local = chosen.iter().filter(|f| f.place.local).count();
        let cloud = chosen.iter().filter(|f| f.place.cloud).count();
        let all = chosen.len();
        let (computer_note, cloud_note) = match chosen {
            [file] => {
                let Place { local, cloud, uploading } = file.place;
                let cloud_note = match (uploading, cloud) {
                    (Some(p), _) => format!("Uploading, {p}%"),
                    (_, true) => "Backed up".into(),
                    _ => "Not backed up".into(),
                };
                (if local { "Up to date".into() } else { "Not kept here".into() }, cloud_note)
            }
            _ => (format!("{local} of {all} files"), format!("{cloud} of {all} files")),
        };
        let place = |i: usize, icon_name, title: &'static str, detail: String, switch| {
            card_row(i, ROW)
                .px(px(14.))
                .gap_3()
                .child(icon(icon_name, 16., MUTE))
                .child(stack(title, detail).flex_1())
                .child(switch)
        };
        let places = card()
            .rounded(px(12.))
            .child(place(0, "laptop", "This computer", computer_note, self.place_switch(true, local == all, cx)))
            .child(place(1, "cloud", "Cloud", cloud_note, self.place_switch(false, cloud == all, cx)));
        section("Available on", 8.).flex_none().child(places)
    }

    /// The file's name in the panel. A click turns it into a field.
    pub fn panel_name(&self, file: &SharedString, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        if self.naming == Some(Naming::Details(file.clone())) {
            // Pulled out by its own padding, so the words stay where they were.
            return self.name_field(window, cx).h(px(26.)).ml(px(-9.)).mt(px(-5.)).mb(px(-3.)).into_any_element();
        }
        row()
            .id("panel-name")
            .group("panel-name")
            .min_w_0()
            .gap(px(6.))
            .cursor_pointer()
            .aria_label("Rename")
            .tooltip(tip("Rename"))
            .child(heading(file.clone()))
            .child(div().flex_none().invisible().group_hover("panel-name", |s| s.visible()).child(icon("pencil", 13., MUTE)))
            .on_click(Self::on(cx, Self::rename_in_details))
            .into_any_element()
    }

    /// The file's label in the panel. A click opens the labels to pick from.
    fn panel_label(&self, file: &File, cx: &mut Context<Self>) -> Stateful<Div> {
        let pill = if file.label.is_empty() {
            tag("Add label", None).flex_row_reverse().pl(px(6.)).child(icon("plus", 12., MUTE))
        } else {
            self.label_tag(&file.label).pr(px(6.)).child(icon("chevron-down", 12., MUTE))
        };
        pill.id("panel-label")
            .cursor_pointer()
            .hover(|s| s.bg(rgb(HOVER)).border_color(rgb(LINE2)))
            .aria_label("Change label")
            .on_click(cx.listener(|this, e: &ClickEvent, _, cx| {
                cx.stop_propagation();
                this.open_menu_at(MenuKind::Label, f32::from(e.position().x) - 24., f32::from(e.position().y) + 14.);
                cx.notify();
            }))
    }

    fn one_file(&self, panel: Stateful<Div>, file: &File, window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let detail = |label: &'static str, value: AnyElement| {
            row().h(px(24.)).child(note(label).w(px(84.))).child(value)
        };
        let people = self.library().shared_with.iter().map(|id| {
            let person = self.person(id);
            row()
                .gap(px(10.))
                .child(avatar(person))
                .child(div().flex_1().truncate().child(person.name.clone()))
                .child(note(self.role(person)).flex_none())
        });
        let people: Vec<_> = people.collect();
        let about = match &file.about {
            Some(about) => format!("{}, {about}", file.size),
            None => file.size.to_string(),
        };
        let picture = self.picture_of(&file.name).filter(|_| is_picture(file)).map(|path| {
            div()
                .h(px(188.))
                .flex_none()
                .rounded(px(8.))
                .border_1()
                .border_color(rgb(LINE))
                .child(img(path).size_full().rounded(px(7.)).object_fit(ObjectFit::Cover))
        });
        let act = |id: &'static str, icon_name, label, act, cx: &mut Context<Self>| {
            button(id, Some(icon_name), label, Style::Outline).on_click(Self::run(cx, act))
        };
        let buttons = if file.folder {
            col().child(act("open-folder", "folder-open", "Open folder", Act::Open, cx))
        } else {
            col()
                .child(act("versions", "history", "Version history", Act::Versions, cx))
                .child(act("ask-file", "message-circle", "Ask about this file", Act::Ask, cx))
        };
        panel
            .children(picture)
            .child(
                row()
                    .flex_none()
                    .gap_3()
                    .child(self.thumb(&file.name, file.folder, true))
                    .child(col().flex_1().min_w_0().child(self.panel_name(&file.name, window, cx)).child(note(about))),
            )
            .children(file.arriving.as_ref().map(arriving))
            .children(self.open_now(file, cx))
            .child(
                section("Details", 8.).flex_none().child(
                    col()
                        .gap(px(5.))
                        .child(detail("Label", self.panel_label(file, cx).into_any_element()))
                        .child(detail("Changed", text(NOTE, INK, file.changed.clone()).into_any_element()))
                        .child(detail(
                            "Added by",
                            text(NOTE, INK, self.person(&file.added_by).name.clone()).into_any_element(),
                        )),
                ),
            )
            .when(!people.is_empty(), |d| d.child(section("Shared with", 8.).flex_none().children(people)))
            .child(self.available_on(&[file], cx))
            .child(buttons.flex_none().gap_2())
    }

    /// Who is working in the selected file.
    fn open_now(&self, file: &File, cx: &mut Context<Self>) -> Option<Div> {
        let people = self.working_in(&file.name);
        if people.is_empty() {
            return None;
        }
        let people = people.into_iter().map(|(person, doing)| {
            row().gap_3().child(self.face(person, 28., PANEL)).child(stack(person.name.clone(), doing.what.clone()).flex_1())
        });
        let go = button("together", None, Self::together_verb(&file.name), Style::Solid).on_click(Self::run(cx, Act::Together));
        let open = card().rounded(px(12.)).p(px(14.)).gap_3().children(people.collect::<Vec<_>>()).child(go);
        Some(section("Open right now", 8.).flex_none().child(open))
    }

    fn several_files(&self, panel: Stateful<Div>, chosen: &[&File], cx: &mut Context<Self>) -> Stateful<Div> {
        let size: f64 = chosen.iter().map(|f| crate::data::megabytes(&f.size)).sum();
        let list = chosen.iter().take(6).map(|file| {
            row()
                .h(px(28.))
                .gap(px(10.))
                .child(type_icon(&file.name, file.folder, file.place.local, 16.))
                .child(div().flex_1().truncate().child(file.name.clone()))
                .child(note(file.size.split(", ").last().unwrap_or_default().to_string()).flex_none())
        });
        let more = chosen.len().saturating_sub(6);
        let act = |id: &'static str, icon_name, label, act, cx: &mut Context<Self>| {
            button(id, Some(icon_name), label, Style::Outline).on_click(Self::run(cx, act))
        };
        let label = button("label-files", Some("tag"), "Label", Style::Outline).on_click(cx.listener(|this, e: &ClickEvent, _, cx| {
            let at = e.position();
            this.open_menu_at(MenuKind::Label, at.x.into(), at.y.into());
            cx.notify();
        }));
        panel
            .child(
                col()
                    .flex_none()
                    .child(heading(format!("{} files", chosen.len())))
                    .child(note(crate::data::size_label(size))),
            )
            .child(
                col()
                    .flex_none()
                    .children(list)
                    .when(more > 0, |d| d.child(note(format!("and {more} more")).pt_1())),
            )
            .child(self.available_on(chosen, cx))
            .child(
                col()
                    .flex_none()
                    .gap_2()
                    .child(act("move-files", "folder-input", "Move to…", Act::Move, cx))
                    .child(label)
                    .child(act("share-files", "share", "Share", Act::Share, cx))
                    .child(act("delete-files", "trash-2", "Delete", Act::Delete, cx)),
            )
    }

    fn empty_library(&self, cx: &mut Context<Self>) -> Stateful<Div> {
        let choose = button("choose", None, "Choose files", Style::Solid)
            .on_click(cx.listener(|_, _, _, cx| Self::pick_files(false, cx)));
        let folder = button("choose-folder", Some("folder-plus"), "Add a folder", Style::Outline)
            .on_click(cx.listener(|_, _, _, cx| Self::pick_files(true, cx)));
        let label = col()
            .relative()
            .items_center()
            .gap(px(4.))
            .px(px(22.))
            .py(px(18.))
            .rounded(px(10.))
            .bg(rgb(PANEL))
            .child(icon("upload", 20., MUTE).mb(px(6.)))
            .child(name("Drop files or a folder here"))
            .child(note("They copy to the cloud on their own"))
            .child(row().mt_3().gap_2().child(choose).child(folder));
        col()
            .id("empty")
            .flex_1()
            .min_h_0()
            .p(px(20.))
            .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Empty, cx))
            .child(landing_zone(false).size_full().child(label))
    }

    // ---- Recently deleted ----

    pub fn recently_deleted(&self, cx: &mut Context<Self>) -> AnyElement {
        let deleted = &self.data.deleted;
        let all = button("delete-all", None, "Delete all for good", Style::Outline).on_click(Self::on(cx, |this| {
            this.selected = this.data.deleted.iter().map(|d| d.id()).collect();
            this.open(Dialog::DeleteForGood);
        }));
        let about = note("Files stay here for 30 days, then they're gone for good");
        // The daemon can't delete anything for good.
        let sample = self.sign_in.daemon.is_none();
        let actions = row().when(sample && !deleted.is_empty(), |d| d.child(all));
        let header = self.browser_header("Recently deleted".into(), about, actions, cx);
        if deleted.is_empty() && !sample && !self.page.listed {
            return screen(header, page());
        }
        if deleted.is_empty() {
            return screen(header, page().child(note("Nothing here")));
        }
        let widths = self.columns([250., 200., 150.]);
        let names: Vec<SharedString> = deleted.iter().map(|d| d.id()).collect();
        let rows = deleted.iter().enumerate().map(|(i, one)| {
            let Deleted { file, from, when, days, notes, .. } = one;
            let on = self.selected.contains(&one.id());
            let was_in = from.iter().map(|n| n.to_string()).collect::<Vec<_>>().join(" / ");
            let left = if *days == 1 { "1 day".into() } else { format!("{days} days") };
            let (clicked, pressed, shown) = (one.id(), one.id(), names.clone());
            table_row(&widths, ROW, vec![
                if notes.is_empty() {
                    self.file_cell(&file.name, file.folder, true, file.size.clone())
                } else {
                    let glyph = row().size(px(28.)).flex_none().justify_center().child(icon("notebook-text", 18., MUTE));
                    row().gap_3().min_w_0().child(glyph).child(stack(file.name.clone(), file.size.clone())).into_any_element()
                },
                note(was_in).into_any_element(),
                note(when.clone()).into_any_element(),
                text(NOTE, if *days <= 3 { ORANGE } else { MUTE }, left).into_any_element(),
            ])
            .id(("deleted", i))
            .flex_none()
            .cursor_pointer()
            .when(on, |d| d.bg(rgb(TINT)))
            .when(!on, |d| d.hover(|s| s.bg(rgb(SUB))))
            .on_click(cx.listener(move |this, e: &ClickEvent, _, cx| {
                cx.stop_propagation();
                this.choose(clicked.clone(), command(&e.modifiers()), e.modifiers().shift, &shown);
                cx.notify();
            }))
            .on_mouse_down(MouseButton::Right, cx.listener(move |this, e: &MouseDownEvent, _, cx| {
                cx.stop_propagation();
                this.choose_for_menu(pressed.clone());
                this.open_menu_at(MenuKind::Deleted, e.position.x.into(), e.position.y.into());
                cx.notify();
            }))
        });
        let rows: Vec<_> = rows.collect();
        let count = self.selected.len();
        let act = |id: &'static str, icon_name, label, act, cx: &mut Context<Self>| {
            button(id, Some(icon_name), label, Style::Outline).on_click(Self::run(cx, act))
        };
        let bar = (count > 0).then(|| {
            let gone = button("delete-for-good", None, "", Style::Outline)
                .child(icon("trash-2", 16., RED))
                .child(div().font_weight(FontWeight::MEDIUM).text_color(rgb(RED)).child("Delete for good"))
                .on_click(Self::run(cx, Act::DeleteForGood));
            row()
                .h(px(52.))
                .px(px(24.))
                .gap_2()
                .flex_none()
                .border_t_1()
                .border_color(rgb(LINE))
                .child(name(format!("{count} selected")).flex_1())
                .child(act("put-back", "undo-2", "Put back", Act::PutBack, cx))
                .when(!self.chose_real(), |d| {
                    d.child(act("put-back-in", "folder-input", "Put back in…", Act::PutBackIn, cx)).child(gone)
                })
        });
        let head = table_head(&widths, &["Name", "Was in", "Deleted", "Time left"]);
        let list = page().gap_0().child(head.flex_none()).children(rows);
        screen(header, col().flex_1().min_h_0().child(list).children(bar))
    }

    /// The star at the end of a row in Favourites.
    pub fn file_star(&self, folder: Folder, file: &File, cx: &mut Context<Self>) -> Div {
        let name = file.name.clone();
        let id = SharedString::from(format!("star {folder:?} {name}"));
        div().w(px(STAR)).flex_none().px(px(10.)).child(star(id, file.starred).on_click(Self::on(cx, move |this| {
            this.change_file(&folder, &name, |f| f.starred ^= true);
        })))
    }
}

/// How a version from someone else is getting on.
fn arriving(arriving: &Arriving) -> Div {
    let Arriving { title, detail, progress, .. } = arriving;
    card()
        .flex_none()
        .px(px(14.))
        .py_3()
        .gap_2()
        .child(row().justify_between().child(name(title.clone())).child(note(format!("{progress}%"))))
        .child(bar(6., &[(*progress as f32 / 100., MUTE)]))
        .child(div().text_size(px(NOTE)).text_color(rgb(MUTE)).line_height(px(17.)).child(detail.clone()))
}
