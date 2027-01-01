//! How syncing goes, what it waits for, what files were before, and the libraries in the account.

use std::{
    path::{Path, PathBuf},
    time::Duration,
};

use tokio::sync::watch;
use tonic::{Code, Response, Status, Streaming, transport::Channel};

use super::{
    Daemon, Error, MAX_RETRY,
    proto::{self, sync_service_client::SyncServiceClient},
    tell,
};

/// The most that's read of a list, which is far more than anyone looks through.
pub const MOST: usize = 500;

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Syncing {
    pub folders: Vec<FolderState>,
    pub paused: bool,
    /// How many bytes a second all uploads together may send. 0 is no limit.
    pub upload_limit: u64,
    /// The server can't be reached.
    pub offline: bool,
    /// When a file last went up or down, in seconds since 1970.
    pub synced_at: Option<i64>,
    /// The files on their way, the largest first. Not all, if there are many.
    pub transfers: Vec<Transfer>,
    /// In bytes a second. 0 if it's too soon to say.
    pub upload_speed: u64,
    pub download_speed: u64,
    /// Another one when `stuck` or `finished` may have something new.
    pub revision: i64,
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct FolderState {
    pub path: PathBuf,
    pub phase: Phase,
    /// Files that aren't on the server as they are here, with those that wait.
    pub changes: u64,
    /// Files that wait for somebody or for another try, and folders that can't be read.
    pub stuck: u64,
    /// How many of `changes` are in `stuck`.
    pub stuck_changes: u64,
    pub to_download: u64,
    pub to_upload_bytes: u64,
    pub to_download_bytes: u64,
}

#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub enum Phase {
    /// Looking at everything for the first time.
    #[default]
    Looking,
    Watching,
    /// It isn't there, such as on a drive that isn't connected.
    Away,
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Transfer {
    pub folder: PathBuf,
    /// Inside the folder.
    pub path: String,
    pub down: bool,
    pub done: u64,
    pub total: u64,
}

/// A file that waits for somebody or for another try, or a folder that can't be read.
#[derive(Clone, Debug, PartialEq)]
pub struct Stuck {
    pub folder: PathBuf,
    /// Inside the folder.
    pub path: String,
    pub what: What,
    pub reason: Reason,
    /// Where the other edits were made, if it has two.
    pub computers: Vec<String>,
    pub size: u64,
    /// How much of it the server has already.
    pub kept: u64,
    /// When it's tried again, in seconds since 1970.
    pub retry_at: Option<i64>,
    /// The file that has its name, inside the folder. Empty if that isn't known.
    pub other: String,
}

impl Stuck {
    pub fn location(&self) -> PathBuf {
        self.folder.join(&self.path)
    }
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum What {
    Upload,
    Download,
    Folder,
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Reason {
    TwoEdits,
    NameTaken,
    Unreadable,
    TooLarge,
    Failing,
    /// This computer is too full.
    NoRoom,
    Unwritable,
    /// The account is too full.
    StorageFull,
}

/// A new or edited file that isn't on the server yet, and that nothing is wrong with.
#[derive(Clone, Debug, PartialEq)]
pub struct Waiting {
    pub folder: PathBuf,
    /// Inside the folder.
    pub path: String,
    pub size: u64,
    pub added: bool,
}

/// A file that went up or down.
#[derive(Clone, Debug, PartialEq)]
pub struct Finished {
    pub folder: PathBuf,
    /// Inside the folder.
    pub path: String,
    pub size: u64,
    pub down: bool,
    /// In seconds since 1970.
    pub at: i64,
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Version {
    /// 0 if the server doesn't have it yet.
    pub number: i64,
    pub size: u64,
    /// In seconds since 1970.
    pub at: i64,
    pub computer: String,
    pub title: String,
    pub tag: String,
    pub newest: bool,
    /// The newest of another edit, which nobody has settled yet.
    pub other_edit: bool,
    /// What's on this computer.
    pub here: bool,
    pub id: String,
    /// The ids of the version it was made from, and of the edit that it brought in.
    pub parent: String,
    pub merged: String,
}

/// Which of two edits stays.
#[derive(Clone, Debug, PartialEq)]
pub enum Choice {
    Mine,
    /// From this computer, if there are several.
    Theirs(Option<String>),
    Both,
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Settled {
    pub settled: u64,
    /// The files that still have two edits, and why.
    pub left: Vec<(PathBuf, Why)>,
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Why {
    StillSyncing,
    /// There are several other edits.
    Which,
    JustChanged,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Deleted {
    pub folder: PathBuf,
    /// Inside the folder.
    pub path: String,
    pub size: u64,
    /// In seconds since 1970. It can't be brought back after `gone_at`.
    pub at: i64,
    pub gone_at: i64,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Library {
    pub id: String,
    pub name: String,
    /// Where it is on this computer.
    pub folder: Option<PathBuf>,
}

/// Why a library can't sync with a folder. Nothing changed then.
#[derive(Clone, Debug, PartialEq)]
pub enum Problem {
    /// The library isn't in the account any more.
    NotFound,
    CantOpen(PathBuf),
    /// The first is inside or around the second, which syncs. Both are the same if the
    /// folder has another library.
    Overlaps(PathBuf, PathBuf),
    /// The library has this folder on this computer.
    AlreadyHere(PathBuf),
    /// Renao can't make a folder for it, so somebody has to choose one.
    NeedsFolder,
    Other,
}

/// How full the account is, in bytes.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct Storage {
    pub used: u64,
    pub limit: u64,
}

impl Daemon {
    /// Follows how syncing goes until the receiver is dropped. It has nothing while
    /// there's no daemon, or one that's too old to say.
    pub fn watch_sync(&self) -> watch::Receiver<Option<Syncing>> {
        let (news, receiver) = watch::channel(None);
        let connection = self.connection();
        let (client, first_retry) = (connection.sync.clone(), self.first_retry);
        connection.runtime.spawn(async move {
            tokio::select! {
                _ = news.closed() => {}
                _ = follow_sync(client, &news, first_retry) => {}
            }
        });
        receiver
    }

    /// Stops all uploads and downloads on this computer, or lets them go on.
    pub async fn set_paused(&self, paused: bool) -> Result<(), Error> {
        let mut client = self.connection().sync.clone();
        self.finish(async move { client.set_paused(proto::SetPausedRequest { paused }).await }).await.map(drop)
    }

    /// Limits all uploads together, or not with 0.
    pub async fn set_upload_limit(&self, bytes_per_second: u64) -> Result<(), Error> {
        let mut client = self.connection().sync.clone();
        let request = proto::SetUploadLimitRequest { bytes_per_second: bytes_per_second as i64 };
        self.finish(async move { client.set_upload_limit(request).await }).await.map(drop)
    }

    /// What waits, up to `MOST`.
    pub async fn stuck(&self) -> Result<Vec<Stuck>, Error> {
        let mut client = self.connection().sync.clone();
        let call = async move { client.list_changes(proto::ListChangesRequest { stuck: true }).await };
        self.gather(call, |part: proto::ListChangesResponse| {
            let folder = PathBuf::from(part.folder);
            // An older daemon sends everything that changed.
            part.changes.into_iter().filter_map(|change| stuck(&folder, change)).collect()
        })
        .await
    }

    /// What's new or edited here, up to `MOST`.
    pub async fn waiting(&self) -> Result<Vec<Waiting>, Error> {
        let mut client = self.connection().sync.clone();
        let call = async move { client.list_changes(proto::ListChangesRequest { stuck: false }).await };
        self.gather(call, |part: proto::ListChangesResponse| {
            let folder = PathBuf::from(part.folder);
            part.changes.into_iter().filter_map(|change| waiting(&folder, change)).collect()
        })
        .await
    }

    /// What went up or down since then, the newest first.
    pub async fn finished(&self, since: i64) -> Result<Vec<Finished>, Error> {
        let mut client = self.connection().sync.clone();
        let call = async move { client.list_finished(proto::ListFinishedRequest { since }).await };
        let files = self.finish(call).await?.files.into_iter().take(MOST);
        Ok(files
            .map(|file| Finished {
                folder: file.folder.into(),
                path: file.path,
                size: count(file.size),
                down: file.download,
                at: file.at,
            })
            .collect())
    }

    /// Tries a file again soon, or everything in a folder. Without a path, that's everything.
    pub async fn try_now(&self, path: Option<&Path>) -> Result<(), Error> {
        let mut client = self.connection().sync.clone();
        let request = proto::TryNowRequest { path: path.map(written).unwrap_or_default() };
        self.finish(async move { client.try_now(request).await }).await.map(drop)
    }

    /// Gives a file another name. It's `Taken` if there's one with that name.
    pub async fn rename(&self, file: &Path, name: String) -> Result<(), Error> {
        let mut client = self.connection().sync.clone();
        let request = proto::RenameFileRequest { path: written(file), name };
        self.finish(async move { client.rename_file(request).await }).await.map(drop)
    }

    /// Settles a file with two edits, or all of them in a folder.
    pub async fn settle(&self, path: &Path, choice: Choice) -> Result<Settled, Error> {
        let mut client = self.connection().sync.clone();
        let (choice, computer) = match choice {
            Choice::Mine => (proto::SettleChoice::Mine, None),
            Choice::Theirs(computer) => (proto::SettleChoice::Theirs, computer),
            Choice::Both => (proto::SettleChoice::Both, None),
        };
        let computer = computer.unwrap_or_default();
        let request = proto::SettleRequest { path: written(path), choice: choice.into(), computer };
        let call = async move {
            let mut parts = client.settle(request).await?.into_inner();
            let mut all = Settled::default();
            while let Some(part) = parts.message().await? {
                all.settled += count(part.settled);
                all.left.extend(part.unsettled.into_iter().map(|file| {
                    let why = match file.problem() {
                        proto::SettleProblem::Which => Why::Which,
                        proto::SettleProblem::Changed => Why::JustChanged,
                        _ => Why::StillSyncing,
                    };
                    (PathBuf::from(file.path), why)
                }));
            }
            Ok(Response::new(all))
        };
        self.finish(call).await
    }

    /// The versions to choose from if a file has two edits, the one here first.
    pub async fn edits(&self, file: &Path) -> Result<Vec<Version>, Error> {
        let mut client = self.connection().history.clone();
        let request = proto::ListEditsRequest { path: written(file) };
        let response = self.finish(async move { client.list_edits(request).await }).await?;
        Ok(response.versions.into_iter().map(Version::from).collect())
    }

    /// The versions of a file, the newest first, up to `MOST`. The file may be deleted.
    pub async fn versions(&self, file: &Path) -> Result<Vec<Version>, Error> {
        let mut client = self.connection().history.clone();
        let request = proto::ListVersionsRequest { path: written(file) };
        let call = async move { client.list_versions(request).await };
        self.gather(call, |part| part.versions.into_iter().map(Version::from).collect()).await
    }

    /// Gets a version to look at, and returns where it is.
    pub async fn open_version(&self, file: &Path, number: i64) -> Result<PathBuf, Error> {
        let mut client = self.connection().history.clone();
        let request = proto::OpenVersionRequest { path: written(file), version: number };
        let response = self.finish(async move { client.open_version(request).await }).await?;
        Ok(response.file.into())
    }

    /// Gives a version a title, or takes it away if it's empty.
    pub async fn name_version(&self, file: &Path, number: i64, title: String) -> Result<(), Error> {
        let mut client = self.connection().history.clone();
        let request = proto::NameVersionRequest { path: written(file), version: number, title: Some(title), tag: None };
        self.finish(async move { client.name_version(request).await }).await.map(drop)
    }

    /// Makes an old version the newest. 0 is the last one of a deleted file.
    pub async fn restore(&self, file: &Path, number: i64) -> Result<(), Error> {
        let mut client = self.connection().history.clone();
        let request = proto::RestoreRequest { path: written(file), version: number };
        self.finish(async move { client.restore(request).await }).await.map(drop)
    }

    /// The files that can be brought back, up to `MOST`.
    pub async fn deleted(&self) -> Result<Vec<Deleted>, Error> {
        let mut client = self.connection().history.clone();
        let call = async move { client.list_deleted(proto::ListDeletedRequest {}).await };
        self.gather(call, |part: proto::ListDeletedResponse| {
            let folder = PathBuf::from(part.folder);
            let deleted = |file: proto::DeletedFile| Deleted {
                folder: folder.clone(),
                path: file.path,
                size: count(file.size),
                at: file.deleted_at,
                gone_at: file.gone_at,
            };
            part.files.into_iter().map(deleted).collect()
        })
        .await
    }

    /// Every library in the account.
    pub async fn libraries(&self) -> Result<Vec<Library>, Error> {
        let mut client = self.connection().libraries.clone();
        let response = self.finish(async move { client.list_libraries(proto::ListLibrariesRequest {}).await }).await?;
        let library = |library: proto::Library| Library {
            id: library.id,
            name: library.name,
            folder: Some(library.folder).filter(|path| !path.is_empty()).map(PathBuf::from),
        };
        Ok(response.libraries.into_iter().map(library).collect())
    }

    /// Syncs a folder with a library, and returns it. Without one, it's made. With `instead`,
    /// the library's folder isn't where it was, and this is where it is now.
    pub async fn connect_library(
        &self,
        id: &str,
        folder: Option<&Path>,
        instead: bool,
    ) -> Result<Result<PathBuf, Problem>, Error> {
        let mut client = self.connection().libraries.clone();
        let folder = folder.map(written).unwrap_or_default();
        let request = proto::ConnectLibraryRequest { library_id: id.into(), folder, instead };
        let response = self.finish(async move { client.connect_library(request).await }).await?;
        let (problem, folder, other) = (response.problem, response.folder.into(), response.other_folder.into());
        Ok(match proto::ConnectProblem::try_from(problem) {
            Ok(proto::ConnectProblem::Unspecified) => Ok(folder),
            Ok(proto::ConnectProblem::NotFound) => Err(Problem::NotFound),
            Ok(proto::ConnectProblem::CantOpen) => Err(Problem::CantOpen(folder)),
            Ok(proto::ConnectProblem::Overlaps) => Err(Problem::Overlaps(folder, other)),
            Ok(proto::ConnectProblem::AlreadyHere) => Err(Problem::AlreadyHere(other)),
            Ok(proto::ConnectProblem::NeedsFolder) => Err(Problem::NeedsFolder),
            Err(_) => Err(Problem::Other),
        })
    }

    /// How full the account is.
    pub async fn storage(&self) -> Result<Storage, Error> {
        let mut client = self.connection().libraries.clone();
        let response = self.finish(async move { client.get_storage(proto::GetStorageRequest {}).await }).await?;
        Ok(Storage { used: count(response.used_bytes), limit: count(response.limit_bytes) })
    }

    /// Reads a list that comes in parts, up to `MOST`.
    async fn gather<P: Send + 'static, T: Send + 'static>(
        &self,
        call: impl Future<Output = Result<Response<Streaming<P>>, Status>> + Send + 'static,
        read: impl Fn(P) -> Vec<T> + Send + 'static,
    ) -> Result<Vec<T>, Error> {
        self.gather_up_to(MOST, call, read).await
    }

    pub(super) async fn gather_up_to<P: Send + 'static, T: Send + 'static>(
        &self,
        most: usize,
        call: impl Future<Output = Result<Response<Streaming<P>>, Status>> + Send + 'static,
        read: impl Fn(P) -> Vec<T> + Send + 'static,
    ) -> Result<Vec<T>, Error> {
        let all = async move {
            let mut parts = call.await?.into_inner();
            let mut all = Vec::new();
            while all.len() < most
                && let Some(part) = parts.message().await?
            {
                all.extend(read(part));
            }
            all.truncate(most);
            Ok(Response::new(all))
        };
        self.finish(all).await
    }
}

async fn follow_sync(
    mut client: SyncServiceClient<Channel>,
    news: &watch::Sender<Option<Syncing>>,
    first_retry: Duration,
) {
    let mut wait = first_retry;
    loop {
        match client.watch_sync(proto::WatchSyncRequest {}).await {
            Ok(response) => {
                let mut messages = response.into_inner();
                while let Ok(Some(message)) = messages.message().await {
                    tell(news, message.into());
                    wait = first_retry;
                }
            }
            // It won't learn to.
            Err(status) if status.code() == Code::Unimplemented => wait = MAX_RETRY,
            Err(_) => {}
        }
        // Nobody knows how it goes now.
        news.send_if_modified(|last| last.take().is_some());
        tokio::time::sleep(wait).await;
        wait = MAX_RETRY.min(wait * 2);
    }
}

pub(super) fn written(path: &Path) -> String {
    path.to_string_lossy().into_owned()
}

/// Sizes and counts are never below 0.
pub(super) fn count(n: i64) -> u64 {
    n.try_into().unwrap_or(0)
}

pub(super) fn time(at: i64) -> Option<i64> {
    Some(at).filter(|at| *at != 0)
}

fn waiting(folder: &Path, change: proto::FileChange) -> Option<Waiting> {
    let added = match change.kind() {
        proto::ChangeKind::Added => true,
        proto::ChangeKind::Edited => false,
        _ => return None,
    };
    let fine = change.waiting == proto::WaitReason::Unspecified as i32;
    fine.then(|| Waiting { folder: folder.into(), path: change.path, size: count(change.size), added })
}

/// Nothing if it doesn't wait.
pub(super) fn reason(waiting: i32) -> Option<Reason> {
    use proto::WaitReason;
    Some(match WaitReason::try_from(waiting) {
        Ok(WaitReason::Unspecified) => return None,
        Ok(WaitReason::Outdated) => Reason::TwoEdits,
        Ok(WaitReason::NameTaken) => Reason::NameTaken,
        Ok(WaitReason::Unreadable) => Reason::Unreadable,
        Ok(WaitReason::TooLarge) => Reason::TooLarge,
        Ok(WaitReason::NoRoom) => Reason::NoRoom,
        Ok(WaitReason::Unwritable) => Reason::Unwritable,
        Ok(WaitReason::StorageFull) => Reason::StorageFull,
        // Or something that only a newer daemon knows.
        Ok(WaitReason::Failing) | Err(_) => Reason::Failing,
    })
}

fn stuck(folder: &Path, change: proto::FileChange) -> Option<Stuck> {
    use proto::ChangeKind;
    let reason = reason(change.waiting)?;
    let what = match change.kind() {
        ChangeKind::Download => What::Download,
        ChangeKind::Folder => What::Folder,
        _ => What::Upload,
    };
    Some(Stuck {
        folder: folder.into(),
        path: change.path,
        what,
        reason,
        computers: change.computers,
        size: count(change.size),
        kept: count(change.kept),
        retry_at: time(change.retry_at),
        other: change.other,
    })
}

impl From<proto::WatchSyncResponse> for Syncing {
    fn from(all: proto::WatchSyncResponse) -> Self {
        let transfer = |t: proto::Transfer| Transfer {
            folder: t.folder.into(),
            path: t.path,
            down: t.download,
            done: count(t.done),
            total: count(t.total),
        };
        Self {
            folders: all.folders.into_iter().map(FolderState::from).collect(),
            paused: all.paused,
            upload_limit: count(all.upload_limit),
            offline: all.offline,
            synced_at: time(all.synced_at),
            transfers: all.transfers.into_iter().map(transfer).collect(),
            upload_speed: count(all.upload_speed),
            download_speed: count(all.download_speed),
            revision: all.revision,
        }
    }
}

impl From<proto::FolderSync> for FolderState {
    fn from(folder: proto::FolderSync) -> Self {
        let phase = match folder.phase() {
            proto::FolderPhase::Watching => Phase::Watching,
            proto::FolderPhase::Away => Phase::Away,
            _ => Phase::Looking,
        };
        let stuck_changes = count(folder.outdated) + count(folder.name_taken) + count(folder.failing);
        Self {
            path: folder.path.into(),
            phase,
            changes: count(folder.changes),
            stuck: stuck_changes + count(folder.not_downloaded) + count(folder.unreadable),
            stuck_changes,
            to_download: count(folder.to_download),
            to_upload_bytes: count(folder.to_upload_bytes),
            to_download_bytes: count(folder.to_download_bytes),
        }
    }
}

impl From<proto::FileVersion> for Version {
    fn from(version: proto::FileVersion) -> Self {
        Self {
            number: version.number,
            size: count(version.size),
            at: version.created_at,
            computer: version.computer,
            title: version.title,
            tag: version.tag,
            newest: version.newest,
            other_edit: version.other_edit,
            here: version.here,
            id: version.id,
            parent: version.parent_id,
            merged: version.merged_id,
        }
    }
}

#[cfg(all(test, unix))]
pub mod tests {
    use std::collections::HashMap;

    use tokio::sync::mpsc;
    use tokio_stream::{iter, wrappers::ReceiverStream};
    use tonic::Request;

    use super::{
        super::tests::{Fake, Folder, serve_old},
        proto::{
            history_service_server::HistoryService, library_service_server::LibraryService,
            sync_service_server::SyncService, *,
        },
        Choice, Daemon, Error, MOST, Path, PathBuf, Phase, Problem, Reason, Settled, Storage, What, Why, watch,
    };

    type Parts<T> = tokio_stream::Iter<std::vec::IntoIter<Result<T, Status>>>;
    type Status = tonic::Status;
    type Answer<T> = Result<tonic::Response<T>, Status>;

    /// What the daemon says about syncing. Tests can change all of it.
    #[derive(Default)]
    pub struct Account {
        how: WatchSyncResponse,
        watchers: Vec<mpsc::Sender<Result<WatchSyncResponse, Status>>>,
        stuck: Vec<super::Stuck>,
        /// What only isn't uploaded yet.
        pub waiting: Vec<super::Waiting>,
        finished: Vec<super::Finished>,
        versions: HashMap<PathBuf, Vec<super::Version>>,
        deleted: Vec<super::Deleted>,
        pub libraries: Vec<super::Library>,
        /// Every list of folders that was set.
        pub lists: Vec<Vec<String>>,
        pub storage: Option<Storage>,
        /// Why a library can't be connected.
        pub problem: Option<ConnectLibraryResponse>,
        /// The one library that it's about, if it isn't about all.
        pub only_for: Option<&'static str>,
        /// Why nothing can be done for now.
        pub refuses: Option<tonic::Code>,
        /// The server goes away as soon as a library should be connected.
        pub leaves: bool,
        /// Every call that changes something, in words.
        pub asked: Vec<String>,
    }

    impl Account {
        pub fn stuck(&mut self, stuck: Vec<super::Stuck>) {
            self.stuck = stuck;
            self.how.revision += 1;
            self.tell();
        }

        pub fn finished(&mut self, finished: Vec<super::Finished>) {
            self.finished = finished;
            self.how.revision += 1;
            self.tell();
        }

        pub fn versions(&mut self, file: &str, versions: Vec<super::Version>) {
            self.versions.insert(file.into(), versions);
        }

        pub fn deleted(&mut self, deleted: Vec<super::Deleted>) {
            self.deleted = deleted;
        }

        /// Adds a folder that syncs, or one that isn't there.
        pub fn syncs(&mut self, path: &Path, away: bool) {
            let phase = if away { FolderPhase::Away } else { FolderPhase::Watching };
            let folder = FolderSync { path: text(path), phase: phase.into(), ..FolderSync::default() };
            self.now(|how| how.folders.push(folder));
        }

        /// Changes how it goes, and tells whoever watches.
        pub fn now(&mut self, change: impl FnOnce(&mut WatchSyncResponse)) {
            change(&mut self.how);
            self.tell();
        }

        fn tell(&mut self) {
            let how = self.how.clone();
            self.watchers.retain(|watcher| !watcher.is_closed() && watcher.try_send(Ok(how.clone())).is_ok());
        }

        fn ask(&mut self, what: String) -> Result<(), Status> {
            self.asked.push(what);
            self.refuses.map_or(Ok(()), |code| Err(Status::new(code, "no")))
        }
    }

    /// A file on its way, by how many percent of it there are.
    pub fn transfer(folder: &str, path: &str, download: bool, percent: i64) -> Transfer {
        Transfer { folder: folder.into(), path: path.into(), download, done: percent, total: 100 }
    }

    pub fn cant_open(path: &str) -> ConnectLibraryResponse {
        ConnectLibraryResponse { problem: ConnectProblem::CantOpen.into(), folder: path.into(), ..Default::default() }
    }

    pub fn needs_folder() -> ConnectLibraryResponse {
        ConnectLibraryResponse { problem: ConnectProblem::NeedsFolder.into(), ..Default::default() }
    }

    impl Fake {
        fn ask(&self, what: impl Into<String>) -> Result<(), Status> {
            self.account.lock().unwrap().ask(what.into())
        }
    }

    fn done<T>(answer: T) -> Answer<T> {
        Ok(tonic::Response::new(answer))
    }

    fn parts<T>(parts: impl IntoIterator<Item = T>) -> Answer<Parts<T>> {
        done(iter(parts.into_iter().map(Ok).collect::<Vec<_>>()))
    }

    fn text(path: &Path) -> String {
        super::written(path)
    }

    #[tonic::async_trait]
    impl SyncService for Fake {
        type WatchSyncStream = ReceiverStream<Result<WatchSyncResponse, Status>>;
        type ListChangesStream = Parts<ListChangesResponse>;
        type SettleStream = Parts<SettleResponse>;

        async fn watch_sync(&self, _: Request<WatchSyncRequest>) -> Answer<Self::WatchSyncStream> {
            let (sender, receiver) = mpsc::channel(100);
            let mut account = self.account.lock().unwrap();
            sender.try_send(Ok(account.how.clone())).unwrap();
            account.watchers.push(sender);
            done(ReceiverStream::new(receiver))
        }

        async fn list_changes(&self, request: Request<ListChangesRequest>) -> Answer<Self::ListChangesStream> {
            if !request.into_inner().stuck {
                let change = |one: &super::Waiting| {
                    let kind = if one.added { ChangeKind::Added } else { ChangeKind::Edited };
                    let change = FileChange { path: one.path.clone(), kind: kind.into(), size: one.size as i64, ..FileChange::default() };
                    // These aren't what waits.
                    let gone = FileChange { kind: ChangeKind::Deleted.into(), ..change.clone() };
                    let fails = FileChange { waiting: WaitReason::Failing.into(), ..change.clone() };
                    ListChangesResponse { folder: text(&one.folder), changes: vec![gone, change, fails] }
                };
                return parts(self.account.lock().unwrap().waiting.iter().map(change).collect::<Vec<_>>());
            }
            let change = |one: &super::Stuck| {
                let waiting = match one.reason {
                    Reason::TwoEdits => WaitReason::Outdated,
                    Reason::NameTaken => WaitReason::NameTaken,
                    Reason::Unreadable => WaitReason::Unreadable,
                    Reason::TooLarge => WaitReason::TooLarge,
                    Reason::Failing => WaitReason::Failing,
                    Reason::NoRoom => WaitReason::NoRoom,
                    Reason::Unwritable => WaitReason::Unwritable,
                    Reason::StorageFull => WaitReason::StorageFull,
                };
                let kind = match one.what {
                    What::Upload => ChangeKind::Edited,
                    What::Download => ChangeKind::Download,
                    What::Folder => ChangeKind::Folder,
                };
                let change = FileChange {
                    path: one.path.clone(),
                    kind: kind.into(),
                    waiting: waiting.into(),
                    computers: one.computers.clone(),
                    size: one.size as i64,
                    kept: one.kept as i64,
                    retry_at: one.retry_at.unwrap_or_default(),
                    other: one.other.clone(),
                    ..FileChange::default()
                };
                ListChangesResponse { folder: text(&one.folder), changes: vec![change] }
            };
            parts(self.account.lock().unwrap().stuck.iter().map(change))
        }

        async fn list_finished(&self, request: Request<ListFinishedRequest>) -> Answer<ListFinishedResponse> {
            let since = request.into_inner().since;
            let file = |file: &super::Finished| FinishedFile {
                folder: text(&file.folder),
                path: file.path.clone(),
                size: file.size as i64,
                download: file.down,
                at: file.at,
            };
            let account = self.account.lock().unwrap();
            done(ListFinishedResponse { files: account.finished.iter().filter(|f| f.at >= since).map(file).collect() })
        }

        async fn settle(&self, request: Request<SettleRequest>) -> Answer<Self::SettleStream> {
            let request = request.into_inner();
            let choice = request.choice().as_str_name().replace("SETTLE_CHOICE_", "").to_lowercase();
            self.ask(format!("settle {} {choice} {}", request.path, request.computer).trim())?;
            let mut account = self.account.lock().unwrap();
            let left = account.stuck.len();
            account.stuck.retain(|one| text(&one.location()) != request.path);
            let settled = (left - account.stuck.len()) as i64;
            account.how.revision += 1;
            account.tell();
            let unsettled = Unsettled { path: request.path, problem: SettleProblem::Syncing.into(), computers: Vec::new() };
            let unsettled = if settled == 0 { vec![unsettled] } else { Vec::new() };
            parts([SettleResponse { settled, unsettled: Vec::new() }, SettleResponse { settled: 0, unsettled }])
        }

        async fn try_now(&self, request: Request<TryNowRequest>) -> Answer<TryNowResponse> {
            self.ask(format!("try {}", request.into_inner().path))?;
            done(TryNowResponse {})
        }

        async fn rename_file(&self, request: Request<RenameFileRequest>) -> Answer<RenameFileResponse> {
            let request = request.into_inner();
            self.ask(format!("rename {} to {}", request.path, request.name))?;
            done(RenameFileResponse {})
        }

        async fn set_paused(&self, request: Request<SetPausedRequest>) -> Answer<SetPausedResponse> {
            let paused = request.into_inner().paused;
            self.ask(if paused { "pause" } else { "resume" })?;
            self.account.lock().unwrap().now(|how| how.paused = paused);
            done(SetPausedResponse {})
        }

        async fn set_upload_limit(&self, request: Request<SetUploadLimitRequest>) -> Answer<SetUploadLimitResponse> {
            let limit = request.into_inner().bytes_per_second;
            self.ask(format!("limit {limit}"))?;
            self.account.lock().unwrap().now(|how| how.upload_limit = limit);
            done(SetUploadLimitResponse {})
        }
    }

    fn version(version: &super::Version) -> FileVersion {
        FileVersion {
            number: version.number,
            size: version.size as i64,
            created_at: version.at,
            computer: version.computer.clone(),
            title: version.title.clone(),
            tag: version.tag.clone(),
            newest: version.newest,
            other_edit: version.other_edit,
            here: version.here,
            id: version.id.clone(),
            parent_id: version.parent.clone(),
            merged_id: version.merged.clone(),
        }
    }

    impl Fake {
        fn versions_of(&self, path: &str) -> Result<Vec<FileVersion>, Status> {
            let account = self.account.lock().unwrap();
            let versions = account.versions.get(Path::new(path)).ok_or(Status::not_found("no such file"))?;
            Ok(versions.iter().map(version).collect())
        }
    }

    #[tonic::async_trait]
    impl HistoryService for Fake {
        type ListVersionsStream = Parts<ListVersionsResponse>;
        type ListDeletedStream = Parts<ListDeletedResponse>;

        async fn list_versions(&self, request: Request<ListVersionsRequest>) -> Answer<Self::ListVersionsStream> {
            let versions = self.versions_of(&request.into_inner().path)?;
            parts(versions.chunks(2).map(|some| ListVersionsResponse { versions: some.into() }).collect::<Vec<_>>())
        }

        async fn list_deleted(&self, _: Request<ListDeletedRequest>) -> Answer<Self::ListDeletedStream> {
            let file = |file: &super::Deleted| ListDeletedResponse {
                folder: text(&file.folder),
                files: vec![DeletedFile {
                    path: file.path.clone(),
                    size: file.size as i64,
                    deleted_at: file.at,
                    gone_at: file.gone_at,
                }],
            };
            parts(self.account.lock().unwrap().deleted.iter().map(file))
        }

        async fn restore(&self, request: Request<RestoreRequest>) -> Answer<RestoreResponse> {
            let request = request.into_inner();
            self.ask(format!("restore {} {}", request.path, request.version))?;
            let mut account = self.account.lock().unwrap();
            account.deleted.retain(|one| text(&one.folder.join(&one.path)) != request.path);
            account.how.revision += 1;
            account.tell();
            done(RestoreResponse { version: 9 })
        }

        async fn list_edits(&self, request: Request<ListEditsRequest>) -> Answer<ListEditsResponse> {
            let versions = self.versions_of(&request.into_inner().path)?;
            done(ListEditsResponse { versions: versions.into_iter().filter(|v| v.here || v.other_edit || v.newest).collect() })
        }

        async fn open_version(&self, request: Request<OpenVersionRequest>) -> Answer<OpenVersionResponse> {
            let request = request.into_inner();
            self.ask(format!("open {} {}", request.path, request.version))?;
            done(OpenVersionResponse { file: format!("/opened/{}", request.version) })
        }

        async fn name_version(&self, request: Request<NameVersionRequest>) -> Answer<NameVersionResponse> {
            let request = request.into_inner();
            assert_eq!(request.tag, None, "the app doesn't change tags");
            let title = request.title.unwrap();
            self.ask(format!("name {} {} {title}", request.path, request.version))?;
            let mut account = self.account.lock().unwrap();
            let versions = account.versions.get_mut(Path::new(&request.path)).into_iter().flatten();
            versions.filter(|v| v.number == request.version).for_each(|v| v.title = title.clone());
            done(NameVersionResponse {})
        }
    }

    #[tonic::async_trait]
    impl LibraryService for Fake {
        async fn list_libraries(&self, _: Request<ListLibrariesRequest>) -> Answer<ListLibrariesResponse> {
            let account = self.account.lock().unwrap();
            if let Some(code) = account.refuses {
                return Err(Status::new(code, "no"));
            }
            let library = |library: &super::Library| Library {
                id: library.id.clone(),
                name: library.name.clone(),
                folder: library.folder.as_deref().map(text).unwrap_or_default(),
            };
            done(ListLibrariesResponse { libraries: account.libraries.iter().map(library).collect() })
        }

        async fn connect_library(&self, request: Request<ConnectLibraryRequest>) -> Answer<ConnectLibraryResponse> {
            let request = request.into_inner();
            let instead = if request.instead { " instead" } else { "" };
            {
                let mut account = self.account.lock().unwrap();
                if account.leaves {
                    account.refuses = Some(tonic::Code::FailedPrecondition);
                }
            }
            self.ask(format!("connect {} {}{instead}", request.library_id, request.folder).trim())?;
            let (folder, was) = {
                let mut account = self.account.lock().unwrap();
                // It may be about one folder only.
                let meant = |problem: &ConnectLibraryResponse| {
                    (problem.folder.is_empty() || request.folder.is_empty() || problem.folder == request.folder)
                        && account.only_for.is_none_or(|id| id == request.library_id)
                };
                if let Some(problem) = account.problem.as_ref().filter(|problem| meant(problem)) {
                    return done(problem.clone());
                }
                let Some(library) = account.libraries.iter_mut().find(|library| library.id == request.library_id) else {
                    return done(ConnectLibraryResponse { problem: ConnectProblem::NotFound.into(), ..Default::default() });
                };
                let made = format!("/Users/ada/Renao/{}", library.name);
                let folder = if request.folder.is_empty() { made } else { request.folder };
                if let Some(other) = library.folder.as_deref().map(text).filter(|other| !request.instead && *other != folder) {
                    return done(ConnectLibraryResponse { problem: ConnectProblem::AlreadyHere.into(), folder: other, ..Default::default() });
                }
                let was = library.folder.replace(folder.clone().into()).map(|was| text(&was));
                (folder, was)
            };
            let mut folders = self.user.lock().unwrap().folders.clone().unwrap_or_default();
            folders.retain(|path| Some(path) != was.as_ref());
            folders.push(folder.clone());
            self.sync_only(folders).await;
            done(ConnectLibraryResponse { folder, ..Default::default() })
        }

        async fn get_storage(&self, _: Request<GetStorageRequest>) -> Answer<GetStorageResponse> {
            let storage = self.account.lock().unwrap().storage.ok_or(Status::failed_precondition("no server"))?;
            done(GetStorageResponse { used_bytes: storage.used as i64, limit_bytes: storage.limit as i64 })
        }
    }

    /// Waits until the news are like that.
    fn expect(news: &mut watch::Receiver<Option<super::Syncing>>, what: &str, ok: impl Fn(Option<&super::Syncing>) -> bool) {
        let runtime = tokio::runtime::Runtime::new().unwrap();
        let arrives = news.wait_for(|news| ok(news.as_ref()));
        runtime
            .block_on(async { tokio::time::timeout(std::time::Duration::from_secs(5), arrives).await.map(|s| s.is_ok()) })
            .unwrap_or_else(|_| panic!("never heard that {what}"));
    }

    fn start() -> (Folder, Fake, tokio::runtime::Runtime, Daemon) {
        let (folder, fake) = (Folder::new(), Fake::default());
        let (server, daemon) = (fake.serve(&folder.socket()), folder.daemon());
        (folder, fake, server, daemon)
    }

    #[test]
    fn says_how_it_goes() {
        let (_folder, fake, _server, daemon) = start();
        fake.account.lock().unwrap().now(|how| {
            *how = WatchSyncResponse {
                folders: vec![
                    FolderSync {
                        path: "/a".into(),
                        phase: FolderPhase::Watching.into(),
                        changes: 9,
                        skipped: 100,
                        unreadable: 1,
                        outdated: 1,
                        name_taken: 2,
                        failing: 3,
                        to_download: 7,
                        to_download_bytes: 70,
                        not_downloaded: 4,
                        to_upload_bytes: 30,
                    },
                    FolderSync { path: "/b".into(), phase: FolderPhase::Away.into(), ..Default::default() },
                    FolderSync { path: "/c".into(), phase: 99, ..Default::default() },
                ],
                upload_limit: 5_000_000,
                synced_at: 1_798_000_000,
                transfers: vec![Transfer { folder: "/a".into(), path: "x/y".into(), download: true, done: 2, total: 5 }],
                download_speed: 12,
                ..Default::default()
            }
        });
        let mut news = daemon.watch_sync();
        expect(&mut news, "it goes", |news| news.is_some());
        let got = news.borrow().clone().unwrap();
        let folder = |path: &str, phase| super::FolderState { path: path.into(), phase, ..Default::default() };
        let busy = super::FolderState {
            changes: 9,
            stuck: 11,
            stuck_changes: 6,
            to_download: 7,
            to_upload_bytes: 30,
            to_download_bytes: 70,
            ..folder("/a", Phase::Watching)
        };
        let want = super::Syncing {
            folders: vec![busy, folder("/b", Phase::Away), folder("/c", Phase::Looking)],
            upload_limit: 5_000_000,
            synced_at: Some(1_798_000_000),
            transfers: vec![super::Transfer { folder: "/a".into(), path: "x/y".into(), down: true, done: 2, total: 5 }],
            download_speed: 12,
            ..Default::default()
        };
        assert_eq!(got, want);

        assert_eq!(gpui::block_on(daemon.set_paused(true)), Ok(()));
        expect(&mut news, "it's paused", |news| news.is_some_and(|news| news.paused));
        assert_eq!(gpui::block_on(daemon.set_upload_limit(0)), Ok(()));
        expect(&mut news, "there's no limit", |news| news.is_some_and(|news| news.upload_limit == 0));
        assert_eq!(fake.account.lock().unwrap().asked, ["pause", "limit 0"]);
    }

    /// Nobody knows how it goes without a daemon. An older one doesn't say, and that isn't "nothing to do".
    #[test]
    fn says_nothing_without_a_daemon_that_knows() {
        let (folder, fake, server, daemon) = start();
        let mut news = daemon.watch_sync();
        expect(&mut news, "it goes", |news| news.is_some());
        drop(server);
        expect(&mut news, "it's gone", |news| news.is_none());
        let server = fake.serve(&folder.socket());
        expect(&mut news, "it's back", |news| news.is_some());
        drop((news, server));

        let old = Folder::new();
        let _server = serve_old(&old.socket());
        let daemon = old.daemon();
        let news = daemon.watch_sync();
        assert_eq!(gpui::block_on(daemon.stuck()), Err(Error::Failed));
        assert_eq!(gpui::block_on(daemon.libraries()), Err(Error::Failed));
        std::thread::sleep(std::time::Duration::from_millis(100));
        assert_eq!(*news.borrow(), None);
    }

    fn one(path: &str, reason: Reason) -> super::Stuck {
        super::Stuck {
            folder: "/a".into(),
            path: path.into(),
            what: What::Upload,
            reason,
            computers: Vec::new(),
            size: 10,
            kept: 0,
            retry_at: None,
            other: String::new(),
        }
    }

    #[test]
    fn lists_what_waits_and_what_finished() {
        let (_folder, fake, _server, daemon) = start();
        let stuck = vec![
            super::Stuck { computers: vec!["iMac".into()], ..one("two", Reason::TwoEdits) },
            super::Stuck { other: "Photo.jpg".into(), ..one("photo.jpg", Reason::NameTaken) },
            super::Stuck { kept: 4, retry_at: Some(77), ..one("full", Reason::StorageFull) },
            super::Stuck { what: What::Download, ..one("down", Reason::NoRoom) },
            super::Stuck { what: What::Folder, ..one("closed", Reason::Unreadable) },
            one("large", Reason::TooLarge),
            one("failing", Reason::Failing),
            one("fixed", Reason::Unwritable),
        ];
        let finished = |at| super::Finished { folder: "/a".into(), path: "x".into(), size: 3, down: true, at };
        {
            let mut account = fake.account.lock().unwrap();
            account.stuck(stuck.clone());
            account.finished(vec![finished(30), finished(10)]);
        }
        assert_eq!(gpui::block_on(daemon.stuck()), Ok(stuck));
        let waiting = [true, false].map(|added| super::Waiting { folder: "/a".into(), path: "x/new".into(), size: 7, added });
        fake.account.lock().unwrap().waiting = waiting.to_vec();
        assert_eq!(gpui::block_on(daemon.waiting()), Ok(waiting.to_vec()));
        assert_eq!(gpui::block_on(daemon.finished(20)), Ok(vec![finished(30)]));

        // An older daemon lists everything that changed.
        assert_eq!(super::stuck(Path::new("/a"), FileChange { path: "x".into(), ..Default::default() }), None);
        let newer = super::stuck(Path::new("/a"), FileChange { waiting: 99, kind: 99, ..Default::default() }).unwrap();
        assert_eq!((newer.reason, newer.what), (Reason::Failing, What::Upload));

        fake.account.lock().unwrap().stuck(vec![one("x", Reason::Failing); MOST + 1]);
        assert_eq!(gpui::block_on(daemon.stuck()).unwrap().len(), MOST);
    }

    #[test]
    fn does_something_about_it() {
        let (_folder, fake, _server, daemon) = start();
        fake.account.lock().unwrap().stuck(vec![one("two", Reason::TwoEdits)]);
        let file = Path::new("/a/two");
        assert_eq!(gpui::block_on(daemon.try_now(Some(file))), Ok(()));
        assert_eq!(gpui::block_on(daemon.try_now(None)), Ok(()));
        assert_eq!(gpui::block_on(daemon.rename(file, "three".into())), Ok(()));
        let settled = gpui::block_on(daemon.settle(file, Choice::Theirs(Some("iMac".into()))));
        assert_eq!(settled, Ok(Settled { settled: 1, left: Vec::new() }));
        let settled = gpui::block_on(daemon.settle(file, Choice::Both));
        assert_eq!(settled, Ok(Settled { settled: 0, left: vec![(file.into(), Why::StillSyncing)] }));
        assert_eq!(
            fake.account.lock().unwrap().asked,
            ["try /a/two", "try ", "rename /a/two to three", "settle /a/two theirs iMac", "settle /a/two both"]
        );
        for (code, error) in [
            (tonic::Code::AlreadyExists, Error::Taken),
            (tonic::Code::InvalidArgument, Error::BadName),
            (tonic::Code::FailedPrecondition, Error::NotNow),
            (tonic::Code::NotFound, Error::NotFound),
            (tonic::Code::ResourceExhausted, Error::NoRoom),
            (tonic::Code::Unauthenticated, Error::SignedOut),
            (tonic::Code::Internal, Error::Failed),
        ] {
            fake.account.lock().unwrap().refuses = Some(code);
            assert_eq!(gpui::block_on(daemon.rename(file, "three".into())), Err(error));
        }
    }

    #[test]
    fn knows_what_files_were() {
        let (_folder, fake, _server, daemon) = start();
        let version = |number, here, other_edit| super::Version {
            number,
            size: 5,
            at: 100 + number,
            computer: "iMac".into(),
            title: "Sent".into(),
            tag: "v".into(),
            here,
            other_edit,
            id: format!("id {number}"),
            parent: format!("id {}", number - 1),
            ..Default::default()
        };
        let versions = vec![version(3, false, true), version(2, true, false), version(1, false, false)];
        let gone = super::Deleted { folder: "/a".into(), path: "old".into(), size: 1, at: 2, gone_at: 3 };
        {
            let mut account = fake.account.lock().unwrap();
            account.versions("/a/x", versions.clone());
            account.deleted(vec![gone.clone()]);
        }
        let file = Path::new("/a/x");
        assert_eq!(gpui::block_on(daemon.versions(file)), Ok(versions.clone()));
        assert_eq!(gpui::block_on(daemon.versions(Path::new("/a/y"))), Err(Error::NotFound));
        assert_eq!(gpui::block_on(daemon.edits(file)), Ok(versions[..2].to_vec()));
        assert_eq!(gpui::block_on(daemon.open_version(file, 3)), Ok("/opened/3".into()));
        assert_eq!(gpui::block_on(daemon.name_version(file, 1, "First".into())), Ok(()));
        assert_eq!(gpui::block_on(daemon.versions(file)).unwrap()[2].title, "First");
        assert_eq!(gpui::block_on(daemon.restore(file, 1)), Ok(()));
        assert_eq!(gpui::block_on(daemon.deleted()), Ok(vec![gone]));
        assert_eq!(fake.account.lock().unwrap().asked, ["open /a/x 3", "name /a/x 1 First", "restore /a/x 1"]);
    }

    #[test]
    fn connects_libraries() {
        let (_folder, fake, _server, daemon) = start();
        assert_eq!(gpui::block_on(daemon.storage()), Err(Error::NotNow));
        let library = |id: &str, folder: Option<&str>| super::Library {
            id: id.into(),
            name: format!("Library {id}"),
            folder: folder.map(PathBuf::from),
        };
        let storage = Storage { used: 60, limit: 100 };
        {
            let mut account = fake.account.lock().unwrap();
            account.libraries = vec![library("1", Some("/a")), library("2", None)];
            account.storage = Some(storage);
        }
        assert_eq!(gpui::block_on(daemon.storage()), Ok(storage));
        assert_eq!(gpui::block_on(daemon.connect_library("2", None, false)), Ok(Ok("/Users/ada/Renao/Library 2".into())));
        let moved = Path::new("/new");
        assert_eq!(gpui::block_on(daemon.connect_library("1", Some(moved), true)), Ok(Ok(moved.into())));
        let want = vec![library("1", Some("/new")), library("2", Some("/Users/ada/Renao/Library 2"))];
        assert_eq!(gpui::block_on(daemon.libraries()), Ok(want));
        assert_eq!(fake.account.lock().unwrap().asked, ["connect 2", "connect 1 /new instead"]);

        for (problem, want) in [
            (ConnectProblem::NotFound as i32, Problem::NotFound),
            (ConnectProblem::CantOpen as i32, Problem::CantOpen("/x".into())),
            (ConnectProblem::Overlaps as i32, Problem::Overlaps("/x".into(), "/y".into())),
            (ConnectProblem::AlreadyHere as i32, Problem::AlreadyHere("/y".into())),
            (ConnectProblem::NeedsFolder as i32, Problem::NeedsFolder),
            (99, Problem::Other),
        ] {
            fake.account.lock().unwrap().problem =
                Some(ConnectLibraryResponse { folder: "/x".into(), problem, other_folder: "/y".into() });
            assert_eq!(gpui::block_on(daemon.connect_library("1", None, false)), Ok(Err(want)));
        }
    }
}
