//! The devices that are connected to file sync.

use gpui::{
    AnyElement, Context, Div, SharedString, Stateful, Window, div, prelude::*, px, relative,
};

use crate::{
    Naming, Renao, Toast,
    data::{Device, DeviceKind, Synced},
    menus::{Act, MenuKind},
    screens::{header, note, screen},
    ui::*,
};

/// How tall the shelf is, and where the devices stand on it.
const SHELF: f32 = 224.;
const FLOOR: f32 = 142.;

// Colours of the drawn devices. They look the same in every theme.
const CASE: u32 = 0x0a0b0d;
const BEZEL: u32 = 0x3a3c43;
const METAL: u32 = 0x4b4e56;

pub fn device_icon(kind: DeviceKind) -> &'static str {
    match kind {
        DeviceKind::Laptop => "laptop",
        DeviceKind::Desktop | DeviceKind::Tower => "monitor",
        DeviceKind::Phone => "smartphone",
    }
}

fn connection(device: &Device) -> Div {
    let (icon_name, color, label) = match device {
        Device { connected: true, paused: true, .. } => ("cloud", MUTE, "Paused"),
        Device { connected: true, .. } => ("circle-check", GREEN, "Connected"),
        _ => ("cloud-off", MUTE, "Not connected"),
    };
    row().gap(px(6.)).child(icon(icon_name, 15., color)).child(text(BODY, if device.connected { INK } else { MUTE }, label))
}

/// What's on a device's screen. One that's off is hatched.
fn display(device: &Device, round: f32) -> Div {
    let picture = device.picture.as_ref().filter(|_| device.connected);
    match picture {
        Some(name) => filled(format!("pictures/{name}.png"), |i| i.rounded(px(round))).size_full(),
        None => div().relative().size_full().child(hatch(METAL.into()).absolute().inset_0().rounded(px(round))),
    }
}

/// A device drawn from boxes. Its feet are at the bottom.
fn drawing(device: &Device) -> Div {
    let foot = |wide: f32, high: f32| div().w(px(wide)).h(px(high)).flex_none().bg(rgb(METAL));
    let rim = |wide: f32, high: f32, round: f32| {
        div().w(px(wide)).h(px(high)).flex_none().p(px(4.)).rounded(px(round)).border_1().border_color(rgb(METAL)).bg(rgb(CASE))
    };
    let stack = col().flex_none().items_center();
    match device.kind {
        DeviceKind::Laptop => stack
            .child(rim(134., 89., 6.).rounded_b(px(0.)).child(display(device, 2.)))
            .child(foot(164., 8.).rounded_b(px(6.)).rounded_t(px(2.))),
        DeviceKind::Desktop => stack
            .child(
                col()
                    .w(px(156.))
                    .h(px(101.))
                    .flex_none()
                    .rounded(px(6.))
                    .bg(rgb(BEZEL))
                    .p(px(4.))
                    .pb(px(13.))
                    .child(display(device, 2.)),
            )
            .child(foot(40., 22.))
            .child(foot(56., 2.)),
        DeviceKind::Tower => row()
            .flex_none()
            .items_end()
            .gap(px(12.))
            .child(
                stack.child(rim(132., 91., 5.).child(display(device, 2.))).child(foot(9., 19.)).child(foot(46., 3.).rounded(px(1.))),
            )
            .child(
                rim(37., 86., 5.)
                    .flex()
                    .flex_col()
                    .items_center()
                    .pt(px(10.))
                    .gap(px(3.))
                    .child(foot(18., 2.))
                    .child(foot(18., 2.)),
            ),
        DeviceKind::Phone => stack.child(
            rim(50., 102., 9.).p(px(3.)).relative().child(display(device, 6.)).child(
                div().absolute().top(px(6.)).left(px(17.)).w(px(14.)).h(px(3.)).rounded_full().bg(rgb(CASE)),
            ),
        ),
    }
}

