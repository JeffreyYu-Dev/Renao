//! Colour themes. Screens name a `Color`, and `rgb` looks it up in the theme
//! that is being drawn.

use std::cell::Cell;

use gpui::{Rgba, SharedString};

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Color {
    Token(Token),
    Raw(u32),
}

impl From<u32> for Color {
    fn from(hex: u32) -> Self {
        Color::Raw(hex)
    }
}

/// The first fifteen are the Figma variables, in the order `Colors` keeps them.
/// The rest follow from those.
#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Token {
    Bg,
    Panel,
    Sub,
    Hover,
    Line,
    Line2,
    Ink,
    Mute,
    Accent,
    Tint,
    AccentInk,
    Ok,
    Warn,
    Bad,
    Off,
    Selected,
    Segment,
    Orange,
    Added,
    AddedMark,
    Removed,
    RemovedMark,
    SolidHover,
}

macro_rules! colors {
    ($($name:ident = $token:ident,)*) => {
        $(pub const $name: Color = Color::Token(Token::$token);)*
    };
}

colors! {
    BG = Bg,
    PANEL = Panel,
    SUB = Sub,
    HOVER = Hover,
    LINE = Line,
    LINE2 = Line2,
    INK = Ink,
    MUTE = Mute,
    ACCENT = Accent,
    TINT = Tint,
    ACCENT_INK = AccentInk,
    GREEN = Ok,
    WARN = Warn,
    ORANGE = Orange,
    RED = Bad,
    BAR = Off,
    SELECTED = Selected,
    SEGMENT = Segment,
    ADDED = Added,
    ADDED_MARK = AddedMark,
    REMOVED = Removed,
    REMOVED_MARK = RemovedMark,
    SOLID_HOVER = SolidHover,
}

#[derive(Clone, Copy, PartialEq, Debug)]
pub struct Colors(pub [u32; 15]);

impl Colors {
    pub fn get(&self, token: Token) -> u32 {
        use Token::*;
        let light = self.is_light();
        match token {
            Selected => mix(self.get(Hover), self.get(Line), 0.15),
            Segment if light => self.get(Panel),
            Segment => mix(self.get(Line), self.get(Line2), 0.45),
            Orange => if light { 0xb4571a } else { 0xd9853b },
            Added => mix(self.get(Panel), self.get(Ok), 0.125),
            AddedMark => mix(self.get(Panel), self.get(Ok), 0.43),
            Removed => mix(self.get(Panel), self.get(Bad), 0.13),
            RemovedMark => mix(self.get(Panel), self.get(Bad), 0.43),
            SolidHover if light => mix(self.get(Ink), self.get(Panel), 0.15),
            SolidHover => 0xffffff,
            base => self.0[base as usize],
        }
    }

    pub fn is_light(&self) -> bool {
        luminance(self.0[Token::Bg as usize]) > 0.4
    }

    /// The same theme with another accent, and its tints to match.
    pub fn with_accent(mut self, accent: u32) -> Self {
        let toward = if self.is_light() { 0x000000 } else { 0xffffff };
        self.0[Token::Accent as usize] = accent;
        self.0[Token::Tint as usize] = mix(self.get(Token::Panel), accent, 0.16);
        self.0[Token::AccentInk as usize] = mix(accent, toward, if self.is_light() { 0.25 } else { 0.5 });
        self
    }

    /// The same theme on another background or with other text. Everything in
    /// between is mixed from those two.
    pub fn with_base(mut self, bg: u32, ink: u32) -> Self {
        if (bg, ink) == (self.get(Token::Bg), self.get(Token::Ink)) {
            return self;
        }
        let steps = [0., 0.03, 0.055, 0.08, 0.125, 0.21, 1., 0.65];
        for (color, step) in self.0.iter_mut().zip(steps) {
            *color = mix(bg, ink, step);
        }
        self.0[Token::Off as usize] = mix(bg, ink, 0.3);
        self
    }
}

#[derive(Clone)]
pub struct Theme {
    pub name: SharedString,
    pub colors: Colors,
}

