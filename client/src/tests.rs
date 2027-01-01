//! Drives the real interface offscreen. Set `SHOTS=<folder>` to also save a
//! picture of every screen, wide and small.

use std::{sync::Arc, time::Duration};

use gpui::{
    AnyWindowHandle, ExternalPaths, FileDropEvent, HeadlessAppContext, KeyDownEvent, Keystroke, Modifiers,
    MouseButton, MouseDownEvent, MouseMoveEvent, MouseUpEvent, PlatformInput, Point, ScrollDelta, ScrollEvent,
    SharedString, WindowHandle, point, prelude::*, px, size,
};
use image::codecs::png::{CompressionType, FilterType, PngEncoder};

use crate::{
    libraries,
    Assets, Naming, Renao, Screen, bind_keys,
    blocks::Line,
    daemon::{
        self, Daemon, Error, Failure, Folders, Provider, Session, State, User,
        files::{Counts, Entry, FileState, Kind, Trouble},
        sync::Reason,
    },
    data::{self, BlockKind, Data, Sheet},
    dialogs::Dialog,
    files::Sort,
    fixes::{Edits, Side},
    load_fonts,
    menus::{Act, Edit, MenuKind},
    picture,
    settings::Tab,
    setup::{Problem, Step},
    sync,
    theme::{Mode, Token, contrast},
};

const WIDE: (f32, f32) = (1360., 860.);
const SMALL: (f32, f32) = (820., 580.);

struct Ui {
    cx: HeadlessAppContext,
    window: WindowHandle<Renao>,
}

impl Ui {
    fn open(size: (f32, f32)) -> Self {
        Self::with(size, data::load())
    }

    fn with((width, height): (f32, f32), data: Data) -> Self {
        let text = Arc::new(gpui_platform_apple::AppleTextSystem::new());
        let mut cx = HeadlessAppContext::with_platform(text, Arc::new(Assets), || {
            gpui_platform::current_headless_renderer()
        });
        cx.update(|cx| {
            // Pictures and clicks should see finished pages.
            cx.set_reduce_motion(true);
            bind_keys(cx);
            load_fonts(cx)
        })
        .unwrap();
        let window = cx
            .open_window(size(px(width), px(height)), |window, cx| {
                cx.new(|cx| {
                    let mut ui = Renao::new(data, window, cx);
                    // The designs are dark. `themes_draw` has the light ones.
                    ui.look.mode = Mode::Dark;
                    ui
                })
            })
            .unwrap();
        cx.run_until_parked();
        Self { cx, window }
    }

    fn any(&self) -> AnyWindowHandle {
        self.window.into()
    }

    fn change<R>(&mut self, f: impl FnOnce(&mut Renao) -> R) -> R {
        self.update(|ui, _| f(ui))
    }

    fn update<R>(&mut self, f: impl FnOnce(&mut Renao, &mut gpui::Context<Renao>) -> R) -> R {
        let result = self
            .window
            .update(&mut self.cx, |ui, _, cx| {
                cx.notify();
                f(ui, cx)
            })
            .unwrap();
        self.draw();
        result
    }

    /// Says yes to the open question.
    fn answer(&mut self) {
        self.window.update(&mut self.cx, |ui, _, cx| ui.answer(cx)).unwrap();
        self.draw();
    }

    /// Presses the button next to a file that waits.
    fn fix(&mut self, stuck: &data::Stuck) {
        self.window.update(&mut self.cx, |ui, _, cx| ui.fix(stuck, cx)).unwrap();
        self.draw();
    }

    /// What the daemon would say.
    fn hear(&mut self, state: State, failure: Option<Failure>) {
        self.change(|ui| ui.session_changed(Session { state, failure }));
    }

    fn draw(&mut self) {
        let window = self.any();
        self.cx.run_until_parked();
        self.cx.update_window(window, |_, window, cx| window.draw(cx).clear(cx)).unwrap();
    }

    fn send(&mut self, event: PlatformInput) {
        let window = self.any();
        self.cx.update_window(window, |_, window, cx| window.dispatch_event(event, cx)).unwrap();
        self.draw();
    }

    fn act(&mut self, act: Act) {
        self.window
            .update(&mut self.cx, |ui, window, cx| {
                ui.act(act, window, cx);
                cx.notify();
            })
            .unwrap();
        self.draw();
    }

    /// Presses keys written like "cmd-shift-n", one after another.
    fn press(&mut self, keys: &'static str) {
        for key in keys.split(' ') {
            let keystroke = Keystroke::parse(key).unwrap();
            let window = self.any();
            self.cx.update_window(window, |_, window, cx| window.dispatch_keystroke(keystroke, cx)).unwrap();
            self.draw();
        }
    }

    fn write(&mut self, words: &str) {
        for letter in words.chars() {
            let key = if letter == ' ' { "space".to_string() } else { letter.to_lowercase().to_string() };
            self.send(PlatformInput::KeyDown(KeyDownEvent {
                keystroke: Keystroke { modifiers: Modifiers::default(), key, key_char: Some(letter.to_string()) },
                is_held: false,
                prefer_character_input: false,
            }));
        }
    }

    fn down(&mut self, button: MouseButton, x: f32, y: f32) {
        let (position, modifiers) = (point(px(x), px(y)), Modifiers::default());
        self.send(PlatformInput::MouseDown(MouseDownEvent {
            button,
            position,
            modifiers,
            click_count: 1,
            first_mouse: false,
        }));
    }

    fn drag(&mut self, x: f32, y: f32) {
        self.send(PlatformInput::MouseMove(MouseMoveEvent {
            position: point(px(x), px(y)),
            pressed_button: Some(MouseButton::Left),
            modifiers: Modifiers::default(),
        }));
    }

    fn let_go(&mut self, x: f32, y: f32) {
        let (position, modifiers) = (point(px(x), px(y)), Modifiers::default());
        self.send(PlatformInput::MouseUp(MouseUpEvent {
            button: MouseButton::Left,
            position,
            modifiers,
            click_count: 1,
        }));
    }

    fn click(&mut self, x: f32, y: f32) {
        let position = point(px(x), px(y));
        let (button, modifiers) = (MouseButton::Left, Modifiers::default());
        self.send(PlatformInput::MouseDown(MouseDownEvent {
            button,
            position,
            modifiers,
            click_count: 1,
            first_mouse: false,
        }));
        self.send(PlatformInput::MouseUp(MouseUpEvent { button, position, modifiers, click_count: 1 }));
    }

    fn scroll(&mut self, x: f32, y: f32, by: f32) {
        self.send(PlatformInput::Scroll(ScrollEvent {
            position: point(px(x), px(y)),
            delta: ScrollDelta::Pixels(Point { x: px(0.), y: px(by) }),
            ..Default::default()
        }));
    }

    fn save(&mut self, name: &str) {
        let Ok(folder) = std::env::var("SHOTS") else { return };
        let window = self.any();
        self.draw();
        let picture = self.cx.capture_screenshot(window).unwrap();
        let file = std::fs::File::create(format!("{folder}/{name}.png")).unwrap();
        // Quick to write. The default compression takes over a second per picture.
        let png = PngEncoder::new_with_quality(file, CompressionType::Fast, FilterType::NoFilter);
        picture.write_with_encoder(png).unwrap();
    }

    fn picture(&mut self) -> image::RgbaImage {
        let window = self.any();
        self.cx.capture_screenshot(window).unwrap()
    }

    /// Waits for something that takes real time.
    fn until(&mut self, done: impl Fn(&Renao) -> bool) {
        for _ in 0..500 {
            if self.change(|ui| done(ui)) {
                return;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
        panic!("it never happened");
    }

    fn wait(&mut self, milliseconds: u64) {
        self.cx.advance_clock(Duration::from_millis(milliseconds));
        self.draw();
    }
}

/// The screens with colours of their own, for a look at them in another theme.
fn colourful_screens(ui: &mut Ui, name: &str) {
    let screens = [
        ("team", Screen::Team),
        ("labels", Screen::Labels),
        ("label", Screen::Label("Client".into())),
        ("devices", Screen::Devices),
        ("note", Screen::Note("north-border".into())),
        ("board", Screen::Note("planting-schedule".into())),
        ("writing", Screen::Together("Soil report.docx".into())),
        ("marking", Screen::Together("Planting plan v7.dwg".into())),
    ];
    for (screen_name, screen) in screens {
        ui.change(|ui| ui.go(screen));
        ui.save(&format!("{name}-{screen_name}"));
    }
}

const HARBOUR: (usize, usize) = (0, 0);
/// Buttons under "Needs you", and the one at the top of Syncing.
const HOME_SECOND: (f32, f32) = (1280., 226.);
const HOME_THIRD: (f32, f32) = (1277., 279.);
/// The first file that finished, and the button next to a version's heading.
const SYNCED: (f32, f32) = (520., 165.);
const NAME_VERSION: (f32, f32) = (1260., 140.);
const PAUSE: (f32, f32) = (1275., 72.);

fn names(list: &[&str]) -> Vec<SharedString> {
    list.iter().map(|n| n.to_string().into()).collect()
}

fn every_screen(size: (f32, f32), kind: &str) {
    let screens = [
        ("home", Screen::Home),
        ("all-files", Screen::AllFiles),
        ("library", Screen::Library),
        ("history", Screen::History),
        ("document", Screen::Versions("Soil report.docx".into())),
        ("drawing", Screen::Versions("Planting plan v7.dwg".into())),
        ("no-titles", Screen::Versions("Bench detail.skp".into())),
        ("syncing", Screen::Syncing),
        ("favourites", Screen::Favourites),
        ("labels", Screen::Labels),
        ("label", Screen::Label("Client".into())),
        ("inner-label", Screen::Label("Approved".into())),
        ("team", Screen::Team),
        ("devices", Screen::Devices),
        ("note", Screen::Note("north-border".into())),
        ("board", Screen::Note("planting-schedule".into())),
        ("card", Screen::Note("tufted-sedge".into())),
        ("visits", Screen::Note("site-visits".into())),
        ("visit", Screen::Note("28-december".into())),
        ("private-note", Screen::Note("last-year".into())),
        ("writing", Screen::Together("Soil report.docx".into())),
        ("marking", Screen::Together("Planting plan v7.dwg".into())),
        ("deleted", Screen::Deleted),
        ("search", Screen::Search),
        ("ask", Screen::Ask),
        ("sign-in", Screen::SignIn),
    ];
    let mut ui = Ui::open(size);
    for (name, screen) in &screens {
        ui.change(|ui| {
            ui.go(screen.clone());
            if *name == "deleted" {
                ui.selected = names(&["Walkway option B.dwg", "Old plant list.xlsx"]);
            }
        });
        ui.save(&format!("{kind}-{name}"));
    }
    ui.change(|ui| {
        ui.data.online = false;
        ui.go(Screen::Syncing);
    });
    ui.save(&format!("{kind}-offline"));
}

fn every_view(size: (f32, f32), kind: &str) {
    let mut ui = Ui::open(size);
    for view in ["List", "Columns", "Gallery"] {
        ui.change(|ui| {
            ui.picks.insert("view".into(), view.into());
            ui.visit(HARBOUR, names(&["Drawings"]));
        });
        ui.save(&format!("{kind}-folder-{view}"));
        ui.change(|ui| ui.visit(HARBOUR, names(&["Reference photos"])));
        ui.save(&format!("{kind}-photos-{view}"));
        ui.act(Act::NewFolder);
        ui.save(&format!("{kind}-naming-{view}"));
        ui.change(|ui| {
            ui.naming = None;
            ui.visit(HARBOUR, Vec::new());
        });
        ui.save(&format!("{kind}-top-{view}"));
    }
    ui.change(|ui| {
        ui.picks.clear();
        ui.selected = names(&["Soil report.docx", "Fee proposal.xlsx", "Contractor invoice 0418.pdf"]);
    });
    ui.save(&format!("{kind}-several"));
    ui.change(|ui| ui.visit((0, 2), Vec::new()));
    ui.save(&format!("{kind}-empty"));
}

fn every_dialog(size: (f32, f32), kind: &str) {
    let dialogs = [
        ("share", Dialog::Share(HARBOUR, "Harbour Park".into())),
        ("same-name", Dialog::SameName),
        ("no-space", Dialog::NoSpace),
        ("add", Dialog::AddFiles),
        ("new-library", Dialog::NewLibrary),
        ("invite", Dialog::Invite),
        ("new-label", Dialog::NewLabel { inside: None, chosen: false }),
        ("label-inside", Dialog::NewLabel { inside: Some("Client".into()), chosen: false }),
        ("edit-label", Dialog::EditLabel("Finance".into())),
        ("new-rule", Dialog::NewRule(None)),
        ("merge", Dialog::Merge),
        ("move", Dialog::Move { back: false }),
        ("find", Dialog::Find),
        ("cloud-full", Dialog::CloudFull),
        ("go-back", Dialog::GoBack("Planting plan v7.dwg".into(), 1)),
        ("leave", Dialog::Leave((1, 0))),
        ("remove", Dialog::Remove("MO".into())),
        ("sign-out", Dialog::SignOut),
        ("delete", Dialog::DeleteForGood),
        ("look", Dialog::Look("Planting plan v7.dwg".into())),
        ("themes", Dialog::Settings(Tab::Themes)),
        ("folders", Dialog::Settings(Tab::Folders)),
        ("sync-settings", Dialog::Settings(Tab::Syncing)),
        ("lookup", Dialog::Settings(Tab::Lookup)),
        ("account", Dialog::Settings(Tab::Account)),
        ("new-theme", Dialog::NewTheme),
        ("device-settings", Dialog::Settings(Tab::Devices)),
        ("share-note", Dialog::ShareNote("north-border".into())),
        ("delete-note", Dialog::DeleteNote("north-border".into())),
        ("delete-in-use", Dialog::DeleteInUse),
        ("connect", Dialog::Connect),
        ("disconnect", Dialog::Disconnect(1)),
        ("keeps", Dialog::Keeps(1)),
    ];
    let mut ui = Ui::open(size);
    let clash = |name: &str, detail: &str| data::Adding { name: name.to_string().into(), folder: false, detail: detail.to_string().into() };
    for (name, dialog) in dialogs {
        ui.change(|ui| {
            ui.visit(HARBOUR, Vec::new());
            ui.adding_to = (HARBOUR, names(&["Drawings"]));
            ui.adding = match &dialog {
                Dialog::SameName => {
                    ui.adding_to.1.clear();
                    vec![clash("Soil report.docx", "1.1 MB"), clash("Fee proposal.xlsx", "90 KB")]
                }
                Dialog::NoSpace => vec![data::Adding { folder: true, ..clash("Site scans", "96 GB") }],
                Dialog::AddFiles => ui.data.adding.clone(),
                _ => Vec::new(),
            };
            if dialog == Dialog::DeleteInUse {
                ui.selected = names(&["Soil report.docx"]);
            }
            ui.open(dialog.clone());
        });
        ui.save(&format!("{kind}-dialog-{name}"));
    }
}

fn every_menu(size: (f32, f32), kind: &str) {
    let mut ui = Ui::open(size);
    let menus = [
        ("file", MenuKind::Files, vec!["Soil report.docx"]),
        ("cloud-file", MenuKind::Files, vec!["Site survey 2026.pdf"]),
        ("folder", MenuKind::Files, vec!["Drawings"]),
        ("several", MenuKind::Files, vec!["Drawings", "Soil report.docx"]),
        ("space", MenuKind::Empty, vec![]),
        ("library", MenuKind::Library(HARBOUR), vec![]),
        ("label", MenuKind::Label, vec!["Soil report.docx"]),
        ("one-label", MenuKind::OneLabel("Client".into()), vec![]),
        ("account", MenuKind::Account, vec![]),
        ("team", MenuKind::Team, vec![]),
        ("person", MenuKind::Person("MO".into()), vec![]),
    ];
    for (name, menu, chosen) in menus {
        ui.change(|ui| {
            ui.visit(HARBOUR, Vec::new());
            ui.selected = names(&chosen);
            ui.open_menu_at(menu, 420., 180.);
        });
        ui.save(&format!("{kind}-menu-{name}"));
    }
    let (page, file) = (Sheet::Note("north-border".into()), Sheet::File("Planting plan v7.dwg".into()));
    let menus = [
        ("who", MenuKind::Who("LF".into()), Screen::Team),
        ("who-away", MenuKind::Who("DW".into()), Screen::Team),
        ("suggest", MenuKind::Suggest(0), Screen::Labels),
        ("labelled", MenuKind::Labelled((HARBOUR, vec![]), "Soil report.docx".into()), Screen::Label("Client".into())),
        ("note", MenuKind::Note("north-border".into()), Screen::Note("north-border".into())),
        ("icons", MenuKind::Icons("north-border".into()), Screen::Note("north-border".into())),
        ("status", MenuKind::Status("north-border".into()), Screen::Note("north-border".into())),
        ("block", MenuKind::Block(page.clone(), 0), Screen::Note("north-border".into())),
        ("turn-into", MenuKind::TurnInto(page.clone(), 0), Screen::Note("north-border".into())),
        ("card", MenuKind::Card("tufted-sedge".into()), Screen::Note("planting-schedule".into())),
        ("new-card", MenuKind::NewCard("planting-schedule".into()), Screen::Note("planting-schedule".into())),
        ("board-who", MenuKind::BoardWho, Screen::Note("planting-schedule".into())),
        ("board-sort", MenuKind::BoardSort, Screen::Note("planting-schedule".into())),
        ("thread", MenuKind::Thread(2), Screen::Together("Planting plan v7.dwg".into())),
        ("zoom", MenuKind::Zoom, Screen::Together("Planting plan v7.dwg".into())),
        ("device", MenuKind::Device(1), Screen::Devices),
        ("this-device", MenuKind::Device(0), Screen::Devices),
        ("their-device", MenuKind::Device(4), Screen::Devices),
    ];
    for (name, menu, screen) in menus {
        ui.change(|ui| {
            ui.go(screen);
            ui.open_menu_at(menu, 420., 180.);
        });
        ui.save(&format!("{kind}-menu-{name}"));
    }
    ui.change(|ui| {
        ui.go(Screen::Together("Planting plan v7.dwg".into()));
        assert!(!ui.threads(&file).is_empty());
        ui.follow("MO".into());
    });
    ui.save(&format!("{kind}-following"));
}

fn every_palette(size: (f32, f32), kind: &str) {
    let mut ui = Ui::open(size);
    ui.change(|ui| {
        ui.go(Screen::Library);
        ui.selected = names(&["Planting plan v7.dwg"]);
    });
    for (name, words) in [("start", ""), ("results", "plan"), ("nothing", "zebra crossing")] {
        ui.change(|ui| {
            ui.open_command();
            ui.fill("command", words, false);
        });
        ui.save(&format!("{kind}-palette-{name}"));
    }
    ui.change(Renao::open_command);
    ui.press("enter");
    ui.write("dr");
    ui.save(&format!("{kind}-palette-move"));
}

#[test]
fn screens_draw_wide() {
    every_screen(WIDE, "wide");
}

#[test]
fn screens_draw_small() {
    every_screen(SMALL, "small");
}

#[test]
fn views_draw_wide() {
    every_view(WIDE, "wide");
}

#[test]
fn views_draw_small() {
    every_view(SMALL, "small");
}

#[test]
fn dialogs_draw_wide() {
    every_dialog(WIDE, "wide");
}

#[test]
fn dialogs_draw_small() {
    every_dialog(SMALL, "small");
}

#[test]
fn menus_draw() {
    every_menu(WIDE, "wide");
}

#[test]
fn small_menus_draw() {
    every_menu(SMALL, "small");
}

#[test]
fn palettes_draw() {
    every_palette(WIDE, "wide");
}

#[test]
fn small_palettes_draw() {
    every_palette(SMALL, "small");
}

/// As the daemon would have them, with a sample picture.
fn two_edits(file: &str, pictures: bool) -> Edits {
    let picture = || {
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/assets/pictures/avenue.png");
        pictures.then(|| picture::look(path.as_ref()).unwrap())
    };
    let here = Side {
        version: 7,
        detail: if pictures { "Today, 14:20, 4.1 MB" } else { "Today, 14:20, 31 MB" }.into(),
        picture: picture(),
        beside: Some(file.replace('.', " (MacBook Pro).")),
        computer: None,
    };
    let there = Side {
        version: 6,
        detail: if pictures { "Today, 14:02, 3.8 MB" } else { "Today, 14:02, 29 MB" }.into(),
        beside: None,
        computer: Some("iMac".into()),
        ..here.clone()
    };
    Edits { at: std::path::Path::new("/Users/priya/Harbour Park").join(file), sides: vec![here, there] }
}

fn every_moment(size: (f32, f32), kind: &str) {
    for moment in ["quiet", "after-a-crash", "stuck", "needs-you", "not-connected", "arriving"] {
        let mut ui = Ui::with(size, data::load_moment(moment));
        ui.save(&format!("{kind}-{moment}-home"));
        ui.change(|ui| ui.go(Screen::Syncing));
        ui.save(&format!("{kind}-{moment}-syncing"));
    }
    let mut ui = Ui::with(size, data::load_moment("needs-you"));
    ui.change(|ui| ui.go(Screen::Syncing));
    let rename = ui.change(|ui| ui.data.sync.stuck[1].clone());
    ui.fix(&rename);
    ui.save(&format!("{kind}-rename"));
    for file in ["Avenue.jpg", "Bench detail.skp"] {
        let pictures = file == "Avenue.jpg";
        ui.change(|ui| ui.edits = Some(two_edits(file, pictures)));
        ui.change(|ui| ui.open(Dialog::Edits));
        ui.save(&format!("{kind}-two-edits{}", if pictures { "" } else { "-no-picture" }));
    }
    ui.change(|ui| {
        let taken = ui.data.sync.stuck[1].clone();
        ui.open(Dialog::Rename(taken));
        ui.fill("new-name", "photo 3.jpg", false);
        ui.name_problem = Some("There's already a file called photo 3.jpg".into());
    });
    ui.save(&format!("{kind}-rename-taken"));

    let mut ui = Ui::open(size);
    ui.change(|ui| {
        ui.data.sync.conflict = None;
        ui.data.sync.stuck = two_edits_of(&FIVE_EDITS);
    });
    ui.save(&format!("{kind}-home-two-edits"));

    let mut ui = Ui::with(size, data::load_moment("not-connected"));
    ui.change(|ui| {
        let why = Ok(daemon::sync::Problem::CantOpen("/Users/priya/Archive".into()));
        ui.libraries.unmoved.insert("/Volumes/Work/Drawings".into(), ("/Users/priya/Archive".into(), why));
        ui.go(Screen::Syncing);
    });
    ui.save(&format!("{kind}-cant-use-the-folder"));
    ui.change(|ui| ui.data.sync = data::Sync { stopped: true, ..Default::default() });
    ui.save(&format!("{kind}-not-running"));
    ui.change(|ui| ui.go(Screen::Home));
    ui.save(&format!("{kind}-not-running-home"));

    let mut ui = Ui::with(size, data::load_moment("not-connected"));
    ui.change(|ui| {
        ui.data.sync.away.clear();
        for file in &mut ui.data.sync.finished {
            file.at = Some(std::path::Path::new("/Users/priya/Harbour Park").join(file.name.as_ref()));
        }
        let second = ui.data.sync.finished[1].at.clone().unwrap();
        ui.go(Screen::Syncing);
        ui.open_menu_at(MenuKind::Synced(second), if size == WIDE { 520. } else { 330. }, 200.);
    });
    ui.save(&format!("{kind}-synced-menu"));

    let mut ui = Ui::open(size);
    ui.change(|ui| {
        let mut history = ui.data.versions.remove("Bench detail.skp").unwrap();
        (history.name, history.library) = ("Bench detail.skp".into(), "Harbour Park".into());
        history.at = Some("/Users/priya/Harbour Park/Bench detail.skp".into());
        history.versions[0].when = "Today, 14:20".into();
        for (version, number) in history.versions.iter_mut().zip((1..=7).rev()) {
            version.number = number;
        }
        ui.data.versions.insert("bench".into(), history);
        ui.go(Screen::Versions("bench".into()));
    });
    ui.save(&format!("{kind}-real-versions"));
    ui.act(Act::NameVersion(0));
    ui.change(|ui| ui.fill("version-name", "Final measurements", false));
    ui.save(&format!("{kind}-name-version"));
    ui.change(|ui| {
        ui.close_dialog();
        let versions = &mut ui.data.versions.get_mut("bench").unwrap().versions;
        versions.truncate(1);
        versions[0].branch.clear();
    });
    ui.save(&format!("{kind}-one-version"));

    let mut ui = Ui::with(size, data::load_moment("arriving"));
    ui.change(|ui| ui.show((HARBOUR, Vec::new()), "Planting plan v6.dwg".into()));
    ui.save(&format!("{kind}-arriving-library"));
}

#[test]
fn moments_draw_wide() {
    every_moment(WIDE, "wide");
}

#[test]
fn moments_draw_small() {
    every_moment(SMALL, "small");
}

#[test]
fn themes_draw() {
    let mut ui = Ui::open(WIDE);
    for i in 0..7 {
        let light = i > 3;
        ui.change(|ui| {
            ui.look.mode = if light { Mode::Light } else { Mode::Dark };
            if light { ui.look.light = i } else { ui.look.dark = i }
            ui.go(Screen::Library);
        });
        ui.save(&format!("theme-{i}"));
    }
    colourful_screens(&mut ui, "theme-6");
    ui.change(|ui| ui.go(Screen::Home));
    ui.save("theme-6-home");
    ui.change(|ui| ui.open(Dialog::Settings(Tab::Themes)));
    ui.save("theme-6-settings");
}

#[test]
fn themes_are_readable() {
    for theme in crate::theme::built_in() {
        let on_panel = |token| contrast(theme.colors.get(token), theme.colors.get(Token::Panel));
        assert!(on_panel(Token::Ink) > 7., "{}: text", theme.name);
        assert!(on_panel(Token::Mute) > 4.5, "{}: muted text", theme.name);
        assert!(on_panel(Token::AccentInk) > 4.5, "{}: accent text", theme.name);
    }
}

#[test]
fn a_new_theme_is_saved_and_used() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| {
        ui.look.mode = Mode::Dark;
        ui.open(Dialog::NewTheme);
        ui.fill("background", "101820", false);
        ui.fill("accent", "E0A84A", false);
        ui.fill("theme", "Night garden", false);
    });
    ui.press("enter");
    ui.change(|ui| {
        let theme = ui.look.theme(true);
        assert_eq!(theme.name, "Night garden");
        assert_eq!(theme.colors.get(Token::Bg), 0x101820);
        assert_eq!(theme.colors.get(Token::Accent), 0xe0a84a);
        assert_eq!(ui.dialog, Some(Dialog::Settings(Tab::Themes)));
    });
}

