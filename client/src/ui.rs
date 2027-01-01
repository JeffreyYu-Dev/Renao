//! Theme tokens and the stateless pieces every screen is built from.

use std::time::Duration;

use gpui::{
    Animation, AnimationElement, AnimationExt as _, AnyElement, Div, ElementId, FontWeight, HighlightStyle, PathBuilder, Rgba,
    SharedString, Stateful, StrikethroughStyle, StyledText, Svg, canvas, div, img, pattern_slash, point,
    prelude::*, px, rgba, svg,
};

use crate::data::{Branch, Person, Place};
pub use crate::theme::*;

// Type sizes: the page title, body text, secondary text and small details.
pub const TITLE: f32 = 16.;
pub const BODY: f32 = 13.;
pub const NOTE: f32 = 12.;
pub const SMALL: f32 = 11.;

/// Height of a table row and of its header.
pub const ROW: f32 = 44.;
pub const HEAD: f32 = 28.;

/// How long things take to appear.
pub const ENTER: Duration = Duration::from_millis(180);

pub fn row() -> Div {
    div().flex().items_center()
}

pub fn col() -> Div {
    div().flex().flex_col()
}

pub fn icon(name: &str, size: f32, color: Color) -> Svg {
    svg().path(format!("icons/{name}.svg")).size(px(size)).flex_none().text_color(rgb(color))
}

/// Single-line text. The root element sets body-size ink; this covers the rest.
pub fn text(size: f32, color: Color, content: impl Into<SharedString>) -> Div {
    div().text_size(px(size)).text_color(rgb(color)).truncate().child(content.into())
}

pub fn heading(content: impl Into<SharedString>) -> Div {
    text(BODY, INK, content).font_weight(FontWeight::SEMIBOLD)
}

pub fn name(content: impl Into<SharedString>) -> Div {
    text(BODY, INK, content).font_weight(FontWeight::MEDIUM)
}

/// A name above a muted detail line.
pub fn stack(title: impl Into<SharedString>, detail: impl Into<SharedString>) -> Div {
    col()
        .min_w_0()
        .child(name(title).line_height(px(18.)))
        .child(text(SMALL, MUTE, detail).line_height(px(16.)))
}

pub fn section(title: impl Into<SharedString>, gap: f32) -> Div {
    col().gap(px(gap)).child(heading(title))
}

pub fn card() -> Div {
    col().rounded(px(10.)).border_1().border_color(rgb(LINE)).bg(rgb(PANEL)).overflow_hidden()
}

/// A card row, with a line above every row but the first.
pub fn card_row(index: usize, height: f32) -> Div {
    row().h(px(height)).px_4().when(index > 0, |d| d.border_t_1().border_color(rgb(LINE)))
}

#[derive(Clone, Copy, PartialEq)]
pub enum Style {
    Ghost,
    Outline,
    Solid,
    /// Solid in the accent, for making something new on a page.
    Accent,
    /// Solid, for what can't be undone.
    Danger,
}

pub fn button(
    id: impl Into<ElementId>,
    icon_name: Option<&str>,
    label: impl Into<SharedString>,
    style: Style,
) -> Stateful<Div> {
    let label = label.into();
    let (bg, border, ink, hover) = match style {
        Style::Ghost => (rgba(0), rgba(0), INK, rgb(HOVER)),
        Style::Outline => (rgb(PANEL), rgb(LINE2), INK, rgb(HOVER)),
        Style::Solid => (rgb(INK), rgb(INK), BG, rgb(SOLID_HOVER)),
        Style::Accent => (rgb(ACCENT), rgb(ACCENT), 0xffffff.into(), alpha(ACCENT, 0.85)),
        Style::Danger => (rgb(RED), rgb(RED), BG, alpha(RED, 0.85)),
    };
    row()
        .id(id)
        .h(px(30.))
        .px(px(11.))
        .gap(px(6.))
        .flex_none()
        .justify_center()
        .rounded(px(7.))
        .border_1()
        .border_color(border)
        .bg(bg)
        .text_color(rgb(ink))
        .cursor_pointer()
        .hover(move |s| s.bg(hover))
        .when(icon_name.is_some() && style == Style::Outline, |d| {
            d.font_weight(FontWeight::MEDIUM)
        })
        .children(icon_name.map(|name| icon(name, 16., ink)))
        .when(!label.is_empty(), |d| d.child(label))
}

