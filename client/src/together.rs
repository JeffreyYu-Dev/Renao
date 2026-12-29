//! Working in one file with others: writing in a document, marking up a
//! drawing, and the comments on both.

use gpui::{
    AnyElement, Bounds, Context, Div, FontWeight, MouseButton, MouseDownEvent, MouseMoveEvent, ObjectFit, PathBuilder,
    Pixels, Point, SharedString, Stateful, Window, canvas, div, img, point, prelude::*, px,
};

use crate::{
    Renao, Screen, TITLE_BAR, Toast,
    blocks::{Hand, KINDS, Line, Writing},
    data::{Block, BlockKind, Mark, Paper, Person, Say, Shape, Sheet, Thread},
    dialogs::{Dialog, field},
    menus::{Act, Edit, MenuKind},
    people::{name_flag, person_color, pointer},
    screens::{note, screen},
    tip,
    ui::*,
};

/// Colours of the paper. It's paper in every theme.
const PAPER: u32 = 0xe9eaec;
const TITLE_INK: u32 = 0x17181b;
const TEXT_INK: u32 = 0x3a3c43;
const PALE_INK: u32 = 0x6a6d76;
/// Behind a drawing, whose lines are light.
const NIGHT: u32 = 0x101215;

/// The size of the drawing at the zoom its marks were measured at.
const PLAN: (f32, f32) = (872., 545.);
const PLAN_ZOOM: f32 = 1.2;
/// How long a metre is on it.
const METRE: f32 = 15.;

const TOOLS: [(&str, &str); 5] = [
    ("mouse-pointer-2", "Look around"),
    ("pen-line", "Draw"),
    ("type", "Write"),
    ("map-pin", "Pin a comment"),
    ("ruler", "Measure"),
];

pub const ZOOMS: [u32; 6] = [50, 75, 100, 120, 150, 200];

/// Draws a mark whose own coordinates start at `from`.
fn paint_mark(mark: &Mark, color: u32, from: Point<Pixels>, scale: f32, window: &mut Window) {
    let at = |x: f32, y: f32| from + point(px(x * scale), px(y * scale));
    let mut path = PathBuilder::stroke(px(2.));
    match (mark.shape, mark.points.as_slice()) {
        (Shape::Pen, [first, rest @ ..]) => {
            path.move_to(at(first.0, first.1));
            rest.iter().for_each(|p| path.line_to(at(p.0, p.1)));
        }
        (Shape::Loop, &[(l, t), (r, b)]) => {
            // An ellipse that runs past its start, as one drawn by hand does.
            let (x, y) = ((l + r) / 2., (t + b) / 2.);
            let (a, c) = ((r - l) / 2. * 0.5523, (b - t) / 2. * 0.5523);
            path.move_to(at(l + 30., t + 8.));
            path.cubic_bezier_to(at(l, y), at(l + 12., t + 12.), at(l, y - c));
            path.cubic_bezier_to(at(x, b), at(l, y + c), at(x - a, b));
            path.cubic_bezier_to(at(r, y), at(x + a, b), at(r, y + c));
            path.cubic_bezier_to(at(x, t), at(r, y - c), at(x + a, t));
            path.cubic_bezier_to(at(l + 8., y + 8.), at(x - a, t), at(l + 6., y - 12.));
        }
        (Shape::Arrow, &[start, bend, end]) => {
            path.move_to(at(start.0, start.1));
            path.curve_to(at(end.0, end.1), at(bend.0, bend.1));
            // The head points the way the line arrives.
            let (dx, dy) = (end.0 - bend.0, end.1 - bend.1);
            let long = dx.hypot(dy).max(0.01);
            let (dx, dy) = (dx / long * 11., dy / long * 11.);
            path.move_to(at(end.0 - dx - dy * 0.7, end.1 - dy + dx * 0.7));
            path.line_to(at(end.0, end.1));
            path.line_to(at(end.0 - dx + dy * 0.7, end.1 - dy - dx * 0.7));
        }
        (Shape::Length, &[start, end]) => {
            let (dx, dy) = (end.0 - start.0, end.1 - start.1);
            let long = dx.hypot(dy).max(0.01);
            let (dx, dy) = (dx / long * 5., dy / long * 5.);
            path.move_to(at(start.0, start.1));
            path.line_to(at(end.0, end.1));
            for (x, y) in [start, end] {
                path.move_to(at(x - dy, y + dx));
                path.line_to(at(x + dy, y - dx));
            }
        }
        _ => return,
    }
    if let Ok(path) = path.build() {
        window.paint_path(path, rgb(color));
    }
}

impl Renao {
    pub fn paper(&self, file: &str) -> Option<&Paper> {
        self.data.papers.iter().find(|p| p.file == file)
    }