#[test]
fn folders_open_and_the_arrows_lead_back() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| {
        ui.visit(HARBOUR, Vec::new());
        ui.selected = names(&["Drawings"]);
    });
    ui.act(Act::Open);
    assert_eq!(ui.change(|ui| ui.path.clone()), names(&["Drawings"]));
    // The back arrow, then the forward arrow.
    ui.click(272., 72.);
    assert_eq!(ui.change(|ui| ui.path.clone()), names(&[]));
    ui.click(302., 72.);
    assert_eq!(ui.change(|ui| ui.path.clone()), names(&["Drawings"]));
}

#[test]
fn a_new_folder_gets_its_name() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.visit(HARBOUR, Vec::new()));
    ui.press("cmd-shift-n");
    ui.write("Site visits");
    ui.press("enter");
    ui.change(|ui| {
        assert_eq!(ui.selected, names(&["Site visits"]));
        assert!(ui.naming.is_none() && ui.here().iter().any(|f| f.folder && f.name == "Site visits"));
    });
    // Escape leaves the old name alone.
    ui.press("enter");
    assert!(ui.change(|ui| ui.naming == Some(Naming::File("Site visits".into()))));
    ui.write("Nope");
    ui.press("escape");
    assert!(ui.change(|ui| ui.naming.is_none() && ui.here().iter().any(|f| f.name == "Site visits")));
}

#[test]
fn deleting_can_be_undone_and_put_back() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.show((HARBOUR, Vec::new()), "Soil report.docx".into()));
    let before = ui.change(|ui| ui.library().files_count.clone());
    ui.press("cmd-backspace");
    // Two people are in it, so it asks first.
    ui.change(|ui| {
        assert_eq!(ui.dialog, Some(Dialog::DeleteInUse));
    });
    ui.answer();
    ui.save("toast");
    ui.update(|ui, cx| {
        assert!(ui.here().iter().all(|f| f.name != "Soil report.docx"));
        assert_ne!(ui.library().files_count, before);
        ui.undo(cx);
        assert!(ui.here().iter().any(|f| f.name == "Soil report.docx"));
        assert_eq!(ui.library().files_count, before);
        ui.selected = names(&["Soil report.docx"]);
        ui.delete_chosen();
        ui.go(Screen::Deleted);
        ui.selected = names(&["Soil report.docx"]);
        ui.put_back(None);
        assert!(ui.library_at(HARBOUR).files.iter().any(|f| f.name == "Soil report.docx"));
        assert!(ui.data.deleted.iter().all(|d| d.file.name != "Soil report.docx"));
    });
}

#[test]
fn the_message_goes_away_by_itself() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| {
        ui.show((HARBOUR, Vec::new()), "Soil report.docx".into());
        ui.delete_chosen();
    });
    ui.wait(4000);
    assert!(ui.change(|ui| ui.toast.is_some()));
    ui.wait(5000);
    assert!(ui.change(|ui| ui.toast.is_none()));
}

#[test]
fn a_file_is_dragged_into_a_folder() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.visit(HARBOUR, Vec::new()));
    // Rows start below the header and the toolbar. Folders come first.
    let y = |i: usize| 44. + 56. + 64. + 28. + 44. * i as f32 + 22.;
    let shown = ui.change(|ui| ui.shown_names());
    let folder = shown.iter().position(|n| n == "Drawings").unwrap();
    let file = shown.iter().position(|n| n == "Soil report.docx").unwrap();
    ui.down(MouseButton::Left, 330., y(file));
    ui.drag(340., y(file) - 10.);
    ui.drag(340., y(folder));
    ui.save("dragging");
    assert_eq!(ui.change(|ui| ui.over.clone()), Some((HARBOUR, names(&["Drawings"]))));
    ui.let_go(340., y(folder));
    ui.change(|ui| {
        assert!(ui.here().iter().all(|f| f.name != "Soil report.docx"));
        let drawings = ui.library().folder(&names(&["Drawings"])).unwrap();
        assert!(drawings.iter().any(|f| f.name == "Soil report.docx"));
    });
}

#[test]
fn a_folder_cannot_move_into_itself() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| {
        let (from, to) = ((HARBOUR, Vec::new()), (HARBOUR, names(&["Drawings", "Details"])));
        ui.move_files(&from, &names(&["Drawings"]), &to, false);
        assert!(ui.library().folder(&names(&["Drawings", "Details"])).is_some());
        assert!(ui.toast.is_none());
    });
}

fn hold(ui: &mut Ui, x: f32, y: f32) {
    let position = point(px(x), px(y));
    let paths = ExternalPaths([std::path::PathBuf::from("/nowhere/Bench quote.pdf")].into_iter().collect());
    ui.send(PlatformInput::FileDrop(FileDropEvent::Entered { position, paths }));
    ui.send(PlatformInput::FileDrop(FileDropEvent::Pending { position }));
    ui.send(PlatformInput::FileDrop(FileDropEvent::Pending { position }));
}

#[test]
fn files_from_other_apps_land_in_the_folder() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.visit(HARBOUR, names(&["Drawings"])));
    hold(&mut ui, 500., 450.);
    ui.save("drop-library");
    let position = point(px(500.), px(450.));
    ui.send(PlatformInput::FileDrop(FileDropEvent::Submit { position }));
    ui.change(|ui| {
        assert!(ui.dropping.is_none());
        let file = ui.here().iter().find(|f| f.name == "Bench quote.pdf").expect("the dropped file");
        assert!(file.place.local && file.place.cloud);
    });
}

#[test]
fn holding_over_a_library_opens_it() {
    let mut ui = Ui::open(WIDE);
    hold(&mut ui, 420., 260.);
    ui.save("drop-home");
    assert!(ui.change(|ui| ui.dropping.as_ref().is_some_and(|d| d.inside.is_none())));
    ui.wait(900);
    assert_eq!(ui.change(|ui| ui.dropping.as_ref().and_then(|d| d.inside)), Some(HARBOUR));
    ui.save("drop-home-folders");
    ui.send(PlatformInput::FileDrop(FileDropEvent::Exited));
    assert!(ui.change(|ui| ui.dropping.is_none()));
}

#[test]
fn adding_asks_about_names_and_space() {
    let mut ui = Ui::open(WIDE);
    let item = |name: &str, detail: &str| data::Adding {
        name: name.to_string().into(),
        folder: false,
        detail: detail.to_string().into(),
    };
    ui.change(|ui| {
        ui.visit(HARBOUR, Vec::new());
        ui.adding_to = (HARBOUR, Vec::new());
        ui.ticks = vec![true];
        ui.adding = vec![item("Soil report.docx", "1.1 MB"), item("New.pdf", "2 MB")];
        ui.add_files();
        assert_eq!(ui.dialog, Some(Dialog::SameName));
        assert!(ui.here().iter().any(|f| f.name == "New.pdf"));
        ui.settle(1, false);
        assert!(ui.dialog.is_none() && ui.here().iter().any(|f| f.name == "Soil report 2.docx"));
        ui.ticks = vec![true];
        ui.adding = vec![item("Scans.zip", "96 GB")];
        ui.add_files();
        assert_eq!(ui.dialog, Some(Dialog::NoSpace));
        ui.ticks = vec![false];
        ui.add_files();
        let scans = ui.here().iter().find(|f| f.name == "Scans.zip").unwrap();
        assert!(ui.dialog.is_none() && !scans.place.local);
    });
}

#[test]
fn the_palette_finds_and_moves() {
    let mut ui = Ui::open(WIDE);
    ui.press("cmd-k");
    ui.write("money");
    ui.press("enter");
    assert!(ui.change(|ui| ui.command.is_none() && ui.library().name == "Money"));

    ui.change(|ui| ui.show((HARBOUR, Vec::new()), "Soil report.docx".into()));
    // "Move to…" is the first thing on offer for a selected file.
    ui.press("cmd-k enter");
    ui.write("superseded");
    ui.press("enter");
    ui.change(|ui| {
        let to = ui.library().folder(&names(&["Drawings", "Superseded"])).unwrap();
        assert!(to.iter().any(|f| f.name == "Soil report.docx"));
    });
    ui.press("cmd-k");
    ui.press("escape");
    assert!(ui.change(|ui| ui.command.is_none()));
}

#[test]
fn an_invite_starts_with_the_typed_email() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| {
        ui.go(Screen::Team);
        ui.fill("invite", "dana@example.com", false);
    });
    ui.press("enter");
    ui.change(|ui| {
        assert_eq!(ui.dialog, Some(Dialog::Invite));
        assert_eq!(ui.invitees, names(&["dana@example.com"]));
        assert_eq!(ui.typed("invite"), "");
    });
    ui.save("wide-dialog-invite-filled");
}

#[test]
fn a_library_is_made() {
    let mut ui = Ui::open(WIDE);
    ui.act(Act::NewLibrary);
    ui.write("Riverside Walk");
    ui.press("enter");
    assert!(ui.change(|ui| ui.dialog.is_none() && ui.library().name == "Riverside Walk" && ui.here().is_empty()));
}

#[test]
fn stuck_uploads_go_on() {
    let mut ui = Ui::with(WIDE, data::load_moment("stuck"));
    ui.change(|ui| {
        ui.open(Dialog::Find);
        ui.unstick(data::Fix::Find, true);
        assert!(ui.dialog.is_none() && ui.data.sync.stuck.len() == 2 && ui.data.sync.active.len() == 2);
    });
}

#[test]
fn sorting_keeps_folders_first() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| {
        ui.visit(HARBOUR, Vec::new());
        for (sort, _) in Sort::ALL {
            for _ in 0..2 {
                ui.sort_by(sort);
                let folders: Vec<bool> = ui.sorted(ui.here()).iter().map(|f| f.folder).collect();
                assert!(folders.is_sorted_by(|a, b| a >= b), "{sort:?}");
            }
        }
    });
}

#[test]
fn leaving_a_library_leaves_a_working_app() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.visit((1, 1), Vec::new()));
    ui.act(Act::LeaveLibrary((1, 1)));
    // Return doesn't answer. The button does.
    ui.press("enter");
    assert!(ui.change(|ui| ui.dialog.is_some()));
    ui.answer();
    assert!(ui.change(|ui| ui.screen == Screen::AllFiles && ui.data.groups[1].libraries.len() == 1));
    ui.change(|ui| ui.go(Screen::Library));
}

#[test]
fn right_click_opens_a_menu_and_escape_closes_it() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.visit(HARBOUR, Vec::new()));
    ui.down(MouseButton::Right, 330., 214.);
    assert!(ui.change(|ui| ui.menu.as_ref().is_some_and(|m| m.kind == MenuKind::Files)));
    ui.press("escape");
    assert!(ui.change(|ui| ui.menu.is_none()));
    ui.press("cmd-,");
    assert_eq!(ui.change(|ui| ui.dialog.clone()), Some(Dialog::Settings(Tab::Themes)));
    ui.press("escape");
    assert!(ui.change(|ui| ui.dialog.is_none()));
}

fn ada() -> User {
    User {
        id: "1".into(),
        name: "Ada Lovelace".into(),
        email: "ada@example.com".into(),
        picture: String::new(),
        own_picture: false,
    }
}

/// Opens the app the way it starts, before the daemon has said anything.
fn starting(size: (f32, f32)) -> Ui {
    let mut ui = Ui::open(size);
    ui.change(|ui| {
        ui.sign_in.session = None;
        ui.go(Screen::SignIn);
    });
    ui
}

#[test]
fn signing_out_of_the_sample_and_in() {
    let mut ui = Ui::open(WIDE);
    ui.act(Act::SignOut);
    assert_eq!(ui.change(|ui| ui.dialog.clone()), Some(Dialog::SignOut));
    ui.answer();
    assert!(ui.change(|ui| ui.screen == Screen::SignIn));
    // "Continue with GitHub"
    ui.click(680., 421.);
    assert!(ui.change(|ui| ui.screen == Screen::Home && ui.back.is_empty()));
}

#[test]
fn opens_at_home_when_signed_in() {
    let mut ui = starting(WIDE);
    ui.hear(State::SignedIn(ada()), None);
    ui.change(|ui| {
        assert!(ui.screen == Screen::Home && ui.back.is_empty() && ui.data.online);
        let you = ui.person(&ui.data.user);
        assert_eq!((you.name.as_ref(), you.email.as_ref()), ("Ada Lovelace", "ada@example.com"));
        assert_eq!((you.initials(), you.photo.as_ref()), ("AL".into(), None));
        ui.dialog = Some(Dialog::Settings(Tab::Account));
    });
    ui.save("wide-signed-in");
}

#[test]
fn opens_offline_without_the_server() {
    let mut ui = starting(WIDE);
    ui.hear(State::Unavailable(Some(ada())), None);
    assert!(ui.change(|ui| ui.screen == Screen::Home && !ui.data.online));
    ui.hear(State::SignedIn(ada()), None);
    assert!(ui.change(|ui| ui.data.online));
}

/// Someone who is working isn't sent anywhere.
#[test]
fn news_from_the_daemon_leaves_the_page_open() {
    let mut ui = starting(WIDE);
    ui.hear(State::SignedIn(ada()), None);
    ui.change(|ui| ui.go(Screen::Labels));
    for state in [State::NotRunning, State::Unavailable(Some(ada())), State::Unavailable(None), State::SignedIn(ada())] {
        ui.hear(state, None);
        assert!(ui.change(|ui| ui.screen == Screen::Labels));
    }
}

#[test]
fn a_session_that_ends_leads_to_the_sign_in_screen() {
    let mut ui = starting(WIDE);
    ui.hear(State::SignedIn(ada()), None);
    ui.change(|ui| ui.open(Dialog::NewLibrary));
    ui.hear(State::SignedOut, None);
    assert!(ui.change(|ui| ui.screen == Screen::SignIn && ui.dialog.is_none()));
}

#[test]
fn continuing_offline_stays_in_the_app() {
    let mut ui = starting(WIDE);
    ui.hear(State::NotRunning, None);
    ui.change(Renao::continue_offline);
    assert!(ui.change(|ui| ui.screen == Screen::Home && !ui.data.online));
    ui.hear(State::SignedOut, None);
    assert!(ui.change(|ui| ui.screen == Screen::Home));
}

#[test]
fn waiting_ends_with_the_sign_in() {
    let page = || Some("https://example.com".to_string());
    let mut ui = starting(WIDE);
    ui.hear(State::SignedOut, None);
    ui.change(|ui| ui.sign_in.page = page());
    ui.hear(State::SigningIn, None);
    assert!(ui.change(|ui| ui.sign_in.page.is_some()));
    ui.hear(State::SignedOut, Some(Failure::Cancelled));
    assert!(ui.change(|ui| ui.sign_in.page.is_none()));

    // "Go back"
    ui.hear(State::SigningIn, None);
    ui.change(|ui| ui.sign_in.page = page());
    ui.click(766., 526.);
    assert!(ui.change(|ui| ui.sign_in.page.is_none()));
}

