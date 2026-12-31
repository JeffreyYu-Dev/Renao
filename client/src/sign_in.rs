//! Signing in with the browser, and what the app does when the daemon says who
//! is signed in.

use std::{path::PathBuf, rc::Rc};

use gpui::{AnyElement, Context, Div, FontWeight, Stateful, Task, div, img, prelude::*, px};

use crate::{
    Renao, Screen, Toast,
    daemon::{Daemon, Error, Failure, Folders, Provider, Session, State, User},
    data::{Person, SyncFolder},
    picture,
    screens::note,
    ui::*,
};

pub struct SignIn {
    /// The sample has none, and lets anyone in.
    pub daemon: Option<Rc<Daemon>>,
    /// What the daemon said last. Nothing until it's found, or isn't there.
    pub session: Option<Session>,
    /// What syncs on this computer. Nothing until the daemon has said.
    pub folders: Option<Folders>,
    /// The page that's open in the browser, while this window waits for it.
    pub page: Option<String>,
    /// The one that was used last.
    pub provider: Provider,
    /// Where the user signed in, if that was since the app opened.
    pub signed_in_with: Option<Provider>,
    /// Which of the user's pictures is showing, and the one that's on its way.
    picture: String,
    fetching: Option<Task<()>>,
    /// Somebody was signed in, as far as the app knows.
    signed_in: bool,
    /// Signing out worked here, but the server doesn't know.
    pub untold: bool,
    /// The last thing that was asked. A new one takes its place, and stops it.
    asking: Option<Task<()>>,
}

impl Default for SignIn {
    fn default() -> Self {
        Self {
            daemon: None,
            session: Some(Session { state: State::SignedOut, failure: None }),
            folders: Some(Folders { paths: Vec::new(), chosen: true, user: None }),
            page: None,
            provider: Provider::GitHub,
            signed_in_with: None,
            picture: String::new(),
            fetching: None,
            signed_in: false,
            untold: false,
            asking: None,
        }
    }
}

impl SignIn {
    /// Whether the daemon can start a sign-in.
    fn ready(&self) -> bool {
        self.session.as_ref().is_some_and(|s| !matches!(s.state, State::NotRunning | State::Unavailable(_)))
    }

    /// What the user should know before they try again.
    fn message(&self) -> Option<Div> {
        let session = self.session.as_ref()?;
        let warning = |title, detail: &str| Some(message(icon("triangle-alert", 16., WARN), title, detail));
        let news = |title, detail| Some(message(icon("info", 16., MUTE), title, detail));
        match (&session.state, session.failure) {
            (State::NotRunning, _) => {
                warning("Syncing isn't running on this computer", "Start the daemon to go on.")
            }
            (State::Unavailable(_), _) => {
                warning("Can't reach the server", "Renao keeps trying. You can continue offline.")
            }
            _ if self.untold => {
                news("Signed out on this computer", "The server wasn't told, and may still list it.")
            }
            (_, None) => None,
            (_, Some(Failure::Cancelled)) => {
                news("Sign-in was cancelled", "Nothing changed. Try again when you're ready.")
            }
            (_, Some(Failure::EmailNotVerified)) => {
                let detail = format!("Verify it with {} first, then try again.", self.provider.name());
                warning("Your email isn't verified", &detail)
            }
            (_, Some(Failure::TimedOut)) => {
                warning("That took too long", "The page stopped working. Try again.")
            }
            (_, Some(Failure::Other)) => warning("That didn't work", "Try again in a moment."),
        }
    }
}

impl Provider {
    pub fn name(self) -> &'static str {
        match self {
            Self::GitHub => "GitHub",
            Self::Google => "Google",
        }
    }

    fn logo(self, size: f32) -> AnyElement {
        match self {
            Self::GitHub => icon("github", size, INK).into_any_element(),
            // An image keeps its own colours.
            Self::Google => img("icons/google.svg").size(px(size)).flex_none().into_any_element(),
        }
    }
}

// ---- What happens ----

