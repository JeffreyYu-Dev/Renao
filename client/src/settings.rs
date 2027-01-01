//! The settings dialog, and making a theme.

use std::{cell::Cell, path::PathBuf, rc::Rc};

use gpui::{
    AnyElement, Bounds, Context, Div, ExternalPaths, FontWeight, MouseButton, MouseDownEvent, MouseMoveEvent,
    PathPromptOptions, Pixels, SharedString, Window, canvas, div, prelude::*, px, relative, rgba,
};

use crate::{MAC, Renao, Screen, data::{self, SyncFolder}, dialogs::Dialog, menus::Act, screens::note, ui::*};

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Tab {
    Themes,
    Folders,
    Syncing,
    Lookup,
    Account,
    Devices,
}

const TABS: [(Tab, &str, &str); 6] = [
    (Tab::Themes, "palette", "Themes"),
    (Tab::Folders, "folder", "Folders and space"),
    (Tab::Syncing, "refresh-cw", "Syncing"),
    (Tab::Lookup, "message-circle", "AI lookup"),
    (Tab::Account, "user", "Account"),
    (Tab::Devices, "monitor-smartphone", "Devices"),
];

/// Accents to use in place of the theme's own.
const ACCENTS: [u32; 5] = [0x3f9fc6, 0x6fae5c, 0xd9a441, 0xd9774f, 0xc96b8f];

/// The app drawn small, `scale` times its size of 144 by 96.
fn miniature(colors: Colors, scale: f32) -> Div {
    let color = move |token| gpui::rgb(colors.get(token));
    let shape = move |x: f32, y: f32, w: f32, h: f32, round: f32, token| {
        div()
            .absolute()
            .left(px(x * scale))
            .top(px(y * scale))
            .w(px(w * scale))
            .h(px(h * scale))
            .rounded(px(round * scale))
            .bg(color(token))
    };
    use Token::*;
    let bars = [(8., 27., 18.), (8., 36., 12.), (8., 45., 16.), (8., 60., 10.), (8., 69., 17.)];
    let rows = (0..4).map(|i| {
        let y = 41. + 12. * i as f32;
        let on = i == 1;
        div()
            .when(on, |d| d.child(shape(39., y - 3.5, 100., 11., 2., Tint)))
            .child(shape(42., y, 4., 4., 1., if on { Accent } else { Off }))
            .child(shape(49., y + 0.75, [30., 38., 26., 34.][i], 2.5, 1.2, if on { AccentInk } else { Ink }))
            .child(shape(98., y + 0.75, 16., 2.5, 1.2, Mute))
            .child(shape(130., y + 0.25, 3.5, 3.5, 1.75, Ok))
    });
    div()
        .relative()
        .size_full()
        .overflow_hidden()
        .rounded(px(7.))
        .bg(color(Bg))
        .child(shape(52., 4., 44., 5., 2.5, Hover))
        .child(shape(5., 14., 26., 8., 2., Hover))
        .child(shape(8., 17., 14., 2.5, 1.2, Ink))
        .children(bars.map(|(x, y, w)| shape(x, y, w, 2.5, 1.2, Off)))
        .child(shape(7., 85., 5., 5., 2.5, Tint))
        .child(
            div()
                .absolute()
                .left(px(36. * scale))
                .top(px(13. * scale))
                .right_0()
                .bottom_0()
                .rounded_tl(px(4. * scale))
                .rounded_br(px(7.))
                .border_l_1()
                .border_t_1()
                .border_color(color(Line))
                .bg(color(Panel)),
        )
        .child(shape(42., 19., 22., 3., 1.5, Ink))
        .child(shape(120., 18., 15., 5.5, 2., Ink))
        .child(shape(36., 28., 118., 0.8, 0., Line))
        .children(rows)
}

fn group(title: &'static str, content: impl IntoElement) -> Div {
    col().flex_none().gap(px(8.)).child(heading(title)).child(content)
}

