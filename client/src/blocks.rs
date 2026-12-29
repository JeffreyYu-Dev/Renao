//! Writing: lines of text with a caret, and the blocks that pages and
//! documents are made of.

use std::{cell::RefCell, ops::Range, rc::Rc};

use gpui::{
    AnyElement, App, Context, Div, FontWeight, HighlightStyle, KeyDownEvent, MouseButton, MouseDownEvent, Pixels,
    Point, SharedString, Stateful, StrikethroughStyle, StyledText, TextLayout, UnderlineStyle, Window, anchored, canvas,
    combine_highlights, deferred, div, point, prelude::*, px, size,
};

use crate::{
    Renao,
    data::{Block, BlockKind, Sheet},
    menus::{Edit, command},
    people::{name_flag, person_color},
    ui::*,
};

/// A line of text that can be written in.
#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Line {
    Title,
    Block(usize),
    /// What a toggle hides.
    Inside(usize),
    /// A cell of a table: the block, the row and the column.
    Cell(usize, usize, usize),
}

/// Where the user is writing.
#[derive(Clone, Debug, PartialEq)]
pub struct Writing {
    pub sheet: Sheet,
    pub line: Line,
    /// Bytes from the start of the line.
    pub at: usize,
    /// The highlighted row of the menu that "/" opens.
    pick: usize,
    /// The menu was closed, so the slash is only a slash.
    shut: bool,
}

/// What undo in the text goes back to.
pub struct Before {
    writing: Writing,
    title: SharedString,
    blocks: Vec<Block>,
}

const UNDOS: usize = 200;

/// The layout of the line with the caret, and where the caret is.
pub type Caret = Rc<RefCell<Option<(TextLayout, Point<Pixels>)>>>;

/// How a line of text looks.
#[derive(Clone, Copy)]
pub struct Hand {
    pub size: f32,
    pub height: f32,
    pub ink: Color,
    pub mute: Color,
    pub weight: FontWeight,
    pub done: bool,
}

/// What "/" offers: the block, its icon and name, and what to type for it.
pub const KINDS: [(BlockKind, &str, &str, &str); 11] = [
    (BlockKind::Text, "text", "Text", ""),
    (BlockKind::Heading, "heading-1", "Heading 1", "#"),
    (BlockKind::Subheading, "heading-2", "Heading 2", "##"),
    (BlockKind::Bullets, "list", "Bulleted list", "-"),
    (BlockKind::Todo, "list-checks", "To-do list", "[]"),
    (BlockKind::Toggle, "chevron-right", "Toggle list", ">"),
    (BlockKind::Table, "table", "Table", ""),
    (BlockKind::Quote, "quote", "Quote", "\""),
    (BlockKind::Callout, "lightbulb", "Callout", ""),
    (BlockKind::File, "file", "File", "Stays in sync"),
    (BlockKind::Photos, "image", "Photos", ""),
];

/// Whether a block is one line of text.
pub fn is_text(kind: BlockKind) -> bool {
    !matches!(kind, BlockKind::Table | BlockKind::File | BlockKind::Photos)
}

/// A block on its way to another place on the page.
#[derive(Clone)]
pub struct DraggedBlock {
    pub sheet: Sheet,
    pub at: usize,
    pub label: SharedString,
}

/// Text that hangs on the pointer while something is dragged.
pub struct Held {
    label: SharedString,
    grabbed: Point<Pixels>,
}

impl Held {
    pub fn new(label: SharedString, grabbed: Point<Pixels>, cx: &mut App) -> gpui::Entity<Self> {
        cx.new(|_| Self { label, grabbed })
    }
}

impl Render for Held {
    fn render(&mut self, _: &mut Window, _: &mut Context<Self>) -> impl IntoElement {
        div().pl(self.grabbed.x + px(12.)).pt(self.grabbed.y + px(14.)).child(
            row()
                .h(px(32.))
                .max_w(px(260.))
                .px(px(10.))
                .rounded(px(8.))
                .border_1()
                .border_color(rgb(ACCENT))
                .bg(rgb(HOVER))
                .shadow(shadow(8., 24., 0.35))
                .font_family("Inter")
                .child(name(self.label.clone())),
        )
    }
}

const MONTHS: [&str; 12] = [
    "January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November",
    "December",
];

/// The day and month of "8 January".
pub fn day_and_month(date: &str) -> Option<(u32, usize)> {
    let (day, month) = date.split_once(' ')?;
    let day = day.parse().ok().filter(|d| (1..=31).contains(d))?;
    MONTHS.iter().position(|m| month == *m).map(|m| (day, m))
}

pub fn month_name(month: usize) -> &'static str {
    MONTHS[month % 12]
}

