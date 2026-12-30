//! Signing in with the browser, and what the app does when the daemon says who
//! is signed in.

use std::rc::Rc;

use gpui::{AnyElement, Context, Div, FontWeight, Stateful, Task, div, img, prelude::*, px};

use crate::{
    Renao, Screen, Toast,
    daemon::{Daemon, Error, Failure, Provider, Session, State, User},
    screens::note,
    ui::*,
};

pub struct SignIn {
    /// The sample has none, and lets anyone in.
    daemon: Option<Rc<Daemon>>,
    /// What the daemon said last. Nothing until it's found, or isn't there.
    pub session: Option<Session>,
    /// The page that's open in the browser, while this window waits for it.
    pub page: Option<String>,
    /// The one that was used last.
    pub provider: Provider,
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
            page: None,
            provider: Provider::GitHub,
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
    fn name(self) -> &'static str {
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
        let mut sessions = daemon.watch();
        cx.spawn(async move |this, cx| {
            while sessions.changed().await.is_ok() {
                let Some(session) = sessions.borrow_and_update().clone() else { continue };
                let changed = this.update(cx, |this, cx| {
                    this.session_changed(session);
                    cx.notify();
                });
                if changed.is_err() {
                    break;
                }
            }
        })
        .detach();
        self.sign_in = SignIn { daemon: Some(Rc::new(daemon)), session: None, ..SignIn::default() };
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
    }

    fn welcome(&mut self, user: &User, online: bool) {
        let id = self.data.user.clone();
        if let Some(you) = self.data.people.iter_mut().find(|p| p.id == id) {
            you.name = user.name.clone().into();
            you.email = user.email.clone().into();
            you.photo = None;
        }
        self.data.online = online;
        self.sign_in.signed_in = true;
        self.sign_in.untold = false;
        if self.screen == Screen::SignIn {
            self.enter_app();
        }
    }

    fn enter_app(&mut self) {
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
    }

    fn start_sign_in(&mut self, provider: Provider, cx: &mut Context<Self>) {
        let Some(daemon) = self.sign_in.daemon.clone() else { return self.enter_app() };
        if !self.sign_in.ready() {
            return;
        }
        self.sign_in.provider = provider;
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
            (_, Some(page)) => outer_card(self.waiting(page.clone(), cx)),
            _ => outer_card(self.choose_provider(cx)),
        };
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
            wide_button(id, "")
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
        let again = wide_button("open-again", "Open the page again")
            .on_click(cx.listener(move |_, _, _, cx| cx.open_url(&page)));
        let back = wide_button("go-back", "Go back").on_click(Self::on(cx, |this| this.sign_in.page = None));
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

fn outer_card(inner: Div) -> Div {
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

fn inner_card() -> Div {
    card().rounded(px(13.)).p(px(28.)).gap(px(18.))
}

fn titled(title: &'static str, detail: &'static str) -> Div {
    col()
        .gap(px(2.))
        .child(img("icons/logo.svg").size(px(40.)).mb(px(12.)))
        .child(text(20., INK, title).line_height(px(26.)).font_weight(FontWeight::SEMIBOLD))
        .child(div().text_color(rgb(MUTE)).child(detail))
}

fn wide_button(id: &'static str, label: &'static str) -> Stateful<Div> {
    button(id, None, label, Style::Outline).h(px(40.)).rounded(px(8.)).font_weight(FontWeight::MEDIUM)
}

/// A box with something to know, between the title and the buttons.
fn message(mark: impl IntoElement, title: impl Into<gpui::SharedString>, detail: &str) -> Div {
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

