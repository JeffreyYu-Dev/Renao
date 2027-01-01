//! What a file was before, and files that were deleted, as the daemon says it.

use std::{collections::HashSet, path::{Path, PathBuf}};

use gpui::{Context, Div, SharedString, Window, prelude::*};
use jiff::Zoned;

use crate::{
    Renao, Screen, Toast,
    daemon::{
        Error,
        sync::{self, Version},
    },
    data::{self, Branch, File, FileHistory, Fix, Place},
    dialogs::{Dialog, labelled},
    menus::{Menu, MenuKind},
    screens::note,
    setup::folder_name,
    sync::{day_and_time, size},
    ui::*,
};

/// Which parts of side branches each version has next to it, the newest version first.
fn branches(versions: &[Version]) -> Vec<Vec<Branch>> {
    let row = |id: &str| versions.iter().position(|v| !id.is_empty() && v.id == id);
    let mut main = HashSet::new();
    let mut next = versions.iter().position(|v| v.newest).or((!versions.is_empty()).then_some(0));
    while let Some(i) = next.filter(|i| main.insert(*i)) {
        next = row(&versions[i].parent);
    }
    let mut parts = vec![Vec::new(); versions.len()];
    for (i, version) in versions.iter().enumerate().filter(|(i, _)| !main.contains(i)) {
        // What came after it: a merge, or another edit on the side.
        let merge = versions.iter().position(|v| !version.id.is_empty() && v.merged == version.id);
        let above = merge.is_some() || versions.iter().enumerate().any(|(j, v)| !main.contains(&j) && v.parent == version.id);
        if let Some(merge) = merge.filter(|merge| *merge < i) {
            if main.contains(&merge) {
                parts[merge].push(Branch::Start);
            }
            (merge + 1..i).for_each(|between| parts[between].push(Branch::Through));
        }
        parts[i].push(match (above, version.parent.is_empty()) {
            (true, false) => Branch::Commit,
            (false, false) => Branch::Tip,
            (true, true) => Branch::Root,
            (false, true) => Branch::Alone,
        });
        if version.parent.is_empty() {
            continue;
        }
        // It may be further down than the list goes.
        let parent = row(&version.parent).unwrap_or(versions.len());
        (i + 1..parent).for_each(|between| parts[between].push(Branch::Through));
        if main.contains(&parent) {
            parts[parent].push(Branch::Join);
        }
    }
    parts
}

/// "MacBook Pro, 31 MB", without what isn't known.
fn joined(parts: [String; 2]) -> SharedString {
    parts.into_iter().filter(|part| !part.is_empty()).collect::<Vec<_>>().join(", ").into()
}

/// A file's versions in words.
fn history(at: &Path, library: &str, versions: Vec<Version>, deleted: bool, now: &Zoned) -> FileHistory {
    let shown = versions.iter().zip(branches(&versions)).map(|(version, branch)| {
        let (when, size) = (day_and_time(version.at, now), size(version.size));
        let from = if version.computer.is_empty() { String::new() } else { format!("from {}", version.computer) };
        let before = versions.iter().find(|v| !version.parent.is_empty() && v.id == version.parent);
        let titled = !version.title.is_empty();
        data::Version {
            id: format!("v{}", version.number).into(),
            number: version.number,
            detail: if titled { joined([when.clone(), version.computer.clone()]) } else { joined([version.computer.clone(), size.clone()]) },
            when: when.clone().into(),
            title: if titled { version.title.clone() } else { when }.into(),
            about: joined([size, from]),
            before: before.map(|v| format!("It was {} before", self::size(v.size))).unwrap_or_default().into(),
            tag: (!version.tag.is_empty()).then(|| version.tag.clone().into()),
            branch,
        }
    });
    FileHistory {
        library: library.to_string().into(),
        versions: shown.collect(),
        name: folder_name(at).into(),
        newest: versions.iter().position(|v| v.newest).unwrap_or_default(),
        at: Some(at.into()),
        deleted,
        ..FileHistory::default()
    }
}

/// How long a version's name can be, in characters. The server has to agree.
pub const LONGEST_NAME: usize = 100;

/// "Today, 14:20" as "today at 14:20", and "18 Dec, 16:30" as "18 Dec at 16:30".
fn in_a_sentence(when: &str) -> String {
    when.replacen(", ", " at ", 1).replace("Today", "today").replace("Yesterday", "yesterday")
}