    /// Opens a file for several people. One the sample has nothing for starts
    /// empty, or as a picture to draw on.
    pub fn open_together(&mut self, file: &SharedString) {
        if self.paper(file).is_none() {
            let holder = self.holder(file);
            let size = holder.as_ref().and_then(|(at, path)| {
                let mut name = path.clone();
                name.push(file.clone());
                self.library_at(*at).at(&name).map(|f| f.size.clone())
            });
            let library = holder.map_or(SharedString::default(), |(at, _)| self.library_at(at).name.clone());
            let kind = file_type(file, false);
            let draws = Self::together_verb(file).starts_with("Mark");
            let first = if kind == "xlsx" { BlockKind::Table } else { BlockKind::Text };
            let title = self.sheet_name(&Sheet::File(file.clone()));
            self.data.papers.push(Paper {
                file: file.clone(),
                about: format!("{library}, {}", size.unwrap_or_default()).into(),
                title,
                subtitle: library,
                blocks: if draws { Vec::new() } else { vec![Block::new(first, "")] },
                threads: Vec::new(),
                program: None,
                foot: if draws { "Marks stay with this version. The file itself doesn't change." } else { "A version is saved when the last person leaves" }.into(),
            });
        }
        self.go(Screen::Together(file.clone()));
    }

    pub fn together(&self, file: &SharedString, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let Some(paper) = self.paper(file) else {
            return screen(row(), page().child(note("This file isn't here any more")));
        };
        let sheet = Sheet::File(file.clone());
        let draws = paper.blocks.is_empty();
        let people = self.everyone_in(&sheet);
        let narrow = self.narrow();
        // Next to the page when there's room, and when asked for otherwise.
        let panel = self.picked("panel", if narrow { "closed" } else { "open" }) == "open";
        let (history, share) = (file.clone(), file.clone());
        let act = if draws {
            paper.program.as_ref().map(|program| {
                button("open-program", Some("external-link"), format!("Open in {program}"), Style::Outline).on_click(Self::run(cx, Act::Nothing))
            })
        } else {
            Some(button("paper-history", Some("history"), "History", Style::Outline).on_click(Self::on(cx, move |this| {
                this.go(Screen::Versions(history.clone()));
            })))
        };
        let toggle = icon_button("panel", "message-circle", if panel { INK } else { MUTE })
            .when(panel, |d| d.bg(rgb(SELECTED)))
            .aria_label("People and comments")
            .tooltip(tip("People and comments"))
            .on_click(Self::on(cx, move |this| {
                this.picks.insert("panel".into(), if panel { "closed" } else { "open" }.into());
            }));
        let head = row()
            .h(px(56.))
            .pl(px(24.))
            .pr(px(20.))
            .gap(px(12.))
            .flex_none()
            .border_b_1()
            .border_color(rgb(LINE))
            .child(type_icon(file, false, true, 28.))
            .child(
                col()
                    .flex_1()
                    .min_w_0()
                    .child(text(TITLE, INK, file.clone()).line_height(px(21.)).font_weight(FontWeight::SEMIBOLD))
                    .child(note(paper.about.clone())),
            )
            .child(self.faces(&people, 28., 4, PANEL))
            .child(
                row()
                    .flex_none()
                    .gap_2()
                    .when(narrow, |d| d.child(toggle))
                    .children(act)
                    .child(button("paper-share", Some("share"), "Share", Style::Outline).on_click(Self::on(cx, move |this| {
                        let library = this.holder(&share).map_or(this.library, |(at, _)| at);
                        this.open(Dialog::Share(library, share.clone()));
                    }))),
            );
        let main = if draws { self.drawing(paper, panel, window, cx) } else { self.document(paper, window, cx) };
        let panel = panel.then(|| self.comments_panel(&sheet, window, cx));
        let content = self.writable(row().flex_1().min_h_0().items_stretch(), cx).child(main).children(panel);
        screen(head, content)
    }

    // ---- A document ----