pub fn icon_button(id: impl Into<ElementId>, name: &str, color: Color) -> Stateful<Div> {
    row()
        .id(id)
        .size(px(28.))
        .flex_none()
        .justify_center()
        .rounded(px(6.))
        .cursor_pointer()
        .hover(|s| s.bg(rgb(HOVER)))
        .child(icon(name, 16., color))
}

pub fn star(id: impl Into<ElementId>, on: bool) -> Stateful<Div> {
    let (name, color) = if on { ("star-filled", ACCENT) } else { ("star", MUTE) };
    icon_button(id, name, color)
}

pub fn switch(id: impl Into<ElementId>, on: bool) -> Stateful<Div> {
    row()
        .id(id)
        .w(px(34.))
        .h(px(20.))
        .p(px(2.))
        .flex_none()
        .when(on, |d| d.justify_end())
        .rounded_full()
        .bg(rgb(if on { ACCENT } else { LINE2 }))
        .cursor_pointer()
        .child(div().size(px(16.)).rounded_full().bg(rgb(0xffffff)))
}

/// The box around a row of segments.
pub fn segment_box() -> Div {
    row().h(px(30.)).p(px(3.)).gap(px(2.)).flex_none().rounded(px(8.)).bg(rgb(HOVER))
}

/// One of a few views to switch between.
pub fn segment(id: impl Into<ElementId>, label: SharedString, count: Option<usize>, on: bool) -> Stateful<Div> {
    row()
        .id(id)
        .h_full()
        .px(px(10.))
        .gap(px(6.))
        .rounded(px(5.))
        .border_1()
        .border_color(if on { rgb(LINE2) } else { rgba(0) })
        .when(on, |d| d.bg(rgb(SEGMENT)))
        .cursor_pointer()
        .child(label)
        .children(count.map(|n| div().text_color(rgb(MUTE)).child(n.to_string())))
}

/// Diagonal lines for whatever isn't there: free space, days without work,
/// files that aren't on this computer.
pub fn hatch(color: Color) -> Div {
    div().when(patterned(), |d| d.bg(pattern_slash(rgb(color), 1.2 * scale(), 3. * scale())))
}

/// A bar filled with one part after another, as fractions of the whole. What's
/// left is hatched.
pub fn bar(height: f32, parts: &[(f32, Color)]) -> Div {
    let mut from = 0.;
    let parts = parts.iter().map(|&(part, color)| {
        let left = from;
        from += part;
        // Only the outer ends are round.
        let round = px(height / 2.);
        let part = part.max(0.);
        div()
            .absolute()
            .h_full()
            .left(gpui::relative(left))
            .w(gpui::relative(part))
            .when(left <= 0., |d| d.rounded_l(round))
            .when(from > 0.99, |d| d.rounded_r(round))
            .bg(rgb(color))
    });
    let parts: Vec<_> = parts.collect();
    div()
        .relative()
        .h(px(height))
        .rounded(px(height / 2.))
        .bg(rgb(HOVER))
        .overflow_hidden()
        .child(hatch(LINE2).absolute().inset_0().rounded(px(height / 2.)))
        .children(parts)
}

pub fn avatar(person: &Person) -> Div {
    avatar_of(person, 24.)
}