/// The files that can be brought back.
fn deleted(files: Vec<sync::Deleted>, now: &Zoned) -> Vec<data::Deleted> {
    let mut seen = HashSet::new();
    // Of several that were deleted at one path, only the last one can.
    let files = files.into_iter().filter(|file| seen.insert(file.folder.join(&file.path)));
    files.map(|file| {
        let at = file.folder.join(&file.path);
        let inside = Path::new(&file.path).parent().into_iter().flatten().map(|part| part.to_string_lossy().into_owned());
        let days = (file.gone_at - now.timestamp().as_second()).max(0) as u64;
        data::Deleted {
            from: std::iter::once(folder_name(&file.folder)).chain(inside).map(SharedString::from).collect(),
            when: day_and_time(file.at, now).into(),
            days: days.div_ceil(86_400) as u32,
            notes: Vec::new(),
            file: File {
                name: folder_name(&at).into(),
                folder: false,
                size: size(file.size).into(),
                label: SharedString::default(),
                changed: SharedString::default(),
                added_by: SharedString::default(),
                place: Place { local: false, cloud: true, uploading: None },
                starred: false,
                files: Vec::new(),
                more: 0,
                about: None,
                arriving: None,
            },
            at: Some(at),
        }
    }).collect()
}

/// What's on the page that the daemon has to be asked for.
#[derive(Default)]
pub struct Page {
    /// Which page it was asked for, and how the news were then.
    of: Option<(Screen, i64)>,
    asking: bool,
    /// The deleted files were listed before.
    pub listed: bool,
}

impl Renao {
    /// Asks for what the open page shows, if that may have changed.
    pub fn refresh_page(&mut self, cx: &mut Context<Self>) {
        let Some(how) = self.news.how.as_ref().filter(|_| self.sign_in.daemon.is_some()) else { return };
        let of = match &self.screen {
            Screen::Deleted => Some((Screen::Deleted, how.revision)),
            Screen::Versions(file) if self.data.versions.get(file).is_some_and(|h| h.at.is_some()) => Some((self.screen.clone(), how.revision)),
            _ => None,
        };
        if self.page.asking || self.page.of == of {
            return;
        }
        self.page.of = of.clone();
        let Some((screen, _)) = of else { return };
        self.page.asking = true;
        match screen {
            Screen::Versions(file) => {
                let at = PathBuf::from(file.as_ref());
                let path = at.clone();
                let done = move |this: &mut Self, answer, cx: &mut Context<Self>| {
                    // What's shown stays if that didn't work.
                    if let Ok(versions) = answer {
                        this.keep_history(&at, versions);
                    }
                    this.page_asked(cx);
                };
                self.call_daemon(async move |daemon| daemon.versions(&path).await, done, cx);
            }
            _ => {
                let done = |this: &mut Self, answer, cx: &mut Context<Self>| {
                    match answer {
                        Ok(files) => {
                            let mut files = deleted(files, &Zoned::now());
                            // Those of the sample that were deleted since are still only here.
                            files.extend(std::mem::take(&mut this.data.deleted).into_iter().filter(|d| d.at.is_none()));
                            this.data.deleted = files;
                            this.page.listed = true;
                        }
                        Err(error) if !this.page.listed => this.say_failed("Couldn't list the deleted files", error),
                        Err(_) => {}
                    }
                    this.page_asked(cx);
                };
                self.call_daemon(async move |daemon| daemon.deleted().await, done, cx);
            }
        }
    }

    /// Asks once more for what the page shows.
    pub fn page_again(&mut self) {
        self.page.of = None;
    }

    /// News can come often, so the next question waits a little.
    fn page_asked(&mut self, cx: &mut Context<Self>) {
        cx.spawn(async move |this, cx| {
            cx.background_executor().timer(std::time::Duration::from_millis(500)).await;
            _ = this.update(cx, |this, cx| {
                this.page.asking = false;
                cx.notify();
            });
        })
        .detach();
    }

    /// Opens the versions of a file, which may be deleted.
    pub fn open_history(&mut self, at: PathBuf, cx: &mut Context<Self>) {
        let path = at.clone();
        let done = move |this: &mut Self, answer, _: &mut Context<Self>| match answer {
            Ok(versions) => {
                let key = this.keep_history(&at, versions);
                this.go(Screen::Versions(key.clone()));
                this.version = this.data.versions[&key].newest;
            }
            Err(error) => {
                let why = this.why_not_back(&at, error);
                let title = format!("Couldn't open the history of {}", folder_name(&at));
                this.toast = Some(Toast::new("triangle-alert", title, why));
            }
        };
        self.call_daemon(async move |daemon| daemon.versions(&path).await, done, cx);
    }

