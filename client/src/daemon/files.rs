//! The files in the folders that sync, and what somebody does with them. All paths are full ones.

use std::path::{Path, PathBuf};

use super::{
    Daemon, Error, proto,
    sync::{Reason, count, reason, time, written},
};

/// The most that's read of one folder.
pub const MOST_ENTRIES: usize = 20_000;

/// A file or folder, as the one it's in lists it.
#[derive(Clone, Debug, PartialEq)]
pub struct Entry {
    pub name: String,
    /// Of all files in it, if it's a folder.
    pub size: u64,
    /// In seconds since 1970. For a folder that's its latest file.
    pub changed: Option<i64>,
    /// It's on this computer, and not still to come.
    pub here: bool,
    pub kind: Kind,
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Kind {
    File(FileState),
    Folder(Counts),
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum FileState {
    Synced,
    ToUpload,
    ToDownload,
    /// It can't go up or down for now.
    Waits(Reason),
    TwoEdits,
}

/// How many files there are in a folder, at any depth.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Counts {
    pub files: u64,
    /// With those that wait.
    pub to_upload: u64,
    pub to_download: u64,
    pub waiting: u64,
}

#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Totals {
    pub counts: Counts,
    pub size: u64,
    /// In seconds since 1970.
    pub changed: Option<i64>,
}

/// What became of one file or folder.
#[derive(Clone, Debug, PartialEq)]
pub struct Outcome {
    pub path: PathBuf,
    /// Where it is now, or its copy. After deleting it, that's empty.
    pub now: Result<PathBuf, Trouble>,
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Trouble {
    NotThere,
    /// The disk doesn't allow it.
    NotAllowed,
    /// A folder can't go into itself.
    IntoItself,
    NoRoom,
    /// Deleting it would lose this many files for good, so nothing was deleted.
    NotSent(u64),
    /// Somebody changed it meanwhile.
    Changed,
}

impl Daemon {
    /// What's directly in a folder, in no order, up to `MOST_ENTRIES`.
    pub async fn list_folder(&self, folder: &Path) -> Result<Vec<Entry>, Error> {
        let mut client = self.connection().files.clone();
        let request = proto::ListFolderRequest { path: written(folder) };
        let call = async move { client.list_folder(request).await };
        self.gather_up_to(MOST_ENTRIES, call, |part| part.entries.into_iter().map(Entry::from).collect()).await
    }

    /// Counts everything in a folder.
    pub async fn totals(&self, folder: &Path) -> Result<Totals, Error> {
        let mut client = self.connection().files.clone();
        let request = proto::GetTotalsRequest { path: written(folder) };
        let all = self.finish(async move { client.get_totals(request).await }).await?;
        let counts = Counts {
            files: count(all.files),
            to_upload: count(all.to_upload),
            to_download: count(all.to_download),
            waiting: count(all.waiting_files),
        };
        Ok(Totals { counts, size: count(all.size), changed: time(all.modified_at) })
    }

    /// Makes a folder and returns where it is. It gets a number if the name is taken.
    pub async fn make_folder(&self, folder: &Path, name: String) -> Result<PathBuf, Error> {
        let mut client = self.connection().files.clone();
        let request = proto::MakeFolderRequest { folder: written(folder), name };
        let made = self.finish(async move { client.make_folder(request).await }).await?;
        Ok(made.path.into())
    }

    /// Moves files and folders to another folder. They get a number if their names are taken.
    pub async fn move_files(&self, paths: &[PathBuf], folder: &Path) -> Result<Vec<Outcome>, Error> {
        let mut client = self.connection().files.clone();
        let request = proto::MoveFilesRequest { paths: all_written(paths), folder: written(folder) };
        let response = self.finish(async move { client.move_files(request).await }).await?;
        Ok(response.results.into_iter().map(Outcome::from).collect())
    }

    /// The same, but they also stay where they are.
    pub async fn copy_files(&self, paths: &[PathBuf], folder: &Path) -> Result<Vec<Outcome>, Error> {
        let mut client = self.connection().files.clone();
        let request = proto::CopyFilesRequest { paths: all_written(paths), folder: written(folder) };
        let response = self.finish(async move { client.copy_files(request).await }).await?;
        Ok(response.results.into_iter().map(Outcome::from).collect())
    }