/// Someone's picture, or their initials without one.
pub fn avatar_of(person: &Person, size: f32) -> Div {
    if let Some(picture) = &person.picture {
        let picture = img(picture.clone()).size_full().rounded_full();
        return div().size(px(size)).flex_none().rounded_full().child(picture);
    }
    if let Some(photo) = &person.photo {
        let photo = img(format!("people/{photo}.png")).size_full().rounded_full();
        return div().size(px(size)).flex_none().rounded_full().child(photo);
    }
    let (bg, ink) = match (person.tone.as_ref(), current().is_light()) {
        ("green", false) => (0x1d3a2d, 0xa9dcc2),
        ("orange", false) => (0x402b18, 0xf0c08d),
        (_, false) => (0x2a3342, 0xb9cbea),
        ("green", true) => (0xd9f0e4, 0x17603f),
        ("orange", true) => (0xfbe5d0, 0x7a4300),
        (_, true) => (0xe1e5ec, 0x353c4a),
    };
    row()
        .size(px(size))
        .flex_none()
        .justify_center()
        .rounded_full()
        .bg(rgb(bg))
        .text_color(rgb(ink))
        .text_size(px((size * 0.42).max(7.)))
        .font_weight(FontWeight::SEMIBOLD)
        .child(person.initials())
}

pub fn file_icon(name: &str, folder: bool) -> &'static str {
    match name.rsplit_once('.').map(|(_, ext)| ext) {
        _ if folder => "folder",
        Some("jpg" | "jpeg" | "png" | "psd") => "file-image",
        Some("xlsx" | "csv") => "file-spreadsheet",
        _ => "file",
    }
}

pub fn tile(icon_name: &str, size: f32) -> Div {
    row()
        .size(px(size))
        .flex_none()
        .justify_center()
        .rounded(px(7.))
        .border_1()
        .border_color(rgb(LINE))
        .bg(rgb(SUB))
        .child(icon(icon_name, 16., MUTE))
}

pub fn status(icon_name: &str, color: Color, label: impl Into<SharedString>) -> Div {
    let ink = if color == ACCENT_INK { ACCENT_INK } else { MUTE };
    row().gap(px(6.)).child(icon(icon_name, 15., color)).child(text(NOTE, ink, label))
}

pub fn place_status(place: Place) -> Div {
    match place {
        Place { uploading: Some(p), .. } => {
            status("refresh-cw", ACCENT_INK, format!("Uploading {p}%"))
        }
        Place { local: true, cloud: true, .. } => status("circle-check", GREEN, "Synced"),
        Place { local: true, .. } => status("laptop", MUTE, "This computer only"),
        _ => status("cloud", MUTE, "Cloud only"),
    }
}

pub fn library_status(syncing: u32, local: bool) -> Div {
    match (syncing, local) {
        (0, true) => status("circle-check", GREEN, "Synced"),
        (0, false) => status("cloud", MUTE, "Cloud only"),
        (n, _) => status("refresh-cw", ACCENT_INK, format!("Syncing {n} files")),
    }
}

pub fn dot(color: Rgba) -> Div {
    div().size(px(6.)).flex_none().rounded_full().bg(color)
}

/// A small outlined pill.
pub fn tag(label: impl Into<SharedString>, color: Option<Rgba>) -> Div {
    row()
        .h(px(20.))
        .px(px(8.))
        .gap(px(6.))
        .flex_none()
        .rounded_full()
        .border_1()
        .border_color(rgb(LINE))
        .children(color.map(dot))
        .child(text(SMALL, INK, label).font_weight(FontWeight::MEDIUM))
}

/// A table row. The first cell fills the space the fixed `widths` leave.
pub fn table_row(widths: &[f32], height: f32, cells: Vec<AnyElement>) -> Div {
    let cells = cells.into_iter().enumerate().map(|(i, cell)| {
        let slot = row().h_full().px(px(10.)).min_w_0().child(cell);
        if i == 0 { slot.flex_1() } else { slot.w(px(widths[i - 1])).flex_none() }
    });
    row().h(px(height)).border_b_1().border_color(rgb(LINE)).children(cells)
}