impl Renao {
    /// Follows the daemon from now on. It says whether to sign in first.
    pub fn connect(&mut self, daemon: Daemon, cx: &mut Context<Self>) {
        let (mut sessions, mut folders) = (daemon.watch(), daemon.watch_folders());
        cx.spawn(async move |this, cx| {
            while folders.changed().await.is_ok() {
                let Some(folders) = folders.borrow_and_update().clone() else { continue };
                let changed = this.update(cx, |this, cx| {
                    this.folders_changed(folders);
                    cx.notify();
                });
                if changed.is_err() {
                    break;
                }
            }
        })
        .detach();
        cx.spawn(async move |this, cx| {
            while sessions.changed().await.is_ok() {
                let Some(session) = sessions.borrow_and_update().clone() else { continue };
                let changed = this.update(cx, |this, cx| {
                    this.session_changed(session);
                    this.fetch_picture(cx);
                    cx.notify();
                });
                if changed.is_err() {
                    break;
                }
            }
        })
        .detach();
        self.sign_in = SignIn { daemon: Some(Rc::new(daemon)), session: None, folders: None, ..SignIn::default() };
        self.screen = Screen::SignIn;
    }

    pub fn session_changed(&mut self, session: Session) {
        if session.state != State::SigningIn {
            self.sign_in.page = None;
        }
        match &session.state {
            State::SignedIn(user) => self.welcome(user, true),
            State::Unavailable(Some(user)) => self.welcome(user, false),
            // Whoever continued offline wasn't signed in, and can go on.
            State::SignedOut if self.sign_in.signed_in => self.show_sign_in(),
            _ => {}
        }
        self.sign_in.session = Some(session);
        self.go_on();
    }

    pub fn folders_changed(&mut self, folders: Folders) {
        self.data.settings.folders = folders.paths.iter().map(|path| SyncFolder::at(path)).collect();
        self.sign_in.folders = Some(folders);
        self.go_on();
    }

    fn welcome(&mut self, user: &User, online: bool) {
        let you = self.you();
        you.name = if user.name.is_empty() { &user.email } else { &user.name }.clone().into();
        you.email = user.email.clone().into();
        you.photo = None;
        self.data.online = online;
        self.sign_in.signed_in = true;
        self.sign_in.untold = false;
    }

    /// The user, in the data.
    pub fn you(&mut self) -> &mut Person {
        let id = &self.data.user;
        self.data.people.iter_mut().find(|p| p.id == *id).expect("the user is one of the people")
    }

    /// Goes on from the sign-in screen, once it's clear who is signed in and
    /// whether they have set up this computer.
    fn go_on(&mut self) {
        if self.screen != Screen::SignIn || !self.sign_in.signed_in {
            return;
        }
        match (self.sign_in.session.as_ref().map(|session| &session.state), &self.sign_in.folders) {
            (Some(State::Unavailable(Some(_))), _) => self.enter_app(),
            // Those of whoever was here before. The right ones are on their way.
            (Some(State::SignedIn(user)), Some(Folders { user: Some(whose), .. })) if *whose != user.id => {}
            (Some(State::SignedIn(_)), Some(Folders { chosen: true, .. })) => self.enter_app(),
            (Some(State::SignedIn(_)), Some(_)) => self.start_setup(),
            _ => {}
        }
    }

    /// Gets the user's picture, if it isn't the one that's showing.
    fn fetch_picture(&mut self, cx: &mut Context<Self>) {
        let Some(Session { state: State::SignedIn(user), .. }) = &self.sign_in.session else { return };
        let Some(daemon) = self.sign_in.daemon.clone().filter(|_| user.picture != self.sign_in.picture) else { return };
        let wanted = user.picture.clone();
        if wanted.is_empty() {
            self.sign_in.fetching = None;
            self.sign_in.picture = wanted;
            self.you().picture = None;
            return;
        }
        self.sign_in.fetching = Some(cx.spawn(async move |this, cx| {
            // Without it, their initials show.
            let Ok(bytes) = daemon.picture().await else { return };
            let small = cx.background_executor().spawn(async move { picture::small(&bytes).map(|png| picture::image(&png)) });
            let Some(image) = small.await else { return };
            _ = this.update(cx, |this, cx| {
                this.sign_in.picture = wanted;
                this.you().picture = Some(image);
                cx.notify();
            });
        }));
    }