#[test]
fn every_sign_in_card() {
    let states = [
        ("checking", None),
        ("choose", Some((State::SignedOut, None))),
        ("no-server", Some((State::Unavailable(None), None))),
        ("not-running", Some((State::NotRunning, None))),
        ("cancelled", Some((State::SignedOut, Some(Failure::Cancelled)))),
        ("not-verified", Some((State::SignedOut, Some(Failure::EmailNotVerified)))),
        ("timed-out", Some((State::SignedOut, Some(Failure::TimedOut)))),
        ("failed", Some((State::SignedOut, Some(Failure::Other)))),
    ];
    for (size, kind) in [(WIDE, "wide"), (SMALL, "small")] {
        let mut ui = starting(size);
        for (name, state) in states.clone() {
            if let Some((state, failure)) = state {
                ui.hear(state, failure);
            }
            assert!(ui.change(|ui| ui.screen == Screen::SignIn));
            ui.save(&format!("{kind}-sign-in-{name}"));
        }
        ui.hear(State::SignedOut, None);
        ui.change(|ui| ui.sign_in.untold = true);
        ui.save(&format!("{kind}-sign-in-untold"));
        ui.hear(State::SigningIn, None);
        for provider in [Provider::GitHub, Provider::Google] {
            ui.change(|ui| {
                ui.sign_in.provider = provider;
                ui.sign_in.page = Some("https://example.com".into());
            });
            ui.save(&format!("{kind}-sign-in-waiting-{provider:?}"));
        }
    }
}

/// The whole way, over a real socket.
#[test]
fn signs_in_and_out_with_the_daemon() {
    let folder = daemon::tests::Folder::new();
    let fake = daemon::tests::Fake::default();
    let server = fake.serve(&folder.socket());
    let mut ui = Ui::open(WIDE);
    let connect = |ui: &mut Ui, daemon: Daemon| ui.window.update(&mut ui.cx, |ui, _, cx| ui.connect(daemon, cx)).unwrap();
    connect(&mut ui, folder.daemon());
    assert!(ui.change(|ui| ui.screen == Screen::SignIn && ui.sign_in.session.is_none()));
    ui.until(|ui| ui.screen == Screen::Home);
    ui.change(|ui| ui.data.sync.active.clear());
    ui.act(Act::SignOut);
    ui.until(|ui| ui.screen == Screen::SignIn);
    // "Continue with GitHub"
    ui.click(680., 421.);
    ui.until(|ui| ui.sign_in.page.as_deref() == Some("https://example.com/PROVIDER_GITHUB"));

    // Signing out can't work without the daemon, so it says so and stays.
    ui.hear(State::SignedIn(ada()), None);
    drop(server);
    ui.until(|ui| ui.sign_in.session.as_ref().is_some_and(|s| s.state == State::NotRunning));
    ui.act(Act::SignOut);
    ui.until(|ui| ui.toast.is_some());
    assert!(ui.change(|ui| ui.screen == Screen::Home));
}

/// An app at Home with a daemon that the test decides about.
struct Syncs {
    ui: Ui,
    fake: daemon::tests::Fake,
    _folder: daemon::tests::Folder,
    _server: tokio::runtime::Runtime,
}

impl Syncs {
    fn new() -> Self {
        let mut app = Self::with(daemon::tests::Fake::default());
        app.ui.until(|ui| ui.screen == Screen::Home && ui.news.how.is_some());
        app.ui.change(|ui| ui.go(Screen::Syncing));
        app
    }

    fn with(fake: daemon::tests::Fake) -> Self {
        Self::sized(WIDE, fake)
    }

    fn sized(size: (f32, f32), fake: daemon::tests::Fake) -> Self {
        let folder = daemon::tests::Folder::new();
        let server = fake.serve(&folder.socket());
        let mut ui = Ui::open(size);
        let daemon = folder.daemon();
        ui.window.update(&mut ui.cx, |ui, _, cx| ui.connect(daemon, cx)).unwrap();
        Self { ui, fake, _folder: folder, _server: server }
    }

    /// At the second step of setting up, with these libraries in the account.
    fn setting_up(libraries: &[&str]) -> Self {
        let fake = daemon::tests::Fake::on_a_new_computer();
        fake.account.lock().unwrap().libraries = libraries.iter().map(|name| library(name, None)).collect();
        let mut app = Self::with(fake);
        let n = libraries.len();
        app.ui.until(move |ui| ui.setup.libraries.len() == n);
        app.ui.click(SKIP_YOU.0, SKIP_YOU.1);
        assert!(app.ui.change(|ui| ui.setup.step == Step::Folders));
        app
    }

    /// The folders that the daemon was told to sync, and no others.
    fn folders(&self) -> Vec<String> {
        self.fake.user.lock().unwrap().folders.clone().unwrap_or_default()
    }