    fn document(&self, paper: &Paper, window: &Window, cx: &mut Context<Self>) -> Div {
        let sheet = Sheet::File(paper.file.clone());
        let at = match &self.writing {
            Some(Writing { sheet: here, line: Line::Block(i), .. }) if *here == sheet => Some(*i),
            _ => None,
        };
        let block = at.and_then(|i| paper.blocks.get(i));
        let kind = block.map_or(BlockKind::Text, |b| b.kind);
        let kind = KINDS.iter().find(|(k, ..)| *k == kind).map_or("Body", |(_, _, name, _)| if *name == "Text" { "Body" } else { name });
        let styles = sheet.clone();
        let menu = button("body-kind", None, kind, Style::Ghost)
            .px(px(8.))
            .ml(px(-8.))
            .child(icon("chevron-down", 14., MUTE))
            .when(at.is_none(), |d| d.opacity(0.5))
            .on_click(cx.listener(move |this, e: &gpui::ClickEvent, _, cx| {
                cx.stop_propagation();
                if let Some(i) = at {
                    this.open_menu_at(MenuKind::TurnInto(styles.clone(), i), f32::from(e.position().x) - 20., f32::from(e.position().y) + 20.);
                }
                cx.notify();
            }));
        let tool = |id: &'static str, icon_name: &'static str, on: bool| {
            icon_button(id, icon_name, if on { INK } else { MUTE })
                .when(on, |d| d.bg(rgb(SELECTED)))
                .when(at.is_none(), |d| d.opacity(0.5))
                // The caret stays where it is.
                .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
        };
        let style = |id: &'static str, label: &'static str, on: bool, cx: &mut Context<Self>| {
            let sheet = sheet.clone();
            tool(id, id, on).aria_label(label).tooltip(tip(label)).on_click(Self::on(cx, move |this| {
                if let Some(i) = at {
                    this.style(&sheet, i, id);
                    this.focus_next = Some("write");
                }
            }))
        };
        let edit = |id: &'static str, label: &'static str, edit: Edit, cx: &mut Context<Self>| {
            let act = at.map_or(Act::Nothing, |i| Act::Block(sheet.clone(), i, edit));
            tool(id, id, false).aria_label(label).tooltip(tip(label)).on_click(Self::run(cx, act))
        };
        let todo = if kind == "To-do list" { BlockKind::Text } else { BlockKind::Todo };
        let rule = || div().w(px(1.)).h(px(16.)).mx(px(6.)).flex_none().bg(rgb(LINE2));
        let bar = row()
            .h(px(44.))
            .px(px(24.))
            .gap(px(4.))
            .flex_none()
            .border_b_1()
            .border_color(rgb(LINE))
            .child(menu)
            .child(rule())
            .child(style("bold", "Bold", block.is_some_and(|b| b.bold), cx))
            .child(style("italic", "Italic", block.is_some_and(|b| b.italic), cx))
            .child(style("underline", "Underline", block.is_some_and(|b| b.underline), cx))
            .child(rule())
            .child(edit("list-checks", "To-do", Edit::Into(todo), cx))
            .child(edit("link", "Copy link to this paragraph", Edit::CopyLink, cx))
            .child(edit("message-circle", "Comment", Edit::Comment, cx))
            .child(div().flex_1())
            .child(self.segments("mode", &[("Editing", None), ("Suggesting", None)], cx));

        let title = Hand {
            size: 28.,
            height: 36.,
            ink: TITLE_INK.into(),
            mute: PALE_INK.into(),
            weight: FontWeight::SEMIBOLD,
            done: false,
        };
        let blocks = paper.blocks.iter().enumerate().map(|(i, block)| self.paper_block(&sheet, i, block, window, cx));
        let blocks: Vec<_> = blocks.collect();
        let end = sheet.clone();
        let paper_page = col()
            .w(px(640.))
            .max_w_full()
            .min_h(px(780.))
            .flex_none()
            .px(px(56.))
            .pt(px(48.))
            .pb(px(56.))
            .rounded(px(4.))
            .bg(rgb(PAPER))
            .text_color(rgb(TEXT_INK))
            .child(row().child(self.line(&sheet, Line::Title, "Untitled", title, window, cx)))
            .child(text(NOTE, PALE_INK.into(), paper.subtitle.clone()).mt(px(4.)).mb(px(16.)))
            .children(blocks);
        let scroll = col()
            .id(SharedString::from(format!("paper {}", paper.file)))
            .flex_1()
            .min_h_0()
            .overflow_y_scroll()
            .items_center()
            .px(px(24.))
            .py(px(24.))
            .bg(rgb(BG))
            .on_mouse_down(MouseButton::Left, cx.listener(move |this, _: &MouseDownEvent, _, cx| {
                let last = this.blocks(&end).len().saturating_sub(1);
                this.write_after(end.clone(), Line::Block(last));
                cx.notify();
            }))
            .child(paper_page);
        let foot = row()
            .h(px(36.))
            .px(px(24.))
            .gap_4()
            .flex_none()
            .justify_between()
            .border_t_1()
            .border_color(rgb(LINE))
            .child(note("Everyone sees changes as you type"))
            .child(note(paper.foot.clone()));
        col().flex_1().min_w_0().child(bar).child(scroll).child(foot)
    }