    /// Deletes files and folders. What the server doesn't have only goes with `for_good`.
    pub async fn delete_files(&self, paths: &[PathBuf], for_good: bool) -> Result<Vec<Outcome>, Error> {
        let mut client = self.connection().files.clone();
        let request = proto::DeleteFilesRequest { paths: all_written(paths), for_good };
        let response = self.finish(async move { client.delete_files(request).await }).await?;
        Ok(response.results.into_iter().map(Outcome::from).collect())
    }
}

fn all_written(paths: &[PathBuf]) -> Vec<String> {
    paths.iter().map(|path| written(path)).collect()
}

impl From<proto::FolderEntry> for Entry {
    fn from(entry: proto::FolderEntry) -> Self {
        let kind = if entry.folder {
            Kind::Folder(Counts {
                files: count(entry.files),
                to_upload: count(entry.to_upload),
                to_download: count(entry.to_download),
                waiting: count(entry.waiting_files),
            })
        } else {
            Kind::File(match entry.state() {
                proto::FileState::Synced => FileState::Synced,
                proto::FileState::ToDownload => FileState::ToDownload,
                proto::FileState::TwoEdits => FileState::TwoEdits,
                proto::FileState::Waiting => FileState::Waits(reason(entry.waiting).unwrap_or(Reason::Failing)),
                // Or something that only a newer daemon knows. Nobody should think that it's safe.
                proto::FileState::ToUpload | proto::FileState::Unspecified => FileState::ToUpload,
            })
        };
        Self { name: entry.name, size: count(entry.size), changed: time(entry.modified_at), here: entry.here, kind }
    }
}

impl From<proto::FileResult> for Outcome {
    fn from(result: proto::FileResult) -> Self {
        let trouble = match proto::FileProblem::try_from(result.problem) {
            Ok(proto::FileProblem::Unspecified) => None,
            Ok(proto::FileProblem::NotThere) => Some(Trouble::NotThere),
            Ok(proto::FileProblem::IntoItself) => Some(Trouble::IntoItself),
            Ok(proto::FileProblem::NoRoom) => Some(Trouble::NoRoom),
            Ok(proto::FileProblem::NotSent) => Some(Trouble::NotSent(count(result.not_sent))),
            Ok(proto::FileProblem::Changed) => Some(Trouble::Changed),
            Ok(proto::FileProblem::NotAllowed) | Err(_) => Some(Trouble::NotAllowed),
        };
        Self { path: result.path.into(), now: trouble.map_or(Ok(result.now.into()), Err) }
    }
}

#[cfg(all(test, unix))]
pub mod tests {
    use std::collections::BTreeMap;

    use tonic::{Request, Response, Status};

    use super::{
        super::tests::{Fake, Folder},
        proto::{file_service_server::FileService, *},
        *,
    };

    type Parts<T> = tokio_stream::Iter<std::vec::IntoIter<Result<T, Status>>>;

    /// What's in the folders that sync. Tests can change all of it.
    #[derive(Default)]
    pub struct Disk {
        pub folders: BTreeMap<String, Vec<FolderEntry>>,
        /// Every call that changes something, in words.
        pub asked: Vec<String>,
        /// What the next results say, if not that it went well.
        pub problem: Option<FileResult>,
        /// Why nothing can be done for now.
        pub refuses: Option<tonic::Code>,
    }

    impl From<Entry> for FolderEntry {
        fn from(entry: Entry) -> Self {
            let all = Self {
                name: entry.name,
                size: entry.size as i64,
                modified_at: entry.changed.unwrap_or_default(),
                here: entry.here,
                ..Self::default()
            };
            match entry.kind {
                Kind::Folder(counts) => Self {
                    folder: true,
                    files: counts.files as i64,
                    to_upload: counts.to_upload as i64,
                    to_download: counts.to_download as i64,
                    waiting_files: counts.waiting as i64,
                    ..all
                },
                Kind::File(state) => {
                    let (state, waiting) = match state {
                        super::FileState::Synced => (proto::FileState::Synced, WaitReason::Unspecified),
                        super::FileState::ToUpload => (proto::FileState::ToUpload, WaitReason::Unspecified),
                        super::FileState::ToDownload => (proto::FileState::ToDownload, WaitReason::Unspecified),
                        super::FileState::TwoEdits => (proto::FileState::TwoEdits, WaitReason::Unspecified),
                        super::FileState::Waits(Reason::NoRoom) => (proto::FileState::Waiting, WaitReason::NoRoom),
                        super::FileState::Waits(_) => (proto::FileState::Waiting, WaitReason::Failing),
                    };
                    Self { state: state.into(), waiting: waiting.into(), ..all }
                }
            }
        }
    }

    impl Disk {
        pub fn put(&mut self, folder: &str, entries: Vec<Entry>) {
            self.folders.insert(folder.into(), entries.into_iter().map(FolderEntry::from).collect());
        }

