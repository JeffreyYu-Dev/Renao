//! What the daemon says about syncing, in words, and what the user can do about it.

use std::{path::PathBuf, rc::Rc};

use gpui::{Context, SharedString};
use jiff::{Timestamp, Zoned, tz::TimeZone};

use crate::{
    MAC, Renao, Toast,
    daemon::{
        Daemon, Error, State,
        sync::{self, Finished, MOST, Phase, Reason, Syncing, What},
    },
    data::{self, Fix, OfflineFile, Stuck, SyncFolder, Transfer},
    setup::folder_name,
    ui::*,
};

pub const HERE: &str = if MAC { "this Mac" } else { "this computer" };
pub const HERE_FIRST: &str = if MAC { "This Mac" } else { "This computer" };

/// What the daemon said, and what was asked about it.
#[derive(Default)]
pub struct News {
    pub how: Option<Syncing>,
    stuck: Option<Vec<sync::Stuck>>,
    finished: Vec<Finished>,
    /// What the lists are of, and whether new ones are on their way.
    listed: Option<Listed>,
    listing: bool,
}

/// Something in the lists may be new when this is another one.
#[derive(Clone, Copy, PartialEq)]
struct Listed {
    revision: i64,
    /// How many files wait for the server to be there again.
    offline: Option<u64>,
}

impl Listed {
    fn of(how: &Syncing) -> Self {
        Self { revision: how.revision, offline: how.offline.then(|| how.folders.iter().map(|f| f.changes).sum()) }
    }
}

// ---- Words ----

/// "212 MB"
pub fn size(bytes: u64) -> String {
    let short = |n: f64, most: f64| if n < most { format!("{n:.1}") } else { format!("{n:.0}") };
    let trim = |s: String| s.strip_suffix(".0").map(str::to_string).unwrap_or(s);
    let n = bytes as f64;
    match bytes {
        0..1000 => format!("{bytes} {}", if bytes == 1 { "byte" } else { "bytes" }),
        1000..999_500 => format!("{:.0} KB", n / 1e3),
        999_500..999_500_000 => format!("{} MB", trim(short(n / 1e6, 9.95))),
        _ => format!("{} GB", trim(short(n / 1e9, 99.95))),
    }
}

/// "87 of 212 MB", or "630 MB of 2.1 GB"
fn part(done: u64, total: u64) -> String {
    let (some, all) = (size(done), size(total));
    let unit = |s: &str| s.rsplit(' ').next().map(str::to_string);
    match some.split_once(' ') {
        Some((number, _)) if unit(&some) == unit(&all) => format!("{number} of {all}"),
        _ => format!("{some} of {all}"),
    }
}

fn percent(done: u64, total: u64) -> u8 {
    (done as f64 / total.max(1) as f64 * 100.).min(100.) as u8
}

/// "40 seconds"
fn left(seconds: u64) -> String {
    let (n, unit) = match seconds {
        0..60 => (seconds.max(1), "second"),
        60..3570 => ((seconds + 30) / 60, "minute"),
        3570..84_600 => ((seconds + 1800) / 3600, "hour"),
        _ => ((seconds + 43_200) / 86_400, "day"),
    };
    format!("{n} {unit}{}", if n == 1 { "" } else { "s" })
}

/// "5 min"
fn left_short(seconds: u64) -> String {
    left(seconds).replace(" seconds", " sec").replace(" second", " sec").replace(" minutes", " min").replace(" minute", " min")
}

/// How long that many bytes take, if it's known.
fn seconds(bytes: u64, speed: u64) -> Option<u64> {
    (speed > 0).then(|| bytes.div_ceil(speed))
}

fn zoned(at: i64, zone: &TimeZone) -> Option<Zoned> {
    Timestamp::from_second(at).ok().map(|at| at.to_zoned(zone.clone()))
}

/// "15:12" if that's today, or the day, like "21 Dec".
pub fn clock(at: i64, now: &Zoned) -> String {
    match zoned(at, now.time_zone()) {
        Some(at) if at.date() == now.date() => at.strftime("%H:%M").to_string(),
        Some(at) if Some(at.date()) == now.date().yesterday().ok() => "Yesterday".into(),
        Some(at) if at.year() == now.year() => at.strftime("%-d %b").to_string(),
        Some(at) => at.strftime("%-d %b %Y").to_string(),
        None => String::new(),
    }
}