    /// Keeps the versions of a file, and returns where. The one that's chosen stays that.
    fn keep_history(&mut self, at: &Path, versions: Vec<Version>) -> SharedString {
        let key = SharedString::from(at.to_string_lossy().into_owned());
        let folders = self.news.how.iter().flat_map(|how| &how.folders).map(|folder| &folder.path);
        let folder = folders.filter(|folder| at.starts_with(folder)).max_by_key(|folder| folder.as_os_str().len());
        let library = folder.map(PathBuf::as_path).or(at.parent()).map(folder_name).unwrap_or_default();
        let deleted = self.data.deleted.iter().any(|d| d.at.as_deref() == Some(at));
        let new = history(at, &library, versions, deleted, &Zoned::now());
        if self.screen == Screen::Versions(key.clone()) {
            let old = self.data.versions.get(&key);
            // Where a version is now. New ones come before it.
            let now = |i: usize| {
                let number = old?.versions.get(i)?.number;
                new.versions.iter().position(|v| v.number == number)
            };
            let chosen = old.filter(|old| old.newest != self.version).and_then(|_| now(self.version));
            self.version = chosen.unwrap_or(new.newest);
            if let Some(Dialog::GoBack(_, i)) = self.dialog {
                self.dialog = now(i).map(|i| Dialog::GoBack(key.clone(), i));
            }
            if let Some(Menu { kind: MenuKind::Version(i), .. }) = &mut self.menu {
                match now(*i) {
                    Some(now) => *i = now,
                    None => self.menu = None,
                }
            }
        }
        self.data.versions.insert(key.clone(), new);
        key
    }