impl Renao {
    // ---- The text itself ----

    pub fn blocks(&self, sheet: &Sheet) -> &[Block] {
        match sheet {
            Sheet::Note(id) => self.data.notes.iter().find(|n| n.id == *id).map_or(&[], |n| &n.blocks),
            Sheet::File(file) => self.data.papers.iter().find(|p| p.file == *file).map_or(&[], |p| &p.blocks),
        }
    }

    pub fn blocks_mut(&mut self, sheet: &Sheet) -> Option<&mut Vec<Block>> {
        match sheet {
            Sheet::Note(id) => self.data.notes.iter_mut().find(|n| n.id == *id).map(|n| &mut n.blocks),
            Sheet::File(file) => self.data.papers.iter_mut().find(|p| p.file == *file).map(|p| &mut p.blocks),
        }
    }

    fn title_mut(&mut self, sheet: &Sheet) -> Option<&mut SharedString> {
        match sheet {
            Sheet::Note(id) => self.data.notes.iter_mut().find(|n| n.id == *id).map(|n| &mut n.title),
            Sheet::File(file) => self.data.papers.iter_mut().find(|p| p.file == *file).map(|p| &mut p.title),
        }
    }

    fn line_mut(&mut self, sheet: &Sheet, line: Line) -> Option<&mut SharedString> {
        match line {
            Line::Title => self.title_mut(sheet),
            Line::Block(i) => self.blocks_mut(sheet)?.get_mut(i).filter(|b| is_text(b.kind)).map(|b| &mut b.text),
            Line::Inside(i) => self.blocks_mut(sheet)?.get_mut(i).map(|b| &mut b.inside),
            Line::Cell(i, r, c) => self.blocks_mut(sheet)?.get_mut(i)?.rows.get_mut(r)?.get_mut(c),
        }
    }

    fn line_text(&mut self, sheet: &Sheet, line: Line) -> SharedString {
        self.line_mut(sheet, line).cloned().unwrap_or_default()
    }

    /// Every line of a page from top to bottom, for the arrow keys.
    fn lines(&self, sheet: &Sheet) -> Vec<Line> {
        let mut lines = vec![Line::Title];
        for (i, block) in self.blocks(sheet).iter().enumerate() {
            match block.kind {
                BlockKind::Table => {
                    let cells = block.rows.iter().enumerate().flat_map(|(r, row)| (0..row.len()).map(move |c| Line::Cell(i, r, c)));
                    lines.extend(cells);
                }
                BlockKind::Toggle if block.on => lines.extend([Line::Block(i), Line::Inside(i)]),
                kind if is_text(kind) => lines.push(Line::Block(i)),
                _ => {}
            }
        }
        lines
    }

    pub fn write_at(&mut self, sheet: Sheet, line: Line, at: usize) {
        // A closed "/" menu stays closed until the caret goes to another line.
        let shut = self.writing.as_ref().is_some_and(|w| w.shut && w.sheet == sheet && w.line == line);
        self.writing = Some(Writing { sheet, line, at, pick: 0, shut });
        self.focus_next = Some("write");
    }

    /// Puts the caret at the end of a line.
    pub fn write_after(&mut self, sheet: Sheet, line: Line) {
        let at = self.line_text(&sheet, line).len();
        self.write_at(sheet, line, at);
    }

    /// Escape closes the "/" menu first, then lets go of the text.
    pub fn stop_writing(&mut self) -> bool {
        if self.slash().is_some() {
            if let Some(writing) = &mut self.writing {
                writing.shut = true;
            }
            return true;
        }
        self.writing.take().is_some()
    }

    /// Remembers the page as it is now, before a change.
    fn remember(&mut self) {
        let Some(writing) = self.writing.clone() else { return };
        let title = self.title_mut(&writing.sheet).cloned().unwrap_or_default();
        let blocks = self.blocks(&writing.sheet).to_vec();
        if self.undos.len() == UNDOS {
            self.undos.remove(0);
        }
        self.undos.push(Before { writing, title, blocks });
    }

    fn unwrite(&mut self) {
        let Some(before) = self.undos.pop() else { return };
        let sheet = before.writing.sheet.clone();
        if let Some(title) = self.title_mut(&sheet) {
            *title = before.title;
        }
        if let Some(blocks) = self.blocks_mut(&sheet) {
            *blocks = before.blocks;
        }
        self.writing = Some(before.writing);
    }