/// "Today, 14:20", "Yesterday, 14:20" or "21 Dec, 10:12"
pub fn day_and_time(at: i64, now: &Zoned) -> String {
    let Some(then) = zoned(at, now.time_zone()) else { return String::new() };
    let day = if then.date() == now.date() { "Today".into() } else { clock(at, now) };
    format!("{day}, {}", then.strftime("%H:%M"))
}

fn midnight(now: &Zoned) -> i64 {
    now.start_of_day().map_or(0, |at| at.timestamp().as_second())
}

/// The last part of a path that the daemon wrote.
fn file_name(path: &str) -> &str {
    path.rsplit('/').next().unwrap_or(path)
}

/// "1 version", "3 versions"
pub fn versions(n: usize) -> String {
    format!("{n} version{}", if n == 1 { "" } else { "s" })
}

/// "1 file", "3 files"
pub fn files(n: usize) -> String {
    crate::files::counted(n as u32)
}

/// Files that go up once the server is there again. This reads when they were changed.
fn waits(files: Vec<sync::Waiting>, now: &Zoned) -> Vec<OfflineFile> {
    let note = |file: &sync::Waiting| {
        let changed = file.folder.join(&file.path).metadata().and_then(|file| file.modified()).ok()?;
        let changed = changed.duration_since(std::time::UNIX_EPOCH).ok()?.as_secs() as i64;
        Some(format!("{} {}", if file.added { "Added" } else { "Edited" }, clock(changed, now)))
    };
    files
        .iter()
        .map(|file| OfflineFile {
            name: file_name(&file.path).to_string().into(),
            folder: false,
            size: size(file.size).into(),
            note: note(file).unwrap_or_default().into(),
            queued: false,
        })
        .collect()
}

/// "8 files need a fix"
fn need_a_fix(n: usize) -> String {
    format!("{} {} a fix", files(n), if n == 1 { "needs" } else { "need" })
}

/// How syncing goes, at the top of the window: an icon, its colour and a word or two.
pub fn in_title_bar(sync: &data::Sync, online: bool) -> (&'static str, Color, String) {
    match (sync.stuck_count(), sync.count()) {
        _ if sync.stopped => ("triangle-alert", WARN, "Not running".into()),
        _ if !online => ("cloud-off", MUTE, "Offline".into()),
        (0, _) if sync.paused => ("refresh-cw", MUTE, "Paused".into()),
        (0, 0) if sync.looking => ("search", MUTE, "Checking".into()),
        (0, 0) => ("circle-check", GREEN, "Synced".into()),
        (0, n) => ("refresh-cw", ACCENT_INK, format!("Syncing {n}")),
        (stuck, _) => ("triangle-alert", WARN, format!("{stuck} stuck")),
    }
}

/// The same for Home, with a detail at the right.
pub fn on_home(sync: &data::Sync, online: bool) -> (&'static str, Color, String, SharedString) {
    let waiting = match sync.count() {
        0 => String::new(),
        n => format!("{} waiting", files(n)),
    };
    let (title, detail) = match (sync.stuck_count(), sync.count()) {
        _ if sync.stopped => ("Syncing isn't running".into(), String::new()),
        _ if !online => ("You're offline".into(), waiting),
        (0, _) if sync.paused => ("Paused".into(), waiting),
        (0, 0) if sync.looking => ("Looking for changes".into(), String::new()),
        (0, 0) => {
            let last = || sync.finished.first().map(|t| t.time.to_string()).unwrap_or_default();
            let detail = match sync.away.len() {
                0 if sync.last.is_empty() => last(),
                0 => sync.last.to_string(),
                1 => "1 folder away".into(),
                n => format!("{n} folders away"),
            };
            ("Everything is synced".into(), detail)
        }
        (0, n) => {
            let left = if sync.eta.is_empty() { String::new() } else { format!("{} left", sync.eta) };
            (format!("Syncing {}", files(n)), left)
        }
        (stuck, _) => (need_a_fix(stuck), String::new()),
    };
    let (icon, color, _) = in_title_bar(sync, online);
    (icon, color, title, detail.into())
}