impl Renao {
    /// Indexes of the user's devices, or of everyone else's.
    fn owned(&self, yours: bool) -> Vec<usize> {
        let devices = self.data.devices.iter().enumerate();
        devices.filter(|(_, d)| (d.owner == self.data.user) == yours).map(|(i, _)| i).collect()
    }

    /// What a device is doing. This computer's own news comes from the syncing page.
    pub fn device_detail(&self, device: &Device) -> String {
        match device {
            Device { this: true, .. } if self.data.sync.paused => "This computer, paused".into(),
            Device { this: true, .. } => match self.data.sync.count() {
                0 => "This computer, up to date".into(),
                1 => "This computer, syncing 1 file".into(),
                n => format!("This computer, syncing {n} files"),
            },
            Device { paused: true, connected: true, .. } => "Paused, changes wait for it".into(),
            _ => device.detail.to_string(),
        }
    }

    pub fn devices(&self, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let connected = self.data.devices.iter().filter(|d| d.connected).count();
        let narrow = self.narrow();
        let connect =
            button("connect-device", Some("plus"), "Connect a device", Style::Solid).on_click(Self::run(cx, Act::ConnectDevice));
        let head = header(
            "Devices",
            note(format!("{connected} of {} devices are connected to file sync", self.data.devices.len())),
            row().child(connect),
        );
        let (yours, team) = (self.owned(true), self.owned(false));
        let list = page()
            .flex_1()
            .min_w_0()
            .when(!narrow, |d| d.child(self.shelf(&yours, cx)))
            .child(self.device_table("Your devices", &yours, window, cx))
            .when(!team.is_empty(), |d| d.child(self.device_table("Team devices", &team, window, cx)));
        let selected = self.data.devices.get(self.device).map(|device| {
            if narrow { self.device_bar(device, cx).into_any_element() } else { self.device_panel(device, cx).into_any_element() }
        });
        let content = if narrow { col() } else { row().items_stretch() };
        screen(head, content.flex_1().min_h_0().child(list).children(selected))
    }

    /// The user's devices, standing next to each other.
    fn shelf(&self, yours: &[usize], cx: &mut Context<Self>) -> AnyElement {
        let mut shown: Vec<usize> = yours.iter().take(4).copied().collect();
        // The selected one is always there.
        if yours.contains(&self.device) && !shown.contains(&self.device) {
            shown[3] = self.device;
        }
        let stands = shown.into_iter().map(|i| {
            let device = &self.data.devices[i];
            let on = i == self.device;
            let state = match device {
                Device { connected: false, .. } => ("cloud-off", MUTE, "Not connected"),
                Device { paused: true, .. } => ("cloud", MUTE, "Paused"),
                Device { this: true, .. } => ("circle-check", GREEN, "Connected, this one"),
                _ => ("circle-check", GREEN, "Connected"),
            };
            col()
                .id(("stand", i))
                .h(px(200.))
                .flex_1()
                .min_w(px(if device.kind == DeviceKind::Phone { 118. } else { 178. }))
                .items_center()
                .rounded(px(10.))
                .cursor_pointer()
                .when(on, |d| d.bg(rgb(TINT)))
                .when(!on, |d| d.hover(|s| s.bg(alpha(HOVER, 0.6))))
                .child(col().h(px(FLOOR - 12.)).flex_none().justify_end().child(drawing(device)))
                .child(name(device.name.clone()).mt(px(16.)))
                .child(row().mt(px(1.)).gap(px(6.)).child(icon(state.0, 15., state.1)).child(note(state.2)))
                .on_mouse_down(gpui::MouseButton::Right, self.menu_on_click(MenuKind::Device(i), cx))
                .on_click(Self::on(cx, move |this| this.device = i))
        });
        let stands: Vec<_> = stands.collect();
        card()
            .relative()
            .h(px(SHELF))
            .flex_none()
            .rounded(px(12.))
            .bg(rgb(SUB))
            .child(div().absolute().top(px(FLOOR)).left_0().w(relative(1.)).h(px(1.)).bg(rgb(LINE2)))
            .child(row().relative().size_full().p(px(12.)).items_start().gap(px(4.)).children(stands))
            .into_any_element()
    }