    /// The page was just changed by the user.
    pub fn touch(&mut self, sheet: &Sheet) {
        match sheet {
            Sheet::Note(id) => {
                if let Some(note) = self.data.notes.iter_mut().find(|n| n.id == *id) {
                    note.edited = "just now".into();
                }
            }
            Sheet::File(file) => {
                let place = self.holder(file).map(|folder| self.trail(&folder));
                if let (Some(paper), Some(place)) = (self.data.papers.iter_mut().find(|p| p.file == *file), place) {
                    paper.about = format!("{place}, saved just now").into();
                }
            }
        }
    }

    /// Replaces part of the line with the caret, and puts the caret after it.
    fn put_text(&mut self, range: Range<usize>, words: &str) {
        let Some(Writing { sheet, line, .. }) = self.writing.clone() else { return };
        let by = (matches!(sheet, Sheet::File(_)) && self.picked("mode", "Editing") == "Suggesting").then(|| self.data.user.clone());
        let Some(text) = self.line_mut(&sheet, line) else { return };
        let mut new = text.to_string();
        new.replace_range(range.clone(), words);
        *text = new.into();
        if let (Some(by), Line::Block(i)) = (by, line)
            && let Some(block) = self.blocks_mut(&sheet).and_then(|b| b.get_mut(i))
        {
            block.by = Some(by);
        }
        if let Some(writing) = &mut self.writing {
            writing.at = range.start + words.len();
            writing.pick = 0;
            // A new slash is a new question.
            writing.shut &= words != "/";
        }
        self.touch(&sheet);
    }

    // ---- Blocks ----

    /// Changes what a block is. Its text stays.
    pub fn turn_into(&mut self, sheet: &Sheet, i: usize, kind: BlockKind) {
        let Some(block) = self.blocks_mut(sheet).and_then(|b| b.get_mut(i)) else { return };
        let fresh = Block::new(kind, block.text.clone());
        *block = Block { by: block.by.clone(), writer: block.writer.clone(), on: kind == BlockKind::Toggle, ..fresh };
        self.touch(sheet);
    }

    pub fn move_block(&mut self, sheet: &Sheet, from: usize, to: usize) {
        self.writing = None;
        let Some(blocks) = self.blocks_mut(sheet) else { return };
        if from < blocks.len() && from != to {
            let block = blocks.remove(from);
            let to = if from < to { to - 1 } else { to };
            blocks.insert(to.min(blocks.len()), block);
            self.touch(sheet);
        }
    }

    /// Adds an empty line below a block, ready to choose what it is.
    pub fn add_below(&mut self, sheet: &Sheet, i: usize) {
        let Some(blocks) = self.blocks_mut(sheet) else { return };
        let empty = blocks.get(i).is_some_and(|b| b.kind == BlockKind::Text && b.text.is_empty());
        let at = if empty { i } else { (i + 1).min(blocks.len()) };
        if empty {
            blocks[at].text = "/".into();
        } else {
            blocks.insert(at, Block::new(BlockKind::Text, "/"));
        }
        self.write_at(sheet.clone(), Line::Block(at), 1);
    }

    fn enter(&mut self, sheet: &Sheet, line: Line, at: usize) {
        let text = self.line_text(sheet, line);
        let (before, after) = (text[..at].to_string(), text[at..].to_string());
        let Some(blocks) = self.blocks_mut(sheet) else { return };
        let next = match line {
            Line::Title => {
                // A new page already has an empty line to go on in.
                let empty = blocks.first().is_some_and(|b| b.kind == BlockKind::Text && b.text.is_empty());
                if !empty || !after.is_empty() {
                    blocks.insert(0, Block::new(BlockKind::Text, after));
                }
                if let Some(title) = self.title_mut(sheet) {
                    *title = before.into();
                }
                Line::Block(0)
            }
            Line::Block(i) => {
                let kind = blocks[i].kind;
                let list = matches!(kind, BlockKind::Bullets | BlockKind::Todo);
                if text.is_empty() && kind != BlockKind::Text {
                    // Return on an empty item ends the list.
                    self.turn_into(sheet, i, BlockKind::Text);
                    return;
                }
                blocks[i].text = before.into();
                // Whoever was writing at the end goes on in the new line.
                let writer = blocks[i].writer.take_if(|_| !after.is_empty());
                let new = Block { writer, ..Block::new(if list { kind } else { BlockKind::Text }, after) };
                blocks.insert(i + 1, new);
                Line::Block(i + 1)
            }
            Line::Inside(i) => {
                blocks.insert(i + 1, Block::new(BlockKind::Text, after));
                blocks[i].inside = before.into();
                Line::Block(i + 1)
            }
            Line::Cell(i, r, c) => {
                if r + 1 == blocks[i].rows.len() {
                    let wide = blocks[i].rows[r].len();
                    blocks[i].rows.push(vec![SharedString::default(); wide]);
                }
                Line::Cell(i, r + 1, c)
            }
        };
        let at = if matches!(next, Line::Cell(..)) { self.line_text(sheet, next).len() } else { 0 };
        self.write_at(sheet.clone(), next, at);
        self.touch(sheet);
    }

