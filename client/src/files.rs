//! What happens to files and folders: finding, sorting, moving, deleting. All
//! of it only changes the sample data.

use std::cmp::Reverse;

use gpui::SharedString;

use crate::{
    Naming, Renao, Screen, Toast,
    data::{Deleted, File, Library, Place, megabytes, size_label, when},
    dialogs::Dialog,
};

/// A folder: a library, as (group, library) indexes, and the names below it.
pub type Folder = ((usize, usize), Vec<SharedString>);

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Sort {
    Name,
    Changed,
    Label,
    Status,
    Size,
}

impl Sort {
    pub const ALL: [(Sort, &str); 5] = [
        (Sort::Name, "Name"),
        (Sort::Changed, "Date changed"),
        (Sort::Label, "Label"),
        (Sort::Status, "Status"),
        (Sort::Size, "Size"),
    ];
}

/// The text of a file count such as "18 files, 2.1 GB" after a change.
fn recount(detail: &str, files: i64, size: f64) -> SharedString {
    let count = detail.split(' ').next().and_then(|n| n.replace(',', "").parse::<i64>().ok()).unwrap_or(0);
    let total = (megabytes(detail) + size).max(0.);
    match (count + files).max(0) {
        0 => "Empty".into(),
        1 => format!("1 file, {}", size_label(total)).into(),
        n => format!("{}, {}", counted(n as u32), size_label(total)).into(),
    }
}

/// "1,120 files", with the comma.
pub fn counted(files: u32) -> String {
    match files {
        1 => "1 file".into(),
        n if n >= 1_000_000 => format!("{},{:03},{:03} files", n / 1_000_000, n / 1000 % 1000, n % 1000),
        n if n >= 1000 => format!("{},{:03} files", n / 1000, n % 1000),
        n => format!("{n} files"),
    }
}

/// How many files an entry stands for.
fn weight(file: &File) -> i64 {
    if !file.folder {
        return 1;
    }
    file.size.split(' ').next().and_then(|n| n.replace(',', "").parse().ok()).unwrap_or(0)
}

/// A name nothing else in the folder has: "Soil report 2.docx".
pub fn free_name(files: &[File], name: &str) -> SharedString {
    let taken = |name: &str| files.iter().any(|f| f.name == name);
    if !taken(name) {
        return name.to_string().into();
    }
    let (stem, extension) = match name.rsplit_once('.') {
        Some((stem, extension)) => (stem, format!(".{extension}")),
        None => (name, String::new()),
    };
    let numbered = (2..).map(|n| format!("{stem} {n}{extension}")).find(|name| !taken(name));
    numbered.unwrap_or_default().into()
}

impl Renao {
    pub fn folder(&self) -> Folder {
        (self.library, self.path.clone())
    }

    /// The files in the open folder.
    pub fn here(&self) -> &[File] {
        self.library().folder(&self.path).map_or(&[], |files| files.as_slice())
    }

    pub fn here_mut(&mut self) -> &mut Vec<File> {
        let path = std::mem::take(&mut self.path);
        let library = &mut self.data.groups[self.library.0].libraries[self.library.1];
        // The folder may have been moved or deleted since it was opened.
        let depth = (0..=path.len()).rev().find(|&n| library.folder(&path[..n]).is_some()).unwrap_or(0);
        self.path = path[..depth].to_vec();
        library.folder_mut(&self.path).expect("the folder was just found")
    }

    pub fn library_at(&self, (group, library): (usize, usize)) -> &Library {
        &self.data.groups[group].libraries[library]
    }

    /// The name of the open folder, or of its library.
    pub fn folder_name(&self, (library, path): &Folder) -> SharedString {
        path.last().cloned().unwrap_or_else(|| self.library_at(*library).name.clone())
    }

    pub fn chosen(&self) -> Vec<&File> {
        self.here().iter().filter(|f| self.selected.contains(&f.name)).collect()
    }