    /// Waits until these sync, and no others.
    fn syncs(&self, want: &[&str]) {
        for _ in 0..500 {
            if self.folders() == want {
                return;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
        assert_eq!(self.folders(), want);
    }

    fn update(&mut self, change: impl FnOnce(&mut Renao, &mut gpui::Context<Renao>)) {
        self.ui.window.update(&mut self.ui.cx, |ui, _, cx| change(ui, cx)).unwrap();
        self.ui.draw();
    }

    fn account<R>(&self, change: impl FnOnce(&mut daemon::sync::tests::Account) -> R) -> R {
        change(&mut self.fake.account.lock().unwrap())
    }

    /// Waits until the daemon was asked for exactly these things since the last time.
    fn asked(&mut self, want: &[&str]) {
        let account = self.fake.account.clone();
        self.ui.until(|_| account.lock().unwrap().asked.len() >= want.len());
        assert_eq!(std::mem::take(&mut account.lock().unwrap().asked), want);
    }

    /// Lists what's stuck, and waits until it's on the screen.
    fn stuck(&mut self, stuck: Vec<daemon::sync::Stuck>) {
        let n = stuck.len();
        self.account(|account| account.stuck(stuck));
        self.listed(move |ui| ui.data.sync.stuck.len() == n);
    }

    /// The lists come with a little delay, by the clock of the app.
    fn listed(&mut self, done: impl Fn(&Renao) -> bool) {
        for _ in 0..500 {
            self.ui.wait(600);
            if self.ui.change(|ui| done(ui)) {
                return;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
        panic!("it was never listed");
    }

    /// Presses the button of the one with this name.
    fn fix(&mut self, name: &str) {
        let stuck = self.ui.change(|ui| ui.data.sync.stuck.iter().find(|s| s.name == name).cloned());
        self.ui.fix(&stuck.expect("it isn't listed"));
    }

    /// Waits until it's said below a library why it doesn't sync.
    fn apart(&mut self, id: &str, why: &str) {
        self.ui.until(|ui| ui.setup.busy.is_none() && ui.libraries.apart.contains_key(id));
        assert_eq!(self.ui.change(|ui| libraries::reason(&ui.libraries.apart[id])), why);
        assert!(self.ui.change(|ui| ui.setup.problem.is_none()));
    }

    /// Waits until it's said about a folder why it isn't somewhere else, and forgets that.
    fn unmoved(&mut self, at: &str, to: &str, why: &str) {
        let at = std::path::Path::new(at);
        self.ui.until(|ui| ui.libraries.unmoved.contains_key(at));
        let (folder, said) = self.ui.change(|ui| ui.libraries.unmoved.remove(at)).unwrap();
        assert_eq!((crate::setup::folder_name(&folder).as_str(), libraries::reason(&said).as_str()), (to, why));
        assert!(self.ui.change(|ui| ui.toast.is_none()));
    }

    fn toast(&mut self, title: &str, detail: &str) {
        self.ui.until(|ui| ui.toast.is_some());
        let toast = self.ui.change(|ui| ui.toast.take()).unwrap();
        assert_eq!((toast.title.as_ref(), toast.detail.as_ref()), (title, detail));
    }
}

const PARK: &str = "/Users/priya/Renao/Harbour Park";
const DRAWINGS: &str = "/Users/priya/Renao/Harbour Park/Drawings";

fn on_disk(name: &str, size: u64, state: FileState) -> Entry {
    let now = jiff::Timestamp::now().as_second();
    Entry { name: name.into(), size, changed: Some(now), here: state != FileState::ToDownload, kind: Kind::File(state) }
}

fn folder_on_disk(name: &str, size: u64, counts: Counts) -> Entry {
    Entry { kind: Kind::Folder(counts), ..on_disk(name, size, FileState::Synced) }
}

/// Three libraries with the files that the designs show, one of them on a drive that isn't there.
impl Syncs {
    fn with_files(size: (f32, f32)) -> Self {
        let mut app = Self::sized(size, daemon::tests::Fake::default());
        app.ui.until(|ui| ui.screen == Screen::Home && ui.news.how.is_some());
        app.ui.change(|ui| ui.libraries.home = "/Users/priya".into());
        let all = |files| Counts { files, ..Counts::default() };
        app.disk(|disk| {
            use FileState::*;
            disk.put(PARK, vec![
                folder_on_disk("Drawings", 2_100_000_000, Counts { files: 18, to_upload: 3, ..Counts::default() }),
                folder_on_disk("Drone footage", 18_400_000_000, Counts { files: 6, to_download: 5, ..Counts::default() }),
                folder_on_disk("Reference photos", 3_600_000_000, all(140)),
                on_disk("Contractor invoice 0418.pdf", 340_000, Synced),
                on_disk("Night lighting sketch.psd", 96_000_000, Waits(Reason::Failing)),
                on_disk("Site survey 2026.pdf", 212_000_000, ToDownload),
                on_disk("Soil report.docx", 1_200_000, ToDownload),
            ]);
            disk.put(DRAWINGS, vec![
                folder_on_disk("Details", 71_000_000, all(6)),
                folder_on_disk("Superseded", 1_700_000_000, all(5)),
                on_disk("Drainage layout.dwg", 36_000_000, Synced),
                on_disk("Lighting layout.dwg", 41_000_000, Synced),
                on_disk("Paving setting-out.dwg", 58_000_000, ToUpload),
                on_disk("Planting plan v7.dwg", 48_000_000, TwoEdits),
                on_disk("Section through lawn.dwg", 29_000_000, Synced),
                on_disk("Tree pit detail.pdf", 3_400_000, Synced),
                on_disk("Walkway option B.dwg", 46_000_000, ToUpload),
            ]);
            disk.put(&format!("{DRAWINGS}/Details"), vec![on_disk("Bench.dwg", 2_000_000, Synced)]);
            disk.put(&format!("{DRAWINGS}/Superseded"), Vec::new());
            disk.put("/Users/priya/Documents/Plant library", vec![folder_on_disk("Trees", 14_000_000_000, all(1120))]);
        });
        app.account(|account| {
            account.libraries = vec![
                library("Harbour Park", Some(PARK)),
                library("Old projects", None),
                library("Site archive", None),
            ];
            for path in LIBRARIES {
                account.syncs(path.as_ref(), path.starts_with("/Volumes"));
            }
        });
        app._server.block_on(app.fake.sync_only(LIBRARIES.map(String::from).into()));
        app.ui.until(|ui| ui.data.settings.folders.len() == 3 && ui.news.how.as_ref().is_some_and(|how| how.folders.len() == 3));
        app.ui.until(|ui| ui.listing(PARK.as_ref()).is_some() && ui.used_here().is_some());
        app
    }

    fn disk<R>(&self, change: impl FnOnce(&mut daemon::files::tests::Disk) -> R) -> R {
        change(&mut self.fake.disk.lock().unwrap())
    }

    /// Opens a folder and waits until it's listed.
    fn enter(&mut self, at: &str) {
        self.ui.change(|ui| ui.open_folder(at.into()));
        self.ui.until(|ui| ui.listing(at.as_ref()).is_some());
    }

    /// Lists the open folder again after a test changed what's in it.
    fn look(&mut self, at: &str, entries: Vec<Entry>) {
        let n = entries.len();
        self.disk(|disk| disk.put(at, entries));
        self.ui.change(|ui| ui.list_again());
        self.ui.until(|ui| ui.entries(at.as_ref()).len() == n);
    }

    fn select(&mut self, files: &[&str]) {
        self.ui.change(|ui| ui.selected = names(files));
    }

    /// Waits until the daemon was asked to change something, and that it was exactly this.
    fn did(&mut self, want: &[&str]) {
        let disk = self.fake.disk.clone();
        self.ui.until(|_| disk.lock().unwrap().asked.len() >= want.len());
        assert_eq!(disk.lock().unwrap().asked(), want);
    }

    fn undo(&mut self) {
        self.ui.until(|ui| ui.toast.as_ref().is_some_and(|toast| toast.undo.is_some()));
        self.update(|ui, cx| ui.undo(cx));
    }
}

const LIBRARIES: [&str; 3] = [PARK, "/Users/priya/Documents/Plant library", "/Volumes/Work/Photos"];

fn library(name: &str, folder: Option<&str>) -> daemon::sync::Library {
    daemon::sync::Library { id: name.to_lowercase(), name: name.into(), folder: folder.map(Into::into) }
}

fn waits(folder: &std::path::Path, path: &str, reason: Reason) -> daemon::sync::Stuck {
    daemon::sync::Stuck {
        folder: folder.into(),
        path: path.into(),
        what: daemon::sync::What::Upload,
        reason,
        computers: if reason == Reason::TwoEdits { vec!["iMac".into()] } else { Vec::new() },
        size: 2_100_000_000,
        kept: 0,
        retry_at: None,
        other: String::new(),
    }
}

#[test]
fn pausing_and_the_speed_are_up_to_the_daemon() {
    let mut app = Syncs::new();
    app.ui.act(Act::Pause);
    app.ui.until(|ui| ui.data.sync.paused);
    app.ui.act(Act::Pause);
    app.ui.until(|ui| !ui.data.sync.paused);
    app.asked(&["pause", "resume"]);
    let speed = |ui: &mut Ui, label: &'static str| {
        ui.window.update(&mut ui.cx, |ui, _, cx| ui.choose_option("speed".into(), label.into(), cx)).unwrap();
    };
    speed(&mut app.ui, "5 MB per second");
    app.ui.until(|ui| ui.picked("speed", "") == "5 MB per second");
    app.asked(&["limit 5000000"]);

    // What didn't work stays as it was, and that's said.
    app.account(|account| account.refuses = Some(tonic::Code::Internal));
    app.ui.act(Act::Pause);
    app.toast("Couldn't pause syncing", "Try again in a moment");
    speed(&mut app.ui, "No limit");
    app.toast("Couldn't change the upload speed", "Try again in a moment");
    assert!(app.ui.change(|ui| !ui.data.sync.paused && ui.picked("speed", "") == "5 MB per second"));
}

#[test]
fn files_that_wait_have_a_way_out() {
    let things = Things::new("waiting");
    let folder = things.folder("Projects");
    std::fs::write(folder.join("photo.jpg"), "a").unwrap();
    std::fs::write(folder.join("photo 2.jpg"), "b").unwrap();
    let mut app = Syncs::new();
    let taken = daemon::sync::Stuck { other: "Photo.jpg".into(), ..waits(&folder, "photo.jpg", Reason::NameTaken) };
    app.stuck(vec![
        taken,
        waits(&folder, "slow.mov", Reason::Failing),
        waits(&folder, "Archive/new/x.zip", Reason::Unwritable),
        waits(&folder, "big.mov", Reason::StorageFull),
        waits(&folder, "huge.dmg", Reason::TooLarge),
    ]);

    app.fix("slow.mov");
    app.asked(&[&format!("try {}", folder.join("slow.mov").display())]);
    // The closest folder that's there.
    app.fix("x.zip");
    assert_eq!(app.ui.change(|ui| std::mem::take(&mut ui.opened)), std::slice::from_ref(&folder));
    app.fix("big.mov");
    assert!(app.ui.change(|ui| ui.dialog == Some(Dialog::Settings(Tab::Account))));
    app.ui.press("escape");
    app.fix("huge.dmg");
    assert!(app.ui.change(|ui| ui.dialog.is_none()));

    // The next free name is filled in. One that's taken says so, and the dialog stays.
    app.fix("photo.jpg");
    assert_eq!(app.ui.change(|ui| ui.typed("new-name").to_string()), "photo 3.jpg");
    let asked = format!("rename {} to photo 3.jpg", folder.join("photo.jpg").display());
    for (code, problem) in [
        (tonic::Code::AlreadyExists, "There's already a file called photo 3.jpg"),
        (tonic::Code::InvalidArgument, "A file can't be called that"),
    ] {
        app.account(|account| account.refuses = Some(code));
        app.ui.press("enter");
        app.ui.until(|ui| ui.name_problem.as_deref() == Some(problem));
        app.asked(&[&asked]);
    }
    app.account(|account| account.refuses = None);
    app.ui.press("enter");
    app.ui.until(|ui| ui.dialog.is_none());
    app.asked(&[&asked]);
    assert!(app.ui.change(|ui| ui.toast.is_none()));
}

fn edit(number: i64, computer: &str, here: bool) -> daemon::sync::Version {
    let size = 1_000_000 * number as u64;
    daemon::sync::Version { number, size, computer: computer.into(), here, other_edit: here, newest: !here, ..Default::default() }
}

#[test]
fn one_of_two_edits_is_chosen() {
    let things = Things::new("edits");
    let folder = things.folder("Harbour Park");
    std::fs::write(folder.join("Avenue.png"), picture::tests::sample(40, 30, 10, image::ImageFormat::Png)).unwrap();
    let mut app = Syncs::new();
    let at = |name: &str| folder.join(name).display().to_string();
    app.account(|account| {
        account.syncs(&folder, false);
        account.versions(&at("Avenue.png"), vec![edit(7, "MacBook Pro", true), edit(6, "iMac", false)]);
        account.versions(&at("b.txt"), vec![edit(3, "MacBook Pro", true), edit(2, "iMac", false)]);
        account.versions(&at("c.txt"), vec![edit(5, "MacBook Pro", true), edit(4, "iMac", false)]);
    });
    let all = ["Avenue.png", "b.txt", "c.txt"].map(|name| waits(&folder, name, Reason::TwoEdits));
    app.stuck(all.to_vec());

    app.fix("Avenue.png");
    app.ui.until(|ui| ui.edits.as_ref().is_some_and(|edits| edits.sides[0].picture.is_some()));
    app.ui.change(|ui| {
        let sides = &ui.edits.as_ref().unwrap().sides;
        assert_eq!((sides[0].version, sides[0].beside.as_deref()), (7, Some("Avenue (MacBook Pro).png")));
        assert_eq!((sides[1].computer.as_deref(), sides[1].beside.as_deref()), (Some("iMac"), None));
        assert!(sides[1].detail.ends_with(", 6 MB"), "{}", sides[1].detail);
        // Nothing can get lost unless somebody asks for it.
        assert_eq!(ui.choice, 2);
        // The daemon can't merge them.
        let buttons: Vec<_> = ui.edits.as_ref().unwrap().choices().into_iter().map(|(_, _, button)| button).collect();
        assert_eq!(buttons, [format!("Keep {}'s", sync::HERE).as_str(), "Keep iMac's", "Keep both"]);
        assert!(ui.data.sync.conflict.is_none());
    });
    app.account(|account| account.asked.clear());
    app.ui.press("escape");

    let choose = |app: &mut Syncs, name: &str, choice: usize, all: bool| {
        app.fix(name);
        app.ui.change(|ui| (ui.choice, ui.ticks) = (choice, vec![all]));
        app.ui.window.update(&mut app.ui.cx, |ui, _, cx| ui.settle_edits(cx)).unwrap();
        assert!(app.ui.change(|ui| ui.dialog.is_none()));
    };
    choose(&mut app, "b.txt", 1, false);
    app.asked(&[&format!("settle {} theirs iMac", at("b.txt"))]);
    app.listed(|ui| ui.data.sync.stuck.len() == 2);
    choose(&mut app, "c.txt", 0, false);
    app.asked(&[&format!("settle {} mine", at("c.txt"))]);
    // The pretend daemon knows no folder, so it says that it's still syncing.
    app.stuck(all.to_vec());
    choose(&mut app, "c.txt", 2, true);
    app.asked(&[&format!("settle {} both", folder.display())]);
    app.toast("Harbour Park is still syncing", "Try again in a moment");

    app.account(|account| account.refuses = Some(tonic::Code::FailedPrecondition));
    choose(&mut app, "c.txt", 2, false);
    app.toast("Couldn't choose for c.txt", "Can't reach the server");
}

#[test]
fn a_choice_settled_elsewhere_closes() {
    let mut app = Syncs::new();
    let folder = std::path::Path::new("/a");
    app.account(|account| account.versions("/a/x.txt", vec![edit(7, "iMac", false)]));
    app.stuck(vec![waits(folder, "x.txt", Reason::TwoEdits)]);
    app.fix("x.txt");
    assert!(app.ui.change(|ui| ui.edits.is_some()));
    app.ui.until(|ui| ui.dialog.is_none());
}

/// Files with two edits, as the daemon lists them.
fn two_edits_of(names: &[(&str, &[&str])]) -> Vec<data::Stuck> {
    let one = |(name, computers): &(&str, &[&str])| data::Stuck {
        name: name.to_string().into(),
        fix: Some(data::Fix::Choose),
        at: Some(format!("/Users/priya/Harbour Park/{name}").into()),
        computers: computers.iter().map(|name| name.to_string().into()).collect(),
        ..Default::default()
    };
    names.iter().map(one).collect()
}

const FIVE_EDITS: [(&str, &[&str]); 5] = [
    ("Avenue.jpg", &["iMac"]),
    ("Soil report.docx", &["iMac", "Mac mini"]),
    ("Site plan.dwg", &["iMac"]),
    ("Paving options.pptx", &["iMac"]),
    ("Bench detail.skp", &["iMac"]),
];

#[test]
fn two_edits_can_be_settled_from_home() {
    let things = Things::new("home-edits");
    let folder = things.folder("Projects");
    let mut app = Syncs::new();
    let twice = |name: &str| waits(&folder, name, Reason::TwoEdits);
    app.stuck(vec![waits(&folder, "slow.mov", Reason::Failing), twice("a.jpg"), twice("b.jpg"), twice("c.jpg")]);
    let b = folder.join("b.jpg").display().to_string();
    app.account(|account| account.versions(&b, vec![edit(3, "MacBook Pro", true), edit(2, "iMac", false)]));
    app.ui.change(|ui| ui.go(Screen::Home));
    app.ui.save("wide-home-edits-with-a-daemon");
    app.ui.click(HOME_SECOND.0, HOME_SECOND.1);
    app.ui.change(|ui| {
        assert_eq!(ui.dialog, Some(Dialog::Edits));
        assert_eq!(ui.edits.as_ref().unwrap().at, folder.join("b.jpg"));
        ui.close_dialog();
    });
    app.ui.click(HOME_THIRD.0, HOME_THIRD.1);
    assert!(app.ui.change(|ui| ui.screen == Screen::Syncing));
}

#[test]
fn says_that_syncing_isnt_running() {
    let mut app = Syncs::new();
    assert!(app.ui.change(|ui| ui.data.online && !ui.data.sync.stopped));
    app.ui.hear(State::NotRunning, None);
    app.ui.change(|ui| ui.sync_changed(None));
    assert!(app.ui.change(|ui| ui.data.sync.stopped));
    // There's nothing to pause.
    app.ui.click(PAUSE.0, PAUSE.1);
    app.asked(&[]);
    app.ui.hear(State::SignedIn(ada()), None);
    assert!(app.ui.change(|ui| !ui.data.sync.stopped));
}

#[test]
fn a_folder_that_moved_is_found() {
    let mut app = Syncs::new();
    app.account(|account| {
        account.libraries = vec![library("other", None), library("drawings", Some("/Volumes/Work/Drawings"))];
        account.syncs("/Volumes/Work/Drawings".as_ref(), true);
    });
    app.ui.until(|ui| ui.data.sync.away.len() == 1);
    let found = |app: &mut Syncs, was: &str| {
        let away = data::SyncFolder::at(was.as_ref());
        app.ui.window.update(&mut app.ui.cx, |ui, _, cx| ui.folder_found(away, "/b/Drawings".into(), cx)).unwrap();
    };
    found(&mut app, "/Volumes/Work/Drawings");
    app.asked(&["connect drawings /b/Drawings instead"]);
    // What's wrong is said in its row, until it's tried again.
    app.account(|account| {
        account.problem = Some(daemon::sync::tests::cant_open("/b/Drawings"));
        account.libraries[1].folder = Some("/Volumes/Work/Drawings".into());
    });
    found(&mut app, "/Volumes/Work/Drawings");
    app.ui.until(|ui| !ui.libraries.unmoved.is_empty());
    app.ui.save("wide-cant-use-the-folder-with-a-daemon");
    app.unmoved("/Volumes/Work/Drawings", "Drawings", "Renao isn't allowed to open it");
    app.account(|account| {
        account.refuses = Some(tonic::Code::Unavailable);
        account.asked.clear();
    });
    found(&mut app, "/Volumes/Work/Drawings");
    app.ui.until(|ui| !ui.libraries.unmoved.is_empty());
    assert!(app.ui.change(|ui| ui.toast.is_none()));
    app.account(|account| {
        account.refuses = None;
        account.now(|how| how.folders.clear());
    });
    app.ui.until(|ui| ui.data.sync.away.is_empty());
    assert!(app.ui.change(|ui| ui.libraries.unmoved.is_empty()), "it's there again");
    found(&mut app, "/Volumes/Gone");
    app.toast("Couldn't connect Gone", "Its library isn't in your account any more");
}

#[test]
fn being_offline_shows_what_waits() {
    let things = Things::new("offline");
    things.file("plan.dwg", b"plan");
    let mut app = Syncs::new();
    let waiting = |path: &str, added| daemon::sync::Waiting { folder: things.0.clone(), path: path.into(), size: 48_000_000, added };
    app.account(|account| {
        account.waiting = vec![waiting("plan.dwg", false), waiting("gone.txt", true)];
        account.now(|how| how.offline = true);
    });
    app.listed(|ui| !ui.data.online && ui.data.offline.waiting.len() == 2);
    app.ui.change(|ui| {
        let [plan, gone] = ui.data.offline.waiting.as_slice() else { panic!() };
        assert_eq!((plan.name.as_ref(), plan.size.as_ref()), ("plan.dwg", "48 MB"));
        assert!(plan.note.starts_with("Edited ") && gone.note.is_empty(), "{}", plan.note);
    });
    app.ui.save("wide-offline-with-a-daemon");
    app.account(|account| account.now(|how| how.offline = false));
    app.ui.until(|ui| ui.data.online);
}

/// Presses what "Put back" or a question would.
fn in_deleted(app: &mut Syncs, wanted: &[String]) {
    app.ui.change(|ui| ui.go(Screen::Deleted));
    let n = wanted.len();
    app.ui.until(move |ui| ui.data.deleted.len() >= n);
    app.ui.change(|ui| ui.selected = wanted.iter().map(|at| at.clone().into()).collect());
}

fn gone(path: &str) -> daemon::sync::Deleted {
    let at = jiff::Timestamp::now().as_second();
    daemon::sync::Deleted { folder: "/a/Harbour Park".into(), path: path.into(), size: 48_000_000, at, gone_at: at + 29 * 86_400 }
}

#[test]
fn deleted_files_are_put_back() {
    let mut app = Syncs::new();
    let all = ["Old/plan.dwg", "New/plan.dwg", "x.txt"];
    app.account(|account| account.deleted(all.map(gone).to_vec()));
    let at = all.map(|path| format!("/a/Harbour Park/{path}"));
    // None of the sample's.
    in_deleted(&mut app, &at[..1]);
    assert_eq!(app.ui.change(|ui| ui.data.deleted.len()), 3);
    app.ui.save("wide-deleted-with-a-daemon");

    // Only the one that's chosen, although another has its name.
    app.ui.act(Act::PutBack);
    app.asked(&[&format!("restore {} 0", at[0])]);
    app.toast("plan.dwg is back in Old", "");
    app.listed(|ui| ui.data.deleted.len() == 2);

    // What the daemon can't do isn't there.
    in_deleted(&mut app, &at[1..]);
    app.ui.act(Act::DeleteForGood);
    app.ui.act(Act::PutBackIn);
    assert!(app.ui.change(|ui| ui.dialog.is_none() && ui.data.deleted.len() == 2));

    for (code, why) in [
        (tonic::Code::AlreadyExists, "Another file has its name now"),
        (tonic::Code::InvalidArgument, "Another file has its name now"),
        (tonic::Code::NotFound, "It isn't there any more"),
        (tonic::Code::FailedPrecondition, "It's still syncing. Try again in a moment"),
    ] {
        app.account(|account| account.refuses = Some(code));
        in_deleted(&mut app, &at[1..2]);
        app.ui.act(Act::PutBack);
        app.toast("Couldn't put back plan.dwg", why);
    }
    app.account(|account| {
        account.refuses = None;
        account.asked.clear();
    });
    in_deleted(&mut app, &at[1..]);
    app.ui.act(Act::PutBack);
    app.asked(&[&format!("restore {} 0", at[1]), &format!("restore {} 0", at[2])]);
    app.toast("2 files put back", "");
    app.listed(|ui| ui.data.deleted.is_empty());
}

#[test]
fn a_file_goes_back_to_an_old_version() {
    let mut app = Syncs::new();
    let at = "/a/Harbour Park/Bench detail.skp";
    app.account(|account| {
        account.syncs("/a/Harbour Park".as_ref(), false);
        let version = |number: i64, newest| daemon::sync::Version { number, newest, id: number.to_string(), ..edit(number, "iMac", false) };
        // Somebody's other edit can be newer than what the file is.
        account.versions(at, vec![daemon::sync::Version { other_edit: true, ..version(8, false) }, version(7, true), version(4, false)]);
        account.deleted(vec![gone("Bench detail.skp")]);
    });
    in_deleted(&mut app, &[at.into()]);
    app.ui.press("cmd-y");
    app.ui.until(|ui| ui.screen == Screen::Versions(at.into()));
    app.ui.save("wide-versions-with-a-daemon");
    // It starts at what the file is now.
    assert_eq!(app.ui.change(|ui| ui.version), 1);

    app.ui.act(Act::GoBack(2));
    assert_eq!(app.ui.change(|ui| ui.dialog.clone()), Some(Dialog::GoBack(at.into(), 2)));
    app.ui.save("wide-go-back-with-a-daemon");
    app.ui.answer();
    app.asked(&[&format!("restore {at} 4")]);
    app.toast("Bench detail.skp is back at version 4", "");

    app.account(|account| account.refuses = Some(tonic::Code::FailedPrecondition));
    app.ui.act(Act::GoBack(2));
    app.ui.answer();
    app.toast("Couldn't go back to version 4", "It's still syncing. Try again in a moment");
    app.account(|account| {
        account.refuses = None;
        account.stuck(vec![waits("/a/Harbour Park".as_ref(), "Bench detail.skp", Reason::TwoEdits)]);
    });
    app.listed(|ui| ui.data.sync.stuck.len() == 1);
    app.account(|account| account.refuses = Some(tonic::Code::FailedPrecondition));
    app.ui.act(Act::GoBack(2));
    app.ui.answer();
    app.toast("Couldn't go back to version 4", "Choose between its two edits first");

    // New versions show up by themselves.
    app.account(|account| {
        account.refuses = None;
        account.versions(at, vec![edit(9, "iMac", false)]);
        account.stuck(Vec::new());
    });
    app.listed(|ui| ui.data.versions[at].versions.len() == 1);
    assert_eq!(app.ui.change(|ui| ui.version), 0);
}

/// The list grows at the top, so the same place is another version then.
#[test]
fn going_back_means_the_version_that_was_chosen() {
    let mut app = Syncs::new();
    let at = "/a/Harbour Park/Bench detail.skp";
    let versions = |from: i64| (1..=from).rev().map(|number| edit(number, "iMac", false)).collect::<Vec<_>>();
    app.account(|account| account.versions(at, versions(3)));
    app.update(|ui, cx| ui.open_history(at.into(), cx));
    app.ui.until(|ui| ui.screen == Screen::Versions(at.into()));
    app.ui.act(Act::GoBack(1));
    app.account(|account| {
        account.versions(at, versions(4));
        account.stuck(Vec::new());
    });
    app.listed(|ui| ui.data.versions[at].versions.len() == 4);
    assert_eq!(app.ui.change(|ui| ui.dialog.clone()), Some(Dialog::GoBack(at.into(), 2)));
    app.ui.answer();
    app.asked(&[&format!("restore {at} 2")]);

    // The same for a menu, which closes if its version is gone.
    app.ui.change(|ui| ui.open_menu_at(MenuKind::Version(2), 400., 300.));
    for (now, want) in [(versions(5), Some(MenuKind::Version(3))), (versions(1), None)] {
        let n = now.len();
        app.account(|account| {
            account.versions(at, now);
            account.stuck(Vec::new());
        });
        app.listed(|ui| ui.data.versions[at].versions.len() == n);
        assert!(app.ui.change(|ui| ui.menu.as_ref().map(|menu| menu.kind.clone())) == want);
    }
}

#[test]
fn files_are_forgotten_after_signing_out() {
    let mut app = Syncs::new();
    let at = "/a/Harbour Park/Bench detail.skp";
    app.account(|account| {
        account.syncs("/a/Harbour Park".as_ref(), false);
        account.versions(at, vec![edit(1, "iMac", false)]);
        account.deleted(vec![gone("Bench detail.skp")]);
    });
    in_deleted(&mut app, &[at.into()]);
    app.ui.press("cmd-y");
    app.ui.until(|ui| ui.screen == Screen::Versions(at.into()));
    app.ui.change(|ui| ui.session_changed(Session { state: State::SignedOut, ..ui.sign_in.session.clone().unwrap() }));
    assert!(app.ui.change(|ui| ui.screen == Screen::SignIn && ui.data.deleted.is_empty() && !ui.page.listed));
    assert!(app.ui.change(|ui| !ui.data.versions.contains_key(at)));
}

#[test]
fn a_synced_file_has_a_menu() {
    let things = Things::new("synced-menu");
    let file = things.file("Fee proposal.xlsx", b"fee");
    let mut app = Syncs::new();
    let finished = |path: &str| daemon::sync::Finished { folder: things.0.clone(), path: path.into(), size: 88_000, down: false, at: jiff::Timestamp::now().as_second() };
    let at = file.display().to_string();
    app.account(|account| {
        account.versions(&at, vec![edit(1, "iMac", false)]);
        account.finished(vec![finished("Fee proposal.xlsx")]);
    });
    app.listed(|ui| ui.data.sync.finished.len() == 1);
    let open = |app: &mut Syncs| {
        app.ui.down(MouseButton::Right, SYNCED.0, SYNCED.1);
        assert!(app.ui.change(|ui| ui.menu.as_ref().is_some_and(|menu| menu.kind == MenuKind::Synced(file.clone()))));
    };
    open(&mut app);
    app.ui.save("wide-synced-menu-with-a-daemon");
    app.ui.click(SYNCED.0 + 60., SYNCED.1 + 48.);
    assert_eq!(app.ui.change(|ui| std::mem::take(&mut ui.opened)), std::slice::from_ref(&file));
    assert!(app.ui.change(|ui| ui.menu.is_none()));

    open(&mut app);
    app.ui.press("cmd-y");
    app.ui.until(|ui| ui.screen == Screen::Versions(at.clone().into()));
    // None of the sample's libraries has it.
    assert!(app.ui.change(|ui| ui.menu.is_none() && !ui.in_library()));
    app.ui.change(|ui| ui.go(Screen::Versions("Planting plan v7.dwg".into())));
    assert!(app.ui.change(|ui| ui.in_library()));
}

#[test]
fn a_version_gets_a_name() {
    let mut app = Syncs::new();
    let at = "/a/Harbour Park/Bench detail.skp";
    app.account(|account| {
        account.syncs("/a/Harbour Park".as_ref(), false);
        let named = daemon::sync::Version { title: "Final".into(), ..edit(4, "iMac", false) };
        account.versions(at, vec![edit(7, "iMac", false), named, daemon::sync::Version { number: 0, ..edit(1, "iMac", false) }]);
    });
    app.update(|ui, cx| ui.open_history(at.into(), cx));
    app.ui.until(|ui| ui.screen == Screen::Versions(at.into()));
    app.ui.click(NAME_VERSION.0, NAME_VERSION.1);
    assert_eq!(app.ui.change(|ui| ui.dialog.clone()), Some(Dialog::NameVersion(at.into(), 7)));
    // Without a name there's nothing to save.
    app.ui.press("enter");
    assert!(app.ui.change(|ui| ui.dialog.is_some()));
    app.ui.write("Sent to Lena");
    app.account(|account| account.refuses = Some(tonic::Code::FailedPrecondition));
    app.ui.press("enter");
    app.toast("Couldn't name version 7", "Can't reach the server");
    assert!(app.ui.change(|ui| ui.dialog.is_some()), "the name isn't lost");
    app.account(|account| {
        account.refuses = None;
        account.asked.clear();
    });
    app.ui.press("enter");
    app.ui.until(|ui| ui.dialog.is_none());
    app.asked(&[&format!("name {at} 7 Sent to Lena")]);
    app.listed(|ui| ui.data.versions[at].versions[0].title == "Sent to Lena");

    // A name can be changed, or taken away.
    app.ui.act(Act::NameVersion(1));
    assert_eq!(app.ui.change(|ui| ui.typed("version-name").to_string()), "Final");
    app.ui.change(|ui| ui.fill("version-name", "", false));
    app.ui.press("enter");
    app.asked(&[&format!("name {at} 4 ")]);
    app.ui.until(|ui| ui.dialog.is_none());
    // The server doesn't have the last one yet.
    app.ui.act(Act::NameVersion(2));
    assert!(app.ui.change(|ui| ui.dialog.is_none()));
    // It can't be longer than the server lets it.
    app.ui.act(Act::NameVersion(0));
    app.ui.write(&"ü".repeat(120));
    assert_eq!(app.ui.change(|ui| ui.typed("version-name").chars().count()), 100);
}

#[test]
fn a_file_without_versions_says_so() {
    let mut app = Syncs::new();
    app.account(|account| account.deleted(vec![gone("x.txt")]));
    in_deleted(&mut app, &["/a/Harbour Park/x.txt".into()]);
    app.ui.press("cmd-y");
    app.toast("Couldn't open the history of x.txt", "It isn't there any more");
    assert!(app.ui.change(|ui| ui.screen == Screen::Deleted));
}

#[test]
fn setting_up_with_libraries() {
    let things = Things::new("libraries");
    let (drawings, photos) = (things.folder("drawings"), things.folder("Photos"));
    let mut app = Syncs::setting_up(&["Projects", "Personal", "Drawings"]);
    let titles = |ui: &Renao| ui.which_options().into_iter().map(|(_, title, detail)| format!("{title}: {detail}")).collect::<Vec<_>>();
    // Nothing comes here unless somebody asks for it.
    app.update(|ui, cx| ui.start_syncing(cx));
    assert!(app.ui.change(|ui| ui.screen == Screen::Setup && ui.setup.libraries.iter().all(|l| !l.on)));
    app.ui.save("wide-setup-libraries-with-a-daemon");
    app.update(|ui, _| ui.tick_library(0));

    // The one with the same name comes first.
    app.update(|ui, cx| ui.add_folders(vec![drawings.clone(), photos.clone()], cx));
    app.ui.until(|ui| ui.libraries.queue.len() == 2);
    app.ui.change(|ui| {
        assert_eq!(titles(ui), ["Drawings: In your account, with the same name", "Personal: In your account", "A new library: If it isn't one of these"]);
        assert_eq!(ui.choice, 0);
    });
    app.update(|ui, cx| ui.which_chosen(cx));
    app.ui.change(|ui| {
        assert_eq!(titles(ui), ["Personal: In your account", "A new library: If it isn't one of these"]);
        assert_eq!(ui.choice, 1, "no library has its name");
    });
    app.update(|ui, cx| ui.which_chosen(cx));
    assert!(app.ui.change(|ui| ui.libraries.queue.is_empty() && ui.setup.folders.len() == 1));
    app.ui.save("wide-setup-libraries-chosen");

    // What went right stays when something else goes wrong.
    app.account(|account| account.refuses = Some(tonic::Code::Internal));
    app.update(|ui, cx| ui.start_syncing(cx));
    app.apart("projects", "That didn't work. Try again");
    app.apart("drawings", "That didn't work. Try again");
    app.account(|account| {
        account.refuses = None;
        account.asked.clear();
    });
    app.update(|ui, cx| ui.start_syncing(cx));
    app.ui.until(|ui| ui.screen == Screen::Home);
    app.asked(&["connect projects", &format!("connect drawings {}", drawings.display())]);
    let made = "/Users/ada/Renao/Projects".to_string();
    assert_eq!(app.folders(), [made, drawings.display().to_string(), photos.display().to_string()]);
}

#[test]
fn only_libraries_need_no_other_folders() {
    let mut app = Syncs::setting_up(&["Projects"]);
    app.update(|ui, _| ui.tick_library(0));
    app.account(|account| {
        account.problem = Some(daemon::sync::tests::cant_open("/Users/ada/Renao/Projects"));
    });
    app.update(|ui, cx| ui.start_syncing(cx));
    app.apart("projects", "Renao isn't allowed to open it");
    app.account(|account| account.problem = None);
    app.update(|ui, cx| ui.start_syncing(cx));
    app.ui.until(|ui| ui.screen == Screen::Home);
    assert_eq!(app.folders(), ["/Users/ada/Renao/Projects"]);
}

/// In setup, with Projects connected and Personal not, because something went wrong.
fn half_connected() -> Syncs {
    let mut app = Syncs::setting_up(&["Projects", "Personal"]);
    app.update(|ui, _| {
        ui.tick_library(0);
        ui.tick_library(1);
    });
    let personal = "/Users/ada/Renao/Personal";
    app.account(|account| {
        account.problem = Some(daemon::sync::tests::cant_open(personal));
        account.only_for = Some("personal");
    });
    app.update(|ui, cx| ui.start_syncing(cx));
    app.apart("personal", "Renao isn't allowed to open it");
    assert_eq!(app.folders(), ["/Users/ada/Renao/Projects"]);
    app.account(|account| {
        account.problem = None;
        account.asked.clear();
    });
    app
}

#[test]
fn what_connected_in_setup_stays_connected() {
    let mut app = half_connected();
    app.update(|ui, cx| ui.start_syncing(cx));
    app.ui.until(|ui| ui.screen == Screen::Home);
    app.asked(&["connect personal"]);
    app.syncs(&["/Users/ada/Renao/Projects", "/Users/ada/Renao/Personal"]);
}

/// A folder that leaves the list starts anew when it comes back.
#[test]
fn folders_that_sync_already_stay_in_setup() {
    let mut app = Syncs::setting_up(&["Projects"]);
    app.account(|account| account.libraries = vec![library("Projects", Some("/a/Projects"))]);
    app.update(|ui, _| {
        ui.folders_changed(Folders { paths: vec!["/a/Projects".into(), "/a/Other".into()], chosen: false, user: None });
        ui.start_setup();
        ui.setup.step = Step::Folders;
    });
    app.ui.until(|ui| ui.setup.libraries.len() == 1);
    app.ui.change(|ui| {
        assert!(ui.setup.libraries[0].on);
        assert_eq!(ui.setup.folders.iter().map(|folder| folder.name.as_ref()).collect::<Vec<_>>(), ["Other"], "it's only there once");
        ui.tick_library(0);
    });
    app.update(|ui, cx| ui.start_syncing(cx));
    app.ui.until(|ui| ui.screen == Screen::Home);
    app.asked(&[]);
    assert_eq!(app.account(|account| account.lists.clone()), [["/a/Other"]]);
}

#[test]
fn an_unticked_library_stops_syncing_in_setup() {
    let mut app = half_connected();
    app.update(|ui, _| ui.tick_library(0));
    app.update(|ui, cx| ui.start_syncing(cx));
    app.ui.until(|ui| ui.screen == Screen::Home);
    app.asked(&["connect personal"]);
    app.syncs(&["/Users/ada/Renao/Personal"]);
}

#[test]
fn a_connected_library_moves_in_setup() {
    let things = Things::new("moves-in-setup");
    let to = things.folder("Projects");
    let mut app = half_connected();
    app.update(|ui, _| {
        ui.place_library(0, to.clone());
        // Two libraries can't be in one folder.
        ui.place_library(1, to.clone());
    });
    app.update(|ui, cx| ui.start_syncing(cx));
    app.ui.until(|ui| ui.screen == Screen::Home);
    app.asked(&[&format!("connect projects {}", to.display()), "connect personal"]);
    app.syncs(&[&to.display().to_string(), "/Users/ada/Renao/Personal"]);
}

/// Settings, with one library here and one that isn't.
fn in_folder_settings(here: &str) -> Syncs {
    let mut app = Syncs::new();
    app.account(|account| account.libraries = vec![library("Projects", Some(here)), library("Personal", None)]);
    let paths = vec![here.into()];
    app.update(|ui, cx| ui.change_folders(paths, cx));
    app.ui.until(|ui| ui.data.settings.folders.len() == 1);
    app.ui.change(|ui| ui.open(Dialog::Settings(Tab::Folders)));
    app.ui.until(|ui| ui.elsewhere().len() == 1);
    app
}

#[test]
fn a_library_syncs_here_from_settings() {
    let mut app = in_folder_settings("/a/Projects");
    app.ui.save("wide-folder-settings-with-a-daemon");
    let personal = app.ui.change(|ui| ui.elsewhere()[0].clone());
    app.update(|ui, cx| ui.sync_here(&personal, cx));
    app.asked(&["connect personal"]);
    app.account(|account| account.problem = Some(daemon::sync::tests::needs_folder()));
    app.update(|ui, cx| ui.sync_here(&personal, cx));
    app.apart("personal", "Its folder has files in it already");
    assert!(app.ui.change(|ui| ui.toast.is_none()), "it's said in the list");
    app.ui.save("wide-folder-settings-cant-connect-with-a-daemon");

    // Nobody would see it there once Settings is closed.
    app.ui.change(|ui| ui.close_dialog());
    assert!(app.ui.change(|ui| ui.libraries.apart.is_empty()));
    app.update(|ui, cx| ui.sync_here(&personal, cx));
    app.toast("Couldn't connect Personal", "There's something in its folder already");
}

#[test]
fn a_new_folder_in_settings_is_one_of_the_libraries() {
    let things = Things::new("new-in-settings");
    let (a, b) = (things.folder("a"), things.folder("b"));
    let mut app = in_folder_settings("/a/Projects");
    let both = vec![a.clone(), b.clone()];
    app.update(|ui, cx| ui.add_sync_folders(both, cx));
    assert!(app.ui.change(|ui| ui.dialog == Some(Dialog::WhichLibrary) && ui.choice == 1));
    app.ui.save("wide-which-library-with-a-daemon");
    app.update(|ui, cx| {
        ui.choice = 0;
        ui.which_chosen(cx)
    });
    app.asked(&[&format!("connect personal {}", a.display())]);
    // It isn't there to choose any more, so the other one needs no question.
    app.ui.until(|ui| ui.dialog == Some(Dialog::Settings(Tab::Folders)));
    app.syncs(&["/a/Projects", &a.display().to_string(), &b.display().to_string()]);

    // Those that are there already aren't added.
    let known = vec![a.clone()];
    app.ui.until(|ui| ui.data.settings.folders.len() == 3);
    let before = app.account(|account| account.lists.len());
    app.update(|ui, cx| ui.add_sync_folders(known, cx));
    app.ui.wait(100);
    assert_eq!(app.account(|account| account.lists.len()), before);

    // Cancelling leads back, and nothing is added.
    app.account(|account| {
        account.libraries.push(library("Other", None));
        account.asked.clear();
    });
    app.ui.press("escape");
    app.ui.change(|ui| ui.open(Dialog::Settings(Tab::Folders)));
    app.ui.until(|ui| ui.elsewhere().len() == 1);
    let c = things.folder("c");
    let once_more = c.clone();
    app.update(|ui, cx| ui.add_sync_folders(vec![c], cx));
    app.update(|ui, _| ui.cancel_which());
    assert!(app.ui.change(|ui| ui.dialog == Some(Dialog::Settings(Tab::Folders)) && ui.libraries.queue.is_empty()));
    app.update(|ui, cx| ui.add_sync_folders(vec![once_more], cx));
    assert!(app.ui.change(|ui| ui.dialog == Some(Dialog::WhichLibrary)));
    app.ui.press("escape");
    assert!(app.ui.change(|ui| ui.dialog == Some(Dialog::Settings(Tab::Folders)) && ui.libraries.queue.is_empty()));
    app.asked(&[]);
}

#[test]
fn libraries_are_forgotten_after_signing_out() {
    let mut app = in_folder_settings("/a/Projects");
    app.ui.change(|ui| ui.session_changed(Session { state: State::SignedOut, ..ui.sign_in.session.clone().unwrap() }));
    assert!(app.ui.change(|ui| ui.screen == Screen::SignIn && ui.libraries.list.is_none()));
}

#[test]
fn a_library_moves_to_another_folder() {
    let things = Things::new("moves");
    let (here, new, locked) = (things.folder("Projects"), things.folder("New"), things.folder("Locked"));
    let (at, to) = (here.display().to_string(), new.display().to_string());
    let mut app = in_folder_settings(&at);
    app.update(|ui, cx| ui.change_folder(0, locked, cx));
    app.unmoved(&at, "Locked", "Renao isn't allowed to open it");
    app.asked(&[]);
    assert_eq!(app.folders(), [at.clone()]);

    // If it can't go there after all, it stays where it was.
    app.account(|account| account.problem = Some(daemon::sync::tests::cant_open(&to)));
    app.update(|ui, cx| ui.change_folder(0, new.clone(), cx));
    app.unmoved(&at, "New", "Renao isn't allowed to open it");
    app.asked(&[&format!("connect projects {to}"), &format!("connect projects {at}")]);
    assert_eq!(app.folders(), [at.clone()]);

    // One that isn't there is only looked for somewhere else.
    app.account(|account| {
        account.problem = None;
        account.syncs(&here, true);
    });
    app.ui.until(|ui| ui.data.sync.away.len() == 1);
    app.update(|ui, cx| ui.change_folder(0, new, cx));
    app.asked(&[&format!("connect projects {to} instead")]);
}

#[test]
fn a_folder_cant_move_into_another_that_syncs() {
    let things = Things::new("overlaps");
    let (here, other) = (things.folder("Projects"), things.folder("Other"));
    let inside = things.folder("Other/Inside");
    let paths = [&here, &other].map(|path| path.display().to_string());
    let mut app = in_folder_settings(&paths[0]);
    let both = vec![here, other];
    app.update(|ui, cx| ui.change_folders(both, cx));
    app.ui.until(|ui| ui.data.settings.folders.len() == 2);
    app.update(|ui, cx| ui.change_folder(0, inside, cx));
    app.unmoved(&paths[0], "Inside", "It's inside Other");
    app.asked(&[]);
    assert_eq!(app.folders(), paths);
}

#[test]
fn a_library_that_cant_go_back_can_be_synced_again() {
    let things = Things::new("nowhere");
    let (here, new) = (things.folder("Projects"), things.folder("New"));
    let mut app = in_folder_settings(&here.display().to_string());
    app.account(|account| account.problem = Some(daemon::sync::tests::needs_folder()));
    app.update(|ui, cx| ui.change_folder(0, new, cx));
    app.apart("projects", "Its folder has files in it already");
    assert!(app.folders().is_empty());
    app.ui.until(|ui| ui.elsewhere().iter().any(|library| library.name == "Projects"));
}

/// Its folder is off the list by then, and can't come back without the server either.
#[test]
fn a_library_says_so_if_the_server_goes_away_while_it_moves() {
    let things = Things::new("leaves");
    let (here, new) = (things.folder("Projects"), things.folder("New"));
    let mut app = in_folder_settings(&here.display().to_string());
    app.account(|account| account.leaves = true);
    app.update(|ui, cx| ui.change_folder(0, new, cx));
    app.apart("projects", "Can't reach the server");
    assert!(app.folders().is_empty());
    // It's in the list that says it, although that can't be asked for now.
    assert!(app.ui.change(|ui| ui.elsewhere().iter().any(|library| library.name == "Projects")));
}

/// It would get a library of its own if the app didn't ask which one it has.
#[test]
fn a_folder_keeps_its_library_before_the_list_is_known() {
    let things = Things::new("not-known");
    let (here, new) = (things.folder("Projects"), things.folder("New"));
    let (at, to) = (here.display().to_string(), new.display().to_string());
    let mut app = in_folder_settings(&at);
    app.account(|account| account.refuses = Some(tonic::Code::Internal));
    let there = new.clone();
    app.update(|ui, cx| {
        ui.libraries.list = None;
        ui.change_folder(0, there, cx)
    });
    app.unmoved(&at, "New", "That didn't work. Try again");
    app.asked(&[]);
    assert_eq!(app.folders(), [at]);

    app.account(|account| account.refuses = None);
    app.update(|ui, cx| ui.change_folder(0, new, cx));
    app.asked(&[&format!("connect projects {to}")]);
    app.syncs(&[&to]);
}

#[test]
fn every_library_in_setup_says_why_it_doesnt_sync() {
    let things = Things::new("every-why");
    let (new, other) = (things.folder("New"), things.folder("Other"));
    let mut app = Syncs::setting_up(&["Projects", "Drawings", "Personal"]);
    app.update(|ui, _| {
        (0..3).for_each(|i| ui.tick_library(i));
        ui.setup.folders.push(data::SyncFolder::at(&new));
    });
    app.account(|account| {
        account.libraries.retain(|library| library.id != "drawings");
        account.problem = Some(daemon::sync::tests::needs_folder());
        account.only_for = Some("personal");
    });
    app.update(|ui, cx| ui.start_syncing(cx));
    app.apart("drawings", "It isn't in your account any more");
    app.apart("personal", "Its folder has files in it already");
    assert!(app.ui.change(|ui| ui.screen == Screen::Setup && ui.libraries.apart.len() == 2));
    // What can sync does.
    app.syncs(&["/Users/ada/Renao/Projects", &new.display().to_string()]);

    // It may be different in another folder, and doesn't matter if it isn't wanted.
    app.update(|ui, _| {
        ui.tick_library(1);
        ui.place_library(2, other.clone());
    });
    assert!(app.ui.change(|ui| ui.libraries.apart.is_empty()));
    app.account(|account| account.problem = None);
    app.update(|ui, cx| ui.start_syncing(cx));
    app.ui.until(|ui| ui.screen == Screen::Home);
    app.syncs(&["/Users/ada/Renao/Projects", &new.display().to_string(), &other.display().to_string()]);
}

/// Without them, a folder could get a second library.
#[test]
fn setup_waits_for_the_libraries() {
    let things = Things::new("no-list");
    let folder = things.folder("Drawings");
    let fake = daemon::tests::Fake::on_a_new_computer();
    {
        let mut account = fake.account.lock().unwrap();
        account.libraries = vec![library("Drawings", None)];
        account.refuses = Some(tonic::Code::Unavailable);
    }
    let mut app = Syncs::with(fake);
    app.ui.until(|ui| ui.screen == Screen::Setup && ui.libraries.failed);
    app.ui.click(SKIP_YOU.0, SKIP_YOU.1);
    app.ui.save("wide-setup-cant-load-with-a-daemon");
    drop_paths(&mut app.ui, FOLDERS.0, FOLDERS.1, std::slice::from_ref(&folder));
    assert!(app.ui.change(|ui| ui.setup.folders.is_empty() && ui.libraries.queue.is_empty()));

    app.account(|account| account.refuses = None);
    app.ui.click(TRY_AGAIN.0, TRY_AGAIN.1);
    app.ui.until(|ui| ui.setup.libraries.len() == 1 && !ui.libraries.failed);
    app.update(|ui, cx| ui.add_folders(vec![folder], cx));
    app.ui.until(|ui| ui.libraries.queue.len() == 1);
}

#[test]
fn settings_waits_for_the_libraries() {
    let mut app = Syncs::new();
    app.account(|account| {
        account.libraries = vec![library("Personal", None)];
        account.refuses = Some(tonic::Code::Unavailable);
    });
    app.ui.change(|ui| ui.open(Dialog::Settings(Tab::Folders)));
    app.ui.until(|ui| ui.libraries.failed);
    app.update(|ui, cx| ui.add_sync_folders(vec!["/a/Personal".into()], cx));
    app.ui.wait(100);
    assert!(app.folders().is_empty() && app.account(|account| account.lists.is_empty()));

    app.account(|account| account.refuses = None);
    app.ui.change(|ui| ui.load_libraries_again());
    app.ui.until(|ui| ui.elsewhere().len() == 1 && !ui.libraries.failed);
    app.update(|ui, cx| ui.add_sync_folders(vec!["/a/Personal".into()], cx));
    assert!(app.ui.change(|ui| ui.dialog == Some(Dialog::WhichLibrary)));
}

/// As in the designs.
#[test]
fn libraries_draw() {
    for (size, kind) in [(WIDE, "wide"), (SMALL, "small")] {
        let mut ui = setting_up(size, ada());
        ui.change(|ui| {
            ui.libraries.home = "/Users/priya".into();
            ui.setup.step = Step::Folders;
            ui.know_libraries(["Projects", "Drawings", "Personal"].map(|name| library(name, None)).to_vec());
            ui.tick_library(0);
            ui.tick_library(1);
        });
        ui.save(&format!("{kind}-setup-libraries"));
        ui.change(|ui| {
            ui.tick_library(2);
            ui.libraries.apart.insert("drawings".into(), Ok(daemon::sync::Problem::NeedsFolder));
            ui.libraries.apart.insert("personal".into(), Ok(daemon::sync::Problem::CantOpen("/Users/priya/Renao/Personal".into())));
        });
        ui.save(&format!("{kind}-setup-cant-connect"));
        ui.change(|ui| {
            ui.tick_library(2);
            ui.tick_library(1);
            ui.tick_library(1);
        });
        ui.change(|ui| {
            ui.tick_library(1);
            ui.tick_library(0);
            ui.setup.libraries.remove(0);
            ui.libraries.queue = vec!["/Users/priya/Documents/Drawings".into()];
        });
        ui.save(&format!("{kind}-setup-which-library"));
        ui.change(|ui| {
            ui.libraries.queue.clear();
            ui.setup.libraries.clear();
            (ui.libraries.list, ui.libraries.asking) = (None, true);
        });
        ui.save(&format!("{kind}-setup-looking"));

        let mut ui = Ui::open(size);
        ui.change(|ui| {
            ui.visit(HARBOUR, names(&["Drawings"]));
            ui.libraries.home = "/Users/priya".into();
            let at = |path: &str| data::SyncFolder::at(path.as_ref());
            ui.data.settings.folders = vec![at("/Users/priya/Projects"), at("/Volumes/Work/Drawings")];
            ui.data.sync.away = vec![at("/Volumes/Work/Drawings")];
            ui.know_libraries(vec![library("Personal", None)]);
            ui.open(Dialog::Settings(Tab::Folders));
        });
        ui.save(&format!("{kind}-folders-and-libraries"));
        ui.change(|ui| {
            let why = || Ok(daemon::sync::Problem::CantOpen("/Users/priya/Archive".into()));
            ui.data.settings.folders[1] = data::SyncFolder::at("/Users/priya/Drawings".as_ref());
            ui.libraries.unmoved.insert("/Users/priya/Drawings".into(), ("/Users/priya/Archive".into(), why()));
            ui.libraries.apart.insert("personal".into(), Ok(daemon::sync::Problem::NeedsFolder));
        });
        ui.save(&format!("{kind}-folders-cant-connect"));
        ui.change(|ui| {
            ui.data.settings.folders[1] = data::SyncFolder::at("/Volumes/Work/Drawings".as_ref());
            (ui.libraries.list, ui.libraries.failed) = (None, true);
        });
        ui.save(&format!("{kind}-folders-cant-load"));
        ui.change(|ui| {
            ui.know_libraries(vec![library("Personal", None), library("Drawings", None)]);
            ui.libraries.queue = vec!["/Users/priya/Documents/Drawings".into()];
            ui.open(Dialog::WhichLibrary);
        });
        ui.save(&format!("{kind}-which-library"));
    }
}

impl Ui {
    fn double_click(&mut self, x: f32, y: f32) {
        self.click(x, y);
        let position = point(px(x), px(y));
        let (button, modifiers) = (MouseButton::Left, Modifiers::default());
        self.send(PlatformInput::MouseDown(MouseDownEvent { button, position, modifiers, click_count: 2, first_mouse: false }));
        self.send(PlatformInput::MouseUp(MouseUpEvent { button, position, modifiers, click_count: 2 }));
    }
}

fn at_folder(path: &str) -> Screen {
    Screen::Folder(path.into())
}

#[test]
fn real_libraries_open_from_everywhere() {
    let mut app = Syncs::with_files(WIDE);
    // In the sidebar, with the mouse.
    app.ui.click(90., 368.);
    assert_eq!(app.ui.change(|ui| ui.screen.clone()), at_folder(PARK));
    // Its chevron shows the folders in it, and one of those opens.
    app.ui.click(213., 368.);
    assert!(app.ui.change(|ui| ui.disk.unfolded.contains(std::path::Path::new(PARK))));
    app.ui.click(90., 398.);
    assert_eq!(app.ui.change(|ui| ui.screen.clone()), at_folder(DRAWINGS));
    app.ui.until(|ui| ui.listing(DRAWINGS.as_ref()).is_some());
    // "Details", with two clicks. One only selects it.
    app.ui.click(360., 220.);
    assert_eq!(app.ui.change(|ui| ui.selected.clone()), names(&["Details"]));
    app.ui.double_click(360., 220.);
    assert_eq!(app.ui.change(|ui| ui.screen.clone()), at_folder(&format!("{DRAWINGS}/Details")));
    // The arrow leads back, and the link above the files up.
    app.ui.click(272., 72.);
    assert_eq!(app.ui.change(|ui| ui.screen.clone()), at_folder(DRAWINGS));
    app.ui.click(360., 83.);
    assert_eq!(app.ui.change(|ui| ui.screen.clone()), at_folder(PARK));
    // From All files.
    app.ui.change(|ui| ui.go(Screen::AllFiles));
    app.ui.click(360., 236.);
    assert_eq!(app.ui.change(|ui| ui.screen.clone()), at_folder(LIBRARIES[1]));
}

#[test]
fn a_real_file_opens() {
    let mut app = Syncs::with_files(WIDE);
    app.enter(DRAWINGS);
    let file = |name: &str| std::path::PathBuf::from(format!("{DRAWINGS}/{name}"));
    let opened = |app: &mut Syncs| app.ui.change(|ui| std::mem::take(&mut ui.opened));
    app.ui.double_click(380., 308.);
    assert_eq!(opened(&mut app), [file("Drainage layout.dwg")]);
    app.ui.press("cmd-o");
    assert_eq!(opened(&mut app), [file("Drainage layout.dwg")]);
    // The button in the panel.
    app.ui.click(1205., 427.);
    assert_eq!(opened(&mut app), [file("Drainage layout.dwg")]);
    app.account(|account| account.versions(&format!("{DRAWINGS}/Drainage layout.dwg"), vec![edit(1, "iMac", false)]));
    app.ui.press("cmd-y");
    app.ui.until(|ui| matches!(ui.screen, Screen::Versions(_)));

    // One that isn't here yet can't, and that's said.
    app.enter(PARK);
    app.select(&["Soil report.docx"]);
    for act in [Act::Open, Act::Rename, Act::Duplicate, Act::Move, Act::Delete] {
        app.ui.act(act);
        app.toast("Soil report.docx is still syncing", "Try again in a moment");
    }
    assert!(opened(&mut app).is_empty() && app.disk(|disk| disk.asked().is_empty()));
    // What's only for the sample does nothing.
    app.ui.press("space cmd-u alt-cmd-c");
    assert!(app.ui.change(|ui| ui.dialog.is_none() && ui.toast.is_none()));
}

#[test]
fn real_folders_are_made_and_renamed() {
    let mut app = Syncs::with_files(WIDE);
    app.enter(DRAWINGS);
    app.ui.press("shift-cmd-n");
    app.ui.write("Photos");
    app.ui.press("enter");
    app.did(&[&format!("make {DRAWINGS}/Photos")]);
    app.ui.until(|ui| ui.selected == names(&["Photos"]) && ui.naming.is_none());

    // With files in it, which can be undone.
    app.select(&["Drainage layout.dwg", "Tree pit detail.pdf"]);
    app.ui.act(Act::NewFolderWith);
    app.ui.write("New");
    app.ui.press("enter");
    app.did(&[
        &format!("make {DRAWINGS}/New"),
        &format!("move {DRAWINGS}/Drainage layout.dwg, {DRAWINGS}/Tree pit detail.pdf to {DRAWINGS}/New"),
    ]);
    app.toast("2 files moved to New", "");

    app.select(&["Drainage layout.dwg"]);
    app.ui.press("enter");
    app.ui.write("Drains.dwg");
    app.ui.press("enter");
    app.asked(&[&format!("rename {DRAWINGS}/Drainage layout.dwg to Drains.dwg")]);
    app.ui.until(|ui| ui.selected == names(&["Drains.dwg"]));

    // Names that can't be.
    for (code, why) in [
        (tonic::Code::AlreadyExists, "Something else has that name already"),
        (tonic::Code::InvalidArgument, "It can't be called that"),
        (tonic::Code::FailedPrecondition, "The disk doesn't allow it"),
    ] {
        app.account(|account| account.refuses = Some(code));
        app.select(&["Lighting layout.dwg"]);
        app.ui.act(Act::Rename);
        app.ui.write("x");
        app.ui.press("enter");
        app.toast("Couldn't rename Lighting layout.dwg", why);
    }
    // Escape leaves it as it is.
    app.ui.act(Act::Rename);
    app.ui.press("escape");
    assert!(app.ui.change(|ui| ui.naming.is_none() && ui.toast.is_none()));
    app.disk(|disk| (disk.refuses, _) = (Some(tonic::Code::PermissionDenied), disk.asked()));
    app.ui.press("shift-cmd-n enter");
    app.toast("Couldn't make Untitled folder", "The disk doesn't allow it");
}

#[test]
fn real_files_move_and_go_back() {
    let mut app = Syncs::with_files(WIDE);
    app.enter(DRAWINGS);
    let (file, details) = (format!("{DRAWINGS}/Drainage layout.dwg"), format!("{DRAWINGS}/Details"));
    // Dragged onto a folder.
    app.ui.down(MouseButton::Left, 380., 308.);
    app.ui.drag(380., 290.);
    app.ui.drag(380., 222.);
    app.ui.save("wide-real-dragging");
    app.ui.let_go(380., 222.);
    app.did(&[&format!("move {file} to {details}")]);
    app.undo();
    app.did(&[&format!("move {details}/Drainage layout.dwg to {DRAWINGS}")]);

    // In the dialog, into another library.
    app.select(&["Drainage layout.dwg", "Tree pit detail.pdf"]);
    app.ui.press("shift-cmd-m");
    assert_eq!(app.ui.change(|ui| (ui.dialog.clone(), ui.disk.to.clone())), (Some(Dialog::MoveOnDisk), DRAWINGS.into()));
    app.ui.save("wide-real-move");
    // The name that's typed can be in a folder that nobody has looked into yet.
    app.disk(|disk| disk.put("/Users/priya/Documents/Plant library/Trees", vec![folder_on_disk("Oaks", 5, Counts::default())]));
    app.ui.write("oak");
    let oaks = "/Users/priya/Documents/Plant library/Trees";
    app.ui.until(|ui| ui.entries(oaks.as_ref()).len() == 1);
    app.ui.save("wide-real-move-find");
    app.ui.change(|ui| ui.disk.to = format!("{oaks}/Oaks").into());
    app.ui.click(877., 548.);
    app.did(&[&format!("move {file}, {DRAWINGS}/Tree pit detail.pdf to {oaks}/Oaks")]);
    app.toast("2 files moved to Oaks", "");

    // A copy goes again.
    app.update(|ui, cx| ui.move_on_disk(vec![file.clone().into()], details.clone().into(), true, cx));
    app.did(&[&format!("copy {file} to {details}")]);
    app.undo();
    app.did(&[&format!("delete {details}/Drainage layout.dwg for good")]);
    app.select(&["Drainage layout.dwg"]);
    app.ui.press("cmd-d");
    app.did(&[&format!("copy {file} to {DRAWINGS}")]);

    // Nothing happens where it is already, or for a folder in itself.
    app.update(|ui, cx| {
        ui.move_on_disk(vec![file.clone().into()], DRAWINGS.into(), false, cx);
        ui.move_on_disk(vec![details.clone().into()], format!("{details}/More").into(), false, cx);
    });
    for (trouble, why) in [
        (Trouble::NoRoom, "There isn't enough space on that drive"),
        (Trouble::NotThere, "It isn't there any more"),
        (Trouble::NotAllowed, "The disk doesn't allow it"),
        (Trouble::Changed, "It was changed just now"),
    ] {
        app.disk(|disk| disk.fails(Some(trouble)));
        app.update(|ui, cx| ui.move_on_disk(vec![file.clone().into()], details.clone().into(), false, cx));
        app.ui.until(|ui| ui.toast.is_some());
        assert!(app.ui.change(|ui| ui.toast.as_ref().is_some_and(|toast| toast.undo.is_none())));
        app.toast("Couldn't move Drainage layout.dwg", why);
    }
    assert_eq!(app.disk(|disk| disk.asked().len()), 4);
}

#[test]
fn real_files_are_deleted_and_put_back() {
    let mut app = Syncs::with_files(WIDE);
    app.enter(DRAWINGS);
    let gone = |name: &str, at| daemon::sync::Deleted { folder: PARK.into(), path: format!("Drawings/{name}"), size: 1, at, gone_at: i64::MAX };
    // An earlier file with that name was deleted before. That one stays deleted.
    app.account(|account| account.deleted(vec![gone("Tree pit detail.pdf", 1)]));
    app.select(&["Drainage layout.dwg", "Tree pit detail.pdf"]);
    app.ui.press("cmd-backspace");
    app.did(&[&format!("delete {DRAWINGS}/Drainage layout.dwg, {DRAWINGS}/Tree pit detail.pdf")]);
    app.ui.until(|ui| ui.toast.is_some());
    app.ui.save("wide-real-deleted");
    let toast = app.ui.change(|ui| ui.toast.as_ref().map(|toast| (toast.title.clone(), toast.detail.clone())));
    assert_eq!(toast, Some(("2 files deleted".into(), "You can put them back for 30 days".into())));
    app.undo();
    app.ui.wait(600);
    assert!(app.account(|account| account.asked.is_empty()));
    // The server hears about one, and then about the other.
    app.account(|account| account.deleted(vec![gone("Tree pit detail.pdf", 1), gone("Drainage layout.dwg", 5)]));
    app.listed(|ui| ui.toast.is_none());
    for _ in 0..500 {
        app.ui.wait(600);
        if app.account(|account| !account.asked.is_empty()) {
            break;
        }
        std::thread::sleep(Duration::from_millis(5));
    }
    app.asked(&[&format!("restore {DRAWINGS}/Drainage layout.dwg 0")]);
    app.account(|account| account.deleted(vec![gone("Tree pit detail.pdf", 7)]));
    app.listed(|ui| ui.toast.is_some());
    app.asked(&[&format!("restore {DRAWINGS}/Tree pit detail.pdf 0")]);
    app.toast("2 files put back", "");

    // Offline there's nothing to bring back yet.
    app.account(|account| account.now(|how| how.offline = true));
    app.ui.until(|ui| !ui.data.online);
    app.select(&["Drainage layout.dwg", "Tree pit detail.pdf"]);
    app.ui.press("cmd-backspace");
    app.ui.until(|ui| ui.toast.is_some());
    app.ui.save("wide-real-deleted-offline");
    assert!(app.ui.change(|ui| ui.toast.as_ref().is_some_and(|toast| toast.undo.is_none())));
    app.toast("2 files deleted", "You can put them back once you're online");
}

#[test]
fn deleting_what_isnt_backed_up_asks_first() {
    let mut app = Syncs::with_files(WIDE);
    app.enter(DRAWINGS);
    _ = app.disk(|disk| disk.asked());
    app.select(&["Drainage layout.dwg", "Section through lawn.dwg", "Walkway option B.dwg"]);
    app.ui.press("cmd-backspace");
    assert!(app.ui.change(|ui| matches!(ui.dialog, Some(Dialog::DeleteOnDisk { .. }))));
    app.ui.save("wide-real-delete");
    app.ui.press("escape");
    assert!(app.disk(|disk| disk.asked().is_empty()));
    app.ui.press("cmd-backspace");
    app.ui.answer();
    app.did(&[&format!("delete {DRAWINGS}/Drainage layout.dwg, {DRAWINGS}/Section through lawn.dwg, {DRAWINGS}/Walkway option B.dwg for good")]);
    app.toast("3 files deleted", "You can put 2 of them back for 30 days");

    // The daemon knows better than the list.
    app.disk(|disk| disk.fails(Some(Trouble::NotSent(1))));
    app.select(&["Drainage layout.dwg"]);
    app.ui.press("cmd-backspace");
    app.ui.until(|ui| matches!(&ui.dialog, Some(Dialog::DeleteOnDisk { unsent, .. }) if unsent.len() == 1 && !unsent[0].folder));
    app.did(&[&format!("delete {DRAWINGS}/Drainage layout.dwg")]);
    app.disk(|disk| disk.fails(None));
    app.ui.answer();
    app.did(&[&format!("delete {DRAWINGS}/Drainage layout.dwg for good")]);
    app.toast("Drainage layout.dwg deleted", "");
}

#[test]
fn an_empty_folder_that_was_deleted_is_made_again() {
    let mut app = Syncs::with_files(WIDE);
    app.look(PARK, vec![folder_on_disk("Empty", 0, Counts::default())]);
    app.enter(PARK);
    app.ui.save("wide-real-empty-folder");
    app.select(&["Empty"]);
    app.ui.press("cmd-backspace");
    app.did(&[&format!("delete {PARK}/Empty")]);
    app.undo();
    app.did(&[&format!("make {PARK}/Empty")]);
    app.toast("Empty is back in Harbour Park", "");
}

#[test]
fn a_folder_that_goes_away_closes() {
    let mut app = Syncs::with_files(WIDE);
    let details = format!("{DRAWINGS}/Details");
    app.enter(&details);
    app.disk(|disk| _ = disk.folders.remove(&details));
    app.ui.change(|ui| ui.list_again());
    app.ui.until(|ui| ui.screen == at_folder(DRAWINGS));
    // The library stops syncing.
    app._server.block_on(app.fake.sync_only(vec![LIBRARIES[1].into()]));
    app.ui.until(|ui| ui.screen == Screen::AllFiles);
    // News from the daemon lists everything again, after a little while.
    app.enter(LIBRARIES[1]);
    app.disk(|disk| disk.put(LIBRARIES[1], vec![on_disk("New.pdf", 1, FileState::Synced)]));
    app.account(|account| account.now(|how| how.revision += 1));
    app.listed(|ui| ui.entries(LIBRARIES[1].as_ref()).iter().any(|entry| entry.name == "New.pdf"));
}

#[test]
fn real_files_are_forgotten_after_signing_out() {
    let mut app = Syncs::with_files(WIDE);
    app.enter(DRAWINGS);
    app.ui.change(|ui| ui.session_changed(Session { state: State::SignedOut, ..ui.sign_in.session.clone().unwrap() }));
    assert!(app.ui.change(|ui| ui.screen == Screen::SignIn && ui.entries(DRAWINGS.as_ref()).is_empty() && ui.back.is_empty()));
}

#[test]
fn a_library_syncs_here_from_all_files() {
    let mut app = Syncs::with_files(WIDE);
    app.ui.change(|ui| ui.go(Screen::AllFiles));
    app.ui.until(|ui| ui.elsewhere().len() == 2);
    // "Sync here", next to "Old projects".
    app.ui.click(1273., 379.);
    app.ui.until(|ui| ui.elsewhere().len() == 1);
    assert!(app.folders().iter().any(|folder| folder.ends_with("Old projects")));
    // A new folder could be the one that's left, and Cancel leads back here and not to Settings.
    app.update(|ui, cx| ui.add_sync_folders(vec!["/Users/priya/New".into()], cx));
    assert_eq!(app.ui.change(|ui| ui.dialog.clone()), Some(Dialog::WhichLibrary));
    app.ui.press("escape");
    assert!(app.ui.change(|ui| ui.dialog.is_none() && ui.screen == Screen::AllFiles));
}

#[test]
fn real_files_are_narrowed_down_and_sorted() {
    let mut app = Syncs::with_files(WIDE);
    app.enter(DRAWINGS);
    let shown = |app: &mut Syncs| app.ui.change(|ui| ui.shown_entries(DRAWINGS.as_ref()).map(|entry| entry.name.clone()).collect::<Vec<_>>());
    // "Not backed up"
    app.ui.click(384., 139.);
    assert_eq!(shown(&mut app), ["Paving setting-out.dwg", "Planting plan v7.dwg", "Walkway option B.dwg"]);
    // ⌘A takes only those that show, and nothing happens to files that another filter hides.
    app.ui.press("cmd-a");
    assert_eq!(app.ui.change(|ui| ui.selected.len()), 3);
    // "Not here yet"
    app.ui.click(500., 139.);
    assert!(shown(&mut app).is_empty());
    app.ui.press("cmd-backspace");
    assert!(app.ui.change(|ui| ui.chosen_entries().is_empty() && ui.dialog.is_none()));
    app.ui.save("wide-real-no-match");
    app.ui.click(290., 139.);
    // A click beside the files lets go of them.
    app.ui.click(600., 720.);
    assert!(app.ui.change(|ui| ui.selected.is_empty()));
    // "Name" turns the order around, and "Status" puts what needs somebody first.
    app.ui.click(290., 178.);
    assert_eq!(shown(&mut app)[..3], ["Superseded", "Details", "Walkway option B.dwg"]);
    app.ui.click(993., 178.);
    assert_eq!(app.ui.change(|ui| ui.sort), (Sort::Status, false));
    assert_eq!(shown(&mut app)[2], "Planting plan v7.dwg");
}

#[test]
fn the_bar_in_a_small_window_works() {
    let mut app = Syncs::with_files(SMALL);
    app.enter(DRAWINGS);
    app.select(&["Drainage layout.dwg"]);
    app.ui.click(498., 545.);
    assert_eq!(app.ui.change(|ui| ui.opened.len()), 1);
    app.select(&["Drainage layout.dwg", "Tree pit detail.pdf"]);
    app.ui.click(660., 545.);
    assert_eq!(app.ui.change(|ui| ui.dialog.clone()), Some(Dialog::MoveOnDisk));
    app.ui.press("escape");
    app.ui.click(755., 545.);
    app.did(&[&format!("delete {DRAWINGS}/Drainage layout.dwg, {DRAWINGS}/Tree pit detail.pdf")]);
}

#[test]
fn many_real_files_scroll() {
    let mut app = Syncs::with_files(WIDE);
    let many: Vec<_> = (0..20_000).map(|i| on_disk(&format!("{i:05}.jpg"), 1000, FileState::Synced)).collect();
    app.disk(|disk| disk.put(LIBRARIES[1], many));
    app.ui.change(|ui| ui.open_folder(LIBRARIES[1].into()));
    app.ui.change(|ui| ui.list_again());
    app.ui.until(|ui| ui.entries(LIBRARIES[1].as_ref()).len() == 20_000);
    for view in ["List", "Columns", "Gallery"] {
        app.ui.act(Act::View(view));
        let began = std::time::Instant::now();
        for _ in 0..10 {
            app.ui.draw();
        }
        println!("{view}: {:?} to draw 20,000 files", began.elapsed() / 10);
    }
    app.ui.act(Act::View("List"));
    app.ui.scroll(600., 500., -44_000.);
    app.ui.click(360., 300.);
    let chosen = app.ui.change(|ui| ui.selected.clone());
    assert!(chosen.len() == 1 && chosen[0].as_ref() > "00900.jpg", "{chosen:?}");
}

fn every_real_screen(size: (f32, f32), kind: &str) {
    let mut app = Syncs::with_files(size);
    let save = |app: &mut Syncs, name: &str| app.ui.save(&format!("{kind}-real-{name}"));
    app.account(|account| account.now(|how| {
        how.folders[0].changes = 3;
        how.folders[0].to_download = 1;
        how.transfers = vec![daemon::sync::tests::transfer(PARK, "Drawings/Paving setting-out.dwg", false, 72), daemon::sync::tests::transfer(PARK, "Site survey 2026.pdf", true, 35)];
    }));
    app.ui.until(|ui| ui.news.how.as_ref().is_some_and(|how| how.transfers.len() == 2));
    app.ui.change(|ui| ui.go(Screen::AllFiles));
    app.ui.until(|ui| ui.elsewhere().len() == 2);
    save(&mut app, "all-files");
    app.ui.change(|ui| _ = ui.disk.unfolded.insert(PARK.into()));
    app.enter(PARK);
    save(&mut app, "library");
    app.ui.change(|ui| ui.open_menu_at(MenuKind::DiskLibrary(PARK.into()), 90., 368.));
    save(&mut app, "library-menu");
    app.select(&["Soil report.docx"]);
    save(&mut app, "not-here");
    app.enter(DRAWINGS);
    app.select(&["Drainage layout.dwg"]);
    for view in ["Columns", "Gallery", "List"] {
        app.ui.act(Act::View(view));
        app.select(&["Drainage layout.dwg"]);
        save(&mut app, view);
        app.ui.act(Act::NewFolder);
        save(&mut app, &format!("{view}-new-folder"));
        app.ui.press("escape");
        app.ui.act(Act::Rename);
        save(&mut app, &format!("{view}-rename"));
        app.ui.press("escape");
    }
    for (name, files) in [("file", &["Drainage layout.dwg"][..]), ("folder", &["Details"]), ("several", &["Drainage layout.dwg", "Section through lawn.dwg", "Walkway option B.dwg"])] {
        app.select(files);
        app.ui.change(|ui| ui.open_menu_at(MenuKind::Files, 480., 300.));
        save(&mut app, &format!("menu-{name}"));
        app.ui.press("escape");
        save(&mut app, &format!("chosen-{name}"));
    }
    app.ui.change(|ui| ui.open_menu_at(MenuKind::Empty, 480., 300.));
    save(&mut app, "menu-empty");
    app.ui.press("escape");
    app.ui.act(Act::Delete);
    save(&mut app, "delete");
    app.ui.press("escape");
    app.enter(&format!("{DRAWINGS}/Superseded"));
    save(&mut app, "empty");
    app.ui.change(|ui| ui.open_folder(LIBRARIES[2].into()));
    save(&mut app, "away");
    app.disk(|disk| disk.refuses = Some(tonic::Code::PermissionDenied));
    app.enter(&format!("{DRAWINGS}/Details"));
    app.ui.until(|ui| ui.listing(format!("{DRAWINGS}/Details").as_ref()).is_some_and(|listing| listing.entries == Err(Error::NotAllowed)));
    save(&mut app, "not-allowed");
    app.disk(|disk| disk.refuses = Some(tonic::Code::Internal));
    app.ui.change(|ui| ui.open_folder(format!("{PARK}/Drone footage").into()));
    save(&mut app, "opening");
    app.disk(|disk| disk.refuses = None);

    app.account(|account| account.refuses = Some(tonic::Code::Unavailable));
    app.ui.change(|ui| {
        ui.libraries.list = None;
        ui.go(Screen::AllFiles);
    });
    app.ui.until(|ui| ui.libraries.failed);
    save(&mut app, "cant-load");
    app.account(|account| account.refuses = None);
    app._server.block_on(app.fake.sync_only(Vec::new()));
    app.ui.until(|ui| ui.data.settings.folders.is_empty());
    app.account(|account| account.libraries.clear());
    app.ui.change(|ui| ui.load_libraries_again());
    app.ui.until(|ui| ui.libraries.list.as_ref().is_some_and(Vec::is_empty));
    save(&mut app, "no-libraries");
}

#[test]
fn real_screens_draw_wide() {
    every_real_screen(WIDE, "wide");
}

#[test]
fn real_screens_draw_small() {
    every_real_screen(SMALL, "small");
}

fn nothing_chosen() -> Folders {
    Folders { paths: Vec::new(), chosen: false, user: None }
}

/// Opens the app right after somebody's first sign-in on this computer.
fn setting_up(size: (f32, f32), user: User) -> Ui {
    let mut ui = starting(size);
    ui.change(|ui| ui.sign_in.folders = Some(nothing_chosen()));
    ui.hear(State::SignedIn(user), None);
    assert!(ui.change(|ui| ui.screen == Screen::Setup && ui.back.is_empty()));
    ui
}

/// Folders and files to choose from. They're gone when this is.
struct Things(std::path::PathBuf);

impl Things {
    fn new(name: &str) -> Self {
        let path = std::env::temp_dir().join(format!("renao-things-{name}-{}", std::process::id()));
        _ = std::fs::remove_dir_all(&path);
        std::fs::create_dir_all(&path).unwrap();
        Self(path)
    }

    fn folder(&self, name: &str) -> std::path::PathBuf {
        let path = self.0.join(name);
        std::fs::create_dir_all(&path).unwrap();
        path
    }

    fn file(&self, name: &str, bytes: &[u8]) -> std::path::PathBuf {
        let path = self.0.join(name);
        std::fs::write(&path, bytes).unwrap();
        path
    }
}

impl Drop for Things {
    fn drop(&mut self) {
        _ = std::fs::remove_dir_all(&self.0);
    }
}

fn hold_paths(ui: &mut Ui, x: f32, y: f32, paths: &[std::path::PathBuf]) {
    let position = point(px(x), px(y));
    let paths = ExternalPaths(paths.iter().cloned().collect());
    ui.send(PlatformInput::FileDrop(FileDropEvent::Entered { position, paths }));
    ui.send(PlatformInput::FileDrop(FileDropEvent::Pending { position }));
    ui.send(PlatformInput::FileDrop(FileDropEvent::Pending { position }));
}

fn drop_paths(ui: &mut Ui, x: f32, y: f32, paths: &[std::path::PathBuf]) {
    hold_paths(ui, x, y, paths);
    ui.send(PlatformInput::FileDrop(FileDropEvent::Submit { position: point(px(x), px(y)) }));
    ui.until(|ui| ui.setup.busy.is_none());
}

// Where the buttons are in a wide window.
const SKIP_YOU: (f32, f32) = (598., 580.);
const CONTINUE: (f32, f32) = (762., 580.);
const BACK: (f32, f32) = (537., 564.);
const SKIP_FOLDERS: (f32, f32) = (630., 564.);
const START: (f32, f32) = (775., 564.);
/// Where "Start syncing" is otherwise, if the libraries can't be loaded.
const TRY_AGAIN: (f32, f32) = (775., 546.);
const FOLDERS: (f32, f32) = (560., 440.);

#[test]
fn setting_up_waits_for_the_folders() {
    let mut ui = starting(WIDE);
    ui.change(|ui| ui.sign_in.folders = None);
    ui.hear(State::SignedIn(ada()), None);
    assert!(ui.change(|ui| ui.screen == Screen::SignIn));
    ui.change(|ui| ui.folders_changed(nothing_chosen()));
    assert!(ui.change(|ui| ui.screen == Screen::Setup));
    // Shortcuts are for the app behind it.
    ui.press("cmd-k cmd-,");
    assert!(ui.change(|ui| ui.command.is_none() && ui.dialog.is_none()));

    let mut ui = starting(WIDE);
    ui.change(|ui| ui.sign_in.folders = None);
    ui.hear(State::SignedIn(ada()), None);
    ui.change(|ui| ui.folders_changed(Folders { paths: vec!["/a/Projects".into()], chosen: true, user: None }));
    ui.change(|ui| {
        assert!(ui.screen == Screen::Home);
        assert_eq!(ui.data.settings.folders[0].name, "Projects");
    });
}

/// The daemon says who is signed in and what their folders are in any order.
#[test]
fn the_next_person_waits_for_their_own_folders() {
    let bo = User { id: "2".into(), name: "Bo".into(), email: "bo@example.com".into(), ..ada() };
    let folders = |user: &str, paths: &[&str], chosen| Folders {
        paths: paths.iter().map(|path| path.into()).collect(),
        chosen,
        user: Some(user.into()),
    };
    for (chosen, goes_to) in [(false, Screen::Setup), (true, Screen::Home)] {
        for folders_first in [false, true] {
            let mut ui = starting(WIDE);
            let ada_has = folders(&ada().id, &["/a/Projects"], true);
            ui.change(|ui| ui.folders_changed(ada_has));
            ui.hear(State::SignedIn(ada()), None);
            assert!(ui.change(|ui| ui.screen == Screen::Home));
            ui.hear(State::SignedOut, None);
            assert!(ui.change(|ui| ui.screen == Screen::SignIn));

            // With nobody signed in there are no folders, and it stays here.
            ui.change(|ui| ui.folders_changed(folders("", &[], false)));
            let bo_has = folders(&bo.id, &[], chosen);
            if folders_first {
                ui.change(|ui| ui.folders_changed(bo_has));
                assert!(ui.change(|ui| ui.screen == Screen::SignIn));
                ui.hear(State::SignedIn(bo.clone()), None);
            } else {
                ui.hear(State::SignedIn(bo.clone()), None);
                assert!(ui.change(|ui| ui.screen == Screen::SignIn));
                ui.change(|ui| ui.folders_changed(bo_has));
            }
            assert!(ui.change(|ui| ui.screen == goes_to));
            assert!(ui.change(|ui| ui.data.settings.folders.is_empty()));
        }
    }

    // The app may hear of Bo before it hears that Ada's folders are gone.
    let mut ui = starting(WIDE);
    let ada_has = folders(&ada().id, &["/a/Projects"], true);
    ui.change(|ui| ui.folders_changed(ada_has));
    ui.hear(State::SignedIn(bo), None);
    assert!(ui.change(|ui| ui.screen == Screen::SignIn));
}

#[test]
fn both_steps_can_be_skipped() {
    let mut ui = setting_up(WIDE, ada());
    ui.write("x");
    ui.click(SKIP_YOU.0, SKIP_YOU.1);
    assert_eq!(ui.change(|ui| ui.setup.step), Step::Folders);
    ui.click(BACK.0, BACK.1);
    assert_eq!(ui.change(|ui| ui.setup.step), Step::You);
    ui.click(SKIP_YOU.0, SKIP_YOU.1);
    // There's nothing to start yet.
    ui.click(START.0, START.1);
    assert!(ui.change(|ui| ui.screen == Screen::Setup));
    ui.click(SKIP_FOLDERS.0, SKIP_FOLDERS.1);
    ui.change(|ui| {
        assert!(ui.screen == Screen::Home && ui.back.is_empty());
        assert_eq!(ui.person(&ui.data.user).name, "Ada Lovelace");
    });
}

#[test]
fn a_name_is_typed_and_kept() {
    let mut ui = setting_up(WIDE, User { name: String::new(), ..ada() });
    assert_eq!(ui.change(|ui| ui.person(&ui.data.user).name.clone()), "ada@example.com");
    // The field is ready to type in, but there's nothing to save yet.
    ui.press("enter");
    assert_eq!(ui.change(|ui| ui.setup.step), Step::You);
    ui.write("Ada Byron");
    ui.press("enter");
    ui.change(|ui| {
        assert_eq!(ui.setup.step, Step::Folders);
        assert_eq!(ui.person(&ui.data.user).name, "Ada Byron");
    });
}

#[test]
fn pictures_are_dropped_in() {
    let things = Things::new("pictures");
    let me = things.file("me.png", &picture::tests::sample(900, 600, 300, image::ImageFormat::Png));
    let letter = things.file("letter.pdf", b"%PDF-1.7");
    let mut ui = setting_up(WIDE, ada());
    drop_paths(&mut ui, 550., 410., &[letter]);
    assert_eq!(ui.change(|ui| ui.setup.problem.clone()), Some(Problem::BadPicture));
    ui.save("wide-setup-bad-picture");
    // The message moved it down.
    drop_paths(&mut ui, 550., 449., &[me]);
    assert_eq!(ui.change(|ui| ui.setup.problem.clone()), None);
    ui.save("wide-setup-own-picture");
    ui.click(CONTINUE.0, CONTINUE.1);
    assert!(ui.change(|ui| ui.person(&ui.data.user).picture.is_some()));

    // "Remove"
    ui.click(BACK.0, BACK.1);
    ui.click(711., 397.);
    ui.click(CONTINUE.0, CONTINUE.1);
    assert!(ui.change(|ui| ui.setup.step == Step::Folders && ui.person(&ui.data.user).picture.is_none()));
}

#[test]
fn folders_are_dropped_in() {
    let things = Things::new("folders");
    let (projects, photos) = (things.folder("Projects"), things.folder("Photos"));
    let file = things.file("notes.txt", b"");
    let mut ui = setting_up(WIDE, ada());
    ui.click(SKIP_YOU.0, SKIP_YOU.1);

    hold_paths(&mut ui, FOLDERS.0, FOLDERS.1, std::slice::from_ref(&file));
    assert_eq!(ui.change(|ui| ui.setup.over.clone()), None);
    ui.send(PlatformInput::FileDrop(FileDropEvent::Exited));
    hold_paths(&mut ui, FOLDERS.0, FOLDERS.1, std::slice::from_ref(&projects));
    assert_eq!(ui.change(|ui| ui.setup.over.clone()).as_deref(), Some("Projects"));
    ui.save("wide-setup-dropping");
    ui.send(PlatformInput::FileDrop(FileDropEvent::Exited));
    assert_eq!(ui.change(|ui| ui.setup.over.clone()), None);

    drop_paths(&mut ui, FOLDERS.0, FOLDERS.1, &[projects.clone(), file]);
    drop_paths(&mut ui, FOLDERS.0, FOLDERS.1, &[projects.clone(), photos]);
    let names = |ui: &Renao| ui.setup.folders.iter().map(|f| f.name.to_string()).collect::<Vec<_>>();
    assert_eq!(ui.change(|ui| names(ui)), ["Projects", "Photos"]);
    ui.save("wide-setup-two-folders");
    // The first one's cross
    ui.click(826., 402.);
    assert_eq!(ui.change(|ui| names(ui)), ["Photos"]);
    ui.click(START.0, START.1);
    ui.change(|ui| {
        assert!(ui.screen == Screen::Home && ui.back.is_empty());
        assert_eq!(ui.data.settings.folders[0].name, "Photos");
    });
}

#[test]
fn every_setup_card() {
    let face = picture::image(include_bytes!("../assets/people/priya.png"));
    let priya = User { name: "Priya Nair".into(), ..ada() };
    for (size, kind) in [(WIDE, "wide"), (SMALL, "small")] {
        let mut ui = setting_up(size, priya.clone());
        ui.change(|ui| {
            ui.sign_in.signed_in_with = Some(Provider::Google);
            ui.you().picture = Some(face.clone());
        });
        ui.save(&format!("{kind}-setup-you"));

        let mut ui = setting_up(size, User { name: String::new(), ..ada() });
        ui.save(&format!("{kind}-setup-nothing-yet"));
        ui.write("Priya Nair");
        ui.save(&format!("{kind}-setup-name"));
        ui.change(|ui| ui.setup.problem = Some(Problem::NotSaved));
        ui.save(&format!("{kind}-setup-not-saved"));

        ui.change(|ui| (ui.setup.step, ui.setup.problem) = (Step::Folders, None));
        ui.save(&format!("{kind}-setup-folder"));
        ui.change(|ui| ui.setup.problem = Some(Problem::CantOpen("Documents".into())));
        ui.save(&format!("{kind}-setup-cant-open"));
        let folder = |name: &str| data::SyncFolder::at(std::path::Path::new(&format!("/Users/priya/{name}")));
        ui.change(|ui| (ui.setup.folders, ui.setup.problem) = (vec![folder("Projects")], None));
        ui.save(&format!("{kind}-setup-chosen"));
        ui.change(|ui| {
            ui.setup.folders.extend(["Photos", "Documents", "A folder with a name that is much too long for its row"].map(folder));
            ui.setup.problem = Some(Problem::CantOpen("Documents".into()));
        });
        ui.save(&format!("{kind}-setup-many"));
    }
}

/// The whole way, over a real socket.
#[test]
fn sets_up_with_the_daemon() {
    let things = Things::new("daemon");
    let (projects, locked) = (things.folder("Projects"), things.folder("Locked"));
    let me = things.file("me.jpg", &picture::tests::sample(900, 600, 300, image::ImageFormat::Jpeg));

    let folder = daemon::tests::Folder::new();
    let fake = daemon::tests::Fake::on_a_new_computer();
    let _server = fake.serve(&folder.socket());
    let mut ui = Ui::open(WIDE);
    ui.window.update(&mut ui.cx, |ui, _, cx| ui.connect(folder.daemon(), cx)).unwrap();
    ui.until(|ui| ui.screen == Screen::Setup);

    drop_paths(&mut ui, 550., 410., &[me]);
    ui.change(|ui| ui.fill("your-name", "Countess", false));
    fake.user.lock().unwrap().stuck = true;
    ui.click(CONTINUE.0, CONTINUE.1);
    ui.until(|ui| ui.setup.problem == Some(Problem::NotSaved));
    fake.user.lock().unwrap().stuck = false;
    // The message moved the button down.
    ui.click(CONTINUE.0, 619.);
    ui.until(|ui| ui.setup.step == Step::Folders);
    {
        let user = fake.user.lock().unwrap();
        assert_eq!((user.name.as_deref(), user.pictures), (Some("Countess"), 1));
        assert!(user.picture.starts_with(b"\x89PNG"));
    }

    drop_paths(&mut ui, FOLDERS.0, FOLDERS.1, &[projects.clone(), locked]);
    ui.change(|ui| {
        assert_eq!(ui.setup.problem, Some(Problem::CantOpen("Locked".into())));
        assert_eq!(ui.setup.folders.len(), 1);
        assert_eq!(ui.data.settings.folders.len(), 0);
    });
    ui.window.update(&mut ui.cx, |ui, _, cx| ui.start_syncing(cx)).unwrap();
    ui.until(|ui| ui.screen == Screen::Home && ui.data.settings.folders.len() == 1);
    assert_eq!(fake.user.lock().unwrap().folders, Some(vec![projects.to_string_lossy().into_owned()]));
    ui.change(|ui| {
        let you = ui.person(&ui.data.user);
        assert!(you.name == "Countess" && you.picture.is_some());
    });

    // Settings changes the same list, and says so if it can't.
    let bad = things.0.join("Locked");
    ui.window.update(&mut ui.cx, |ui, _, cx| ui.change_folders(vec![bad], cx)).unwrap();
    ui.until(|ui| ui.toast.is_some());
    assert_eq!(ui.change(|ui| ui.data.settings.folders.len()), 1);
    ui.window.update(&mut ui.cx, |ui, _, cx| ui.change_folders(Vec::new(), cx)).unwrap();
    ui.until(|ui| ui.data.settings.folders.is_empty());
}

#[test]
fn skipping_is_remembered() {
    let folder = daemon::tests::Folder::new();
    let fake = daemon::tests::Fake::on_a_new_computer();
    let _server = fake.serve(&folder.socket());
    let mut ui = Ui::open(WIDE);
    ui.window.update(&mut ui.cx, |ui, _, cx| ui.connect(folder.daemon(), cx)).unwrap();
    ui.until(|ui| ui.screen == Screen::Setup);
    ui.click(SKIP_YOU.0, SKIP_YOU.1);
    ui.click(SKIP_FOLDERS.0, SKIP_FOLDERS.1);
    assert!(ui.change(|ui| ui.screen == Screen::Home));
    ui.until(|_| fake.user.lock().unwrap().folders == Some(Vec::new()));
    assert_eq!(fake.user.lock().unwrap().name, None);
}

#[test]
fn an_older_daemon_goes_straight_to_home() {
    let folder = daemon::tests::Folder::new();
    let _server = daemon::tests::serve_old(&folder.socket());
    let mut ui = Ui::open(WIDE);
    ui.window.update(&mut ui.cx, |ui, _, cx| ui.connect(folder.daemon(), cx)).unwrap();
    ui.until(|ui| ui.screen == Screen::Home);
}

fn open_a_select(ui: &mut Renao) {
    ui.go(Screen::Search);
    ui.open_menu = Some("search-place".into());
}

#[test]
fn scrolling_closes_an_open_menu() {
    let mut ui = Ui::open(WIDE);
    ui.change(open_a_select);
    ui.save("select");
    ui.scroll(800., 600., -80.);
    assert_eq!(ui.change(|ui| ui.open_menu.clone()), None);
}

#[test]
fn clicking_outside_only_closes_the_menu() {
    let mut ui = Ui::open(WIDE);
    ui.change(open_a_select);
    // "Home" in the sidebar is under the backdrop.
    ui.click(80., 116.);
    assert!(ui.change(|ui| ui.open_menu.is_none() && ui.screen == Screen::Search));
    ui.click(80., 116.);
    assert!(ui.change(|ui| ui.screen == Screen::Home));
}

#[test]
fn the_toggle_hides_the_sidebar_or_peeks() {
    let toggle = if crate::MAC { 94. } else { 26. };
    let mut wide = Ui::open(WIDE);
    assert!(!wide.change(|ui| ui.has_rail()));
    wide.click(toggle, 22.);
    assert!(wide.change(|ui| ui.has_rail()));
    wide.save("collapsed");

    let mut small = Ui::open(SMALL);
    assert!(small.change(|ui| ui.has_rail() && !ui.peeking));
    small.click(toggle, 22.);
    assert!(small.change(|ui| ui.peeking));
    small.save("peek");
    small.click(700., 400.);
    assert!(!small.change(|ui| ui.peeking));
}

/// Opens something with motion on, and checks it moves and then settles on the
/// same picture as without motion.
fn moves_then_settles(size: (f32, f32), name: &str, open: fn(&mut Renao)) {
    let mut ui = Ui::open(size);
    ui.change(open);
    let still = ui.picture();

    let mut ui = Ui::open(size);
    ui.cx.update(|cx| cx.set_reduce_motion(false));
    ui.change(open);
    let first = ui.picture();
    ui.save(&format!("{name}-0"));
    ui.wait(60);
    let middle = ui.picture();
    ui.save(&format!("{name}-60"));
    ui.wait(1000);
    assert!(first != middle && middle != still, "{name} should move");
    assert!(ui.picture() == still, "{name} should settle");
}

#[test]
fn a_page_comes_in() {
    moves_then_settles(WIDE, "enter-page", |ui| ui.go(Screen::Library));
}

#[test]
fn a_menu_comes_in() {
    moves_then_settles(WIDE, "enter-menu", open_a_select);
}

#[test]
fn the_small_sidebar_slides_in() {
    moves_then_settles(SMALL, "enter-peek", |ui| ui.peeking = true);
}

#[test]
fn the_share_dialog_comes_in() {
    moves_then_settles(WIDE, "enter-share", |ui| {
        ui.go(Screen::Library);
        ui.open(Dialog::Share(HARBOUR, "Harbour Park".into()));
    });
}

#[test]
fn the_palette_comes_in() {
    moves_then_settles(WIDE, "enter-palette", Renao::open_command);
}

// ---- Notes, people and devices ----

fn north_border() -> Sheet {
    Sheet::Note("north-border".into())
}

fn open_note(ui: &mut Ui, id: &str) {
    let id = SharedString::from(id.to_string());
    ui.change(|ui| ui.go(Screen::Note(id)));
}

/// The open page's blocks as words.
fn words(ui: &mut Ui, sheet: &Sheet) -> Vec<String> {
    ui.change(|ui| ui.blocks(sheet).iter().map(|b| b.text.to_string()).collect())
}

#[test]
fn a_note_is_made_and_written() {
    let mut ui = Ui::open(WIDE);
    ui.press("cmd-alt-n");
    let id = ui.change(|ui| match &ui.screen {
        Screen::Note(id) => id.clone(),
        other => panic!("{other:?}"),
    });
    let sheet = Sheet::Note(id.clone());
    ui.write("Hedge plan");
    ui.press("enter");
    ui.write("First line");
    ui.press("enter");
    ui.write("- one");
    ui.press("enter");
    ui.write("two");
    ui.change(|ui| {
        assert_eq!(ui.note_title(&id), "Hedge plan");
        let blocks: Vec<_> = ui.blocks(&sheet).iter().map(|b| (b.kind, b.text.to_string())).collect();
        assert_eq!(blocks, vec![
            (BlockKind::Text, "First line".to_string()),
            (BlockKind::Bullets, "one".to_string()),
            (BlockKind::Bullets, "two".to_string()),
        ]);
    });
    ui.save("wide-note-new");
    ui.press("cmd-backspace backspace");
    assert_eq!(words(&mut ui, &sheet).len(), 3, "an empty bullet turns into text first");
    ui.press("cmd-z cmd-z cmd-z");
    assert!(words(&mut ui, &sheet).len() >= 2);
    // Writing somewhere else in the app isn't lost.
    ui.change(|ui| ui.go(Screen::Home));
    assert_eq!(ui.change(|ui| ui.note_title(&id)), "Hedge plan");
}

#[test]
fn the_slash_menu_adds_blocks() {
    let mut ui = Ui::open(WIDE);
    open_note(&mut ui, "28-december");
    let sheet = Sheet::Note("28-december".into());
    let count = words(&mut ui, &sheet).len();
    ui.change(|ui| ui.write_after(sheet.clone(), Line::Block(count - 1)));
    ui.press("enter");
    ui.write("/");
    ui.save("wide-slash");
    ui.write("to-do");
    ui.press("enter");
    ui.write("Buy sedge");
    ui.change(|ui| {
        let last = ui.blocks(&sheet).iter().find(|b| b.text == "Buy sedge").expect("the new block");
        assert_eq!(last.kind, BlockKind::Todo);
    });
    // Words that match nothing stay words.
    ui.press("enter");
    ui.write("/zebra");
    ui.press("enter");
    assert!(words(&mut ui, &sheet).contains(&"/zebra".to_string()));
}

#[test]
fn clicking_a_line_puts_the_caret_in_it() {
    let mut ui = Ui::open(WIDE);
    open_note(&mut ui, "north-border");
    let before = words(&mut ui, &north_border());
    ui.change(|ui| ui.write_at(north_border(), Line::Block(0), 0));
    ui.write("Now ");
    ui.save("wide-note-writing");
    let after = words(&mut ui, &north_border());
    assert_eq!(after[0], format!("Now {}", before[0]));
    // Escape stops writing and stays on the page.
    ui.press("escape");
    ui.change(|ui| {
        assert!(ui.writing.is_none());
        assert_eq!(ui.screen, Screen::Note("north-border".into()));
    });
}

#[test]
fn blocks_change_move_and_go() {
    let mut ui = Ui::open(WIDE);
    open_note(&mut ui, "north-border");
    let sheet = north_border();
    let before = words(&mut ui, &sheet);
    let at = ui.change(|ui| ui.blocks(&sheet).iter().position(|b| b.kind == BlockKind::Todo).unwrap());
    ui.act(Act::Block(sheet.clone(), at, Edit::Into(BlockKind::Quote)));
    assert_eq!(ui.change(|ui| ui.blocks(&sheet)[at].kind), BlockKind::Quote);
    ui.act(Act::Block(sheet.clone(), at, Edit::Duplicate));
    assert_eq!(words(&mut ui, &sheet).len(), before.len() + 1);
    ui.act(Act::Block(sheet.clone(), at, Edit::Delete));
    assert_eq!(words(&mut ui, &sheet), before);
    ui.act(Act::Block(sheet.clone(), at, Edit::MoveTo("fee-ideas".into())));
    assert_eq!(words(&mut ui, &sheet).len(), before.len() - 1);
    assert!(words(&mut ui, &Sheet::Note("fee-ideas".into())).contains(&before[at]));
    ui.act(Act::Block(sheet.clone(), at, Edit::Page));
    ui.change(|ui| {
        assert!(ui.data.notes.iter().filter(|n| n.parent.as_deref() == Some("north-border")).count() > 1);
    });
}

#[test]
fn a_note_is_deleted_and_put_back() {
    let mut ui = Ui::open(WIDE);
    open_note(&mut ui, "north-border");
    let all = ui.change(|ui| ui.data.notes.len());
    ui.press("cmd-backspace");
    ui.change(|ui| {
        assert_eq!(ui.dialog, Some(Dialog::DeleteNote("north-border".into())));
    });
    ui.answer();
    ui.change(|ui| {
        assert!(ui.note_at("planting-schedule").is_none(), "the page inside goes too");
        assert!(ui.data.notes.len() < all);
        ui.go(Screen::Deleted);
    });
    ui.save("wide-deleted-note");
    ui.update(|ui, cx| {
        ui.selected = names(&["North border"]);
        ui.put_back(None);
        assert_eq!(ui.data.notes.len(), all);
        assert!(ui.note_at("tufted-sedge").is_some());
        ui.delete_note(&"north-border".into());
        ui.undo(cx);
        assert_eq!(ui.data.notes.len(), all);
        assert!(ui.data.deleted.iter().all(|d| d.notes.is_empty()));
    });
}

#[test]
fn a_card_moves_between_stages() {
    let mut ui = Ui::open(WIDE);
    open_note(&mut ui, "planting-schedule");
    let stages = ui.change(|ui| ui.note_at("planting-schedule").unwrap().stages.clone());
    let last = stages.last().unwrap().name.clone();
    ui.act(Act::CardStage("tufted-sedge".into(), last.clone()));
    ui.change(|ui| assert_eq!(ui.note_at("tufted-sedge").unwrap().card.as_ref().unwrap().stage, last));
    let all = ui.change(|ui| ui.data.notes.len());
    ui.act(Act::NewCard("planting-schedule".into(), last));
    ui.change(|ui| assert_eq!(ui.data.notes.len(), all + 1));
    for view in ["Table", "Calendar"] {
        ui.change(|ui| {
            ui.go(Screen::Note("planting-schedule".into()));
            ui.picks.insert("board-view".into(), view.into());
        });
        ui.save(&format!("wide-board-{view}"));
    }
    ui.change(|ui| {
        ui.picks.remove("board-view");
        ui.open_beside("siberian-iris".into());
    });
    ui.save("wide-board-beside");
}

#[test]
fn a_page_cannot_move_into_itself() {
    let mut ui = Ui::open(WIDE);
    ui.act(Act::MoveNote("north-border".into(), Some("planting-schedule".into()), "Harbour Park".into()));
    ui.change(|ui| assert_eq!(ui.note_at("north-border").unwrap().parent, None));
    ui.act(Act::MoveNote("north-border".into(), None, "Private".into()));
    ui.change(|ui| assert_eq!(ui.note_at("tufted-sedge").unwrap().space, "Private", "pages inside come along"));
}

#[test]
fn a_file_goes_into_a_note() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.show((HARBOUR, Vec::new()), "Fee proposal.xlsx".into()));
    ui.act(Act::AddToNote("site-visits".into()));
    ui.change(|ui| {
        let blocks = ui.blocks(&Sheet::Note("site-visits".into()));
        assert!(blocks.iter().any(|b| b.kind == BlockKind::File && b.names.iter().any(|n| n == "Fee proposal.xlsx")));
    });
}

#[test]
fn people_are_followed_and_joined() {
    let mut ui = Ui::open(WIDE);
    ui.act(Act::Join("LF".into()));
    ui.change(|ui| {
        assert_eq!(ui.screen, Screen::Together("Soil report.docx".into()));
        ui.follow("MO".into());
        assert_eq!(ui.following.as_deref(), Some("MO"));
    });
    ui.save("wide-following");
    ui.press("escape");
    ui.change(|ui| {
        assert!(ui.following.is_none());
        // Someone who's away has nothing to follow.
        ui.follow("DW".into());
        assert!(ui.following.is_none());
    });
    ui.act(Act::Away);
    ui.change(|ui| assert!(!ui.is_here(ui.person("PN"))));
}

#[test]
fn a_document_is_edited_and_discussed() {
    let mut ui = Ui::open(WIDE);
    let sheet = Sheet::File("Soil report.docx".into());
    ui.change(|ui| ui.open_together(&"Soil report.docx".into()));
    ui.change(|ui| ui.write_after(sheet.clone(), Line::Block(0)));
    ui.write(" Yes");
    assert!(words(&mut ui, &sheet)[0].ends_with(" Yes"));
    let count = ui.change(|ui| ui.threads(&sheet).len());
    ui.press("cmd-shift-c");
    ui.write("Is this right");
    ui.save("wide-comment");
    ui.press("enter");
    ui.change(|ui| {
        assert_eq!(ui.threads(&sheet).len(), count + 1);
        assert!(ui.threads(&sheet).iter().any(|t| t.says.iter().any(|s| s.text == "Is this right")));
    });
    // A comment nobody wrote doesn't stay.
    ui.change(|ui| ui.write_after(sheet.clone(), Line::Block(0)));
    ui.press("cmd-shift-c");
    ui.change(|ui| ui.go(Screen::Home));
    ui.change(|ui| assert_eq!(ui.threads(&sheet).len(), count + 1));
}

#[test]
fn a_mark_is_drawn_on_the_plan() {
    let mut ui = Ui::open(WIDE);
    let sheet = Sheet::File("Planting plan v7.dwg".into());
    ui.change(|ui| ui.open_together(&"Planting plan v7.dwg".into()));
    let count = ui.change(|ui| ui.threads(&sheet).len());
    ui.down(MouseButton::Left, 420., 500.);
    ui.drag(460., 520.);
    ui.drag(500., 510.);
    ui.let_go(500., 510.);
    ui.write("Move this");
    ui.press("enter");
    ui.save("wide-marked");
    ui.change(|ui| {
        assert_eq!(ui.threads(&sheet).len(), count + 1);
        ui.zoom = 0.75;
    });
    ui.save("wide-marking-small");
}

#[test]
fn devices_connect_and_disconnect() {
    let mut ui = Ui::open(WIDE);
    let count = ui.change(|ui| ui.data.devices.len());
    ui.act(Act::ConnectDevice);
    ui.change(|ui| {
        ui.connect_waiting();
        assert_eq!(ui.data.devices.len(), count + 1);
        assert_eq!(ui.data.devices[ui.device].name, "Site laptop");
    });
    ui.save("wide-connected");
    ui.act(Act::ConnectDevice);
    ui.save("wide-dialog-connect-nobody");
    ui.change(|ui| ui.close_dialog());
    let at = ui.change(|ui| ui.device);
    ui.act(Act::Disconnect(at));
    ui.answer();
    ui.update(|ui, cx| {
        assert_eq!(ui.data.devices.len(), count);
        ui.undo(cx);
        assert_eq!(ui.data.devices.len(), count + 1);
    });
    ui.act(Act::RenameDevice(1));
    ui.save("wide-device-naming");
    ui.press("cmd-a");
    ui.write("Big screen");
    ui.press("enter");
    ui.change(|ui| assert_eq!(ui.data.devices[1].name, "Big screen"));
    ui.act(Act::PauseDevice(1));
    ui.save("wide-device-paused");
}

#[test]
fn renaming_a_library_keeps_its_notes() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| {
        ui.naming = Some(Naming::Library(HARBOUR));
        ui.fill("naming", "Harbour Gardens", true);
        ui.finish_naming();
        assert_eq!(ui.note_at("north-border").unwrap().space, "Harbour Gardens");
    });
}