/// The line below the title of Syncing.
pub fn summary(sync: &data::Sync) -> String {
    if sync.stopped {
        return "Not running".into();
    }
    let (stuck, moving) = (sync.stuck_count(), sync.count());
    if stuck > 0 {
        let need = need_a_fix(stuck);
        let are = if moving == 1 { "is" } else { "are" };
        let doing = match sync.active.as_slice() {
            _ if sync.paused => "waiting",
            [] => "syncing",
            active if active.iter().all(|t| !t.up) => "downloading",
            active if active.iter().all(|t| t.up) => "uploading",
            _ => "syncing",
        };
        return if moving == 0 { need } else { format!("{need}, {moving} {are} {doing}") };
    }
    match moving {
        0 if sync.paused => "Paused".into(),
        0 if sync.looking => "Looking for changes".into(),
        0 => match sync.away.len() {
            0 => "Everything is synced".into(),
            1 => "Everything is synced, but 1 folder isn't connected".into(),
            n => format!("Everything is synced, but {n} folders aren't connected"),
        },
        n if sync.paused => format!("{}, paused", files(n)),
        n if sync.eta_long.is_empty() => files(n),
        n => format!("{}, {}", files(n), sync.eta_long),
    }
}

/// The files that were changed in two places, if the app can settle them.
pub fn twice(sync: &data::Sync) -> impl Iterator<Item = &Stuck> {
    sync.stuck.iter().filter(|file| file.fix == Some(Fix::Choose) && file.at.is_some())
}

/// "iMac" or "iMac and Studio PC"
pub fn all_of(places: &[SharedString]) -> String {
    match places {
        [one] => one.to_string(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
        [] => String::new(),
    }
}

/// Why something waits, what there is to do about it, and where.
fn stuck(one: &sync::Stuck, now: &Zoned) -> Stuck {
    let at = one.location();
    let mut shown = Stuck {
        name: file_name(&one.path).to_string().into(),
        folder: one.what == What::Folder,
        reason: SharedString::default(),
        short: None,
        kept: SharedString::default(),
        progress: 0,
        fix: None,
        at: Some(at.clone()),
        other: one.other.clone().into(),
        computers: one.computers.iter().map(|name| name.clone().into()).collect(),
    };
    if shown.name.is_empty() {
        shown.name = folder_name(&one.folder).into();
    }
    let (reason, fix) = match one.reason {
        Reason::TwoEdits => {
            let places: String = one.computers.iter().map(|name| format!(" and on {name}")).collect();
            let places = if places.is_empty() { " and somewhere else".into() } else { places };
            (format!("Changed on {HERE}{places}"), Some(Fix::Choose))
        }
        Reason::NameTaken => {
            // The one that's called that here is the one that can change.
            if one.what == What::Download && !one.other.is_empty() {
                shown.at = Some(one.folder.join(&one.other));
                shown.name = file_name(&one.other).to_string().into();
                shown.other = one.path.clone().into();
            }
            let other = file_name(&shown.other);
            let other = if other.is_empty() { shown.name.as_ref() } else { other };
            (format!("Another file is already called {other}"), Some(Fix::Rename))
        }
        Reason::StorageFull => {
            if one.kept > 0 {
                shown.kept = format!("{} kept", part(one.kept, one.size)).into();
                shown.progress = percent(one.kept, one.size);
            }
            ("There isn't enough cloud space".into(), Some(Fix::Space))
        }
        Reason::NoRoom => (format!("{HERE_FIRST} is too full. It needs {}", size(one.size)), Some(Fix::Retry)),
        Reason::Unreadable => {
            let what = if shown.folder { "folder" } else { "file" };
            (format!("Renao isn't allowed to open this {what}"), Some(Fix::Show))
        }
        Reason::Unwritable => {
            let folder = at.parent().map(folder_name).unwrap_or_default();
            (format!("Renao isn't allowed to save in {folder}"), Some(Fix::Show))
        }
        Reason::Failing => {
            let again = one.retry_at.map(|at| format!(". Trying again at {}", clock(at, now))).unwrap_or_default();
            (format!("It keeps failing{again}"), Some(Fix::Retry))
        }
        Reason::TooLarge => ("Files over 100 GB can't sync".into(), None),
    };
    (shown.reason, shown.fix) = (reason.into(), fix);
    shown
}

/// A file that wants a name that one here has is the other side of that one's trouble, so
/// they're only listed once.
fn once(all: &[sync::Stuck]) -> impl Iterator<Item = &sync::Stuck> {
    let uploads: Vec<PathBuf> = all.iter().filter(|s| s.what == What::Upload && s.reason == Reason::NameTaken).map(|s| s.location()).collect();
    all.iter().filter(move |s| s.what != What::Download || s.reason != Reason::NameTaken || !uploads.contains(&s.folder.join(&s.other)))
}

/// What the screens show of it all.
fn shown(news: &News, now: &Zoned) -> data::Sync {
    let Some(how) = &news.how else { return data::Sync { looking: true, ..data::Sync::default() } };
    let sum = |count: fn(&sync::FolderState) -> u64| how.folders.iter().map(count).sum::<u64>();
    let waiting = sum(|f| f.changes.saturating_sub(f.stuck_changes) + f.to_download) as usize;

    let speed = |down| if down { how.download_speed } else { how.upload_speed };
    let active: Vec<Transfer> = how.transfers.iter().map(|t| {
        // Files that go together share the speed.
        let together = how.transfers.iter().filter(|other| other.down == t.down).count() as u64;
        Transfer {
            name: file_name(&t.path).to_string().into(),
            folder: false,
            up: !t.down,
            detail: part(t.done, t.total).into(),
            progress: percent(t.done, t.total),
            before: 0,
            checking: false,
            time: seconds(t.total.saturating_sub(t.done) * together, speed(t.down)).filter(|_| !how.paused).map(left).unwrap_or_default().into(),
            at: None,
        }
    }).collect();
    let (up, down) = (sum(|f| f.to_upload_bytes), sum(|f| f.to_download_bytes));
    let eta = match (up, seconds(up, how.upload_speed), down, seconds(down, how.download_speed)) {
        (0, _, _, Some(down)) => Some(down),
        (_, Some(up), 0, _) => Some(up),
        (_, Some(up), _, Some(down)) => Some(up.max(down)),
        _ => None,
    };

    let total = sum(|f| f.stuck) as usize;
    let stuck: Vec<Stuck> = news.stuck.iter().flat_map(|all| once(all)).map(|one| stuck(one, now)).collect();
    let more_stuck = match &news.stuck {
        Some(all) if all.len() < MOST => 0,
        _ => total.saturating_sub(stuck.len()),
    };
    let finished = news.finished.iter().map(|f| Transfer {
        name: file_name(&f.path).to_string().into(),
        folder: false,
        up: !f.down,
        detail: size(f.size).into(),
        progress: 100,
        before: 0,
        checking: false,
        time: clock(f.at, now).into(),
        at: Some(f.folder.join(&f.path)),
    });
    data::Sync {
        eta: eta.map(left_short).unwrap_or_default().into(),
        eta_long: eta.map(|s| format!("about {} left", left(s))).unwrap_or_default().into(),
        paused: how.paused,
        looking: waiting == 0 && how.folders.iter().any(|f| f.phase == Phase::Looking),
        active,
        waiting,
        stuck,
        more_stuck,
        away: how.folders.iter().filter(|f| f.phase == Phase::Away).map(|f| SyncFolder::at(&f.path)).collect(),
        finished: finished.collect(),
        last: how.synced_at.map(|at| clock(at, now)).unwrap_or_default().into(),
        ..data::Sync::default()
    }
}

const SPEED: &str = " MB per second";
const NO_LIMIT: &str = "No limit";

/// An upload speed as Settings has it, and back to bytes a second.
fn speed_label(limit: u64) -> String {
    if limit == 0 { NO_LIMIT.into() } else { format!("{}{SPEED}", data::gb(limit as f64 / 1e6)) }
}

fn speed_of(label: &str) -> u64 {
    label.strip_suffix(SPEED).and_then(|n| n.parse::<f64>().ok()).map_or(0, |n| (n * 1e6) as u64)
}

impl Error {
    /// What to say below what didn't work.
    pub fn why(self) -> &'static str {
        match self {
            Self::NotRunning => "Syncing isn't running on this computer",
            Self::NotNow => "Can't reach the server",
            Self::SignedOut => "Sign in again first",
            Self::NoRoom if MAC => "This Mac is too full",
            Self::NoRoom => "This computer is too full",
            _ => "Try again in a moment",
        }
    }
}