    /// Selects by click: plain, one more with the command key, or a run with shift.
    pub fn choose(&mut self, name: SharedString, more: bool, run: bool, shown: &[SharedString]) {
        let at = |name: &SharedString| shown.iter().position(|n| n == name);
        match (more, run, self.selected.last().and_then(at), at(&name)) {
            (_, true, Some(from), Some(to)) => {
                let last = self.selected.last().cloned();
                self.selected = shown[from.min(to)..=from.max(to)].to_vec();
                // The next run starts from the same place.
                if let Some(last) = last {
                    self.selected.retain(|n| *n != last);
                    self.selected.push(last);
                }
            }
            (true, ..) if self.selected.contains(&name) => self.selected.retain(|n| *n != name),
            (true, ..) => self.selected.push(name),
            _ => self.selected = vec![name],
        }
    }

    /// Selects the file unless it's part of the selection already.
    pub fn choose_for_menu(&mut self, name: SharedString) {
        if !self.selected.contains(&name) {
            self.selected = vec![name];
        }
    }

    /// Folders first, then by the chosen column.
    pub fn sorted<'a>(&self, files: &'a [File]) -> Vec<&'a File> {
        let mut files: Vec<&File> = files.iter().collect();
        let name = |f: &File| f.name.to_lowercase();
        let place = |f: &File| (f.place.uploading.is_none(), !f.place.local, !f.place.cloud);
        match self.sort.0 {
            Sort::Name => files.sort_by_key(|f| name(f)),
            Sort::Changed => files.sort_by_key(|f| (Reverse(when(&f.changed)), name(f))),
            Sort::Label => files.sort_by_key(|f| (f.label.clone(), name(f))),
            Sort::Status => files.sort_by_key(|f| (place(f), name(f))),
            Sort::Size => files.sort_by_key(|f| (Reverse((megabytes(&f.size) * 1000.) as u64), name(f))),
        }
        if self.sort.1 {
            files.reverse();
        }
        files.sort_by_key(|f| !f.folder);
        files
    }

    pub fn sort_by(&mut self, sort: Sort) {
        self.sort = (sort, self.sort.0 == sort && !self.sort.1);
    }

    /// "Lena and Marcus", for whoever else can open a library.
    pub fn shared_names(&self, library: (usize, usize)) -> Option<String> {
        let people = &self.library_at(library).shared_with;
        let first: Vec<_> =
            people.iter().map(|id| self.person(id).name.split(' ').next().unwrap_or_default()).collect();
        match first.as_slice() {
            [] => None,
            [one] => Some(one.to_string()),
            [most @ .., last] => Some(format!("{} and {last}", most.join(", "))),
        }
    }

    /// Finds a folder or file from the name of its library down.
    pub fn locate(&self, path: &[SharedString]) -> Option<Folder> {
        let (name, rest) = path.split_first()?;
        let library = self.libraries().find(|at| self.library_at(*at).name == *name)?;
        Some((library, rest.to_vec()))
    }

    pub fn libraries(&self) -> impl Iterator<Item = (usize, usize)> + '_ {
        let groups = self.data.groups.iter().enumerate();
        groups.flat_map(|(g, group)| (0..group.libraries.len()).map(move |l| (g, l)))
    }

    /// Every file and folder there is, with the folder it's in.
    pub fn everything(&self) -> Vec<(Folder, &File)> {
        fn walk<'a>(at: (usize, usize), path: &[SharedString], files: &'a [File], out: &mut Vec<(Folder, &'a File)>) {
            for file in files {
                out.push(((at, path.to_vec()), file));
                walk(at, &[path, std::slice::from_ref(&file.name)].concat(), &file.files, out);
            }
        }
        let mut out = Vec::new();
        for at in self.libraries() {
            walk(at, &[], &self.library_at(at).files, &mut out);
        }
        out
    }

    /// The first folder that holds a file with this name.
    pub fn holder(&self, name: &str) -> Option<Folder> {
        self.everything().into_iter().find(|(_, f)| f.name == name).map(|(folder, _)| folder)
    }

    /// Keeps the counts of a folder and everything around it right.
    fn count(&mut self, (library, path): &Folder, files: i64, size: f64) {
        let library = &mut self.data.groups[library.0].libraries[library.1];
        let total = recount(&format!("{}, {}", library.files_count, library.size), files, size);
        let (count, size_now) = total.split_once(", ").unwrap_or(("No files", "nothing here yet"));
        (library.files_count, library.size) = (count.to_string().into(), size_now.to_string().into());
        for depth in 1..=path.len() {
            if let Some(parent) = library.folder_mut(&path[..depth - 1]) {
                for folder in parent.iter_mut().filter(|f| f.name == path[depth - 1]) {
                    folder.size = recount(&folder.size, files, size);
                }
            }
        }
    }

    /// Takes files out of a folder.
    fn take(&mut self, from: &Folder, names: &[SharedString]) -> Vec<File> {
        let library = &mut self.data.groups[from.0.0].libraries[from.0.1];
        let Some(files) = library.folder_mut(&from.1) else { return Vec::new() };
        let (taken, kept): (Vec<_>, Vec<_>) =
            std::mem::take(files).into_iter().partition(|f| names.contains(&f.name));
        *files = kept;
        let size: f64 = taken.iter().map(|f| megabytes(&f.size)).sum();
        self.count(from, -taken.iter().map(weight).sum::<i64>(), -size);
        taken
    }

    /// Puts files into a folder, under new names where the old ones are taken.
    pub fn put(&mut self, to: &Folder, files: Vec<File>) -> Vec<SharedString> {
        let (count, size) =
            files.iter().fold((0, 0.), |(n, mb), f| (n + weight(f), mb + megabytes(&f.size)));
        let library = &mut self.data.groups[to.0.0].libraries[to.0.1];
        let Some(folder) = library.folder_mut(&to.1) else { return Vec::new() };
        let mut names = Vec::new();
        for mut file in files {
            file.name = free_name(folder, &file.name);
            names.push(file.name.clone());
            folder.push(file);
        }
        self.count(to, count, size);
        names
    }

    pub fn delete_chosen(&mut self) {
        if self.selected.is_empty() {
            return;
        }
        let undo = self.snapshot();
        let from = self.folder();
        let names = std::mem::take(&mut self.selected);
        let mut path = vec![self.library().name.clone()];
        path.extend(self.path.iter().cloned());
        let files = self.take(&from, &names);
        let title = match files.as_slice() {
            [one] => format!("{} deleted", one.name),
            _ => format!("{} files deleted", files.len()),
        };
        let detail = self.shared_names(self.library).map(|who| format!("{who} can't open {} now either", if files.len() == 1 { "it" } else { "them" }));
        let deleted = files.into_iter().map(|mut file| {
            file.place = Place { local: false, cloud: true, uploading: None };
            Deleted { file, from: path.clone(), when: "You, just now".into(), days: 30, notes: Vec::new(), at: None }
        });
        let deleted: Vec<_> = deleted.collect();
        self.data.deleted.splice(0..0, deleted);
        self.toast = Some(Toast::new("trash-2", title, detail.unwrap_or_default()).with_undo(undo));
    }

    /// Moves files, or copies them, and offers to undo it.
    pub fn move_files(&mut self, from: &Folder, names: &[SharedString], to: &Folder, copy: bool) {
        // A folder can't go into itself, and moving to the same place does nothing.
        let inside = names.iter().any(|name| {
            from.0 == to.0 && to.1.len() > from.1.len() && to.1.starts_with(&from.1) && to.1[from.1.len()] == *name
        });
        if names.is_empty() || inside || (from == to && !copy) {
            return;
        }
        let undo = self.snapshot();
        let files = if copy {
            let library = self.library_at(from.0);
            let files = library.folder(&from.1).into_iter().flatten();
            files.filter(|f| names.contains(&f.name)).cloned().collect()
        } else {
            self.take(from, names)
        };
        let verb = if copy { "copied" } else { "moved" };
        let what = match files.as_slice() {
            [one] => one.name.to_string(),
            _ => format!("{} files", files.len()),
        };
        self.put(to, files);
        self.selected.clear();
        let icon = if copy { "copy" } else { "folder-input" };
        let title = format!("{what} {verb} to {}", self.folder_name(to));
        self.toast = Some(Toast::new(icon, title, "").with_undo(undo));
    }

    pub fn duplicate_chosen(&mut self) {
        let copies = self.chosen().into_iter().cloned().map(|mut f| {
            f.changed = "Just now".into();
            f.starred = false;
            f
        });
        let copies: Vec<_> = copies.collect();
        let to = self.folder();
        self.selected = self.put(&to, copies);
    }

    pub fn keep_chosen(&mut self) {
        let keep = !self.chosen().iter().all(|f| f.place.local);
        self.change_chosen(|file| {
            file.place.local = keep;
            // A file has to stay somewhere.
            file.place.cloud |= !keep;
        });
    }

    pub fn change_chosen(&mut self, change: impl Fn(&mut File)) {
        let selected = self.selected.clone();
        self.here_mut().iter_mut().filter(|f| selected.contains(&f.name)).for_each(change);
    }

    /// Starts a folder in the open one, with its name ready to type over.
    pub fn new_folder(&mut self, with_chosen: bool) {
        if self.screen != Screen::Library {
            self.go(Screen::Library);
        }
        self.naming = Some(Naming::Folder { with_chosen });
        self.fill("naming", "Untitled folder", true);
    }

    pub fn rename_chosen(&mut self) {
        if let [name] = self.selected.as_slice() {
            let name = name.clone();
            self.naming = Some(Naming::File(name.clone()));
            self.fill("naming", &name, true);
        }
    }

    /// Like `rename_chosen`, but typed in the panel instead of the list.
    pub fn rename_in_details(&mut self) {
        // A real file has to be here first.
        if self.chosen_entries().iter().any(|entry| !entry.here) {
            return;
        }
        self.rename_chosen();
        if let Some(Naming::File(name)) = self.naming.take() {
            self.naming = Some(Naming::Details(name));
        }
    }

    pub fn finish_naming(&mut self) {
        let Some(naming) = self.naming.take() else { return };
        let name = self.typed("naming").to_string();
        if name.is_empty() {
            return;
        }
        match naming {
            Naming::Folder { with_chosen } => {
                let folder = self.empty_folder(&name);
                let here = self.folder();
                let inside = if with_chosen { std::mem::take(&mut self.selected) } else { Vec::new() };
                let made = self.put(&here, vec![folder]);
                if !inside.is_empty() {
                    let to = (here.0, [here.1.as_slice(), &made].concat());
                    self.move_files(&here, &inside, &to, false);
                }
                self.selected = made;
            }
            Naming::File(old) | Naming::Details(old) if old != name => {
                let name = free_name(self.here(), &name);
                for file in self.here_mut().iter_mut().filter(|f| f.name == old) {
                    file.name = name.clone();
                }
                self.selected = vec![name];
            }
            Naming::Library((g, l)) => {
                let name = SharedString::from(name);
                let old = std::mem::replace(&mut self.data.groups[g].libraries[l].name, name.clone());
                // Its pages go by its name.
                self.data.notes.iter_mut().filter(|n| n.space == old).for_each(|n| n.space = name.clone());
            }
            Naming::Device(i) => {
                if let Some(device) = self.data.devices.get_mut(i) {
                    device.name = name.into();
                }
            }
            Naming::File(_) | Naming::Details(_) => {}
        }
    }

    pub fn empty_folder(&self, name: &str) -> File {
        File {
            name: name.to_string().into(),
            folder: true,
            size: "Empty".into(),
            label: "Drafts".into(),
            changed: "Just now".into(),
            added_by: self.data.user.clone(),
            place: Place { local: true, cloud: true, uploading: None },
            starred: false,
            files: Vec::new(),
            more: 0,
            about: None,
            arriving: None,
        }
    }

    /// Puts deleted files back where they were, or into `to`.
    pub fn put_back(&mut self, to: Option<Folder>) {
        let undo = self.snapshot();
        let names = std::mem::take(&mut self.selected);
        let (back, kept): (Vec<_>, Vec<_>) =
            std::mem::take(&mut self.data.deleted).into_iter().partition(|d| names.contains(&d.file.name));
        self.data.deleted = kept;
        let count = back.len();
        let mut place = SharedString::default();
        for deleted in back {
            if !deleted.notes.is_empty() {
                place = deleted.from.first().cloned().unwrap_or_default();
                self.data.notes.extend(deleted.notes);
                continue;
            }
            // Its old folder may be gone too. The nearest one left will do.
            let old = self.locate(&deleted.from).map(|(at, mut path)| {
                while self.library_at(at).folder(&path).is_none() {
                    path.pop();
                }
                (at, path)
            });
            let to = to.clone().or(old).unwrap_or(((0, 0), Vec::new()));
            place = self.folder_name(&to);
            self.put(&to, vec![deleted.file]);
        }
        let title = match (count, names.first()) {
            (1, Some(name)) => format!("{name} is back in {place}"),
            _ => format!("{count} files put back"),
        };
        self.toast = Some(Toast::new("undo-2", title, "").with_undo(undo));
    }

    /// Adds what the Add files dialog lists to a folder, one name clash at a time.
    pub fn add_files(&mut self) {
        let to = self.adding_to.clone();
        let label = match self.picked("add-label", "None") {
            none if none == "None" => SharedString::default(),
            label => label,
        };
        let taken = |ui: &Self, name: &str| {
            ui.library_at(to.0).folder(&to.1).is_some_and(|files| files.iter().any(|f| f.name == name))
        };
        let keep = self.ticks.first().copied().unwrap_or(true);
        let room = self.data.settings.limit.saturating_sub(self.data.storage.computer.used) as f64 * 1000.;
        let size: f64 = self.adding.iter().map(|a| megabytes(&a.detail)).sum();
        if keep && size > room {
            self.open(Dialog::NoSpace);
            return;
        }
        let clash = self.adding.iter().position(|a| taken(self, &a.name));
        // Everything without a clash goes in at once. The rest wait for an answer.
        let (ready, waiting): (Vec<_>, Vec<_>) =
            std::mem::take(&mut self.adding).into_iter().partition(|a| !taken(self, &a.name));
        self.adding = waiting;
        let files = ready.into_iter().map(|a| File {
            folder: a.folder,
            size: a.detail,
            label: label.clone(),
            place: Place { local: keep, cloud: true, uploading: Some(1) },
            ..self.empty_folder(&a.name)
        });
        let files: Vec<_> = files.collect();
        let added = self.put(&to, files);
        if self.folder() != to || self.screen != Screen::Library {
            self.visit(to.0, to.1.clone());
        }
        self.selected = added;
        if clash.is_some() {
            self.open(Dialog::SameName);
        } else {
            self.dialog = None;
        }
    }

    /// Settles a name clash: 0 makes the new file an earlier version, 1 keeps
    /// both, 2 skips it.
    pub fn settle(&mut self, choice: usize, all: bool) {
        let count = if all { self.adding.len() } else { 1.min(self.adding.len()) };
        let settled: Vec<_> = self.adding.drain(..count).collect();
        if choice == 1 {
            let to = self.adding_to.clone();
            let files = settled.into_iter().map(|a| File {
                folder: a.folder,
                size: a.detail,
                place: Place { local: true, cloud: true, uploading: Some(1) },
                ..self.empty_folder(&a.name)
            });
            let files: Vec<_> = files.collect();
            self.selected = self.put(&to, files);
        }
        if self.adding.is_empty() {
            self.dialog = None;
        }
    }
}