impl Renao {
    /// Settings, with the open page beside the list of them.
    fn settings_frame(&self, tab: Tab, page: Div, cx: &mut Context<Self>) -> Div {
        let small = self.narrow() || self.viewport.height < px(700.);
        let (width, height) = if small { (780., 540.) } else { (900., 640.) };
        let entry = |(to, icon_name, label): (Tab, &'static str, &'static str)| {
            let on = tab == to;
            row()
                .id(label)
                .h(px(30.))
                .px(px(10.))
                .gap(px(10.))
                .flex_none()
                .rounded(px(7.))
                .cursor_pointer()
                .when(on, |d| d.bg(rgb(HOVER)))
                .when(!on, |d| d.hover(|s| s.bg(rgb(PANEL))))
                .child(icon(icon_name, 16., if on { INK } else { MUTE }))
                .child(label)
                .on_click(Self::on(cx, move |this| this.dialog = Some(Dialog::Settings(to))))
        };
        let label = |label: &'static str| {
            text(SMALL, MUTE, label).font_weight(FontWeight::MEDIUM).px(px(10.)).pt_3().pb_1()
        };
        let [themes, folders, syncing, lookup, account, devices] = TABS.map(entry);
        let side = col()
            .w(px(194.))
            .flex_none()
            .pt(px(14.))
            .px(px(8.))
            .pb(px(10.))
            .gap(px(2.))
            .child(heading("Settings").px(px(10.)))
            .child(label("This computer"))
            .children([themes, folders, syncing, lookup])
            .child(label("You"))
            .children([account, devices])
            .child(div().flex_1())
            .child(
                row()
                    .px(px(10.))
                    .gap_1()
                    .child(key(if MAC { "⌘" } else { "Ctrl" }))
                    .child(key(","))
                    .child(text(SMALL, MUTE, "opens this").ml_1()),
            );
        self.outer(width)
            .h(px(height))
            .flex_row()
            .child(side)
            .child(page)
    }

    pub fn settings(&self, tab: Tab, cx: &mut Context<Self>) -> Div {
        let (title, body) = match tab {
            Tab::Themes => ("Themes", self.themes(cx)),
            Tab::Folders => ("Folders and space", self.folders_and_space(cx)),
            Tab::Syncing => ("Syncing", self.sync_settings(cx)),
            Tab::Lookup => ("AI lookup", self.lookup(cx)),
            Tab::Account => ("Account", self.account(cx)),
            Tab::Devices => ("Devices", self.device_settings(cx)),
        };
        let page = card()
            .flex_1()
            .min_w_0()
            .h_full()
            .rounded(px(12.))
            .child(self.settings_head(title, false, cx))
            .child(
                // Each tab scrolls on its own.
                col().id(title).flex_1().min_h_0().overflow_y_scroll().px(px(20.)).pt(px(16.)).pb(px(20.)).gap(px(20.)).child(body),
            );
        self.settings_frame(tab, page, cx)
    }

    fn settings_head(&self, title: &'static str, back: bool, cx: &mut Context<Self>) -> Div {
        row()
            .h(px(52.))
            .pl(px(20.))
            .pr(px(12.))
            .gap_2()
            .flex_none()
            .border_b_1()
            .border_color(rgb(LINE))
            .when(back, |d| {
                d.child(icon_button("theme-back", "arrow-left", MUTE).ml(px(-6.)).on_click(Self::on(cx, |this| {
                    this.close_dialog();
                })))
            })
            .child(text(TITLE, INK, title).font_weight(FontWeight::SEMIBOLD).flex_1())
            .child(self.close_button(cx))
    }

    /// Rows of a name, a line about it, and a control.
    fn setting(&self, i: usize, title: &'static str, detail: impl Into<SharedString>, control: impl IntoElement) -> Div {
        card_row(i, 52.).gap_4().child(stack(title, detail).flex_1()).child(control)
    }

    // ---- Themes ----

    fn themes(&self, cx: &mut Context<Self>) -> Div {
        let modes = [(Mode::Dark, "moon", "Dark"), (Mode::Light, "sun", "Light"), (Mode::Auto, "monitor", if MAC { "Match my Mac" } else { "Match my system" })];
        let modes = modes.map(|(mode, icon_name, label)| {
            let on = self.look.mode == mode;
            row()
                .id(label)
                .h_full()
                .px(px(10.))
                .gap(px(6.))
                .rounded(px(5.))
                .border_1()
                .border_color(if on { rgb(LINE2) } else { rgba(0) })
                .when(on, |d| d.bg(rgb(SEGMENT)))
                .cursor_pointer()
                .child(icon(icon_name, 14., if on { INK } else { MUTE }))
                .child(label)
                .on_click(Self::on(cx, move |this| this.look.mode = mode))
        });
        let dark = self.look.is_dark(self.system_is_dark);
        let now = if dark { "Dark right now" } else { "Light right now" };
        let modes = row()
            .justify_between()
            .flex_none()
            .child(row().h(px(30.)).p(px(3.)).gap(px(2.)).rounded(px(8.)).bg(rgb(HOVER)).children(modes))
            .child(note(now));

        let shelf = |for_dark: bool, make: bool, cx: &mut Context<Self>| {
            let chosen = if for_dark { self.look.dark } else { self.look.light };
            let themes = self.look.themes.iter().enumerate().filter(|(_, t)| t.colors.is_light() != for_dark);
            let cards = themes.map(|(i, theme)| {
                let on = i == chosen;
                col()
                    .id(("theme", i))
                    .gap(px(6.))
                    .cursor_pointer()
                    .child(
                        div()
                            .h(px(101.))
                            .rounded(px(8.))
                            .overflow_hidden()
                            .map(|d| if on { d.border_2().border_color(rgb(ACCENT)) } else { d.border_1().border_color(rgb(LINE2)) })
                            .child(miniature(theme.colors, 1.056)),
                    )
                    .child(
                        row()
                            .h(px(18.))
                            .justify_between()
                            .child(text(NOTE, if on { INK } else { MUTE }, theme.name.clone()))
                            .when(on, |d| d.child(icon("check", 14., ACCENT_INK))),
                    )
                    .on_click(Self::on(cx, move |this| {
                        let slot = if for_dark { &mut this.look.dark } else { &mut this.look.light };
                        *slot = i;
                    }))
            });
            let mut cards: Vec<AnyElement> = cards.map(|c| c.into_any_element()).collect();
            if make {
                cards.push(
                    col()
                        .id("make-theme")
                        .gap(px(6.))
                        .cursor_pointer()
                        .child(
                            row()
                                .relative()
                                .h(px(101.))
                                .justify_center()
                                .rounded(px(8.))
                                .overflow_hidden()
                                .border_1()
                                .border_dashed()
                                .border_color(rgb(LINE2))
                                .child(hatch(LINE).absolute().inset_0())
                                .child(
                                    row()
                                        .relative()
                                        .size(px(28.))
                                        .justify_center()
                                        .rounded_full()
                                        .bg(rgb(HOVER))
                                        .child(icon("plus", 16., INK)),
                                ),
                        )
                        .child(note("Make your own").h(px(18.)))
                        .on_click(Self::on(cx, |this| this.open(Dialog::NewTheme)))
                        .into_any_element(),
                );
            }
            div().grid().grid_cols(4).gap_3().children(cards)
        };
        let own = self.look.theme(dark).colors.get(Token::Accent);
        let accents = std::iter::once((None, own)).chain(ACCENTS.map(|a| (Some(a), a)));
        let accents = accents.enumerate().map(|(i, (accent, color))| {
            let on = self.look.accent == accent;
            row()
                .id(("accent", i))
                .size(px(26.))
                .justify_center()
                .rounded_full()
                .border(px(1.5))
                .border_color(if on { rgb(INK) } else { rgba(0) })
                .cursor_pointer()
                .child(div().size(px(18.)).rounded_full().bg(rgb(color)))
                .on_click(Self::on(cx, move |this| this.look.accent = accent))
        });
        let accents: Vec<_> = accents.collect();
        let pattern = switch("pattern", self.look.pattern).on_click(Self::on(cx, |this| this.look.pattern ^= true));
        col()
            .gap(px(20.))
            .child(modes)
            .child(group("When it's dark", shelf(true, false, cx)))
            .child(group("When it's light", shelf(false, true, cx)))
            .child(
                card()
                    .flex_none()
                    .child(self.setting(0, "Accent colour", "For selections, links and progress", row().gap(px(2.)).children(accents)))
                    .child(self.setting(1, "Pattern in empty space", "Free space, days ahead and files that aren't on this computer", pattern)),
            )
    }

    /// The colours typed so far. Anything unreadable keeps the starting theme's.
    fn drafted(&self) -> Colors {
        let base = self.picked("theme-base", "Graphite");
        let base = self.look.themes.iter().find(|t| t.name == base).map_or(theme_colors(0), |t| t.colors);
        let color = |id, token| parse(self.typed(id)).unwrap_or(base.get(token));
        let colors = base.with_base(color("background", Token::Bg), color("text", Token::Ink));
        let accent = color("accent", Token::Accent);
        if accent == colors.get(Token::Accent) { colors } else { colors.with_accent(accent) }
    }

    pub fn new_theme(&self, window: &Window, cx: &mut Context<Self>) -> Div {
        let small = self.narrow() || self.viewport.height < px(700.);
        let colors = self.drafted();
        let names: Vec<SharedString> = self.look.themes.iter().map(|t| t.name.clone()).collect();
        let base = self.picked("theme-base", "Graphite");
        let start = row().id("theme-start").child(self.select("theme-base", &base, &names, 200., cx));
        let mut line = |i: usize, label: &'static str, id: &'static str, token| {
            let ok = parse(self.typed(id)).is_some();
            card_row(i, 44.)
                .px_3()
                .gap_3()
                .child(div().size(px(18.)).flex_none().rounded(px(5.)).border_1().border_color(rgb(LINE2)).bg(rgb(colors.get(token))))
                .child(div().flex_1().child(label))
                .child(
                    row()
                        .w(px(92.))
                        .h(px(28.))
                        .px_2()
                        .gap(px(2.))
                        .rounded(px(6.))
                        .border_1()
                        .border_color(rgb(if ok { LINE2 } else { RED }))
                        .child(note("#"))
                        .child(self.input(id, "", window, cx)),
                )
        };
        let own = card()
            .flex_none()
            .child(line(0, "Background", "background", Token::Bg))
            .child(line(1, "Text", "text", Token::Ink))
            .child(line(2, "Accent", "accent", Token::Accent));
        let reads = contrast(colors.get(Token::Bg), colors.get(Token::Ink)) >= 7.;
        let accent_reads = contrast(colors.get(Token::Panel), colors.get(Token::AccentInk)) >= 4.5;
        let (mark, color, verdict) = match (reads, accent_reads) {
            (true, true) => ("circle-check", GREEN, "Text and accent are easy to read on this background"),
            (false, _) => ("triangle-alert", WARN, "Text is hard to read on this background"),
            _ => ("triangle-alert", WARN, "The accent is hard to read on this background"),
        };
        let labelled = |label: &'static str, content: AnyElement| col().gap(px(6.)).child(note(label)).child(content);
        let form = col()
            .flex_1()
            .min_w_0()
            .gap_4()
            .child(labelled("Name", self.text_field("theme", "Night garden", window, cx).into_any_element()))
            .child(labelled("Start from", start.into_any_element()))
            .child(labelled("Colours", own.into_any_element()));
        let wide = if small { 260. } else { 372. };
        let preview = col()
            .w(px(wide))
            .flex_none()
            .gap_3()
            .child(note("Preview"))
            .child(
                div()
                    .h(px(wide * 2. / 3.))
                    .rounded(px(10.))
                    .overflow_hidden()
                    .border_1()
                    .border_color(rgb(LINE2))
                    .child(miniature(colors, wide / 144.)),
            )
            .child(row().items_start().gap_2().child(icon(mark, 15., color)).child(div().flex_1().min_w_0().text_size(px(NOTE)).text_color(rgb(MUTE)).child(verdict)));
        let page = card()
            .flex_1()
            .min_w_0()
            .h_full()
            .rounded(px(12.))
            .child(self.settings_head("New theme", true, cx))
            .child(
                row()
                    .id("new-theme")
                    .items_start()
                    .flex_1()
                    .min_h_0()
                    .overflow_y_scroll()
                    .p(px(20.))
                    .gap(px(24.))
                    .child(form)
                    .child(preview),
            )
            .child(
                row()
                    .h(px(56.))
                    .px(px(20.))
                    .gap_2()
                    .flex_none()
                    .justify_end()
                    .border_t_1()
                    .border_color(rgb(LINE))
                    .child(button("theme-cancel", None, "Cancel", Style::Outline).on_click(Self::on(cx, |this| {
                        this.close_dialog();
                    })))
                    .child(
                        button("theme-save", None, "Save theme", Style::Solid)
                            .when(self.typed("theme").is_empty(), |d| d.opacity(0.5))
                            .on_click(Self::on(cx, Self::save_theme)),
                    ),
            );
        self.settings_frame(Tab::Themes, page, cx)
    }

    pub fn save_theme(&mut self) {
        let name = SharedString::from(self.typed("theme").to_string());
        if name.is_empty() {
            return;
        }
        let colors = self.drafted();
        self.look.themes.push(Theme { name, colors });
        let i = self.look.themes.len() - 1;
        // The new theme brings an accent of its own.
        self.look.accent = None;
        if colors.is_light() {
            self.look.light = i;
        } else {
            self.look.dark = i;
        }
        self.dialog = Some(Dialog::Settings(Tab::Themes));
    }

    // ---- Folders and space ----

    fn folders_and_space(&self, cx: &mut Context<Self>) -> Div {
        let settings = &self.data.settings;
        let folders = settings.folders.iter().enumerate().map(|(i, folder)| {
            card_row(i, 52.)
                .gap_3()
                .child(icon("folder", 16., MUTE))
                .child(stack(folder.name.clone(), folder.path.clone()).flex_1())
                .child(button(("change-folder", i), None, "Change", Style::Outline).on_click(cx.listener(move |_, _, _, cx| {
                    Self::pick_sync_folder(Some(i), cx);
                })))
        });
        let folders: Vec<_> = folders.collect();
        let add = row()
            .id("add-folder")
            .h(px(44.))
            .px_4()
            .gap_3()
            .border_t_1()
            .border_color(rgb(LINE))
            .cursor_pointer()
            .hover(|s| s.bg(rgb(SUB)))
            .drag_over::<ExternalPaths>(|s, _, _, _| s.bg(rgb(TINT)))
            .child(icon("folder-plus", 16., MUTE))
            .child(note("Add a folder, or drop one here"))
            .on_click(cx.listener(|_, _, _, cx| Self::pick_sync_folder(None, cx)))
            .on_drop(cx.listener(|this, paths: &ExternalPaths, _, cx| {
                let folders: Vec<_> = paths.paths().iter().filter(|path| path.is_dir()).cloned().collect();
                this.set_sync_folders(None, folders, cx);
                cx.notify();
            }));
        let used = self.data.storage.computer.used;
        let limit = settings.limit;
        let left = limit.saturating_sub(used);
        let fraction = (used as f32 / limit.max(1) as f32).min(1.);
        let space = card()
            .flex_none()
            .child(
                col()
                    .p_4()
                    .gap_2()
                    .child(row().justify_between().child(name("Used now")).child(format!("{used} GB")))
                    .child(bar(10., &[(fraction, ACCENT)]))
                    .child(note(format!("{left} GB left before your limit"))),
            )
            .child(self.limit(cx))
            .child(self.setting(
                1,
                "Always keep favourites here",
                "So they open when you're offline",
                switch("keep-favourites", settings.keep_favourites)
                    .on_click(Self::on(cx, |this| this.data.settings.keep_favourites ^= true)),
            ));
        col()
            .gap(px(20.))
            .child(group("Folders to sync", card().children(folders).child(add)))
            .child(group("Space on this computer", space))
    }

    fn pick_sync_folder(at: Option<usize>, cx: &mut Context<Self>) {
        let options = PathPromptOptions { files: false, directories: true, multiple: false, prompt: None };
        let paths = cx.prompt_for_paths(options);
        cx.spawn(async move |this, cx| {
            let Ok(Ok(Some(paths))) = paths.await else { return };
            let _ = this.update(cx, |this, cx| {
                this.set_sync_folders(at, paths, cx);
                cx.notify();
            });
        })
        .detach();
    }

    /// Puts folders in the place of one, or adds them.
    fn set_sync_folders(&mut self, at: Option<usize>, new: Vec<PathBuf>, cx: &mut Context<Self>) {
        let mut folders: Vec<_> = self.data.settings.folders.iter().map(SyncFolder::location).collect();
        let at = at.filter(|&at| at < folders.len());
        folders.splice(at.map_or(folders.len()..folders.len(), |at| at..at + 1), new);
        self.change_folders(folders, cx);
    }

    /// The slider for the most space to use.
    fn limit(&self, cx: &mut Context<Self>) -> Div {
        let limit = self.data.settings.limit;
        let track = Rc::new(Cell::new(Bounds::<Pixels>::default()));
        let measure = track.clone();
        let set = Rc::new(move |this: &mut Self, x: Pixels, cx: &mut Context<Self>| {
            let fraction = (x - track.get().left()) / track.get().size.width;
            this.data.settings.limit = gb_at(fraction);
            cx.notify();
        });
        let drag = set.clone();
        let slider = div()
            .id("limit")
            .relative()
            .h(px(16.))
            .cursor_pointer()
            .child(canvas(move |bounds, _, _| measure.set(bounds), |_, _, _, _| ()).absolute().size_full())
            .child(
                div()
                    .absolute()
                    .top(px(5.))
                    .left_0()
                    .right_0()
                    .h(px(6.))
                    .rounded(px(3.))
                    .bg(rgb(LINE2))
                    .child(div().h_full().w(relative(gb(limit))).rounded(px(3.)).bg(rgb(ACCENT))),
            )
            .child(
                div()
                    .absolute()
                    .left(relative(gb(limit)))
                    .ml(px(-8.))
                    .size(px(16.))
                    .rounded_full()
                    .bg(rgb(0xffffff))
                    .shadow(shadow(1., 3., 0.3)),
            )
            .on_mouse_down(MouseButton::Left, cx.listener(move |this, e: &MouseDownEvent, _, cx| set(this, e.position.x, cx)))
            .on_mouse_move(cx.listener(move |this, e: &MouseMoveEvent, _, cx| {
                if e.dragging() {
                    drag(this, e.position.x, cx);
                }
            }));
        col()
            .p_4()
            .gap_2()
            .border_t_1()
            .border_color(rgb(LINE))
            .child(row().justify_between().child(name("Use at most")).child(format!("{limit} GB")))
            .child(slider)
            .child(note("Past the limit, files you haven't opened lately move to cloud only"))
    }

    // ---- The rest ----

    fn sync_settings(&self, cx: &mut Context<Self>) -> Div {
        let settings = &self.data.settings;
        let start = switch("start", settings.start).on_click(Self::on(cx, |this| this.data.settings.start ^= true));
        let metered = switch("metered", settings.metered).on_click(Self::on(cx, |this| this.data.settings.metered ^= true));
        let speed = self.select("speed", &settings.speeds[0], &settings.speeds, 180., cx);
        card()
            .flex_none()
            .child(self.setting(0, "Start when I sign in to this computer", "Runs quietly in the background", start))
            .child(self.setting(1, "Pause on metered connections", "Phone hotspots and limited Wi-Fi", metered))
            .child(self.setting(2, "Upload speed", "Leave room for calls and browsing", speed))
    }

    fn lookup(&self, cx: &mut Context<Self>) -> Div {
        let settings = &self.data.settings;
        let answers = switch("answers", settings.answers).on_click(Self::on(cx, |this| this.data.settings.answers ^= true));
        let here = switch("only-here", settings.only_here).on_click(Self::on(cx, |this| this.data.settings.only_here ^= true));
        card()
            .flex_none()
            .child(self.setting(0, "Answer questions about my files", "Turn off to use file search only", answers))
            .child(self.setting(1, "Only use this computer for AI", "Files and questions never leave it. Cloud only files are skipped.", here))
    }

    fn account(&self, cx: &mut Context<Self>) -> Div {
        let user = self.person(&self.data.user);
        let sign_out = button("sign-out", None, "Sign out", Style::Outline).on_click(Self::run(cx, Act::SignOut));
        let manage = button("manage-team", None, "Manage team", Style::Outline).on_click(Self::on(cx, |this| {
            this.dialog = None;
            this.go(Screen::Team);
        }));
        let cloud = self.data.storage.cloud;
        let team = format!("{} people, {} shared libraries", self.data.people.len(), self.data.shared.len());
        let space = card().flex_none().child(
            col()
                .p_4()
                .gap_2()
                .child(
                    row()
                        .justify_between()
                        .child(name("Used by the team"))
                        .child(format!("{} of {} GB", data::gb(cloud.used), data::gb(cloud.total))),
                )
                .child(bar(10., &[((cloud.used / cloud.total.max(1e-9)) as f32, ACCENT)]))
                .child(note(format!("{} GB left", data::gb((cloud.total - cloud.used).max(0.))))),
        );
        col()
            .gap(px(20.))
            .child(
                card().flex_none().child(
                    row()
                        .h(px(64.))
                        .px_4()
                        .gap_3()
                        .child(avatar_of(user, 32.))
                        .child(stack(user.name.clone(), user.email.clone()).flex_1())
                        .child(sign_out),
                ),
            )
            .child(group(
                "Studio team",
                card().child(
                    row().h(px(56.)).px_4().gap_3().child(stack(team, "You own this team").flex_1()).child(manage),
                ),
            ))
            .child(group("Being online", {
                let on = self.data.settings.show_here;
                let here = switch("show-here", on).on_click(Self::on(cx, |this| this.data.settings.show_here ^= true));
                card().child(self.setting(0, "Show when I'm here", "The team sees that you're online and which file you have open", here))
            }))
            .child(group("Cloud space", space))
    }

    fn device_settings(&self, cx: &mut Context<Self>) -> Div {
        let yours = self.data.devices.iter().enumerate().filter(|(_, d)| d.owner == self.data.user);
        let rows = yours.enumerate().map(|(n, (i, device))| {
            let detail = if device.connected {
                self.device_detail(device)
            } else {
                let day = device.synced.split(',').next().unwrap_or_default();
                format!("Not connected since {day}, {}", device.detail.replace(" for it", ""))
            };
            let off = button(("disconnect", i), None, "Disconnect", Style::Outline).on_click(Self::run(cx, Act::Disconnect(i)));
            card_row(n, 52.)
                .gap_3()
                .child(icon(crate::devices::device_icon(device.kind), 16., MUTE))
                .child(stack(device.name.clone(), detail).flex_1())
                .when(!device.this, |d| d.child(off))
        });
        let rows: Vec<_> = rows.collect();
        let settings = &self.data.settings;
        let ask = switch("ask-devices", settings.ask_devices).on_click(Self::on(cx, |this| this.data.settings.ask_devices ^= true));
        let show = switch("show-devices", settings.show_devices).on_click(Self::on(cx, |this| this.data.settings.show_devices ^= true));
        let connect = button("settings-connect", None, "Connect a device", Style::Outline).on_click(Self::run(cx, Act::ConnectDevice));
        col()
            .gap(px(20.))
            .child(
                col()
                    .flex_none()
                    .gap(px(8.))
                    .child(row().justify_between().child(heading("Your devices")).child(connect))
                    .child(card().children(rows)),
            )
            .child(group(
                "New devices",
                card()
                    .child(self.setting(0, "Ask me before a new device connects", "A message goes to this computer first", ask))
                    .child(self.setting(1, "Let the team see my devices", "They see the name and when it last synced", show)),
            ))
    }
}

fn theme_colors(i: usize) -> Colors {
    built_in()[i].colors
}

/// Reads "E0A84A" or "#e0a84a".
fn parse(hex: &str) -> Option<u32> {
    let hex = hex.trim_start_matches('#');
    (hex.len() == 6).then(|| u32::from_str_radix(hex, 16).ok()).flatten()
}