fn label_files(ui: &mut Ui, label: &str) -> u32 {
    ui.change(|ui| ui.data.labels.iter().find(|l| l.name == label).map_or(0, |l| l.files))
}

fn label_of(ui: &mut Ui, file: &str) -> SharedString {
    ui.change(|ui| ui.everything().into_iter().find(|(_, f)| f.name == file).unwrap().1.label.clone())
}

#[test]
fn labels_gather_files() {
    let mut ui = Ui::open(WIDE);
    let files = |ui: &mut Ui, label: &str| -> Vec<SharedString> {
        ui.change(|ui| ui.labelled(label).iter().map(|(_, f)| f.name.clone()).collect())
    };
    // A label has the files of those inside it too.
    let (client, approved) = (files(&mut ui, "Client"), files(&mut ui, "Approved"));
    assert!(!approved.is_empty() && approved.iter().all(|f| client.contains(f)));
    ui.change(|ui| assert_eq!(ui.label_color("Approved"), ui.label_color("Client")));

    // Moving a file from one to another moves both counts.
    let (before, finance) = (label_files(&mut ui, "Client"), label_files(&mut ui, "Finance"));
    ui.change(|ui| {
        ui.visit(HARBOUR, Vec::new());
        ui.selected = names(&["Soil report.docx"]);
    });
    ui.act(Act::Label("Invoices".into()));
    assert_eq!(label_of(&mut ui, "Soil report.docx"), "Invoices");
    assert_eq!((label_files(&mut ui, "Client"), label_files(&mut ui, "Finance")), (before - 1, finance + 1));

    // A suggestion, and changing one's mind.
    ui.act(Act::Suggest(0, Some("Drafts".into())));
    ui.update(|ui, cx| {
        assert_eq!(ui.data.unlabelled.len(), 3);
        ui.undo(cx);
        assert_eq!(ui.data.unlabelled.len(), 4);
    });
}