    /// Why a file can't be brought back or become what it was.
    fn why_not_back(&self, at: &Path, error: Error) -> &'static str {
        let two_edits = || self.data.sync.stuck.iter().any(|s| s.fix == Some(Fix::Choose) && s.at.as_deref() == Some(at));
        match error {
            // The file that's there now has to go or be renamed first.
            Error::Taken | Error::BadName => "Another file has its name now",
            Error::NotFound => "It isn't there any more",
            Error::NotNow if !self.data.online => error.why(),
            Error::NotNow if two_edits() => "Choose between its two edits first",
            Error::NotNow => "It's still syncing. Try again in a moment",
            _ => error.why(),
        }
    }

    /// Makes an old version the newest.
    pub fn go_back_to(&mut self, at: PathBuf, number: i64, cx: &mut Context<Self>) {
        let path = at.clone();
        let done = move |this: &mut Self, answer, _: &mut Context<Self>| match answer {
            Ok(()) => {
                let name = folder_name(&at);
                this.toast = Some(Toast::new("undo-2", format!("{name} is back at version {number}"), ""));
                this.page.of = None;
                let key = SharedString::from(at.to_string_lossy().into_owned());
                if this.screen == Screen::Versions(key.clone())
                    && let Some(history) = this.data.versions.get(&key)
                {
                    this.version = history.newest;
                }
            }
            Err(error) => {
                let why = this.why_not_back(&at, error);
                this.toast = Some(Toast::new("triangle-alert", format!("Couldn't go back to version {number}"), why));
            }
        };
        self.call_daemon(async move |daemon| daemon.restore(&path, number).await, done, cx);
    }

    // ---- Naming a version ----

    /// Asks what one of the open file's versions should be called.
    pub fn name_version(&mut self, i: usize) {
        let Screen::Versions(file) = self.screen.clone() else { return };
        let Some(version) = self.data.versions.get(&file).filter(|h| h.at.is_some()).and_then(|h| h.versions.get(i)) else { return };
        if version.number == 0 {
            return;
        }
        let name = if version.title == version.when { SharedString::default() } else { version.title.clone() };
        self.open(Dialog::NameVersion(file, version.number));
        self.fill("version-name", &name, true);
    }

    fn version_called(&self, file: &SharedString, number: i64) -> Option<(&FileHistory, &data::Version)> {
        let history = self.data.versions.get(file)?;
        Some((history, history.versions.iter().find(|version| version.number == number)?))
    }

    pub fn name_version_dialog(&self, file: &SharedString, number: i64, window: &Window, cx: &mut Context<Self>) -> Div {
        let field = labelled("Name", self.text_field("version-name", "Name", window, cx));
        let body = col().child(field.child(note("It shows in the history on all your devices.")));
        let save = button("save-name", None, "Save", Style::Solid).on_click(cx.listener(|this, _, _, cx| {
            this.save_version_name(cx);
            cx.notify();
        }));
        let detail = match self.version_called(file, number) {
            Some((history, version)) => format!("{}, {}", history.name, in_a_sentence(&version.when)),
            None => String::new(),
        };
        self.dialog_frame(480., "pencil", "Name this version", detail, body, None, vec![self.cancel(cx), save], cx)
    }

    pub fn save_version_name(&mut self, cx: &mut Context<Self>) {
        let Some(Dialog::NameVersion(file, number)) = self.dialog.clone() else { return };
        let Some((history, version)) = self.version_called(&file, number) else { return };
        let (at, unnamed, name) = (history.at.clone(), version.title == version.when, self.typed("version-name").to_string());
        let Some(at) = at.filter(|_| !name.is_empty() || !unnamed) else { return };
        let asked = self.dialog.clone();
        let done = move |this: &mut Self, answer, _: &mut Context<Self>| match answer {
            Ok(()) => {
                this.page.of = None;
                if this.dialog == asked {
                    this.close_dialog();
                }
            }
            Err(error) => this.say_failed(format!("Couldn't name version {number}"), error),
        };
        self.call_daemon(async move |daemon| daemon.name_version(&at, number, name).await, done, cx);
    }

    /// Whether one of the chosen deleted files is a real one.
    pub fn chose_real(&self) -> bool {
        self.data.deleted.iter().any(|d| d.at.is_some() && self.selected.contains(&d.id()))
    }

    /// Brings deleted files back to where they were.
    pub fn bring_back(&mut self, files: Vec<data::Deleted>, cx: &mut Context<Self>) {
        let paths: Vec<_> = files.iter().filter_map(|d| d.at.clone()).collect();
        let call = async move |daemon: std::rc::Rc<crate::daemon::Daemon>| {
            let (mut back, mut failed): (Vec<PathBuf>, Option<(PathBuf, Error)>) = (Vec::new(), None);
            for path in paths {
                match daemon.restore(&path, 0).await {
                    Ok(()) => back.push(path),
                    Err(error) => failed = failed.or(Some((path, error))),
                }
            }
            Ok((back, failed))
        };
        let done = move |this: &mut Self, answer: Result<(Vec<PathBuf>, Option<(PathBuf, Error)>), Error>, _: &mut Context<Self>| {
            let Ok((back, failed)) = answer else { return };
            this.data.deleted.retain(|d| d.at.as_ref().is_none_or(|at| !back.contains(at)));
            this.page.of = None;
            this.toast = Some(match (failed, back.as_slice()) {
                (Some((path, error)), _) => {
                    let why = this.why_not_back(&path, error);
                    Toast::new("triangle-alert", format!("Couldn't put back {}", folder_name(&path)), why)
                }
                (None, [path]) => {
                    let place = path.parent().map(folder_name).unwrap_or_default();
                    Toast::new("undo-2", format!("{} is back in {place}", folder_name(path)), "")
                }
                (None, more) => Toast::new("undo-2", format!("{} put back", crate::sync::files(more.len())), ""),
            });
        };
        self.call_daemon(call, done, cx);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn now() -> Zoned {
        "2026-12-31T16:00:00+01:00[Europe/Berlin]".parse().unwrap()
    }

    fn at(time: &str) -> i64 {
        format!("{time}+01:00[Europe/Berlin]").parse::<Zoned>().unwrap().timestamp().as_second()
    }

    /// Versions as "7<5+6": made from the 5th, and brought in the 6th. The first one is the newest,
    /// unless another has a star. An open edit has a question mark.
    fn made(all: &str) -> Vec<Version> {
        let star = all.contains('*');
        all.split(' ')
            .enumerate()
            .map(|(i, one)| {
                let bare: String = one.chars().filter(|c| !"*?".contains(*c)).collect();
                let (number, from) = bare.split_once('<').unwrap_or((&bare, ""));
                let (parent, merged) = from.split_once('+').unwrap_or((from, ""));
                Version {
                    number: number.parse().unwrap(),
                    id: number.into(),
                    parent: parent.into(),
                    merged: merged.into(),
                    newest: if star { one.contains('*') } else { i == 0 },
                    other_edit: one.contains('?'),
                    ..Version::default()
                }
            })
            .collect()
    }

    #[test]
    fn says_when_a_version_was_made() {
        for (when, said) in [("Today, 14:20", "today at 14:20"), ("Yesterday, 17:05", "yesterday at 17:05"), ("18 Dec, 16:30", "18 Dec at 16:30"), ("3 Jan 2025, 09:15", "3 Jan 2025 at 09:15")] {
            assert_eq!(in_a_sentence(when), said);
        }
    }

    #[test]
    fn side_branches_come_from_what_each_was_made_from() {
        use Branch::*;
        for (all, want) in [
            ("3<2 2<1 1", vec![vec![], vec![], vec![]]),
            // The one in the designs.
            ("7<5+6 6<4 5<4 4<3 3", vec![vec![Start], vec![Commit], vec![Through], vec![Join], vec![]]),
            // Two edits on the side.
            ("5<3+4 4<2 3<1 2<1 1", vec![vec![Start], vec![Commit], vec![Through], vec![Commit], vec![Join]]),
            // Nobody has settled it yet, and it's newer than the main line.
            ("3<1? 2<1* 1", vec![vec![Tip], vec![Through], vec![Join]]),
            // Two files at one path have nothing in common.
            ("3<2+1 2 1", vec![vec![Start], vec![Through], vec![Root]]),
            ("2? 1*", vec![vec![Alone], vec![]]),
            // One after the other, both at the 3rd.
            ("5<3+4 4<3 3<1+2 2<1 1", vec![vec![Start], vec![Commit], vec![Join, Start], vec![Commit], vec![Join]]),
            // What it was made from isn't listed.
            ("9<7+8 8<2 7<6", vec![vec![Start], vec![Commit], vec![Through]]),
        ] {
            assert_eq!(branches(&made(all)), want, "{all}");
        }
    }

    #[test]
    fn versions_in_words() {
        let one = |number: i64, time: &str, size, computer: &str, title: &str| Version {
            number,
            size,
            at: at(time),
            computer: computer.into(),
            title: title.into(),
            id: number.to_string(),
            parent: (number - 1).to_string(),
            ..Version::default()
        };
        let all = vec![
            Version { newest: true, ..one(4, "2026-12-31T14:20:00", 31_000_000, "MacBook Pro", "") },
            Version { tag: "Sent to client".into(), ..one(3, "2026-12-21T10:12:00", 29_000_000, "iMac", "Final measurements") },
            one(1, "2026-12-17T09:15:00", 22_000_000, "", ""),
        ];
        let history = history("/Users/ada/Harbour Park/a/Bench.skp".as_ref(), "Harbour Park", all, false, &now());
        assert_eq!((history.name.as_ref(), history.library.as_ref(), history.newest), ("Bench.skp", "Harbour Park", 0));
        let got: Vec<_> = history.versions.iter().map(|v| [&v.id, &v.title, &v.detail, &v.about, &v.before].map(|s| s.to_string())).collect();
        assert_eq!(got, [
            ["v4", "Today, 14:20", "MacBook Pro, 31 MB", "31 MB, from MacBook Pro", "It was 29 MB before"],
            ["v3", "Final measurements", "21 Dec, 10:12, iMac", "29 MB, from iMac", ""],
            ["v1", "17 Dec, 09:15", "22 MB", "22 MB", ""],
        ]);
        assert_eq!(history.versions.iter().map(|v| v.tag.as_deref()).collect::<Vec<_>>(), [None, Some("Sent to client"), None]);
    }

    #[test]
    fn deleted_files_in_words() {
        let file = |path: &str, gone: &str| sync::Deleted {
            folder: "/Users/ada/Harbour Park".into(),
            path: path.into(),
            size: 48_000_000,
            at: at("2026-12-30T14:20:00"),
            gone_at: at(gone),
        };
        // Only the last one that was deleted at a path can come back.
        let all = vec![
            file("Drawings/Old/plan.dwg", "2027-01-29T14:20:00"),
            file("plan.dwg", "2026-12-31T17:00:00"),
            file("plan.dwg", "2026-12-31T16:30:00"),
        ];
        let got = deleted(all, &now());
        let words: Vec<_> = got.iter().map(|d| (d.file.name.to_string(), d.file.size.to_string(), d.from.join("/"), d.when.to_string(), d.days)).collect();
        let row = |from: &str, days| ("plan.dwg".to_string(), "48 MB".to_string(), from.to_string(), "Yesterday, 14:20".to_string(), days);
        assert_eq!(words, [row("Harbour Park/Drawings/Old", 29), row("Harbour Park", 1)]);
        // Two with the same name are still two.
        assert_ne!(got[0].id(), got[1].id());
    }
}