    fn device_table(&self, title: &'static str, which: &[usize], window: &Window, cx: &mut Context<Self>) -> Div {
        let widths = self.columns([130., 170., 150.]);
        let connected = which.iter().filter(|&&i| self.data.devices[i].connected).count();
        let rows = which.iter().map(|&i| {
            let device = &self.data.devices[i];
            let on = i == self.device;
            let owner = self.person(&device.owner);
            let glyph = if device.owner == self.data.user {
                row().w(px(18.)).justify_center().child(icon(device_icon(device.kind), 18., MUTE)).into_any_element()
            } else {
                avatar_of(owner, 24.).when(!device.connected, |d| d.opacity(0.55)).into_any_element()
            };
            let label = if self.naming == Some(Naming::Device(i)) {
                self.name_field(window, cx).into_any_element()
            } else {
                stack(device.name.clone(), self.device_detail(device)).into_any_element()
            };
            table_row(&widths, ROW, vec![
                row().gap_3().min_w_0().child(glyph).child(label).into_any_element(),
                text(BODY, MUTE, device.system.clone()).into_any_element(),
                connection(device).into_any_element(),
                text(BODY, MUTE, device.synced.clone()).into_any_element(),
            ])
            .id(("device", i))
            .flex_none()
            .cursor_pointer()
            .when(on, |d| d.bg(rgb(TINT)))
            .when(!on, |d| d.hover(|s| s.bg(rgb(SUB))))
            .on_mouse_down(gpui::MouseButton::Right, self.menu_on_click(MenuKind::Device(i), cx))
            .on_click(Self::on(cx, move |this| {
                if this.naming.is_some() && this.device != i {
                    this.finish_naming();
                }
                this.device = i;
            }))
        });
        let rows: Vec<_> = rows.collect();
        let count = note(format!("{connected} of {} connected", which.len()));
        col()
            .flex_none()
            .gap(px(4.))
            .child(row().justify_between().child(heading(title)).child(count))
            .child(table(Some(table_head(&widths, &["Name", "System", "File sync", "Last synced"])), rows))
    }

    /// Turns syncing on a device off for a while, or on again.
    pub fn pause_device(&mut self, i: usize, cx: &mut Context<Self>) {
        if self.data.devices.get(i).is_some_and(|d| d.this) {
            return self.toggle_pause(cx);
        }
        if let Some(device) = self.data.devices.get_mut(i) {
            device.paused ^= true;
        }
    }

    fn device_switch(&self, device: &Device, cx: &mut Context<Self>) -> Stateful<Div> {
        let (i, live) = (self.device, device.connected);
        let on = live && !self.device_paused(device);
        switch("device-sync", on).when(!live, |d| d.opacity(0.5)).on_click(cx.listener(move |this, _, _, cx| {
            cx.stop_propagation();
            if live {
                this.pause_device(i, cx);
            }
            cx.notify();
        }))
    }

    fn device_paused(&self, device: &Device) -> bool {
        if device.this { self.data.sync.paused } else { device.paused }
    }