#[test]
fn labels_are_made_changed_and_deleted() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.go(Screen::Label("Client".into())));
    ui.act(Act::NewLabelIn("Client".into()));
    ui.write("Sent");
    ui.save("wide-dialog-label-typed");
    ui.press("enter");
    ui.change(|ui| assert_eq!(ui.outer_label("Sent").unwrap().name, "Client"));

    // A new name goes along everywhere, and a taken one isn't accepted.
    ui.act(Act::EditLabel("Client".into()));
    ui.write("Finance");
    ui.press("enter");
    ui.change(|ui| assert!(ui.dialog.is_some()));
    ui.press("cmd-a");
    ui.write("Customer");
    ui.press("enter");
    ui.change(|ui| {
        assert!(ui.dialog.is_none());
        assert_eq!(ui.screen, Screen::Label("Customer".into()));
        assert!(ui.data.rules.iter().any(|r| r.label == "Customer" && r.then == "Label it Customer"));
        assert!(ui.data.labels.iter().all(|l| l.name != "Client"));
    });
    assert_eq!(label_of(&mut ui, "Soil report.docx"), "In review");

    // Files of a label inside another go back to the outer one.
    ui.act(Act::DeleteLabel("In review".into()));
    assert_eq!(label_of(&mut ui, "Soil report.docx"), "Customer");
    ui.act(Act::DeleteLabel("Customer".into()));
    assert_eq!(label_of(&mut ui, "Soil report.docx"), "");
    ui.update(|ui, cx| {
        assert_eq!(ui.screen, Screen::Labels);
        assert!(ui.data.labels.iter().all(|l| l.name != "Approved"));
        ui.undo(cx);
        assert!(ui.data.labels.iter().any(|l| l.name == "Approved"));
    });
    assert_eq!(label_of(&mut ui, "Soil report.docx"), "Customer");

    // A label nothing has yet.
    ui.act(Act::NewLabel);
    ui.write("Planting");
    ui.press("enter");
    ui.save("wide-labels-four");
    ui.act(Act::Go(Screen::Label("Planting".into())));
    ui.save("wide-label-empty");
}