pub fn table_head(widths: &[f32], titles: &[&'static str]) -> Div {
    let cell = |t: &&'static str| {
        text(SMALL, MUTE, *t).font_weight(FontWeight::MEDIUM).into_any_element()
    };
    table_row(widths, HEAD, titles.iter().map(cell).collect())
}

pub fn table(head: Option<Div>, rows: impl IntoIterator<Item = impl IntoElement>) -> Div {
    col().children(head).children(rows)
}

pub fn marked(content: &SharedString, mark: &str, color: Color, strike: bool) -> StyledText {
    // ASCII case folding keeps byte offsets valid in the original text.
    let at = content.to_ascii_lowercase().find(&mark.to_ascii_lowercase());
    let style = HighlightStyle {
        background_color: Some(rgb(color).into()),
        strikethrough: strike
            .then(|| StrikethroughStyle { thickness: px(1.), color: Some(rgb(RED).into()) }),
        ..Default::default()
    };
    let range = at.filter(|_| !mark.is_empty()).map(|at| (at..at + mark.len(), style));
    StyledText::new(content.clone()).with_highlights(range)
}

pub struct Node {
    pub height: f32,
    /// Vertical centre of the dot.
    pub at: f32,
    /// How far side branches are from the left.
    pub side: f32,
    pub first: bool,
    pub last: bool,
    pub branch: Vec<Branch>,
    pub color: Color,
    pub filled: bool,
}

/// One row of a timeline: the main line, any side branch, and this row's dot.
pub fn timeline(node: Node) -> Div {
    let Node { height, at, side, first, last, branch, color, filled } = node;
    let main = 10.;
    let on_side = branch.iter().any(|b| matches!(b, Branch::Commit | Branch::Tip | Branch::Root | Branch::Alone));
    let color = if on_side { ORANGE } else { color };
    let (top, bottom) = (if first { at } else { 0. }, if last { at } else { height });

    let curve = canvas(
        |_, _, _| (),
        move |bounds, _, window, _| {
            if branch.is_empty() {
                return;
            }
            let p = |x: f32, y: f32| bounds.origin + point(px(x), px(y));
            let bend = |path: &mut PathBuilder, x0: f32, y0: f32, x1: f32, y1: f32| {
                let mid = (y0 + y1) / 2.;
                path.cubic_bezier_to(p(x1, y1), p(x0, mid), p(x1, mid));
            };
            let mut path = PathBuilder::stroke(px(1.5));
            for branch in &branch {
                match branch {
                Branch::Start => {
                    path.move_to(p(main, at));
                    bend(&mut path, main, at, side, height);
                    path.line_to(p(side, height));
                }
                Branch::Through | Branch::Commit => {
                    path.move_to(p(side, 0.));
                    path.line_to(p(side, height));
                }
                Branch::End => {
                    path.move_to(p(side, 0.));
                    path.line_to(p(side, height / 2.));
                    bend(&mut path, side, height / 2., main, height);
                }
                Branch::Join => {
                    path.move_to(p(side, 0.));
                    bend(&mut path, side, 0., main, at);
                }
                Branch::Tip => {
                    path.move_to(p(side, at));
                    path.line_to(p(side, height));
                }
                Branch::Root => {
                    path.move_to(p(side, 0.));
                    path.line_to(p(side, at));
                }
                Branch::Alone => {}
                }
            }
            if let Ok(path) = path.build() {
                window.paint_path(path, rgb(ORANGE));
            }
        },
    );

    div()
        .relative()
        .w(px(side + 12.))
        .h(px(height))
        .flex_none()
        .child(
            div()
                .absolute()
                .left(px(main - 0.75))
                .top(px(top))
                .w(px(1.5))
                .h(px(bottom - top))
                .bg(rgb(LINE2)),
        )
        .child(curve.absolute().size_full())
        .child(
            div()
                .absolute()
                .left(px(if on_side { side } else { main } - 5.))
                .top(px(at - 5.))
                .size(px(10.))
                .rounded_full()
                .border_2()
                .border_color(rgb(color))
                .bg(rgb(if filled { color } else { PANEL })),
        )
}