// ---- What happens ----

impl Renao {
    /// Follows how syncing goes from now on.
    pub fn follow_sync(&mut self, daemon: &Daemon, cx: &mut Context<Self>) {
        let mut news = daemon.watch_sync();
        cx.spawn(async move |this, cx| {
            while news.changed().await.is_ok() {
                let how = news.borrow_and_update().clone();
                let changed = this.update(cx, |this, cx| {
                    this.sync_changed(how);
                    this.list_sync(cx);
                    cx.notify();
                });
                if changed.is_err() {
                    break;
                }
            }
        })
        .detach();
        self.show_sync();
    }

    /// Nothing if nobody knows how it goes.
    pub fn sync_changed(&mut self, how: Option<Syncing>) {
        if how.is_none() {
            // The next news may come from another daemon.
            self.list_again();
            self.news = News::default();
        }
        self.news.how = how;
        self.show_sync();
    }

    /// Puts the last news on the screens.
    fn show_sync(&mut self) {
        let was = std::mem::replace(&mut self.data.sync, shown(&self.news, &Zoned::now()));
        // Why a folder couldn't be used doesn't matter once it's there again.
        for folder in was.away.iter().filter(|folder| !self.data.sync.away.contains(folder)) {
            self.libraries.unmoved.remove(&folder.location());
        }
        if let Some(how) = &self.news.how {
            self.picks.insert("speed".into(), speed_label(how.upload_limit).into());
        }
        self.show_online();
    }