    fn paper_block(&self, sheet: &Sheet, i: usize, block: &Block, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let body = Hand {
            size: 14.,
            height: 24.,
            ink: TEXT_INK.into(),
            mute: PALE_INK.into(),
            weight: FontWeight::NORMAL,
            done: false,
        };
        let strong = Hand { size: 16., ink: TITLE_INK.into(), weight: FontWeight::SEMIBOLD, ..body };
        let line = |hint, hand, cx: &mut Context<Self>| self.line(sheet, Line::Block(i), hint, hand, window, cx);
        let content = match block.kind {
            BlockKind::Heading => row().pt(px(18.)).child(line("Heading 1", Hand { size: 20., height: 28., ..strong }, cx)),
            BlockKind::Subheading => row().pt(px(11.)).child(line("Heading 2", strong, cx)),
            BlockKind::Todo | BlockKind::Bullets | BlockKind::Toggle => {
                let at = sheet.clone();
                let mark = match block.kind {
                    BlockKind::Todo => row()
                        .id("tick")
                        .size(px(14.))
                        .justify_center()
                        .rounded(px(3.))
                        .cursor_pointer()
                        .map(|d| if block.on { d.bg(rgb(0x2f6be0)).child(icon("check", 11., 0xffffff.into())) } else { d.border(px(1.5)).border_color(rgb(PALE_INK)) })
                        .on_click(Self::on(cx, move |this| {
                            if let Some(block) = this.blocks_mut(&at).and_then(|b| b.get_mut(i)) {
                                block.on ^= true;
                            }
                        }))
                        .into_any_element(),
                    _ => div().size(px(5.)).rounded_full().bg(rgb(TEXT_INK)).into_any_element(),
                };
                let done = block.kind == BlockKind::Todo && block.on;
                row()
                    .items_start()
                    .gap(px(10.))
                    .child(row().h(px(24.)).w(px(14.)).flex_none().justify_center().child(mark))
                    .child(line("List", Hand { done, ..body }, cx))
            }
            BlockKind::Quote | BlockKind::Callout => {
                row().pl(px(13.)).border_l_3().border_color(rgb(PALE_INK)).child(line("Quote", body, cx))
            }
            BlockKind::Table => {
                let rows = block.rows.iter().enumerate().map(|(r, cells)| {
                    let hand = Hand { size: 13., height: 20., weight: if r == 0 { FontWeight::SEMIBOLD } else { FontWeight::NORMAL }, ..body };
                    let cells = (0..cells.len()).map(|c| {
                        row().flex_1().min_w_0().px(px(8.)).py(px(5.)).when(c > 0, |d| d.border_l_1().border_color(rgb(0xc9cbd1))).child(
                            self.line(sheet, Line::Cell(i, r, c), "", hand, window, cx),
                        )
                    });
                    row().items_stretch().when(r > 0, |d| d.border_t_1().border_color(rgb(0xc9cbd1))).children(cells.collect::<Vec<_>>())
                });
                col().border_1().border_color(rgb(0xc9cbd1)).children(rows.collect::<Vec<_>>())
            }
            _ => row().child(line(if i == 0 { "Start writing" } else { "" }, body, cx)),
        };
        // A suggestion waits on the colour of whoever made it.
        let by = block.by.as_ref().map(|id| self.person(id));
        let content = match by {
            Some(person) => {
                let (color, _) = person_color(&person.tone);
                let edge = mix(color, 0x000000, 0.2);
                let at = sheet.clone();
                let keep = text(SMALL, mix(color, 0x000000, 0.55).into(), "Keep")
                    .id("keep")
                    .font_weight(FontWeight::MEDIUM)
                    .cursor_pointer()
                    .hover(|s| s.underline())
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .on_click(Self::on(cx, move |this| {
                        if let Some(block) = this.blocks_mut(&at).and_then(|b| b.get_mut(i)) {
                            block.by = None;
                        }
                    }));
                div()
                    .group("suggestion")
                    .relative()
                    .px(px(13.))
                    .py(px(10.))
                    .border_l_3()
                    .border_color(rgb(edge))
                    .bg(alpha(color, 0.22))
                    .child(content)
                    .child(row().absolute().right(px(10.)).bottom(px(4.)).invisible().group_hover("suggestion", |s| s.visible()).child(keep))
            }
            None => div().child(content),
        };
        div().flex_none().pb(px(12.)).child(content).into_any_element()
    }

    /// A small look at a file with someone in it, for the Team page.
    pub fn glimpse(&self, file: &SharedString, person: &Person) -> AnyElement {
        let blocks = self.paper(file).map_or(&[][..], |p| p.blocks.as_slice());
        if let Some(paper) = self.paper(file).filter(|_| !blocks.is_empty()) {
            let small = |size: f32, height: f32, ink: u32, words: SharedString| {
                div().text_size(px(size)).line_height(px(height)).text_color(rgb(ink)).child(words)
            };
            let blocks = blocks.iter().take(5).map(|block| {
                let words = block.text.clone();
                let strong = matches!(block.kind, BlockKind::Heading | BlockKind::Subheading);
                let line = if strong { small(8., 11., TITLE_INK, words).font_weight(FontWeight::SEMIBOLD) } else { small(6.5, 9., TEXT_INK, words) };
                let (color, _) = person_color(&person.tone);
                let suggested = block.by.as_ref().map(|id| person_color(&self.person(id).tone).0);
                let flag = (block.writer.as_ref() == Some(&person.id)).then(|| {
                    div()
                        .absolute()
                        .left(px(92.))
                        .top(px(-18.))
                        .child(name_flag(person).rounded_bl(px(0.)))
                        .child(div().w(px(1.5)).h(px(14.)).bg(rgb(color)))
                });
                div()
                    .relative()
                    .flex_none()
                    .when_some(suggested, |d, color| d.px(px(7.)).py(px(4.)).border_l_2().border_color(rgb(color)).bg(alpha(color, 0.22)))
                    .child(line)
                    .children(flag)
            });
            return col()
                .absolute()
                .left(px(15.))
                .top_0()
                .w(px(194.))
                .h_full()
                .overflow_hidden()
                .px(px(18.))
                .pt(px(7.))
                .gap(px(7.))
                .bg(rgb(PAPER))
                .child(
                    col()
                        .flex_none()
                        .child(small(12., 15., TITLE_INK, paper.title.clone()).font_weight(FontWeight::SEMIBOLD))
                        .child(small(6.5, 9., PALE_INK, paper.subtitle.clone())),
                )
                .children(blocks)
                .into_any_element();
        }
        let Some(path) = self.plan_of(file) else {
            return row().size_full().justify_center().child(type_icon(file, false, true, 48.)).into_any_element();
        };
        // Close enough to see what they're doing, with their pointer in view.
        let scale = 0.5;
        let at = person.open.iter().find(|d| d.sheet == Sheet::File(file.clone())).and_then(|d| d.at).unwrap_or(PLAN);
        let left = (100. - at.0 * scale).clamp(224. - PLAN.0 * scale, 0.);
        let top = (44. - at.1 * scale).clamp(174. - PLAN.1 * scale, 0.);
        div()
            .absolute()
            .left(px(left))
            .top(px(top))
            .w(px(PLAN.0 * scale))
            .h(px(PLAN.1 * scale))
            .bg(rgb(NIGHT))
            .child(img(path).size_full().object_fit(ObjectFit::Contain))
            .child(div().absolute().left(px(at.0 * scale)).top(px(at.1 * scale)).child(pointer(person)))
            .into_any_element()
    }