    /// Backspace at the start of a line: the block turns into text first, and
    /// then joins the one above.
    fn join_above(&mut self, sheet: &Sheet, line: Line) {
        let Line::Block(i) = line else { return };
        let Some(blocks) = self.blocks_mut(sheet) else { return };
        if blocks[i].kind != BlockKind::Text {
            self.turn_into(sheet, i, BlockKind::Text);
            return;
        }
        if i == 0 {
            if blocks[0].text.is_empty() {
                blocks.remove(0);
            }
            self.write_after(sheet.clone(), Line::Title);
            return;
        }
        if is_text(blocks[i - 1].kind) {
            let block = blocks.remove(i);
            let above = &mut blocks[i - 1];
            let at = above.text.len();
            above.text = format!("{}{}", above.text, block.text).into();
            above.writer = above.writer.take().or(block.writer);
            self.write_at(sheet.clone(), Line::Block(i - 1), at);
        } else if blocks[i].text.is_empty() {
            blocks.remove(i);
            self.writing = None;
        } else {
            blocks.remove(i - 1);
            self.write_at(sheet.clone(), Line::Block(i - 1), 0);
        }
        self.touch(sheet);
    }

    // ---- The "/" menu ----

    /// The words after "/", while its menu is open.
    fn slash(&self) -> Option<(Sheet, usize, String)> {
        let writing = self.writing.as_ref().filter(|w| !w.shut)?;
        let Line::Block(i) = writing.line else { return None };
        let block = self.blocks(&writing.sheet).get(i)?;
        let words = block.text.strip_prefix('/').filter(|_| block.kind == BlockKind::Text)?;
        let words = words.to_lowercase();
        (!offered(&words).is_empty()).then(|| (writing.sheet.clone(), i, words))
    }

    fn pick_block(&mut self, sheet: &Sheet, i: usize, kind: BlockKind) {
        self.remember();
        if let Some(block) = self.blocks_mut(sheet).and_then(|b| b.get_mut(i)) {
            block.text = SharedString::default();
        }
        self.turn_into(sheet, i, kind);
        match kind {
            BlockKind::Table => self.write_at(sheet.clone(), Line::Cell(i, 0, 0), 0),
            BlockKind::File | BlockKind::Photos => {
                self.writing = None;
                let at = self.caret.borrow().as_ref().map(|(_, at)| *at).unwrap_or_default();
                let kind = crate::menus::MenuKind::Choose(sheet.clone(), i);
                self.open_menu_at(kind, at.x.into(), f32::from(at.y) + 28.);
            }
            _ => self.write_at(sheet.clone(), Line::Block(i), 0),
        }
    }