    fn device_state(&self, device: &Device) -> &'static str {
        match (device.connected, self.device_paused(device)) {
            (false, _) => "Not connected",
            (_, true) => "Off, changes wait for it",
            _ => "On, connected now",
        }
    }

    /// The selected device in a narrow window, below the list.
    fn device_bar(&self, device: &Device, cx: &mut Context<Self>) -> Div {
        let yours = device.owner == self.data.user;
        let i = self.device;
        row()
            .h(px(52.))
            .flex_none()
            .px_4()
            .gap_4()
            .border_t_1()
            .border_color(rgb(LINE))
            .child(stack(device.name.clone(), self.device_state(device)).flex_1())
            .when(yours, |d| {
                d.child(row().gap(px(6.)).child(note("File sync")).child(self.device_switch(device, cx)))
                    .when(!device.this, |d| {
                        d.child(button("disconnect", None, "Disconnect", Style::Outline).on_click(Self::run(cx, Act::Disconnect(i))))
                    })
            })
    }

    fn device_panel(&self, device: &Device, cx: &mut Context<Self>) -> Stateful<Div> {
        let yours = device.owner == self.data.user;
        let owner = self.person(&device.owner);
        let whose = match device {
            Device { this: true, .. } => format!("This computer, on {}", device.system),
            _ if yours => format!("Your device, on {}", device.system),
            _ => format!("{}'s device, on {}", owner.first(), device.system),
        };
        let line = |label: &'static str, value: SharedString| {
            row().h(px(27.)).gap_3().justify_between().child(note(label).flex_none()).child(text(NOTE, INK, value))
        };
        let latest = device.latest.iter().enumerate().map(|(i, Synced { name, folder, time })| {
            card_row(i, 40.)
                .px(px(12.))
                .gap(px(10.))
                .child(type_icon(name, *folder, true, 16.))
                .child(div().flex_1().truncate().child(name.clone()))
                .child(note(time.clone()).flex_none())
        });
        let latest: Vec<_> = latest.collect();
        let i = self.device;
        let actions = (yours && !device.this).then(|| {
            col()
                .flex_none()
                .gap(px(8.))
                .child(button("disconnect", None, "Disconnect", Style::Outline).on_click(Self::run(cx, Act::Disconnect(i))))
                .child(
                    div()
                        .text_size(px(NOTE))
                        .text_color(rgb(MUTE))
                        .line_height(px(17.))
                        .child("It stops getting changes. Your files stay in the cloud."),
                )
        });
        col()
            .id("device-panel")
            .w(px(292.))
            .flex_none()
            .overflow_y_scroll()
            .p(px(20.))
            .gap(px(24.))
            .border_l_1()
            .border_color(rgb(LINE))
            .child(
                row()
                    .flex_none()
                    .gap_3()
                    .child(tile(device_icon(device.kind), 28.))
                    .child(col().min_w_0().child(name(device.name.clone()).line_height(px(18.))).child(note(whose).line_height(px(17.)))),
            )
            .when(yours, |d| {
                d.child(
                    card().flex_none().rounded(px(12.)).child(
                        row()
                            .h(px(56.))
                            .px(px(14.))
                            .gap_3()
                            .child(
                                col()
                                    .flex_1()
                                    .min_w_0()
                                    .child(name("File sync").line_height(px(18.)))
                                    .child(note(self.device_state(device)).line_height(px(17.))),
                            )
                            .child(self.device_switch(device, cx)),
                    ),
                )
            })
            .child(
                section("Connection", 5.)
                    .flex_none()
                    .child(line("Last synced", device.synced.clone()))
                    .child(line("Network", device.network.clone()))
                    .child(line("Connected since", device.since.clone()))
                    .child(line("Added", device.added.clone())),
            )
            .when(!latest.is_empty(), |d| {
                d.child(section("Latest synced", 8.).flex_none().child(card().rounded(px(10.)).children(latest)))
            })
            .children(actions)
    }

    /// Lets the device that's waiting on this network in.
    pub fn connect_waiting(&mut self) {
        if let Some(device) = self.data.waiting.take() {
            let title = format!("{} is connected", device.name);
            // After the user's own, before the team's.
            let at = self.owned(true).last().map_or(0, |i| i + 1);
            self.data.devices.insert(at, device);
            self.device = at;
            self.dialog = None;
            self.go(crate::Screen::Devices);
            self.toast = Some(Toast::new("monitor-smartphone", title, "Its files are on their way"));
        }
    }

    pub fn disconnect(&mut self, i: usize) {
        if i >= self.data.devices.len() {
            return;
        }
        let undo = crate::Snapshot { devices: Some(self.data.devices.clone()), ..Default::default() };
        let device = self.data.devices.remove(i);
        self.device = 0;
        self.naming = None;
        self.toast = Some(Toast::new("cloud-off", format!("{} is disconnected", device.name), "").with_undo(undo));
    }
}