#[test]
fn rules_are_added() {
    let mut ui = Ui::open(WIDE);
    let count = ui.change(|ui| ui.data.rules.len());
    ui.act(Act::NewRule("Drafts".into()));
    ui.press("enter");
    ui.change(|ui| assert_eq!(ui.data.rules.len(), count, "it needs words first"));
    ui.write("option");
    ui.press("enter");
    ui.change(|ui| {
        let rule = ui.data.rules.last().unwrap();
        assert_eq!((rule.when.as_ref(), rule.then.as_ref()), ("When a file name contains \"option\"", "Label it Drafts"));
        ui.go(Screen::Labels);
        ui.data.unlabelled.clear();
    });
    ui.save("wide-labels-done");
    ui.act(Act::DeleteRule(count));
    ui.change(|ui| assert_eq!(ui.data.rules.len(), count));
}

#[test]
fn files_are_dropped_on_a_label() {
    let mut ui = Ui::open(WIDE);
    ui.change(|ui| ui.visit(HARBOUR, Vec::new()));
    let count = label_files(&mut ui, "Finance");
    // Soil report, from the list to Finance in the sidebar.
    ui.down(MouseButton::Left, 340., 566.);
    ui.drag(330., 570.);
    ui.drag(90., 604.);
    ui.save("wide-label-dragging");
    ui.let_go(90., 604.);
    assert_eq!(label_of(&mut ui, "Soil report.docx"), "Finance");
    assert_eq!(label_files(&mut ui, "Finance"), count + 1);
    ui.update(|ui, cx| ui.undo(cx));
    assert_eq!(label_of(&mut ui, "Soil report.docx"), "In review");
}