    /// Whether changes get to the server.
    pub fn show_online(&mut self) {
        let Some(session) = self.sign_in.session.as_ref().filter(|_| self.sign_in.daemon.is_some()) else { return };
        let signed_in = matches!(session.state, State::SignedIn(_));
        self.data.sync.stopped = session.state == State::NotRunning;
        self.data.online = signed_in && !self.news.how.as_ref().is_some_and(|how| how.offline);
    }

    /// Asks what's stuck and what finished, if that changed. One question at a time, so news
    /// that comes often doesn't ask as often.
    fn list_sync(&mut self, cx: &mut Context<Self>) {
        let Some(daemon) = self.sign_in.daemon.clone() else { return };
        let Some(wanted) = self.news.how.as_ref().map(Listed::of) else { return };
        if self.news.listing || self.news.listed == Some(wanted) {
            return;
        }
        self.news.listing = true;
        cx.spawn(async move |this, cx| {
            let since = midnight(&Zoned::now());
            let (stuck, finished, storage) = (daemon.stuck().await, daemon.finished(since).await, daemon.storage().await);
            let waiting = if wanted.offline.is_some() { daemon.waiting().await.unwrap_or_default() } else { Vec::new() };
            let waiting = cx.background_executor().spawn(async move { waits(waiting, &Zoned::now()) }).await;
            // Long enough for a few more news to come together.
            cx.background_executor().timer(std::time::Duration::from_millis(500)).await;
            _ = this.update(cx, |this, cx| {
                this.news.listing = false;
                if let Ok(storage) = storage {
                    let gb = |bytes| bytes as f64 / 1e9;
                    this.data.storage.cloud = data::Cloud { used: gb(storage.used), total: gb(storage.limit) };
                }
                if let (Ok(stuck), Ok(finished)) = (stuck, finished) && this.news.how.is_some() {
                    (this.news.stuck, this.news.finished) = (Some(stuck), finished);
                    this.news.listed = Some(wanted);
                    this.data.offline.waiting = waiting;
                    this.show_sync();
                    this.list_sync(cx);
                }
                cx.notify();
            });
        })
        .detach();
    }