pub fn built_in() -> Vec<Theme> {
    let theme = |name: &'static str, colors| Theme { name: name.into(), colors: Colors(colors) };
    vec![
        theme("Graphite", [
            0x0d0e10, 0x141517, 0x191a1d, 0x1f2023, 0x282a2f, 0x3a3c43, 0xe7e8eb, 0x9a9da6, 0x4a83f0, 0x1a2333,
            0x9cbcf8, 0x4cb782, 0xe8b93e, 0xeb6a5e, 0x4b4e56,
        ]),
        theme("Blueprint", [
            0x0a1220, 0x0f192a, 0x142034, 0x1a2840, 0x22334e, 0x35496a, 0xe6edf7, 0x93a4bd, 0x3f9fc6, 0x12304a,
            0x9bd8ee, 0x4cb78f, 0xe8b93e, 0xf07a6c, 0x465a78,
        ]),
        theme("Moss", [
            0x0c100d, 0x131814, 0x181e19, 0x1f2620, 0x29322b, 0x3c473e, 0xe6ebe5, 0x98a59a, 0x6fae5c, 0x1c2b1b,
            0xb0d8a2, 0x4cb782, 0xe8b93e, 0xeb6a5e, 0x4a564c,
        ]),
        theme("Clay", [
            0x120e0c, 0x1a1512, 0x201a16, 0x28211c, 0x352c26, 0x4b3f37, 0xefe8e3, 0xab9d93, 0xd9774f, 0x33211a,
            0xf0b597, 0x5fb583, 0xe8b93e, 0xeb6a5e, 0x5a4d45,
        ]),
        theme("Paper", [
            0xf5f6f7, 0xffffff, 0xfafafb, 0xeeeff1, 0xe5e6e9, 0xd2d4d9, 0x16181d, 0x5f636d, 0x2f6be0, 0xeaf0fc,
            0x2257bd, 0x1e7f53, 0x8a5a00, 0xbf2f28, 0x8b8f99,
        ]),
        theme("Linen", [
            0xf4f0e8, 0xfdfbf6, 0xf9f6ef, 0xefe9dd, 0xe6dfd1, 0xd3cabb, 0x211d17, 0x6a6155, 0xb4532a, 0xf7e6dc,
            0x93401d, 0x1e7f53, 0x8a5a00, 0xbf2f28, 0x968c7d,
        ]),
        theme("Sage", [
            0xeff3ee, 0xfbfdfa, 0xf6f9f5, 0xe7ede5, 0xdce4da, 0xc6d1c4, 0x161c16, 0x58645a, 0x3d7a3a, 0xe3f0e0,
            0x2e622c, 0x1e7f53, 0x8a5a00, 0xbf2f28, 0x879287,
        ]),
    ]
}

/// The look the user chose. Kept for as long as the app runs.
pub struct Look {
    pub themes: Vec<Theme>,
    pub mode: Mode,
    /// Indexes into `themes`.
    pub dark: usize,
    pub light: usize,
    /// Replaces the theme's own accent.
    pub accent: Option<u32>,
    /// Hatch free space, days ahead and files that aren't on this computer.
    pub pattern: bool,
}

#[derive(Clone, Copy, PartialEq)]
pub enum Mode {
    Dark,
    Light,
    Auto,
}

impl Look {
    pub fn new() -> Self {
        Self { themes: built_in(), mode: Mode::Auto, dark: 0, light: 4, accent: None, pattern: true }
    }

    pub fn is_dark(&self, system_is_dark: bool) -> bool {
        match self.mode {
            Mode::Dark => true,
            Mode::Light => false,
            Mode::Auto => system_is_dark,
        }
    }

    pub fn theme(&self, dark: bool) -> &Theme {
        &self.themes[if dark { self.dark } else { self.light }]
    }

    pub fn colors(&self, dark: bool) -> Colors {
        let colors = self.theme(dark).colors;
        self.accent.map_or(colors, |accent| colors.with_accent(accent))
    }
}

thread_local! {
    static CURRENT: Cell<(Colors, bool, f32)> = Cell::new((built_in()[0].colors, true, 1.));
}

/// Draws everything that follows with these colours, at `scale` pixels a point.
pub fn apply(colors: Colors, pattern: bool, scale: f32) {
    CURRENT.set((colors, pattern, scale));
}

pub fn current() -> Colors {
    CURRENT.get().0
}

pub fn patterned() -> bool {
    CURRENT.get().1
}

/// Pixels in a point. Patterns are the only thing measured in pixels.
pub fn scale() -> f32 {
    CURRENT.get().2
}

pub fn hex(color: impl Into<Color>) -> u32 {
    match color.into() {
        Color::Token(token) => current().get(token),
        Color::Raw(hex) => hex,
    }
}

pub fn rgb(color: impl Into<Color>) -> Rgba {
    gpui::rgb(hex(color))
}

pub fn alpha(color: impl Into<Color>, alpha: f32) -> Rgba {
    Rgba { a: alpha, ..rgb(color) }
}

/// `t` of the way from `a` to `b`.
pub fn mix(a: u32, b: u32, t: f32) -> u32 {
    [16, 8, 0].iter().fold(0, |out, shift| {
        let part = |c: u32| (c >> shift & 0xff) as f32;
        out | (((part(a) + (part(b) - part(a)) * t).round() as u32) << shift)
    })
}

fn luminance(color: u32) -> f32 {
    let part = |shift: u32| {
        let c = (color >> shift & 0xff) as f32 / 255.;
        if c <= 0.04045 { c / 12.92 } else { ((c + 0.055) / 1.055).powf(2.4) }
    };
    0.2126 * part(16) + 0.7152 * part(8) + 0.0722 * part(0)
}

/// How far apart two colours are to the eye, from 1 to 21.
pub fn contrast(a: u32, b: u32) -> f32 {
    let (a, b) = (luminance(a), luminance(b));
    (a.max(b) + 0.05) / (a.min(b) + 0.05)
}