        /// What was asked since the last time.
        pub fn asked(&mut self) -> Vec<String> {
            std::mem::take(&mut self.asked)
        }

        /// The next results say that nothing could be done, for this reason.
        pub fn fails(&mut self, trouble: Option<Trouble>) {
            let problem = |problem: FileProblem, not_sent| FileResult { problem: problem.into(), not_sent, ..FileResult::default() };
            self.problem = trouble.map(|trouble| match trouble {
                Trouble::NotThere => problem(FileProblem::NotThere, 0),
                Trouble::NotAllowed => problem(FileProblem::NotAllowed, 0),
                Trouble::IntoItself => problem(FileProblem::IntoItself, 0),
                Trouble::NoRoom => problem(FileProblem::NoRoom, 0),
                Trouble::NotSent(files) => problem(FileProblem::NotSent, files as i64),
                Trouble::Changed => problem(FileProblem::Changed, 0),
            });
        }

        fn ask(&mut self, what: String) -> Result<(), Status> {
            self.asked.push(what);
            self.works()
        }

        fn works(&self) -> Result<(), Status> {
            self.refuses.map_or(Ok(()), |code| Err(Status::new(code, "no")))
        }

        fn results(&self, paths: Vec<String>, to: &str) -> Vec<FileResult> {
            let result = |path: String| {
                let name = path.rsplit('/').next().unwrap_or_default();
                let now = if to.is_empty() { String::new() } else { format!("{to}/{name}") };
                let fine = FileResult { now, ..FileResult::default() };
                FileResult { path, ..self.problem.clone().unwrap_or(fine) }
            };
            paths.into_iter().map(result).collect()
        }
    }

    #[tonic::async_trait]
    impl FileService for Fake {
        type ListFolderStream = Parts<ListFolderResponse>;

        async fn list_folder(
            &self,
            request: Request<ListFolderRequest>,
        ) -> Result<Response<Self::ListFolderStream>, Status> {
            let disk = self.disk.lock().unwrap();
            disk.works()?;
            let entries = disk.folders.get(&request.into_inner().path).ok_or(Status::not_found("no"))?;
            // In parts, as the real one does.
            let parts = entries.chunks(2).map(|part| Ok(ListFolderResponse { entries: part.to_vec() }));
            Ok(Response::new(tokio_stream::iter(parts.collect::<Vec<_>>())))
        }

        async fn get_totals(&self, request: Request<GetTotalsRequest>) -> Result<Response<GetTotalsResponse>, Status> {
            let disk = self.disk.lock().unwrap();
            disk.works()?;
            let entries = disk.folders.get(&request.into_inner().path).ok_or(Status::not_found("no"))?;
            let mut all = GetTotalsResponse::default();
            for entry in entries {
                all.files += if entry.folder { entry.files } else { entry.here.into() };
                all.size += entry.size;
                all.modified_at = all.modified_at.max(entry.modified_at);
                all.to_upload += entry.to_upload;
                all.to_download += entry.to_download;
                all.waiting_files += entry.waiting_files;
            }
            Ok(Response::new(all))
        }

        async fn make_folder(&self, request: Request<MakeFolderRequest>) -> Result<Response<MakeFolderResponse>, Status> {
            let MakeFolderRequest { folder, name } = request.into_inner();
            let path = format!("{folder}/{name}");
            self.disk.lock().unwrap().ask(format!("make {path}"))?;
            Ok(Response::new(MakeFolderResponse { path }))
        }

        async fn move_files(&self, request: Request<MoveFilesRequest>) -> Result<Response<MoveFilesResponse>, Status> {
            let MoveFilesRequest { paths, folder } = request.into_inner();
            let mut disk = self.disk.lock().unwrap();
            disk.ask(format!("move {} to {folder}", paths.join(", ")))?;
            Ok(Response::new(MoveFilesResponse { results: disk.results(paths, &folder) }))
        }

        async fn copy_files(&self, request: Request<CopyFilesRequest>) -> Result<Response<CopyFilesResponse>, Status> {
            let CopyFilesRequest { paths, folder } = request.into_inner();
            let mut disk = self.disk.lock().unwrap();
            disk.ask(format!("copy {} to {folder}", paths.join(", ")))?;
            Ok(Response::new(CopyFilesResponse { results: disk.results(paths, &folder) }))
        }

        async fn delete_files(
            &self,
            request: Request<DeleteFilesRequest>,
        ) -> Result<Response<DeleteFilesResponse>, Status> {
            let DeleteFilesRequest { paths, for_good } = request.into_inner();
            let mut disk = self.disk.lock().unwrap();
            disk.ask(format!("delete {}{}", paths.join(", "), if for_good { " for good" } else { "" }))?;
            Ok(Response::new(DeleteFilesResponse { results: disk.results(paths, "") }))
        }
    }