    fn slash_menu(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let (sheet, i, words) = self.slash()?;
        let pick = self.writing.as_ref()?.pick;
        let label = |label: &'static str| {
            row().h(px(28.)).px(px(8.)).child(text(SMALL, MUTE, label).font_weight(FontWeight::MEDIUM))
        };
        let mut rows: Vec<AnyElement> = Vec::new();
        let kinds = offered(&words);
        for (n, &&(kind, icon_name, title, keys)) in kinds.iter().enumerate() {
            let library = matches!(kind, BlockKind::File | BlockKind::Photos);
            let first = n == 0 || library && !matches!(kinds[n - 1].0, BlockKind::File | BlockKind::Photos);
            if first {
                rows.push(label(if library { "From your libraries" } else { "Basic blocks" }).into_any_element());
            }
            let sheet = sheet.clone();
            rows.push(
                row()
                    .id(SharedString::from(format!("add {title}")))
                    .h(px(28.))
                    .px(px(8.))
                    .gap(px(10.))
                    .rounded(px(6.))
                    .cursor_pointer()
                    .when(n == pick, |d| d.bg(rgb(SEGMENT)))
                    .hover(|s| s.bg(rgb(SEGMENT)))
                    .child(icon(icon_name, 16., MUTE))
                    .child(div().flex_1().child(title))
                    .when(!keys.is_empty(), |d| d.child(text(SMALL, MUTE, keys)))
                    .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
                    .on_click(Self::on(cx, move |this| this.pick_block(&sheet, i, kind)))
                    .into_any_element(),
            );
        }
        let close = row()
            .id("close-slash")
            .h(px(28.))
            .px(px(8.))
            .rounded(px(6.))
            .cursor_pointer()
            .hover(|s| s.bg(rgb(SEGMENT)))
            .child(text(BODY, MUTE, "Close menu").flex_1())
            .child(text(SMALL, MUTE, "esc"))
            .on_mouse_down(MouseButton::Left, |_, _, cx| cx.stop_propagation())
            .on_click(Self::on(cx, |this| {
                this.stop_writing();
            }));
        let list = col()
            .occlude()
            .w(px(300.))
            .p(px(5.))
            .rounded(px(9.))
            .border_1()
            .border_color(rgb(LINE2))
            .bg(rgb(HOVER))
            .shadow(shadow(8., 24., 0.35))
            .text_size(px(BODY))
            .line_height(gpui::relative(1.4))
            .text_color(rgb(INK))
            .font_weight(FontWeight::NORMAL)
            .children(rows)
            .child(div().h(px(1.)).my(px(4.)).bg(rgb(LINE2)))
            .child(close);
        // Below the line when there's room, and above it otherwise.
        let caret = self.caret.borrow().as_ref().map(|(_, at)| at.y);
        let tall = px(75. + 28. * (kinds.len() + 2) as f32);
        let up = caret.is_some_and(|y| y + px(28.) + tall > self.viewport.height && y > tall);
        let anchor = if up { gpui::Anchor::BottomLeft } else { gpui::Anchor::TopLeft };
        let holder = div().absolute().left_0().map(|d| if up { d.top(px(-4.)) } else { d.top(px(28.)) });
        let menu = anchored().anchor(anchor).snap_to_window_with_margin(px(8.)).child(list);
        Some(holder.child(deferred(menu).with_priority(2)).into_any_element())
    }

    // ---- Keys ----

    pub fn write_key(&mut self, e: &KeyDownEvent, cx: &mut Context<Self>) -> bool {
        let Some(Writing { sheet, line, at, pick, .. }) = self.writing.clone() else { return false };
        let key = &e.keystroke;
        let held = command(&key.modifiers);
        let text = self.line_text(&sheet, line);
        let at = at.min(text.len());
        let kinds = self.slash().map(|(.., words)| offered(&words));
        match key.key.as_str() {
            "z" if held => self.unwrite(),
            "v" if held => {
                let pasted = cx.read_from_clipboard().and_then(|c| c.text()).unwrap_or_default();
                self.remember();
                for (i, part) in pasted.lines().enumerate() {
                    if i > 0
                        && let Some(Writing { sheet, line, at, .. }) = self.writing.clone()
                    {
                        self.enter(&sheet, line, at);
                    }
                    let at = self.writing.as_ref().map_or(0, |w| w.at);
                    self.put_text(at..at, part);
                }
            }
            "enter" | "tab" if kinds.is_some() => {
                let kinds = kinds.unwrap_or_default();
                if let Line::Block(i) = line {
                    self.pick_block(&sheet, i, kinds[pick.min(kinds.len() - 1)].0);
                }
            }
            "up" | "down" if kinds.is_some() => {
                let count = kinds.map_or(1, |k| k.len());
                if let Some(writing) = &mut self.writing {
                    writing.pick = (pick + if key.key == "down" { 1 } else { count - 1 }) % count;
                }
            }
            "enter" if key.modifiers.shift => {
                self.remember();
                self.put_text(at..at, "\n");
            }
            "enter" if held => return false,
            "enter" => {
                self.remember();
                self.enter(&sheet, line, at);
            }
            "tab" => {
                let lines = self.lines(&sheet);
                let next = lines.iter().position(|l| *l == line).and_then(|i| lines.get(i + 1)).copied();
                if let Some(next) = next.filter(|_| matches!(line, Line::Cell(..))) {
                    self.write_after(sheet, next);
                }
            }
            "backspace" if held => {
                self.remember();
                self.put_text(0..at, "");
            }
            "backspace" if at == 0 => {
                self.remember();
                self.join_above(&sheet, line);
            }
            "backspace" => {
                self.remember();
                let start = if key.modifiers.alt { word_start(&text, at) } else { before(&text, at) };
                self.put_text(start..at, "");
            }
            "delete" if at < text.len() => {
                self.remember();
                self.put_text(at..after(&text, at), "");
            }
            "home" => self.write_at(sheet, line, 0),
            "end" => self.write_at(sheet, line, text.len()),
            "left" if held => self.write_at(sheet, line, 0),
            "right" if held => self.write_at(sheet, line, text.len()),
            "left" if at > 0 => {
                let to = if key.modifiers.alt { word_start(&text, at) } else { before(&text, at) };
                self.write_at(sheet, line, to);
            }
            "right" if at < text.len() => {
                let to = if key.modifiers.alt { word_end(&text, at) } else { after(&text, at) };
                self.write_at(sheet, line, to);
            }
            "left" | "right" | "up" | "down" => self.leave_line(sheet, line, at, &key.key),
            _ if held || key.modifiers.control => return false,
            _ => {
                let Some(typed) = key.key_char.as_ref().filter(|c| !c.chars().any(char::is_control)) else {
                    return false;
                };
                self.remember();
                if typed == " "
                    && let Line::Block(i) = line
                    && self.blocks(&sheet)[i].kind == BlockKind::Text
                    && let Some(&(kind, ..)) = KINDS.iter().find(|(kind, _, _, keys)| {
                        *keys == &text[..at] && !keys.is_empty() && *kind != BlockKind::File
                    })
                {
                    // "# " starts a heading, "- " a list, and so on.
                    self.put_text(0..at, "");
                    self.turn_into(&sheet, i, kind);
                    self.write_at(sheet, line, 0);
                } else {
                    self.put_text(at..at, typed);
                }
            }
        }
        true
    }

    /// Moves the caret to the line above or below, on the page or in the same
    /// paragraph.
    fn leave_line(&mut self, sheet: Sheet, line: Line, at: usize, key: &str) {
        let drawn = self.caret.borrow().clone();
        if let Some((layout, caret)) = drawn.filter(|_| matches!(key, "up" | "down")) {
            let step = layout.line_height();
            let y = caret.y + if key == "up" { -step } else { step } + step / 2.;
            let bounds = layout.bounds();
            if y > bounds.top() && y < bounds.bottom() {
                let to = layout.index_for_position(point(caret.x, y)).unwrap_or_else(|near| near);
                self.write_at(sheet, line, to);
                return;
            }
        }
        let lines = self.lines(&sheet);
        let Some(i) = lines.iter().position(|l| *l == line) else { return };
        let (to, end) = match key {
            "left" => (i.checked_sub(1), true),
            "up" => (i.checked_sub(1), false),
            _ => (Some(i + 1), false),
        };
        let Some(&to) = to.and_then(|to| lines.get(to)) else { return };
        let text = self.line_text(&sheet, to);
        let at = match key {
            _ if end => text.len(),
            "right" => 0,
            // About as far along as before.
            _ => (0..=at.min(text.len())).rev().find(|&n| text.is_char_boundary(n)).unwrap_or(0),
        };
        self.write_at(sheet, to, at);
    }

    // ---- Drawing a line ----

    /// The parts of a text that name someone or a date.
    fn mentions(&self, text: &str) -> Vec<Range<usize>> {
        let ends = |start: usize| {
            let rest = &text[start + 1..];
            let person = self.data.people.iter().map(|p| p.first()).find(|name| rest.starts_with(name));
            let date = || {
                let second = rest.match_indices(' ').nth(1).map_or(rest.len(), |(i, _)| i);
                let date = rest[..second].trim_end_matches(['.', ',', ':']);
                day_and_month(date).map(|_| date)
            };
            person.or_else(date).map(|words| start..start + 1 + words.len())
        };
        text.match_indices('@').filter_map(|(start, _)| ends(start)).collect()
    }

    /// The comments on a line, as their numbers and the words they're about.
    fn comments_on(&self, sheet: &Sheet, line: Line, text: &str) -> Vec<(usize, Range<usize>)> {
        let Line::Block(i) = line else { return Vec::new() };
        let blocks = self.blocks(sheet);
        let threads = self.threads(sheet).iter().enumerate().filter(|(_, t)| !t.on.is_empty());
        let found = threads.filter(|(_, t)| blocks.iter().position(|b| b.text.contains(t.on.as_ref())) == Some(i));
        found.filter_map(|(n, t)| text.find(t.on.as_ref()).map(|at| (n, at..at + t.on.len()))).collect()
    }

    /// One line of text, with the caret of whoever is writing in it.
    pub fn line(
        &self,
        sheet: &Sheet,
        line: Line,
        hint: &'static str,
        hand: Hand,
        window: &Window,
        cx: &mut Context<Self>,
    ) -> Stateful<Div> {
        let block = match line {
            Line::Block(i) => self.blocks(sheet).get(i),
            _ => None,
        };
        let content: SharedString = match line {
            Line::Title => match sheet {
                Sheet::Note(id) => self.data.notes.iter().find(|n| n.id == *id).map(|n| n.title.clone()),
                Sheet::File(file) => self.data.papers.iter().find(|p| p.file == *file).map(|p| p.title.clone()),
            },
            Line::Block(_) => block.map(|b| b.text.clone()),
            Line::Inside(i) => self.blocks(sheet).get(i).map(|b| b.inside.clone()),
            Line::Cell(i, r, c) => self.blocks(sheet).get(i).and_then(|b| b.rows.get(r)?.get(c)).cloned(),
        }
        .unwrap_or_default();
        let here = self.writing.as_ref().filter(|w| w.sheet == *sheet && w.line == line);
        let focused = self.inputs["write"].focus.is_focused(window);
        let caret = here.filter(|_| focused).map(|w| w.at.min(content.len()));

        let comments = self.comments_on(sheet, line, &content);
        let mention = HighlightStyle { color: Some(rgb(hand.mute).into()), ..Default::default() };
        let mentions = self.mentions(&content).into_iter().map(|range| (range, mention));
        let marks = comments.iter().map(|(n, range)| {
            let strength = if *n == self.thread { 0.45 } else { 0.28 };
            let color = alpha(0xd9853b, strength);
            (range.clone(), HighlightStyle { background_color: Some(color.into()), ..Default::default() })
        });
        let whole = HighlightStyle {
            strikethrough: hand.done.then(|| StrikethroughStyle { thickness: px(1.), color: None }),
            underline: block.is_some_and(|b| b.underline).then(|| UnderlineStyle {
                thickness: px(1.),
                color: None,
                wavy: false,
            }),
            ..Default::default()
        };
        let whole = (0..content.len(), whole);
        let highlights = combine_highlights(std::iter::once(whole).chain(mentions), marks);
        let text = StyledText::new(content.clone()).with_highlights(highlights);
        let layout = text.layout().clone();

        let writer = block.and_then(|b| b.writer.as_ref()).map(|id| self.person(id));
        let writer = writer.filter(|p| self.is_here(p) && p.id != self.data.user);
        let writer = writer.map(|p| (person_color(&p.tone).0, name_flag(p).into_any_element()));
        let yours = if matches!(sheet, Sheet::File(_)) { Color::from(0x2f6be0) } else { ACCENT };
        let (drawn, slot) = (layout.clone(), self.caret.clone());
        let end = content.len();
        let carets = canvas(
            move |_, window, cx| {
                let writer = writer.and_then(|(color, mut flag)| {
                    let at = drawn.position_for_index(end)?;
                    let room = size(gpui::AvailableSpace::MaxContent, gpui::AvailableSpace::MaxContent);
                    flag.prepaint_as_root(at - point(px(0.), px(16.)), room, window, cx);
                    Some((at, color, flag))
                });
                let you = caret.and_then(|at| drawn.position_for_index(at));
                if let Some(at) = you {
                    *slot.borrow_mut() = Some((drawn.clone(), at));
                }
                (writer, you, drawn.line_height())
            },
            move |_, (writer, you, tall), window, cx| {
                let mut stroke = |at: Point<Pixels>, color: Color| {
                    let bounds = gpui::Bounds::new(at + point(px(-0.5), px(2.)), size(px(2.), tall - px(4.)));
                    window.paint_quad(gpui::fill(bounds, rgb(color)));
                };
                if let Some(at) = you {
                    stroke(at, yours);
                }
                if let Some((at, color, mut flag)) = writer {
                    stroke(at, color.into());
                    flag.paint(window, cx);
                }
            },
        );
        let blank = content.is_empty() && !hint.is_empty();
        let click = sheet.clone();
        div()
            .id(SharedString::from(format!("{sheet:?} {line:?}")))
            .relative()
            .flex_1()
            .min_w_0()
            .min_h(px(hand.height))
            .text_size(px(hand.size))
            .line_height(px(hand.height))
            .font_weight(if block.is_some_and(|b| b.bold) { FontWeight::SEMIBOLD } else { hand.weight })
            .when(block.is_some_and(|b| b.italic), |d| d.italic())
            .text_color(rgb(if hand.done { hand.mute } else { hand.ink }))
            .cursor_text()
            .when(blank, |d| d.child(div().absolute().top_0().left_0().text_color(alpha(hand.mute, 0.6)).child(hint)))
            .child(text)
            .child(carets.absolute().inset_0())
            .children(here.and_then(|_| self.slash_menu(cx)))
            .on_mouse_down(MouseButton::Left, cx.listener(move |this, e: &MouseDownEvent, _, cx| {
                cx.stop_propagation();
                let at = layout.index_for_position(e.position).unwrap_or_else(|near| near).min(end);
                if let Some((n, _)) = comments.iter().find(|(_, range)| range.contains(&at)) {
                    this.thread = *n;
                }
                (this.menu, this.open_menu) = (None, None);
                this.write_at(click.clone(), line, at);
                cx.notify();
            }))
    }

    /// Takes the keys for the text inside.
    pub fn writable(&self, page: Div, cx: &mut Context<Self>) -> Div {
        page.track_focus(&self.inputs["write"].focus)
            .on_action(cx.listener(|this, _: &crate::ToggleSidebar, _, cx| {
                match this.writing.clone() {
                    Some(Writing { sheet, line: Line::Block(i), .. }) => this.style(&sheet, i, "bold"),
                    _ => this.toggle_sidebar(),
                }
                cx.notify();
            }))
            .on_key_down(cx.listener(|this, e: &KeyDownEvent, _, cx| {
                let held = command(&e.keystroke.modifiers);
                let style = match (held, e.keystroke.key.as_str()) {
                    (true, "i") => Some("italic"),
                    (true, "u") => Some("underline"),
                    _ => None,
                };
                let used = match (style, this.writing.clone()) {
                    (Some(style), Some(Writing { sheet, line: Line::Block(i), .. })) => {
                        this.style(&sheet, i, style);
                        true
                    }
                    _ => this.write_key(e, cx),
                };
                if used {
                    cx.stop_propagation();
                    cx.notify();
                }
            }))
    }

    /// Turns bold, italic or underline on or off for a whole block.
    pub fn style(&mut self, sheet: &Sheet, i: usize, style: &str) {
        self.remember();
        if let Some(block) = self.blocks_mut(sheet).and_then(|b| b.get_mut(i)) {
            match style {
                "bold" => block.bold ^= true,
                "italic" => block.italic ^= true,
                _ => block.underline ^= true,
            }
            self.touch(sheet);
        }
    }

    /// Runs one of the commands from a block's menu.
    pub fn edit_block(&mut self, sheet: &Sheet, i: usize, edit: Edit, cx: &mut Context<Self>) {
        let Some(block) = self.blocks(sheet).get(i).cloned() else { return };
        match edit {
            Edit::Into(kind) => {
                self.turn_into(sheet, i, kind);
                self.write_after(sheet.clone(), Line::Block(i));
            }
            Edit::Page => {
                let Sheet::Note(parent) = sheet else { return };
                if let Some(blocks) = self.blocks_mut(sheet) {
                    blocks.remove(i);
                }
                let id = self.make_note(Some(parent), None, block.text);
                self.go(crate::Screen::Note(id));
            }
            Edit::Comment => self.comment_on(sheet, block.text),
            Edit::CopyLink => self.copy_text(format!("https://twofold.example/n/{i}"), "Link copied", cx),
            Edit::Duplicate => {
                if let Some(blocks) = self.blocks_mut(sheet) {
                    blocks.insert(i + 1, Block { writer: None, ..block });
                }
            }
            Edit::MoveTo(id) => {
                let title = self.note_title(&id);
                let undo = self.notes_snapshot();
                if let Some(blocks) = self.blocks_mut(sheet) {
                    blocks.remove(i);
                }
                if let Some(blocks) = self.blocks_mut(&Sheet::Note(id)) {
                    blocks.push(block);
                }
                self.writing = None;
                self.toast = Some(crate::Toast::new("folder-input", format!("Moved to {title}"), "").with_undo(undo));
            }
            Edit::Delete => {
                if let Some(blocks) = self.blocks_mut(sheet) {
                    blocks.remove(i);
                }
                self.writing = None;
            }
            Edit::Put(file) => {
                if let Some(block) = self.blocks_mut(sheet).and_then(|b| b.get_mut(i)) {
                    match block.names.iter().position(|n| *n == file) {
                        Some(at) => drop(block.names.remove(at)),
                        None if block.kind == BlockKind::File => block.names = vec![file],
                        None => block.names.push(file),
                    }
                }
            }
        }
        self.touch(sheet);
    }
}

/// What the "/" menu lists for these words. Quotes and callouts only come up by
/// name, which keeps the list short.
fn offered(words: &str) -> Vec<&'static (BlockKind, &'static str, &'static str, &'static str)> {
    let kinds = KINDS.iter().filter(|(kind, ..)| !words.is_empty() || !matches!(kind, BlockKind::Quote | BlockKind::Callout));
    kinds.filter(|(_, _, title, _)| title.to_lowercase().contains(words)).collect()
}

/// The start of the letter before `at`, and the end of the one after it.
fn before(text: &str, at: usize) -> usize {
    text[..at].char_indices().next_back().map_or(0, |(i, _)| i)
}

fn after(text: &str, at: usize) -> usize {
    text[at..].chars().next().map_or(at, |c| at + c.len_utf8())
}

fn word_start(text: &str, at: usize) -> usize {
    let words = text[..at].trim_end();
    words.rfind(char::is_whitespace).map_or(0, |i| after(words, i))
}

fn word_end(text: &str, at: usize) -> usize {
    let skipped = text.len() - text[at..].trim_start().len();
    text[skipped..].find(char::is_whitespace).map_or(text.len(), |i| skipped + i)
}