    /// What a drawing is shown with.
    fn plan_of(&self, file: &str) -> Option<String> {
        match file {
            "Planting plan v7.dwg" => Some("plans/planting-plan-v7.svg".into()),
            _ => self.picture_of(file),
        }
    }

    // ---- A drawing ----

    fn drawing(&self, paper: &Paper, panel: bool, window: &Window, cx: &mut Context<Self>) -> Div {
        let sheet = Sheet::File(paper.file.clone());
        let tool = self.picked("tool", "pen-line");
        let scale = self.zoom / PLAN_ZOOM;
        let (wide, tall) = (PLAN.0 * scale, PLAN.1 * scale);
        let room = (
            self.main_width() - if panel { 300. } else { 0. },
            f32::from(self.viewport.height) - TITLE_BAR - 8. - 57.,
        );
        // In the middle, a little up to leave room for the tools.
        let left = ((room.0 - wide) / 2.).max(0.);
        let top = ((room.1 - 62. - tall) / 2.).max(16.);
        let picture = self.plan_of(&paper.file).map_or(type_icon(&paper.file, false, true, 56.), |path| img(path).size_full().object_fit(ObjectFit::Contain));

        let marks: Vec<(Mark, u32)> = paper
            .threads
            .iter()
            .filter_map(|t| Some((t.mark.clone()?, person_color(&self.person(&t.says.first()?.who).tone).0)))
            .chain(self.sketch.clone().map(|m| (m, person_color(&self.person(&self.data.user).tone).0)))
            .collect();
        let origin = self.plan.clone();
        let strokes = canvas(
            move |bounds: Bounds<Pixels>, _, _| origin.set(bounds.origin),
            move |bounds, _, window, _| marks.iter().for_each(|(mark, color)| paint_mark(mark, *color, bounds.origin, scale, window)),
        );
        let numbers = paper.threads.iter().enumerate().filter_map(|(i, thread)| {
            let mark = thread.mark.as_ref()?;
            let (color, _) = person_color(&self.person(&thread.says.first()?.who).tone);
            let label = (!mark.label.is_empty()).then(|| {
                div()
                    .absolute()
                    .left(px(mark.label_at.0 * scale))
                    .top(px(mark.label_at.1 * scale))
                    .text_size(px(BODY))
                    .font_weight(FontWeight::MEDIUM)
                    .text_color(rgb(color))
                    .child(mark.label.clone())
            });
            let number = div()
                .absolute()
                .left(px(mark.at.0 * scale - 11.))
                .top(px(mark.at.1 * scale - 11.))
                .when(i == self.thread, |d| {
                    d.child(div().absolute().top(px(-4.)).left(px(-4.)).size(px(30.)).rounded_full().bg(alpha(color, 0.35)))
                })
                .child(
                    self.mark_number(i, self.person(&thread.says[0].who))
                        .id(("mark", i))
                        .cursor_pointer()
                        .relative()
                        .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                        .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Thread(i), cx))
                        .on_click(Self::on(cx, move |this| this.thread = i)),
                );
            Some(div().children(label).child(number))
        });
        let numbers: Vec<_> = numbers.collect();
        let pointers = self.people_in(&sheet).into_iter().filter(|(p, _)| p.id != self.data.user).filter_map(|(person, doing)| {
            let at = doing.at?;
            Some(div().absolute().left(px(at.0 * scale)).top(px(at.1 * scale)).child(pointer(person)))
        });
        let pointers: Vec<_> = pointers.collect();
        let plan = div()
            .absolute()
            .left(px(left))
            .top(px(top))
            .w(px(wide))
            .h(px(tall))
            .child(row().absolute().inset_0().justify_center().child(picture))
            .child(strokes.absolute().inset_0())
            .children(numbers)
            .children(pointers);
        let draws = tool != "mouse-pointer-2";
        let ground = div()
            .id("ground")
            .relative()
            .w(px((left + wide).max(room.0)))
            .h(px((top + tall + 62.).max(room.1)))
            .flex_none()
            .when(draws, |d| d.cursor_crosshair())
            .child(plan)
            .on_mouse_down(MouseButton::Left, cx.listener(|this, e: &MouseDownEvent, _, cx| {
                cx.stop_propagation();
                this.start_mark(e.position);
                cx.notify();
            }))
            .on_mouse_move(cx.listener(|this, e: &MouseMoveEvent, _, cx| {
                if this.sketch.is_some() {
                    this.draw_mark(e.position);
                    cx.notify();
                }
            }))
            .on_mouse_up(MouseButton::Left, cx.listener(|this, _, _, cx| {
                this.finish_mark();
                cx.notify();
            }));
        let tools = TOOLS.map(|(icon_name, label)| {
            let on = tool == icon_name;
            icon_button(icon_name, icon_name, if on { INK } else { MUTE })
                .when(on, |d| d.bg(rgb(LINE2)))
                .aria_label(label)
                .tooltip(tip(label))
                .on_click(Self::on(cx, move |this| {
                    this.picks.insert("tool".into(), icon_name.into());
                }))
        });
        let zoom = button("zoom", None, format!("{:.0}%", self.zoom * 100.), Style::Ghost)
            .h(px(28.))
            .px(px(8.))
            .child(icon("chevron-down", 14., MUTE))
            .on_click(cx.listener(|this, e: &gpui::ClickEvent, _, cx| {
                cx.stop_propagation();
                this.open_menu_at(MenuKind::Zoom, f32::from(e.position().x) - 40., f32::from(e.position().y) - 20.);
                cx.notify();
            }));
        let bar = row()
            .occlude()
            .h(px(38.))
            .px(px(5.))
            .gap(px(4.))
            .rounded(px(10.))
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(HOVER))
            .shadow(shadow(8., 24., 0.35))
            .children(tools)
            .child(div().w(px(1.)).h(px(16.)).mx(px(2.)).bg(rgb(LINE2)))
            .child(zoom);
        let _ = window;
        div()
            .relative()
            .flex_1()
            .min_w_0()
            .bg(rgb(NIGHT))
            .rounded_bl(px(9.))
            .when(!panel, |d| d.rounded_br(px(9.)))
            .overflow_hidden()
            .child(div().id("plan").size_full().overflow_scroll().child(ground))
            .child(row().absolute().bottom(px(22.)).left_0().right_0().justify_center().child(bar))
    }

    fn mark_number(&self, i: usize, person: &Person) -> Div {
        let (color, ink) = person_color(&person.tone);
        row()
            .size(px(22.))
            .flex_none()
            .justify_center()
            .rounded_full()
            .bg(rgb(color))
            .text_size(px(NOTE))
            .font_weight(FontWeight::SEMIBOLD)
            .text_color(rgb(ink))
            .child((i + 1).to_string())
    }

    /// A place in the window, in the coordinates of the drawing.
    fn on_plan(&self, at: Point<Pixels>) -> (f32, f32) {
        let scale = self.zoom / PLAN_ZOOM;
        let at = at - self.plan.get();
        (f32::from(at.x) / scale, f32::from(at.y) / scale)
    }

    fn start_mark(&mut self, at: Point<Pixels>) {
        let at = self.on_plan(at);
        let shape = match self.picked("tool", "pen-line").as_ref() {
            "pen-line" => Shape::Pen,
            "ruler" => Shape::Length,
            "type" => Shape::Words,
            "map-pin" => Shape::Pin,
            _ => return,
        };
        self.sketch = Some(Mark { shape, at, points: vec![at], label: "".into(), label_at: at });
    }

    fn draw_mark(&mut self, at: Point<Pixels>) {
        let at = self.on_plan(at);
        let Some(mark) = &mut self.sketch else { return };
        match mark.shape {
            Shape::Pen => mark.points.push(at),
            Shape::Length => {
                mark.points.truncate(1);
                mark.points.push(at);
            }
            _ => {}
        }
    }

    /// The mark is drawn. What it's for comes next.
    fn finish_mark(&mut self) {
        let Some(mut mark) = self.sketch.take() else { return };
        let (first, last) = (mark.points[0], mark.points[mark.points.len() - 1]);
        let reach = mark.points.iter().map(|p| (p.0 - first.0).hypot(p.1 - first.1)).fold(0., f32::max);
        match mark.shape {
            // A click with the pen isn't a drawing.
            Shape::Pen | Shape::Length if reach < 4. => return,
            Shape::Length => {
                let long = (last.0 - first.0).hypot(last.1 - first.1);
                mark.at = (first.0, first.1 - 19.);
                mark.label = format!("{:.1} m", long / METRE).into();
                mark.label_at = (last.0 - 17., last.1 + 10.);
            }
            Shape::Pen => mark.at = (first.0 - 14., first.1 - 14.),
            _ => mark.label_at = (first.0 + 18., first.1 - 9.),
        }
        let Some(sheet) = self.viewing() else { return };
        self.start_thread(&sheet, SharedString::default(), Some(mark));
    }

    // ---- Comments and marks ----

    pub fn threads(&self, sheet: &Sheet) -> &[Thread] {
        match sheet {
            Sheet::Note(id) => self.note_at(id).map_or(&[], |n| &n.threads),
            Sheet::File(file) => self.paper(file).map_or(&[], |p| &p.threads),
        }
    }

    pub fn threads_mut(&mut self, sheet: &Sheet) -> Option<&mut Vec<Thread>> {
        match sheet {
            Sheet::Note(id) => self.note_mut(id).map(|n| &mut n.threads),
            Sheet::File(file) => self.data.papers.iter_mut().find(|p| p.file == *file).map(|p| &mut p.threads),
        }
    }

    fn start_thread(&mut self, sheet: &Sheet, on: SharedString, mark: Option<Mark>) {
        self.drop_empty_comments();
        let who = self.data.user.clone();
        let Some(threads) = self.threads_mut(sheet) else { return };
        threads.push(Thread { on, says: vec![Say { who, time: "Now".into(), text: "".into() }], mark });
        self.thread = threads.len() - 1;
        self.changing = None;
        self.writing = None;
        let panel = if matches!(sheet, Sheet::Note(_)) { "comments" } else { "panel" };
        self.picks.insert(panel.into(), "open".into());
        self.fill("reply", "", false);
    }

    /// Starts a comment on a line of text: on the sentence with the caret, or
    /// the first one.
    pub fn comment_on(&mut self, sheet: &Sheet, words: SharedString) {
        let at = self.writing.as_ref().map_or(0, |w| w.at).min(words.len());
        let start = words[..at].rfind(". ").map_or(0, |i| i + 2);
        let sentence = words[start..].split(['.', '\n', '?']).next().unwrap_or_default().trim();
        if !sentence.is_empty() {
            self.start_thread(sheet, sentence.to_string().into(), None);
        }
    }

    /// A comment nobody finished goes away. A mark stays without words.
    pub fn drop_empty_comments(&mut self) {
        let notes = self.data.notes.iter_mut().map(|n| &mut n.threads);
        for threads in notes.chain(self.data.papers.iter_mut().map(|p| &mut p.threads)) {
            threads.retain(|t| t.mark.is_some() || t.says.first().is_some_and(|s| !s.text.is_empty()));
        }
    }

    pub fn send_reply(&mut self) {
        let words = SharedString::from(self.typed("reply").to_string());
        let (Some(sheet), at) = (self.viewing(), self.thread) else { return };
        if words.is_empty() {
            return;
        }
        let (who, changing) = (self.data.user.clone(), self.changing.take());
        let Some(thread) = self.threads_mut(&sheet).and_then(|t| t.get_mut(at)) else { return };
        let first = thread.says.first().is_some_and(|s| s.text.is_empty()).then_some(0);
        match changing.or(first).and_then(|i| thread.says.get_mut(i)) {
            Some(say) => say.text = words.clone(),
            None => thread.says.push(Say { who, time: "Now".into(), text: words.clone() }),
        }
        if let Some(mark) = thread.mark.as_mut().filter(|m| m.shape == Shape::Words && first.is_some()) {
            mark.label = words;
        }
        self.fill("reply", "", false);
    }

    /// The user's last words in a thread, which only they can change.
    pub fn own_words(&self, i: usize) -> Option<(usize, SharedString)> {
        let sheet = self.viewing()?;
        let says = &self.threads(&sheet).get(i)?.says;
        let at = says.iter().rposition(|s| s.who == self.data.user && !s.text.is_empty())?;
        Some((at, says[at].text.clone()))
    }

    /// Takes a thread, or the user's last answer in it, off the page.
    pub fn remove_thread(&mut self, i: usize, title: &'static str, answer: Option<usize>) {
        let Some(sheet) = self.viewing() else { return };
        let undo = match &sheet {
            Sheet::Note(_) => self.notes_snapshot(),
            Sheet::File(_) => crate::Snapshot { papers: Some(self.data.papers.clone()), ..Default::default() },
        };
        let Some(threads) = self.threads_mut(&sheet).filter(|t| i < t.len()) else { return };
        match answer.filter(|&n| n > 0) {
            Some(n) => drop(threads[i].says.remove(n)),
            None => drop(threads.remove(i)),
        }
        self.thread = 0;
        self.toast = Some(Toast::new("check", title, "").with_undo(undo));
    }

    /// Who is on the page, and what they say about it.
    pub fn comments_panel(&self, sheet: &Sheet, window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let mut people: Vec<&Person> = vec![self.person(&self.data.user)];
        let others = self.people_in(sheet).into_iter().map(|(p, _)| p).filter(|p| p.id != self.data.user);
        people.extend(others);
        // Whoever works here comes before whoever only has it open.
        people[1..].sort_by_key(|p| p.open.first().map(|d| &d.sheet) != Some(sheet));
        let rows = people.into_iter().map(|person| {
            let you = person.id == self.data.user;
            let doing = person.open.iter().find(|d| d.sheet == *sheet).map(|d| d.what.clone());
            let doing = doing.unwrap_or(if matches!(sheet, Sheet::Note(_)) { "On this page" } else { "In this file" }.into());
            let title = if you { "You".into() } else { person.name.clone() };
            row()
                .h(px(47.))
                .gap(px(10.))
                .child(self.face(person, 24., PANEL))
                .child(col().flex_1().min_w_0().child(name(title).line_height(px(18.))).child(note(doing).line_height(px(17.))))
                .when(!you, |d| d.child(self.follow_button(person, cx)))
        });
        let rows: Vec<_> = rows.collect();
        let threads = self.threads(sheet);
        let marks = self.paper(match sheet {
            Sheet::File(file) => file,
            Sheet::Note(_) => "",
        });
        let marks = marks.is_some_and(|p| p.blocks.is_empty());
        let cards = threads.iter().enumerate().map(|(i, thread)| self.thread_card(i, thread, window, cx));
        let cards: Vec<_> = cards.collect();
        let foot = match (marks, sheet) {
            (true, Sheet::File(file)) => self.paper(file).map(|p| p.foot.clone()),
            _ => None,
        };
        let none = threads.is_empty().then(|| {
            let hint = if marks { "Draw, pin or measure something to start one" } else { "Right-click a line to comment on it" };
            div().text_size(px(NOTE)).text_color(rgb(MUTE)).line_height(px(17.)).child(hint)
        });
        col()
            .id("comments-panel")
            .w(px(300.))
            .flex_none()
            .overflow_y_scroll()
            .p(px(20.))
            .border_l_1()
            .border_color(rgb(LINE))
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .child(heading(if matches!(sheet, Sheet::Note(_)) { "On this page" } else { "In this file" }).flex_none().mb(px(4.)))
            .child(col().flex_none().children(rows))
            .child(
                row()
                    .flex_none()
                    .mt(px(18.))
                    .mb(px(10.))
                    .justify_between()
                    .child(heading(if marks { "Marks" } else { "Comments" }))
                    .when(!threads.is_empty(), |d| d.child(note(format!("{} open", threads.len())))),
            )
            .child(col().flex_none().gap(px(if marks { 8. } else { 12. })).children(cards).children(none))
            .children(foot.map(|foot| {
                div().flex_none().mt(px(24.)).text_size(px(NOTE)).text_color(rgb(MUTE)).line_height(px(17.)).child(foot)
            }))
    }

    fn thread_card(&self, i: usize, thread: &Thread, window: &Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let on = i == self.thread;
        let marked = thread.mark.is_some();
        let says = thread.says.iter().enumerate().map(|(n, say)| {
            let person = self.person(&say.who);
            let who = if say.who == self.data.user { "You".to_string() } else { person.first().to_string() };
            let face = if marked && n == 0 { self.mark_number(i, person) } else { avatar_of(person, 22.) };
            row().items_start().gap(px(10.)).child(face).child(
                col()
                    .flex_1()
                    .min_w_0()
                    .child(
                        row()
                            .gap(px(6.))
                            .child(text(NOTE, INK, who).font_weight(FontWeight::MEDIUM).line_height(px(18.)))
                            .child(text(SMALL, MUTE, say.time.clone())),
                    )
                    .when(!say.text.is_empty(), |d| {
                        d.child(div().text_size(px(NOTE)).line_height(px(18.)).child(say.text.clone()))
                    }),
            )
        });
        let draft = thread.says.first().is_some_and(|s| s.text.is_empty());
        let hint = if draft { "Say what it's about" } else { "Reply" };
        let focused = self.inputs["reply"].focus.is_focused(window);
        let reply = on.then(|| {
            field(30.)
                .px(px(10.))
                .text_size(px(NOTE))
                .when(focused, |d| d.border_color(rgb(ACCENT)))
                .child(self.input("reply", hint, window, cx))
        });
        card()
            .id(("thread", i))
            .flex_none()
            .p(px(12.))
            .gap(px(10.))
            .cursor_pointer()
            .when(on, |d| d.bg(rgb(SUB)).border_color(rgb(LINE2)))
            .when(!thread.on.is_empty(), |d| d.child(text(SMALL, MUTE, format!("On “{}”", thread.on))))
            .children(says.collect::<Vec<_>>())
            .children(reply)
            .on_mouse_down(MouseButton::Right, self.menu_on_click(MenuKind::Thread(i), cx))
            .on_click(Self::on(cx, move |this| {
                if this.thread != i {
                    this.thread = i;
                    this.changing = None;
                    this.inputs.get_mut("reply").expect("a field").text.clear();
                }
            }))
    }
}