    /// Syncs these folders instead. If that fails, everything stays as it was.
    pub fn change_folders(&mut self, folders: Vec<PathBuf>, cx: &mut Context<Self>) {
        let Some(daemon) = self.sign_in.daemon.clone() else {
            self.data.settings.folders = folders.iter().map(|path| SyncFolder::at(path)).collect();
            return;
        };
        cx.spawn(async move |this, cx| {
            let (title, detail) = match daemon.set_folders(&folders).await {
                Ok(None) => return,
                Ok(Some(path)) => (format!("Couldn't open {}", crate::setup::folder_name(&path)), "Nothing changed"),
                Err(Error::NotRunning) => {
                    ("Couldn't change the folders".into(), "Syncing isn't running on this computer")
                }
                Err(Error::Failed) => ("Couldn't change the folders".into(), "Try again in a moment"),
            };
            _ = this.update(cx, |this, cx| {
                this.toast = Some(Toast::new("triangle-alert", title, detail));
                cx.notify();
            });
        })
        .detach();
    }

    pub fn enter_app(&mut self) {
        self.go(Screen::Home);
        self.back.clear();
    }

    pub fn continue_offline(&mut self) {
        self.data.online = false;
        self.enter_app();
    }

    fn show_sign_in(&mut self) {
        self.dialog = None;
        self.menu = None;
        self.open_menu = None;
        self.command = None;
        self.go(Screen::SignIn);
        self.back.clear();
        self.forward.clear();
        self.sign_in.signed_in = false;
        // The next one may be someone else.
        self.sign_in.fetching = None;
        self.sign_in.picture.clear();
        self.you().picture = None;
    }

    fn start_sign_in(&mut self, provider: Provider, cx: &mut Context<Self>) {
        let Some(daemon) = self.sign_in.daemon.clone() else { return self.enter_app() };
        if !self.sign_in.ready() {
            return;
        }
        self.sign_in.provider = provider;
        self.sign_in.signed_in_with = Some(provider);
        self.sign_in.untold = false;
        self.sign_in.asking = Some(cx.spawn(async move |this, cx| {
            let page = daemon.start_sign_in(provider).await;
            _ = this.update(cx, |this, cx| {
                match page {
                    Ok(page) => {
                        cx.open_url(&page);
                        this.sign_in.page = Some(page);
                    }
                    Err(_) => {
                        if let Some(session) = &mut this.sign_in.session {
                            session.failure = Some(Failure::Other);
                        }
                    }
                }
                cx.notify();
            });
        }));
    }

    pub fn sign_out(&mut self, cx: &mut Context<Self>) {
        self.dialog = None;
        let Some(daemon) = self.sign_in.daemon.clone() else { return self.show_sign_in() };
        self.sign_in.asking = Some(cx.spawn(async move |this, cx| {
            let told = daemon.sign_out().await;
            _ = this.update(cx, |this, cx| {
                match told {
                    Ok(told) => {
                        this.show_sign_in();
                        this.sign_in.untold = !told;
                    }
                    // They continued offline, and want to sign in after all.
                    Err(Error::NotRunning) if !this.sign_in.signed_in => this.show_sign_in(),
                    Err(error) => {
                        let why = match error {
                            Error::NotRunning => "Syncing isn't running on this computer",
                            Error::Failed => "Try again in a moment",
                        };
                        this.toast = Some(Toast::new("triangle-alert", "Couldn't sign out", why));
                    }
                }
                cx.notify();
            });
        }));
    }
}

// ---- How it looks ----

impl Renao {
    pub fn sign_in_screen(&self, cx: &mut Context<Self>) -> Div {
        let content = match (&self.sign_in.session, &self.sign_in.page) {
            (None, _) => checking(),
            // The folders are still to come.
            (Some(Session { state: State::SignedIn(_), .. }), _) if self.sign_in.signed_in => checking(),
            (_, Some(page)) => card_on_dots(self.waiting(page.clone(), cx)),
            _ => card_on_dots(self.choose_provider(cx)),
        };
        self.on_dots(content, cx)
    }

    /// In the middle of a window that has nothing else.
    pub fn on_dots(&self, content: Div, cx: &mut Context<Self>) -> Div {
        row()
            .relative()
            .size_full()
            .justify_center()
            .child(dots().absolute().inset_0())
            .child(content)
            .child(self.drag_strip(cx).absolute().top_0().left_0())
    }