pub fn dashed_line() -> Div {
    div().h(px(1.)).border_t_1().border_dashed().border_color(rgb(LINE2))
}

/// Plays `change` once when the element appears, from 0 to 1. The system's
/// reduced motion setting skips straight to the end.
pub fn enter<E: IntoElement + 'static>(
    element: E,
    id: &'static str,
    change: impl Fn(E, f32) -> E + 'static,
) -> AnimationElement<E> {
    let ease_out = |t: f32| 1. - (1. - t).powi(3);
    element.with_animation(id, Animation::new(ENTER).with_easing(ease_out), change)
}

pub fn page() -> Stateful<Div> {
    col().id("page").flex_1().min_h_0().overflow_y_scroll().px(px(24.)).py(px(20.)).gap(px(24.))
}

pub const fn gb(limit: u32) -> f32 {
    // The storage slider runs from 10 to 500 GB.
    (limit as f32 - 10.) / 490.
}

pub fn gb_at(fraction: f32) -> u32 {
    (10. + fraction.clamp(0., 1.) * 490.).round() as u32
}

/// What kind of file this is, by its name. Names the picture of its icon.
pub fn file_type(name: &str, folder: bool) -> &'static str {
    let extension = name.rsplit_once('.').map(|(_, ext)| ext.to_ascii_lowercase());
    match extension.as_deref() {
        _ if folder => "folder",
        Some("dwg" | "dwt" | "dxf") => "dwg",
        Some("skp") => "skp",
        Some("pdf") => "pdf",
        Some("docx" | "doc") => "docx",
        Some("xlsx" | "xls" | "csv") => "xlsx",
        Some("pptx" | "ppt") => "pptx",
        Some("psd") => "psd",
        Some("jpg" | "jpeg" | "png" | "heic") => "jpg",
        Some("mp4" | "mov") => "mp4",
        Some("zip") => "zip",
        _ => "file",
    }
}

/// A file's icon: 16, 28 or 56 across. Files that aren't here are dimmed.
pub fn type_icon(name: &str, folder: bool, here: bool, size: f32) -> gpui::Img {
    let (kind, height) = match size as u32 {
        ..=16 => ("small", 16.),
        ..=28 => ("medium", 28.),
        _ => ("large", 64.),
    };
    img(format!("types/{}-{kind}.svg", file_type(name, folder)))
        .w(px(size))
        .h(px(height))
        .flex_none()
        .when(!here, |d| d.opacity(0.55))
}

/// A key to press.
/// A box filled by a picture, cropped where it's too tall or too wide. It's a
/// flex box because the picture would keep its own height in a plain one.
pub fn filled(path: impl Into<SharedString>, round: impl FnOnce(gpui::Img) -> gpui::Img) -> Div {
    let path: SharedString = path.into();
    div().flex().min_w_0().overflow_hidden().child(round(gpui::img(path).size_full().min_w_0().object_fit(gpui::ObjectFit::Cover)))
}

pub fn key(label: &'static str) -> Div {
    row()
        .h(px(18.))
        .min_w(px(18.))
        .px(px(5.))
        .flex_none()
        .justify_center()
        .rounded(px(4.))
        .border_1()
        .border_color(rgb(LINE2))
        .bg(rgb(HOVER))
        .text_size(px(SMALL))
        .text_color(rgb(MUTE))
        .child(label)
}

/// A shadow under something that floats: this far down, this soft, this dark.
pub fn shadow(down: f32, blur: f32, strength: f32) -> Vec<gpui::BoxShadow> {
    vec![gpui::BoxShadow {
        color: rgba((strength * 255.) as u32).into(),
        offset: point(px(0.), px(down)),
        blur_radius: px(blur),
        spread_radius: px(0.),
        inset: false,
    }]
}
