//! The frame around every page: title bar, sidebar, and the rail that replaces
//! it in a small window.

use gpui::{
    AnyElement, App, Context, Div, FontWeight, MouseButton, MouseDownEvent, MouseMoveEvent, SharedString,
    Stateful, Window, WindowControlArea, div, img, prelude::*, px,
};

use crate::{
    MAC, Naming, RAIL, Renao, SIDEBAR, Screen, TITLE_BAR, data,
    dialogs::Dialog,
    drop::{Dragged, Preview},
    files::Folder,
    menus::{Act, MenuKind},
    settings::Tab,
    tip,
    ui::*,
};

impl Renao {
    pub fn nav(&self, icon_name: &'static str, label: &'static str, screen: Screen, cx: &mut Context<Self>) -> Stateful<Div> {
        let on = self.at_place(&screen);
        let color = if on { INK } else { MUTE };
        // Files that need a hand come before those that move on their own.
        let sync = &self.data.sync;
        let count = if sync.stuck_count() == 0 { sync.count() } else { sync.stuck_count() };
        nav_row(label, on)
            .px(px(8.))
            .gap(px(10.))
            .text_color(rgb(color))
            .child(icon(icon_name, 16., color))
            .child(div().flex_1().child(label))
            .when(screen == Screen::Syncing && self.data.online && count > 0, |d| {
                d.child(text(SMALL, MUTE, count.to_string()))
            })
            .on_click(Self::on(cx, move |this| this.go(screen.clone())))
    }

    /// Whether a place in the sidebar is where the user is. Any page counts as
    /// Notes, and any label as Labels.
    fn at_place(&self, place: &Screen) -> bool {
        self.screen == *place || *place == Screen::Notes && matches!(self.screen, Screen::Note(_)) || *place == Screen::Labels && matches!(self.screen, Screen::Label(_))
    }

    /// The top edge of the window, which moves it.
    pub fn drag_strip(&self, cx: &mut Context<Self>) -> Stateful<Div> {
        row()
            .id("title-bar")
            .window_control_area(WindowControlArea::Drag)
            .h(px(TITLE_BAR))
            .w_full()
            .flex_none()
            .on_mouse_down(MouseButton::Left, cx.listener(|this, _, _, _| this.moving = true))
            .on_mouse_up(MouseButton::Left, cx.listener(|this, _, _, _| this.moving = false))
            .on_mouse_move(cx.listener(|this, e: &MouseMoveEvent, window, _| {
                if std::mem::take(&mut this.moving) && e.dragging() {
                    window.start_window_move();
                }
            }))
            .on_click(|e, window, _| {
                if e.click_count() == 2 {
                    window.titlebar_double_click();
                }
            })
    }

    /// Search and sync status, in one bar with the window buttons.
    pub fn title_bar(&self, window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let (status_icon, color, status) = crate::sync::in_title_bar(&self.data.sync, self.data.online);
        // Pressing a control shouldn't start moving the window.
        let hold = |_: &MouseDownEvent, _: &mut Window, cx: &mut App| cx.stop_propagation();
        let search = row()
            .id("find")
            .h(px(28.))
            .w(px(320.))
            .px(px(10.))
            .gap_2()
            .flex_none()
            .rounded(px(7.))
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(PANEL))
            .cursor_pointer()
            .hover(|s| s.bg(rgb(HOVER)))
            .child(icon("search", 14., MUTE))
            .child(text(BODY, MUTE, "Search or ask").flex_1())
            .child(text(SMALL, MUTE, if MAC { "⌘K" } else { "Ctrl K" }))
            .on_mouse_down(MouseButton::Left, hold)
            .on_click(Self::on(cx, Self::open_command));
        // The Mac draws its window buttons here, except in full screen.
        let buttons = if MAC && !window.is_fullscreen() { 80. } else { 12. };