#[test]
fn adding_files_starts_empty() {
    for (kind, size) in [("wide", WIDE), ("small", SMALL)] {
        let mut ui = Ui::open(size);
        ui.change(|ui| ui.open(Dialog::AddFiles));
        ui.save(&format!("{kind}-dialog-add-empty"));
    }
}

#[test]
fn the_mouse_works_on_the_new_screens() {
    let mut ui = Ui::open(WIDE);
    open_note(&mut ui, "north-border");
    // The end of "Swap the last eight grasses for sedge @Priya".
    ui.click(860., 779.);
    ui.write(" today");
    assert!(words(&mut ui, &north_border()).iter().any(|w| w.ends_with("@Priya today")));
    // Its box.
    ui.click(450., 779.);
    ui.change(|ui| {
        let line = ui.blocks(&north_border()).iter().find(|b| b.text.starts_with("Swap")).unwrap();
        assert!(line.on);
    });
    // Someone on the Team page.
    ui.change(|ui| ui.go(Screen::Team));
    ui.click(420., 472.);
    ui.save("wide-who-from-team");
    ui.change(|ui| assert_eq!(ui.menu.as_ref().map(|m| m.kind.clone()), Some(MenuKind::Who("LF".into()))));
    ui.press("escape");
    // A card dragged from Ordered to Planted.
    open_note(&mut ui, "planting-schedule");
    ui.down(MouseButton::Left, 640., 470.);
    ui.drag(660., 474.);
    ui.drag(1180., 330.);
    ui.save("wide-card-dragging");
    ui.let_go(1180., 330.);
    ui.change(|ui| {
        assert_eq!(ui.note_at("purple-moor-grass").unwrap().card.as_ref().unwrap().stage, "Planted");
        assert_eq!(ui.screen, Screen::Note("planting-schedule".into()), "letting go doesn't open it");
    });
    // A device on the shelf, and its switch.
    ui.change(|ui| ui.go(Screen::Devices));
    ui.click(556., 290.);
    assert_eq!(ui.change(|ui| ui.device), 1);
    ui.click(1299., 209.);
    assert!(ui.change(|ui| ui.data.devices[1].paused));
}

#[test]
fn details_are_changed_in_the_panel() {
    let mut ui = Ui::open(WIDE);
    let details = || (HARBOUR, names(&["Drawings", "Details"]));
    ui.change(|ui| ui.show(details(), "Bench detail.skp".into()));
    ui.save("wide-details");

    // The label opens every label there is, and takes a new one.
    let label = (1190., 216.);
    ui.click(label.0, label.1);
    ui.save("wide-details-label");
    ui.change(|ui| assert_eq!(ui.menu.as_ref().map(|m| m.kind.clone()), Some(MenuKind::Label)));
    ui.act(Act::NewLabelFor);
    ui.write("Joinery");
    ui.press("enter");
    assert_eq!(label_of(&mut ui, "Bench detail.skp"), "Joinery");
    ui.change(|ui| ui.toast = None);
    ui.save("wide-details-new-label");
    ui.act(Act::Label(SharedString::default()));
    assert_eq!(label_of(&mut ui, "Bench detail.skp"), "");
    ui.save("wide-details-no-label");
    ui.click(label.0, label.1);
    ui.change(|ui| assert_eq!(ui.menu.as_ref().map(|m| m.kind.clone()), Some(MenuKind::Label)));
    ui.press("escape");

    // The name is typed over in the panel. Escape keeps the old one.
    let name = (1150., 130.);
    ui.click(name.0, name.1);
    ui.change(|ui| assert!(ui.naming == Some(Naming::Details("Bench detail.skp".into()))));
    ui.save("wide-details-naming");
    ui.write("Nope");
    ui.press("escape");
    ui.change(|ui| assert_eq!(ui.selected, names(&["Bench detail.skp"])));
    ui.click(name.0, name.1);
    ui.write("Oak bench.skp");
    // A click elsewhere in the panel saves it.
    ui.click(1200., 780.);
    ui.change(|ui| {
        assert!(ui.naming.is_none());
        assert_eq!(ui.selected, names(&["Oak bench.skp"]));
        assert!(ui.here().iter().any(|f| f.name == "Oak bench.skp"));
    });
    ui.save("wide-details-renamed");
}