    /// Asks the daemon for something, if there's one.
    pub fn call_daemon<T: 'static>(
        &mut self,
        call: impl AsyncFnOnce(Rc<Daemon>) -> Result<T, Error> + 'static,
        done: impl FnOnce(&mut Self, Result<T, Error>, &mut Context<Self>) + 'static,
        cx: &mut Context<Self>,
    ) {
        let Some(daemon) = self.sign_in.daemon.clone() else { return };
        cx.spawn(async move |this, cx| {
            let answer = call(daemon).await;
            _ = this.update(cx, |this, cx| {
                done(this, answer, cx);
                cx.notify();
            });
        })
        .detach();
    }

    /// The same, and says so if it didn't work. Nothing changes here until the daemon says
    /// that it did.
    pub fn ask_daemon<T: 'static>(
        &mut self,
        failed: impl Into<SharedString>,
        call: impl AsyncFnOnce(Rc<Daemon>) -> Result<T, Error> + 'static,
        done: impl FnOnce(&mut Self, T, &mut Context<Self>) + 'static,
        cx: &mut Context<Self>,
    ) {
        let failed = failed.into();
        let done = move |this: &mut Self, answer, cx: &mut Context<Self>| match answer {
            Ok(answer) => done(this, answer, cx),
            Err(error) => this.say_failed(failed, error),
        };
        self.call_daemon(call, done, cx);
    }

    pub fn say_failed(&mut self, what: impl Into<SharedString>, error: Error) {
        self.toast = Some(Toast::new("triangle-alert", what, error.why()));
    }

    /// Stops all uploads and downloads on this computer, or lets them go on.
    pub fn toggle_pause(&mut self, cx: &mut Context<Self>) {
        let paused = !self.data.sync.paused;
        if self.sign_in.daemon.is_none() {
            self.data.sync.paused = paused;
            return;
        }
        let failed = if paused { "Couldn't pause syncing" } else { "Couldn't resume syncing" };
        self.ask_daemon(failed, async move |daemon| daemon.set_paused(paused).await, |_, _, _| {}, cx);
    }

    /// Picks an option of a dropdown.
    pub fn choose_option(&mut self, id: SharedString, value: SharedString, cx: &mut Context<Self>) {
        if id == "speed" && self.sign_in.daemon.is_some() {
            let limit = speed_of(&value);
            self.ask_daemon("Couldn't change the upload speed", async move |daemon| daemon.set_upload_limit(limit).await, |_, _, _| {}, cx);
            return;
        }
        self.picks.insert(id, value);
    }

    /// Tries a file again now, or everything that waits.
    pub fn try_now(&mut self, at: Option<PathBuf>, cx: &mut Context<Self>) {
        self.ask_daemon("Couldn't try again", async move |daemon| daemon.try_now(at.as_deref()).await, |_, _, _| {}, cx);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::daemon::sync::FolderState;

    /// 16:00 on New Year's Eve, an hour east of UTC.
    fn now() -> Zoned {
        "2026-12-31T16:00:00+01:00[Europe/Berlin]".parse().unwrap()
    }

    fn at(time: &str) -> i64 {
        format!("{time}+01:00[Europe/Berlin]").parse::<Zoned>().unwrap().timestamp().as_second()
    }

    #[test]
    fn sizes_and_times_in_words() {
        for (bytes, want) in [
            (0, "0 bytes"),
            (1, "1 byte"),
            (999, "999 bytes"),
            (1000, "1 KB"),
            (88_200, "88 KB"),
            (999_999, "1 MB"),
            (1_200_000, "1.2 MB"),
            (212_400_000, "212 MB"),
            (999_999_999, "1 GB"),
            (2_100_000_000, "2.1 GB"),
            (18_400_000_000, "18.4 GB"),
            (120_000_000_000, "120 GB"),
        ] {
            assert_eq!(size(bytes), want);
        }
        assert_eq!(part(87_000_000, 212_000_000), "87 of 212 MB");
        assert_eq!(part(630_000_000, 2_100_000_000), "630 MB of 2.1 GB");
        assert_eq!((percent(1, 3), percent(0, 0), percent(9, 3)), (33, 0, 100));
        for (seconds, long, short) in [
            (0, "1 second", "1 sec"),
            (40, "40 seconds", "40 sec"),
            (60, "1 minute", "1 min"),
            (290, "5 minutes", "5 min"),
            (3580, "1 hour", "1 hour"),
            (7200, "2 hours", "2 hours"),
            (200_000, "2 days", "2 days"),
        ] {
            assert_eq!((left(seconds), left_short(seconds)), (long.into(), short.into()));
        }
        for (time, want) in [
            ("2026-12-31T15:12:30", "15:12"),
            ("2026-12-31T00:00:00", "00:00"),
            ("2026-12-30T23:59:59", "Yesterday"),
            ("2026-12-21T10:00:00", "21 Dec"),
            ("2025-01-02T10:00:00", "2 Jan 2025"),
        ] {
            assert_eq!(clock(at(time), &now()), want);
        }
        for (time, want) in [
            ("2026-12-31T14:20:00", "Today, 14:20"),
            ("2026-12-30T09:05:00", "Yesterday, 09:05"),
            ("2026-12-21T10:12:00", "21 Dec, 10:12"),
            ("2025-01-02T10:00:00", "2 Jan 2025, 10:00"),
        ] {
            assert_eq!(day_and_time(at(time), &now()), want);
        }
        assert_eq!(midnight(&now()), at("2026-12-31T00:00:00"));
        for (limit, label) in [(0, "No limit"), (1_000_000, "1 MB per second"), (2_500_000, "2.5 MB per second"), (10_000_000, "10 MB per second")] {
            assert_eq!((speed_label(limit), speed_of(label)), (label.into(), limit));
        }
    }

    fn one(path: &str, what: What, reason: Reason) -> sync::Stuck {
        sync::Stuck {
            folder: "/Users/ada/Work".into(),
            path: path.into(),
            what,
            reason,
            computers: Vec::new(),
            size: 2_100_000_000,
            kept: 0,
            retry_at: None,
            other: String::new(),
        }
    }

    #[test]
    fn every_reason_has_words_and_a_way_out() {
        let here = if MAC { "this Mac" } else { "this computer" };
        let here_first = if MAC { "This Mac" } else { "This computer" };
        use {Reason::*, What::*};
        let taken = |what, path: &str, other: &str| sync::Stuck { other: other.into(), ..one(path, what, NameTaken) };
        for (from, name, reason, fix, at) in [
            (
                sync::Stuck { computers: vec!["iMac".into()], ..one("a/Avenue.jpg", Upload, TwoEdits) },
                "Avenue.jpg",
                format!("Changed on {here} and on iMac"),
                Some(Fix::Choose),
                "a/Avenue.jpg",
            ),
            (taken(Upload, "a/photo.jpg", "a/Photo.jpg"), "photo.jpg", "Another file is already called Photo.jpg".into(), Some(Fix::Rename), "a/photo.jpg"),
            (taken(Upload, "a/photo.jpg", ""), "photo.jpg", "Another file is already called photo.jpg".into(), Some(Fix::Rename), "a/photo.jpg"),
            (taken(Download, "a/Photo.jpg", "a/photo.jpg"), "photo.jpg", "Another file is already called Photo.jpg".into(), Some(Fix::Rename), "a/photo.jpg"),
            (one("x.mp4", Upload, StorageFull), "x.mp4", "There isn't enough cloud space".into(), Some(Fix::Space), "x.mp4"),
            (one("x.mp4", Download, NoRoom), "x.mp4", format!("{here_first} is too full. It needs 2.1 GB"), Some(Fix::Retry), "x.mp4"),
            (one("Contracts", Folder, Unreadable), "Contracts", "Renao isn't allowed to open this folder".into(), Some(Fix::Show), "Contracts"),
            (one("x", Upload, Unreadable), "x", "Renao isn't allowed to open this file".into(), Some(Fix::Show), "x"),
            (one("Archive/x", Download, Unwritable), "x", "Renao isn't allowed to save in Archive".into(), Some(Fix::Show), "Archive/x"),
            (one("x", Download, Unwritable), "x", "Renao isn't allowed to save in Work".into(), Some(Fix::Show), "x"),
            (
                sync::Stuck { retry_at: Some(at("2026-12-31T16:10:00")), ..one("x", Upload, Failing) },
                "x",
                "It keeps failing. Trying again at 16:10".into(),
                Some(Fix::Retry),
                "x",
            ),
            (one("x", Upload, Failing), "x", "It keeps failing".into(), Some(Fix::Retry), "x"),
            (one("x", Upload, TooLarge), "x", "Files over 100 GB can't sync".into(), None, "x"),
        ] {
            let got = stuck(&from, &now());
            assert_eq!((got.name.as_ref(), got.reason.to_string(), got.fix), (name, reason, fix));
            assert_eq!(got.at, Some(PathBuf::from("/Users/ada/Work").join(at)));
            assert_eq!((got.kept.as_ref(), got.folder), ("", from.what == Folder));
        }
        let some = sync::Stuck { size: 18_400_000_000, kept: 1_200_000_000, ..one("x", Upload, StorageFull) };
        let got = stuck(&some, &now());
        assert_eq!((got.kept.as_ref(), got.progress), ("1.2 of 18.4 GB kept", 6));

        // Both files want the name, and that's one thing to fix.
        let both = [taken(Upload, "photo.jpg", "Photo.jpg"), taken(Download, "Photo.jpg", "photo.jpg"), taken(Download, "B", "b")];
        assert_eq!(once(&both).map(|s| s.path.as_str()).collect::<Vec<_>>(), ["photo.jpg", "B"]);
    }

    #[test]
    fn counts_versions() {
        assert_eq!([versions(1), versions(3)], ["1 version", "3 versions"]);
    }

    #[test]
    fn every_state_has_its_words() {
        let drive = || SyncFolder::at(std::path::Path::new("/Volumes/Work/Drawings"));
        let base = || data::Sync { last: "15:12".into(), ..Default::default() };
        let busy = || data::Sync { waiting: 3, eta: "5 min".into(), eta_long: "about 5 minutes left".into(), ..base() };
        let stuck = || data::Sync { more_stuck: 8, ..base() };
        for (sync, online, icon, title, home, detail, line) in [
            (base(), true, "circle-check", "Synced", "Everything is synced", "15:12", "Everything is synced"),
            (
                data::Sync { away: vec![drive()], ..base() },
                true,
                "circle-check",
                "Synced",
                "Everything is synced",
                "1 folder away",
                "Everything is synced, but 1 folder isn't connected",
            ),
            (data::Sync { looking: true, ..base() }, true, "search", "Checking", "Looking for changes", "", "Looking for changes"),
            (busy(), true, "refresh-cw", "Syncing 3", "Syncing 3 files", "5 min left", "3 files, about 5 minutes left"),
            (data::Sync { waiting: 1, ..base() }, true, "refresh-cw", "Syncing 1", "Syncing 1 file", "", "1 file"),
            (data::Sync { paused: true, ..busy() }, true, "refresh-cw", "Paused", "Paused", "3 files waiting", "3 files, paused"),
            (data::Sync { paused: true, ..base() }, true, "refresh-cw", "Paused", "Paused", "", "Paused"),
            (stuck(), true, "triangle-alert", "8 stuck", "8 files need a fix", "", "8 files need a fix"),
            (data::Sync { waiting: 1, ..stuck() }, true, "triangle-alert", "8 stuck", "8 files need a fix", "", "8 files need a fix, 1 is syncing"),
            (data::Sync { more_stuck: 1, ..busy() }, true, "triangle-alert", "1 stuck", "1 file needs a fix", "", "1 file needs a fix, 3 are syncing"),
            (data::Sync { stopped: true, ..busy() }, false, "triangle-alert", "Not running", "Syncing isn't running", "", "Not running"),
            (busy(), false, "cloud-off", "Offline", "You're offline", "3 files waiting", "3 files, about 5 minutes left"),
        ] {
            let bar = in_title_bar(&sync, online);
            assert_eq!((bar.0, bar.2.as_str()), (icon, title));
            let card = on_home(&sync, online);
            assert_eq!((card.0, card.2.as_str(), card.3.as_ref()), (icon, home, detail));
            assert_eq!(summary(&sync), line);
        }
    }

    #[test]
    fn counts_what_is_on_its_way() {
        let folder = FolderState {
            path: "/a".into(),
            phase: Phase::Watching,
            changes: 30,
            stuck: 7,
            stuck_changes: 5,
            to_download: 3,
            to_upload_bytes: 300_000_000,
            to_download_bytes: 50_000_000,
        };
        let down = |path: &str, done, total| sync::Transfer { folder: "/a".into(), path: path.into(), down: true, done, total };
        let how = Syncing {
            folders: vec![folder.clone(), FolderState { path: "/Volumes/Work/Drawings".into(), phase: Phase::Away, ..Default::default() }],
            transfers: vec![down("x/y.pdf", 20_000_000, 60_000_000), down("z", 0, 10_000_000)],
            upload_speed: 1_000_000,
            download_speed: 1_000_000,
            synced_at: Some(at("2026-12-31T15:12:00")),
            ..Default::default()
        };
        let news = News { how: Some(how.clone()), ..News::default() };
        let got = shown(&news, &now());
        assert_eq!((got.count(), got.stuck_count(), got.active.len(), got.looking), (28, 7, 2, false));
        assert_eq!((got.eta.as_ref(), got.eta_long.as_ref(), got.last.as_ref()), ("5 min", "about 5 minutes left", "15:12"));
        let first = &got.active[0];
        assert_eq!((first.name.as_ref(), first.detail.as_ref(), first.progress, first.up), ("y.pdf", "20 of 60 MB", 33, false));
        assert_eq!(first.time, "1 minute", "two files share the speed");
        assert_eq!((got.away[0].name.as_ref(), got.away[0].path.as_ref()), ("Drawings", "/Volumes/Work/Drawings"));

        // The list is what counts once it's there, unless it's cut off.
        let stuck = vec![one("x", What::Upload, Reason::TooLarge); 2];
        let got = shown(&News { stuck: Some(stuck), how: Some(how.clone()), ..News::default() }, &now());
        assert_eq!(got.stuck_count(), 2);
        let many = Syncing { folders: vec![FolderState { stuck: 800, ..folder }], ..how.clone() };
        let stuck = vec![one("x", What::Upload, Reason::TooLarge); MOST];
        let got = shown(&News { stuck: Some(stuck), how: Some(many), ..News::default() }, &now());
        assert_eq!((got.stuck.len(), got.stuck_count()), (MOST, 800));

        // Nobody knows how long it takes before the first bytes, or while it's paused.
        let slow = Syncing { upload_speed: 0, ..how.clone() };
        assert_eq!(shown(&News { how: Some(slow), ..News::default() }, &now()).eta, "");
        let paused = Syncing { paused: true, upload_speed: 0, download_speed: 0, ..how };
        let got = shown(&News { how: Some(paused), ..News::default() }, &now());
        assert!(got.paused && got.active[0].time.is_empty());
        // Without a daemon that knows, nothing is claimed.
        assert!(shown(&News::default(), &now()).looking);
    }
}