        self.drag_strip(cx)
            .child(
                row().flex_1().min_w_0().child(
                    icon_button("toggle-sidebar", "panel-left", MUTE)
                        .ml(px(buttons))
                        .aria_label("Show or hide the sidebar")
                        .tooltip(tip("Show or hide the sidebar"))
                        .on_mouse_down(MouseButton::Left, hold)
                        .on_click(Self::on(cx, Self::toggle_sidebar)),
                ),
            )
            .child(search)
            .child(
                row().flex_1().min_w_0().justify_end().child(
                    row()
                        .id("sync-status")
                        .mr(px(10.))
                        .h(px(28.))
                        .px(px(8.))
                        .gap(px(6.))
                        .rounded(px(6.))
                        .cursor_pointer()
                        .hover(|s| s.bg(rgb(HOVER)))
                        .child(icon(status_icon, 14., color))
                        .child(text(NOTE, INK, status))
                        .on_mouse_down(MouseButton::Left, hold)
                        .on_click(Self::on(cx, |this| this.go(Screen::Syncing))),
                ),
            )
    }

    /// The sidebar when there's no room for it, or when it's hidden.
    pub fn rail(&self, cx: &mut Context<Self>) -> Div {
        let item = |icon_name, label: &'static str, screen: Screen, cx: &mut Context<Self>| {
            // The rail has no libraries, so an open library counts as files.
            let on = self.at_place(&screen) || screen == Screen::AllFiles && (self.in_library() || self.open_path_now().is_some());
            nav_row(label, on)
                .size(px(36.))
                .justify_center()
                .aria_label(label)
                .tooltip(tip(label))
                .child(icon(icon_name, 18., if on { INK } else { MUTE }))
                .on_click(Self::on(cx, move |this| this.go(screen.clone())))
        };
        let top: Vec<_> = PLACES.map(|(icon, label, screen)| item(icon, label, screen, cx)).into();
        col()
            .w(px(RAIL))
            .h_full()
            .flex_none()
            .items_center()
            .pt_1()
            .pb_2()
            .gap_1()
            .children(top)
            .child(div().flex_1())
            .child(item("trash-2", "Recently deleted", Screen::Deleted, cx))
            .child(
                nav_row("Settings", false)
                    .size(px(36.))
                    .justify_center()
                    .aria_label("Settings")
                    .tooltip(tip("Settings"))
                    .child(icon("settings", 18., MUTE))
                    .on_click(Self::run(cx, Act::Settings)),
            )
    }

    pub fn in_library(&self) -> bool {
        match &self.screen {
            Screen::Library | Screen::History => true,
            // Real files aren't in any of the libraries that are listed.
            Screen::Versions(file) => self.data.versions.get(file).is_none_or(|history| history.at.is_none()),
            _ => false,
        }
    }

    pub fn sidebar(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let team = row()
            .id("team")
            .h(px(44.))
            .px(px(6.))
            .gap(px(10.))
            .flex_none()
            .rounded(px(8.))
            .cursor_pointer()
            .hover(|s| s.bg(rgb(PANEL)))
            .child(img("icons/logo.svg").size(px(28.)).flex_none())
            .child(
                col()
                    .flex_1()
                    .min_w_0()
                    .child(heading(self.data.team.name.clone()).line_height(px(17.)))
                    .child(text(SMALL, MUTE, self.data.team.company.clone()).line_height(px(15.))),
            )
            .child(icon("chevrons-up-down", 14., MUTE))
            .on_click(Self::on(cx, |this| this.open_menu_at(MenuKind::Team, 12., TITLE_BAR + 46.)));

        // Labels have a list of their own further down.
        let places = PLACES.into_iter().filter(|(.., screen)| *screen != Screen::Labels);
        let nav: Vec<_> = places.map(|(icon, label, screen)| self.nav(icon, label, screen, cx)).collect();

        // Notes have their own tree in place of the libraries.
        let notes = self.at_place(&Screen::Notes);
        let mut libraries: Vec<AnyElement> = if notes { self.notes_tree(cx) } else { Vec::new() };
        let real = self.is_real();
        if real && !notes {
            libraries = self.disk_tree(cx);
        }
        let titled = !notes && !(real && libraries.is_empty());
        for (g, group) in self.data.groups.iter().enumerate().filter(|_| !notes && !real) {
            libraries.push(
                nav_row(group.name.clone(), false)
                    .when(g > 0, |d| d.mt(px(2.)))
                    .px(px(8.))
                    .gap(px(10.))
                    .font_weight(FontWeight::NORMAL)
                    .child(icon("folder", 16., INK))
                    .child(div().flex_1().child(group.name.clone()))
                    .child(icon(if group.open { "chevron-up" } else { "chevron-down" }, 14., MUTE))
                    .on_click(Self::on(cx, move |this| this.data.groups[g].open ^= true))
                    .into_any_element(),
            );
            for (l, library) in group.libraries.iter().enumerate().filter(|_| group.open) {
                let last = l + 1 == group.libraries.len();
                libraries.push(self.library_row((g, l), last, window, cx));
                let folders: Vec<_> = library.files.iter().filter(|f| f.folder).collect();
                let unfolded = self.unfolded.contains(&(g, l));
                for (i, folder) in folders.iter().enumerate().filter(|_| unfolded) {
                    let end = i + 1 == folders.len();
                    libraries.push(self.folder_row((g, l), &folder.name, last, end, cx));
                }
            }
        }

        let usage = |icon_name, label, used: String| {
            row()
                .px(px(8.))
                .gap(px(10.))
                .child(icon(icon_name, 14., MUTE))
                .child(text(SMALL, MUTE, label).flex_1())
                .child(text(SMALL, MUTE, used))
        };
        let data::Storage { computer, cloud } = &self.data.storage;
        let on_computer = match real {
            true => self.used_here().unwrap_or_default(),
            false => format!("{} of {} GB", computer.used, self.data.settings.limit),
        };
        let user = self.person(&self.data.user);
        let settings = matches!(self.dialog, Some(Dialog::Settings(_)));
        let account_menu = self.viewport.height - px(52.);

        col()
            .w(px(SIDEBAR))
            .h_full()
            .flex_none()
            .px(px(12.))
            .pb_1()
            .child(team)
            // The whole list scrolls, so a short window never squeezes the libraries.
            .child(
                col()
                    .id("places")
                    .flex_1()
                    .min_h_0()
                    .overflow_y_scroll()
                    .py_3()
                    .child(col().flex_none().gap(px(2.)).children(nav))
                    .when(titled, |d| {
                        d.child(
                            text(SMALL, MUTE, "Libraries")
                                .flex_none()
                                .mt(px(20.))
                                .mb(px(6.))
                                .pl(px(8.))
                                .font_weight(FontWeight::MEDIUM),
                        )
                    })
                    .children(libraries)
                    .child(self.label_list(cx))
                    .child(self.nav("trash-2", "Recently deleted", Screen::Deleted, cx).mt(px(10.))),
            )
            .child(
                col()
                    .flex_none()
                    .pt_3()
                    .gap(px(6.))
                    .border_t_1()
                    .border_color(rgb(LINE))
                    // Settings show this too, so a short window gives the room to the libraries.
                    .when(self.viewport.height >= px(640.), |d| {
                        d.child(usage("laptop", "This computer", on_computer))
                            .child(usage("cloud", "Cloud", format!("{} of {} GB", data::gb(cloud.used), data::gb(cloud.total))))
                    })
                    .child(
                        row()
                            .h(px(36.))
                            .gap(px(4.))
                            .child(
                                row()
                                    .id("account")
                                    .flex_1()
                                    .min_w_0()
                                    .h_full()
                                    .px(px(6.))
                                    .gap(px(10.))
                                    .rounded(px(8.))
                                    .cursor_pointer()
                                    .hover(|s| s.bg(rgb(PANEL)))
                                    .child(if self.away { self.face(user, 24., BG) } else { avatar(user) })
                                    .child(name(user.name.clone()).flex_1().text_color(rgb(MUTE)))
                                    .on_click(Self::on(cx, move |this| {
                                        this.open_menu_at(MenuKind::Account, 12., account_menu.into());
                                    })),
                            )
                            .child(
                                icon_button("settings", "settings", if settings { INK } else { MUTE })
                                    .mr(px(6.))
                                    .when(settings, |d| d.bg(rgb(SELECTED)))
                                    .aria_label("Settings")
                                    .tooltip(tip("Settings"))
                                    .on_click(Self::on(cx, |this| this.open(Dialog::Settings(Tab::Themes)))),
                            ),
                    ),
            )
    }

    /// A library in the sidebar. Its chevron shows the folders in it.
    fn library_row(&self, at: (usize, usize), last: bool, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let library = self.library_at(at);
        let on = match &self.screen {
            // Working in a file counts as being in its library.
            Screen::Together(file) => self.holder(file).is_some_and(|f| f.0 == at),
            _ => self.in_library() && self.library == at && self.path.is_empty(),
        };
        let inside = self.in_library() && self.library == at;
        let has_folders = library.files.iter().any(|f| f.folder);
        let unfolded = self.unfolded.contains(&at);
        let renaming = self.naming == Some(Naming::Library(at));
        let label = if renaming {
            self.name_field(window, cx).into_any_element()
        } else {
            div().flex_1().truncate().child(library.name.clone()).into_any_element()
        };
        let chevron = row()
            .id("unfold")
            .size(px(20.))
            .mr(px(-3.))
            .flex_none()
            .justify_center()
            .rounded(px(5.))
            .hover(|s| s.bg(rgb(HOVER)))
            .child(icon(if unfolded { "chevron-down" } else { "chevron-right" }, 14., MUTE))
            .aria_label("Show folders")
            .on_click(Self::on(cx, move |this| {
                if unfolded {
                    this.unfolded.retain(|l| *l != at);
                } else {
                    this.unfolded.push(at);
                }
            }));
        row()
            .h(px(NAV_ROW))
            .flex_none()
            .child(connector(28., 16., last))
            .child(
                self.drop_target(nav_row(SharedString::from(format!("library {at:?}")), on), (at, Vec::new()), cx)
                    .flex_1()
                    .min_w_0()
                    .px(px(8.))
                    .gap_1()
                    .text_color(rgb(if inside || on { INK } else { MUTE }))
                    .child(label)
                    .when(has_folders, |d| d.child(chevron))
                    .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Library(at), cx))
                    .on_click(Self::on(cx, move |this| this.visit(at, Vec::new()))),
            )
            .into_any_element()
    }

    /// A folder at the top of a library, one step further in.
    fn folder_row(&self, at: (usize, usize), folder: &SharedString, last_library: bool, last: bool, cx: &mut Context<Self>) -> AnyElement {
        let path = vec![folder.clone()];
        let on = self.in_library() && self.library == at && self.path.first() == Some(folder);
        let trunk = div().absolute().left(px(16.)).top_0().h_full().border_l_1().border_color(rgb(LINE2));
        let id = SharedString::from(format!("folder {at:?} {folder}"));
        let visit = path.clone();
        let dragged = Dragged { from: (at, Vec::new()), names: path.clone(), folder: true };
        row()
            .h(px(NAV_ROW))
            .flex_none()
            .child(div().relative().w(px(28.)).h_full().flex_none().when(!last_library, |d| d.child(trunk)))
            .child(connector(17., 5., last))
            .child(
                self.drop_target(nav_row(id, on), (at, path), cx)
                    .flex_1()
                    .min_w_0()
                    .px(px(8.))
                    .text_color(rgb(if on { INK } else { MUTE }))
                    .child(div().truncate().child(folder.clone()))
                    .on_drag(dragged, Preview::new)
                    .on_click(Self::on(cx, move |this| this.visit(at, visit.clone()))),
            )
            .into_any_element()
    }

    /// Lets files be dropped on a row that leads to a folder.
    pub fn drop_target(&self, row: Stateful<Div>, folder: Folder, cx: &mut Context<Self>) -> Stateful<Div> {
        let over = self.over.as_ref() == Some(&folder) && cx.has_active_drag();
        let to = folder.clone();
        row.when(over, |d| d.bg(rgb(TINT)).border_1().border_color(rgb(ACCENT)))
            .on_drag_move(cx.listener(move |this, e: &gpui::DragMoveEvent<Dragged>, _, cx| {
                let inside = e.bounds.contains(&e.event.position);
                let was = this.over.as_ref() == Some(&folder);
                if inside != was {
                    this.over = inside.then(|| folder.clone());
                    cx.notify();
                }
            }))
            .on_drop(cx.listener(move |this, dragged: &Dragged, window, cx| {
                this.move_files(&dragged.from, &dragged.names, &to, window.modifiers().alt);
                this.over = None;
                cx.notify();
            }))
    }
}