    fn start() -> (Folder, Fake, tokio::runtime::Runtime, Daemon) {
        let (folder, fake) = (Folder::new(), Fake::default());
        let (server, daemon) = (fake.serve(&folder.socket()), folder.daemon());
        (folder, fake, server, daemon)
    }

    #[test]
    fn lists_folders() {
        let (_folder, fake, _server, daemon) = start();
        let file = |name: &str, state: i32, waiting: WaitReason| FolderEntry {
            name: name.into(),
            size: 5,
            modified_at: 9,
            here: true,
            state,
            waiting: waiting.into(),
            ..FolderEntry::default()
        };
        let none = WaitReason::Unspecified;
        let plans = FolderEntry {
            name: "Plans".into(),
            folder: true,
            size: 7,
            here: true,
            files: 4,
            to_upload: 3,
            to_download: 2,
            waiting_files: 1,
            ..FolderEntry::default()
        };
        let entries = vec![
            plans,
            file("a", proto::FileState::Synced.into(), none),
            file("b", proto::FileState::ToUpload.into(), none),
            file("c", proto::FileState::ToDownload.into(), none),
            file("d", proto::FileState::Waiting.into(), WaitReason::NoRoom),
            file("e", proto::FileState::TwoEdits.into(), none),
            file("f", 99, none),
        ];
        fake.disk.lock().unwrap().folders.insert("/a".into(), entries);
        let counts = Counts { files: 4, to_upload: 3, to_download: 2, waiting: 1 };
        let one = |name: &str, state| Entry { name: name.into(), size: 5, changed: Some(9), here: true, kind: Kind::File(state) };
        let want = vec![
            Entry { name: "Plans".into(), size: 7, changed: None, here: true, kind: Kind::Folder(counts) },
            one("a", super::FileState::Synced),
            one("b", super::FileState::ToUpload),
            one("c", super::FileState::ToDownload),
            one("d", super::FileState::Waits(Reason::NoRoom)),
            one("e", super::FileState::TwoEdits),
            one("f", super::FileState::ToUpload),
        ];
        assert_eq!(gpui::block_on(daemon.list_folder(Path::new("/a"))), Ok(want));
        let totals = Totals { counts: Counts { files: 10, ..counts }, size: 37, changed: Some(9) };
        assert_eq!(gpui::block_on(daemon.totals(Path::new("/a"))), Ok(totals));
        assert_eq!(gpui::block_on(daemon.list_folder(Path::new("/b"))), Err(Error::NotFound));
        fake.disk.lock().unwrap().refuses = Some(tonic::Code::PermissionDenied);
        assert_eq!(gpui::block_on(daemon.list_folder(Path::new("/a"))), Err(Error::NotAllowed));
    }

    #[test]
    fn changes_files() {
        let (_folder, fake, _server, daemon) = start();
        let (x, to) = (PathBuf::from("/a/x"), Path::new("/b"));
        let paths = std::slice::from_ref(&x);
        let became = |now: Result<&str, Trouble>| Ok(vec![Outcome { path: x.clone(), now: now.map(PathBuf::from) }]);
        assert_eq!(gpui::block_on(daemon.make_folder(to, "New".into())), Ok("/b/New".into()));
        assert_eq!(gpui::block_on(daemon.move_files(paths, to)), became(Ok("/b/x")));
        assert_eq!(gpui::block_on(daemon.copy_files(paths, to)), became(Ok("/b/x")));
        assert_eq!(gpui::block_on(daemon.delete_files(paths, false)), became(Ok("")));
        for (problem, want) in [
            (FileProblem::NotThere.into(), Trouble::NotThere),
            (FileProblem::NotAllowed.into(), Trouble::NotAllowed),
            (FileProblem::IntoItself.into(), Trouble::IntoItself),
            (FileProblem::NoRoom.into(), Trouble::NoRoom),
            (FileProblem::NotSent.into(), Trouble::NotSent(3)),
            (FileProblem::Changed.into(), Trouble::Changed),
            (99, Trouble::NotAllowed),
        ] {
            fake.disk.lock().unwrap().problem = Some(FileResult { problem, not_sent: 3, ..FileResult::default() });
            assert_eq!(gpui::block_on(daemon.delete_files(paths, true)), became(Err(want)));
        }
        let asked = &fake.disk.lock().unwrap().asked;
        assert_eq!(asked[..5], ["make /b/New", "move /a/x to /b", "copy /a/x to /b", "delete /a/x", "delete /a/x for good"]);
    }
}