    fn choose_provider(&self, cx: &mut Context<Self>) -> Div {
        let ready = self.sign_in.ready();
        let buttons = [("github", Provider::GitHub), ("google", Provider::Google)].map(|(id, provider)| {
            wide_button(id, "", Style::Outline)
                .gap_2()
                .child(provider.logo(16.))
                .child(name(format!("Continue with {}", provider.name())))
                .when(!ready, |d| d.opacity(0.5))
                .on_click(cx.listener(move |this, _, _, cx| {
                    this.start_sign_in(provider, cx);
                    cx.notify();
                }))
        });
        inner_card()
            .child(titled("Sign in to Renao", "Your files, here and in the cloud"))
            .children(self.sign_in.message())
            .child(col().gap_2().children(buttons))
            .child(note("Opens your browser, and makes an account if you're new."))
            .child(dashed_line())
            .child(
                row()
                    .id("continue-offline")
                    .gap_3()
                    .cursor_pointer()
                    .child(tile("laptop", 32.))
                    .child(
                        col()
                            .flex_1()
                            .min_w_0()
                            .gap(px(2.))
                            .child(name("Continue offline"))
                            .child(note("Open the files already on this computer")),
                    )
                    .on_click(Self::on(cx, Self::continue_offline)),
            )
    }

    /// Shown while the user is in the browser.
    fn waiting(&self, page: String, cx: &mut Context<Self>) -> Div {
        let provider = self.sign_in.provider;
        let again = wide_button("open-again", "Open the page again", Style::Outline)
            .on_click(cx.listener(move |_, _, _, cx| cx.open_url(&page)));
        let back = wide_button("go-back", "Go back", Style::Outline).on_click(Self::on(cx, |this| this.sign_in.page = None));
        inner_card()
            .child(titled(
                "Finish in your browser",
                "Sign in on the page that just opened. This window moves on by itself.",
            ))
            .child(message(
                provider.logo(20.),
                format!("Waiting for {}", provider.name()),
                "The page works for 5 minutes",
            ))
            .child(row().gap_2().child(again.flex_1()).child(back.flex_1()))
    }
}

/// Before the daemon has said anything.
fn checking() -> Div {
    col()
        .relative()
        .items_center()
        .gap(px(14.))
        .child(img("icons/logo.svg").size(px(40.)))
        .child(text(BODY, MUTE, "Checking who's signed in"))
}

pub fn card_on_dots(inner: Div) -> Div {
    div()
        .relative()
        .w(px(400.))
        .p(px(5.))
        .rounded(px(18.))
        .border_1()
        .border_color(rgb(LINE))
        .bg(rgb(SUB))
        .shadow(shadow(16., 48., 0.3))
        .child(inner)
}

pub fn inner_card() -> Div {
    card().rounded(px(13.)).p(px(28.)).gap(px(18.))
}

fn titled(title: &'static str, detail: &'static str) -> Div {
    col()
        .gap(px(2.))
        .child(img("icons/logo.svg").size(px(40.)).mb(px(12.)))
        .child(text(20., INK, title).line_height(px(26.)).font_weight(FontWeight::SEMIBOLD))
        .child(div().text_color(rgb(MUTE)).child(detail))
}

pub fn wide_button(id: &'static str, label: &'static str, style: Style) -> Stateful<Div> {
    button(id, None, label, style).h(px(40.)).rounded(px(8.)).font_weight(FontWeight::MEDIUM)
}

/// A box with something to know, between the title and the buttons.
pub fn message(mark: impl IntoElement, title: impl Into<gpui::SharedString>, detail: &str) -> Div {
    row()
        .gap(px(10.))
        .px(px(12.))
        .py(px(11.))
        .rounded(px(8.))
        .border_1()
        .border_color(rgb(LINE))
        .bg(rgb(SUB))
        .child(mark)
        .child(col().flex_1().min_w_0().gap(px(2.)).child(name(title)).child(note(detail.to_string())))
}

/// A quiet grid of dots.
fn dots() -> gpui::Canvas<()> {
    gpui::canvas(
        |_, _, _| (),
        |bounds, _, window, _| {
            let gap = 22.;
            let (w, h) = (f32::from(bounds.size.width), f32::from(bounds.size.height));
            for y in 0..(h / gap) as u32 {
                for x in 0..(w / gap) as u32 {
                    let at = bounds.origin + gpui::point(px((x as f32 + 0.5) * gap), px((y as f32 + 0.5) * gap));
                    let dot = gpui::Bounds::new(at, gpui::size(px(1.5), px(1.5)));
                    window.paint_quad(gpui::fill(dot, rgb(BAR)));
                }
            }
        },
    )
}