const NAV_ROW: f32 = 28.;

/// Where the sidebar and the rail lead, in order.
const PLACES: [(&str, &str, Screen); 8] = [
    ("house", "Home", Screen::Home),
    ("folder", "All files", Screen::AllFiles),
    ("notebook-text", "Notes", Screen::Notes),
    ("refresh-cw", "Syncing", Screen::Syncing),
    ("star", "Favourites", Screen::Favourites),
    ("tag", "Labels", Screen::Labels),
    ("users", "Team", Screen::Team),
    ("monitor-smartphone", "Devices", Screen::Devices),
];

pub fn nav_row(id: impl Into<SharedString>, on: bool) -> Stateful<Div> {
    row()
        .id(id.into())
        .h(px(NAV_ROW))
        .flex_none()
        .rounded(px(6.))
        .border_1()
        .border_color(if on { rgb(LINE) } else { gpui::rgba(0) })
        .font_weight(FontWeight::MEDIUM)
        .cursor_pointer()
        .when(on, |d| d.bg(rgb(SELECTED)))
        .when(!on, |d| d.hover(|s| s.bg(rgb(PANEL))))
}

/// The line from a group to one of its libraries, or from a library to one of
/// its folders. It fills the row's full height, so it runs unbroken from the
/// first to the last.
pub fn connector(width: f32, at: f32, last: bool) -> Div {
    let line = || div().absolute().left(px(at)).top_0().border_color(rgb(LINE2));
    div()
        .relative()
        .w(px(width))
        .h_full()
        .flex_none()
        .when(!last, |d| d.child(line().h_full().border_l_1()))
        .child(line().w(px(9.)).h(px(NAV_ROW / 2.)).border_l_1().border_b_1().rounded_bl(px(6.)))
}
