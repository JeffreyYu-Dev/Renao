//! The app's only way to the daemon, which syncs and keeps the user signed in.
//! Screens use the types here, never the generated ones.

use std::{
    env,
    path::{Path, PathBuf},
    sync::OnceLock,
    time::Duration,
};

use tokio::{
    runtime::{Builder, Runtime},
    sync::watch,
};
use tonic::{
    Code, Response, Status,
    transport::{Channel, Endpoint},
};

use proto::{
    file_service_client::FileServiceClient, folder_service_client::FolderServiceClient, history_service_client::HistoryServiceClient,
    library_service_client::LibraryServiceClient, session_service_client::SessionServiceClient,
    sync_service_client::SyncServiceClient,
};

pub mod files;
pub mod sync;

mod proto {
    tonic::include_proto!("renao.daemon.v1");
}

/// Waits before looking for the daemon again. Each is twice as long as the last.
const FIRST_RETRY: Duration = Duration::from_secs(1);
const MAX_RETRY: Duration = Duration::from_secs(5);

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Provider {
    GitHub,
    Google,
}

#[derive(Clone, Debug, PartialEq)]
pub struct User {
    pub id: String,
    pub name: String,
    pub email: String,
    /// Names their picture, and changes whenever it does. Empty without one.
    pub picture: String,
    /// They chose or removed the picture themselves.
    pub own_picture: bool,
}

#[derive(Clone, Debug, PartialEq)]
pub enum State {
    /// There's no daemon to ask.
    NotRunning,
    SignedOut,
    /// Waiting for the user in the browser.
    SigningIn,
    SignedIn(User),
    /// The server or the keychain can't be reached. Has whoever was signed in
    /// before, if that's known.
    Unavailable(Option<User>),
}

/// Why a sign-in didn't finish.
#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Failure {
    Cancelled,
    EmailNotVerified,
    TimedOut,
    Other,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Session {
    pub state: State,
    /// How the last sign-in went, until the next one or signing out.
    pub failure: Option<Failure>,
}

/// What syncs on this computer, for whoever is signed in.
#[derive(Clone, Debug, PartialEq)]
pub struct Folders {
    pub paths: Vec<PathBuf>,
    /// They have chosen, even if it was nothing.
    pub chosen: bool,
    /// The id of whose folders these are, or empty for nobody. An older daemon
    /// doesn't say.
    pub user: Option<String>,
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Error {
    NotRunning,
    SignedOut,
    /// It can't be done for now. For what's about the account, the server can't be reached.
    NotNow,
    NotFound,
    /// There's a file with that name.
    Taken,
    /// It can't be called that.
    BadName,
    /// This computer is too full.
    NoRoom,
    /// The disk doesn't let the daemon do that.
    NotAllowed,
    /// The daemon's log says why.
    Failed,
}

/// Where the daemon listens. `daemon/internal/socket` has to agree.
pub fn socket_path() -> Option<PathBuf> {
    let set = |name| env::var_os(name).filter(|value| !value.is_empty()).map(PathBuf::from);
    set("RENAO_SOCKET")
        .or_else(|| Some(default_path(crate::MAC, &env::home_dir()?, set("XDG_RUNTIME_DIR").as_deref())))
}

fn default_path(mac: bool, home: &Path, runtime_dir: Option<&Path>) -> PathBuf {
    match runtime_dir {
        _ if mac => home.join("Library/Application Support/Renao/daemon.sock"),
        Some(dir) => dir.join("renao/daemon.sock"),
        None => home.join(".config/renao/daemon.sock"),
    }
}

/// Calls can be awaited on any executor, GPUI's included.
pub struct Daemon {
    socket: PathBuf,
    first_retry: Duration,
    connection: OnceLock<Connection>,
}

/// gRPC needs tokio, which GPUI doesn't use, so it gets a thread of its own.
struct Connection {
    runtime: Runtime,
    client: SessionServiceClient<Channel>,
    folders: FolderServiceClient<Channel>,
    libraries: LibraryServiceClient<Channel>,
    sync: SyncServiceClient<Channel>,
    history: HistoryServiceClient<Channel>,
    files: FileServiceClient<Channel>,
}

impl Daemon {
    /// Nothing starts until the first call.
    pub fn new(socket: PathBuf) -> Self {
        Self { socket, first_retry: FIRST_RETRY, connection: OnceLock::new() }
    }

    /// Returns the page to open in the browser. How it went arrives in `watch`.
    pub async fn start_sign_in(&self, provider: Provider) -> Result<String, Error> {
        let provider = match provider {
            Provider::GitHub => proto::Provider::Github,
            Provider::Google => proto::Provider::Google,
        };
        let request = proto::StartSignInRequest { provider: provider.into() };
        let mut client = self.connection().client.clone();
        let response = self.finish(async move { client.start_sign_in(request).await }).await?;
        Ok(response.url)
    }

    /// Returns whether the server was told. This computer is signed out either way.
    pub async fn sign_out(&self) -> Result<bool, Error> {
        let mut client = self.connection().client.clone();
        let response = self.finish(async move { client.sign_out(proto::SignOutRequest {}).await }).await?;
        Ok(response.ended_on_server)
    }

    /// Changes the user's name. `watch` has it afterwards.
    pub async fn set_name(&self, name: String) -> Result<(), Error> {
        let mut client = self.connection().client.clone();
        self.finish(async move { client.set_name(proto::SetNameRequest { name }).await }).await.map(drop)
    }

    /// Changes the user's picture, or removes it if there's none. `watch` has its
    /// name afterwards.
    pub async fn set_picture(&self, png: Option<Vec<u8>>) -> Result<(), Error> {
        let mut client = self.connection().client.clone();
        let request = proto::SetPictureRequest { image: png.unwrap_or_default() };
        self.finish(async move { client.set_picture(request).await }).await.map(drop)
    }

    /// The picture that `User::picture` names, in any format.
    pub async fn picture(&self) -> Result<Vec<u8>, Error> {
        let mut client = self.connection().client.clone();
        let response = self.finish(async move { client.get_picture(proto::GetPictureRequest {}).await }).await?;
        Ok(response.image)
    }

    /// Whether the daemon can open a folder. The system lets it in by itself, not
    /// along with the app.
    pub async fn can_open(&self, folder: &Path) -> Result<bool, Error> {
        let mut client = self.connection().folders.clone();
        let request = proto::CheckFolderRequest { path: folder.to_string_lossy().into_owned() };
        let response = self.finish(async move { client.check_folder(request).await }).await?;
        Ok(response.can_open)
    }

    /// Syncs these folders and no others. Returns one that can't be opened, if
    /// that kept everything as it was.
    pub async fn set_folders(&self, folders: &[PathBuf]) -> Result<Option<PathBuf>, Error> {
        let mut client = self.connection().folders.clone();
        let paths = folders.iter().map(|path| path.to_string_lossy().into_owned()).collect();
        let response = self.finish(async move { client.set_folders(proto::SetFoldersRequest { paths }).await }).await?;
        Ok(Some(response.cant_open).filter(|path| !path.is_empty()).map(PathBuf::from))
    }

    /// Follows the folders until the receiver is dropped. It has nothing until the
    /// daemon answers.
    pub fn watch_folders(&self) -> watch::Receiver<Option<Folders>> {
        let (folders, receiver) = watch::channel(None);
        let connection = self.connection();
        let (client, first_retry) = (connection.folders.clone(), self.first_retry);
        connection.runtime.spawn(async move {
            tokio::select! {
                _ = folders.closed() => {}
                _ = follow_folders(client, &folders, first_retry) => {}
            }
        });
        receiver
    }

    /// Follows who is signed in until the receiver is dropped. It has nothing
    /// until the daemon answers, or turns out not to be running.
    pub fn watch(&self) -> watch::Receiver<Option<Session>> {
        let (sessions, receiver) = watch::channel(None);
        let Connection { runtime, client, .. } = self.connection();
        let (client, first_retry) = (client.clone(), self.first_retry);
        runtime.spawn(async move {
            tokio::select! {
                _ = sessions.closed() => {}
                _ = follow(client, &sessions, first_retry) => {}
            }
        });
        receiver
    }

    fn connection(&self) -> &Connection {
        self.connection.get_or_init(|| {
            let runtime = Builder::new_multi_thread()
                .worker_threads(1)
                .thread_name("daemon")
                .enable_all()
                .build()
                .expect("a thread should start");
            let _guard = runtime.enter();
            let channel = Endpoint::from_shared(format!("unix:{}", self.socket.display()))
                .expect("any path should do")
                .connect_lazy();
            Connection {
                folders: FolderServiceClient::new(channel.clone()),
                libraries: LibraryServiceClient::new(channel.clone()),
                sync: SyncServiceClient::new(channel.clone()),
                history: HistoryServiceClient::new(channel.clone()),
                files: FileServiceClient::new(channel.clone()),
                client: SessionServiceClient::new(channel),
                runtime,
            }
        })
    }

    /// Runs a call on the connection's own thread.
    async fn finish<T: Send + 'static>(
        &self,
        call: impl Future<Output = Result<Response<T>, Status>> + Send + 'static,
    ) -> Result<T, Error> {
        match self.connection().runtime.spawn(call).await {
            Ok(Ok(response)) => Ok(response.into_inner()),
            Ok(Err(status)) => Err(match status.code() {
                Code::Unavailable => Error::NotRunning,
                Code::Unauthenticated => Error::SignedOut,
                Code::FailedPrecondition => Error::NotNow,
                Code::NotFound => Error::NotFound,
                Code::AlreadyExists => Error::Taken,
                Code::InvalidArgument => Error::BadName,
                Code::ResourceExhausted => Error::NoRoom,
                Code::PermissionDenied => Error::NotAllowed,
                _ => Error::Failed,
            }),
            Err(_) => Err(Error::Failed),
        }
    }
}

/// Passes on what the daemon says, and looks for it again whenever it's gone.
async fn follow(
    mut client: SessionServiceClient<Channel>,
    sessions: &watch::Sender<Option<Session>>,
    first_retry: Duration,
) {
    let mut wait = first_retry;
    loop {
        if let Ok(response) = client.watch_session(proto::WatchSessionRequest {}).await {
            let mut messages = response.into_inner();
            while let Ok(Some(message)) = messages.message().await {
                tell(sessions, message.session.unwrap_or_default().into());
                wait = first_retry;
            }
        }
        tell(sessions, Session { state: State::NotRunning, failure: None });
        tokio::time::sleep(wait).await;
        wait = MAX_RETRY.min(wait * 2);
    }
}

/// The same for the folders. While the daemon is gone, the last ones stand.
async fn follow_folders(
    mut client: FolderServiceClient<Channel>,
    folders: &watch::Sender<Option<Folders>>,
    first_retry: Duration,
) {
    let mut wait = first_retry;
    loop {
        match client.watch_folders(proto::WatchFoldersRequest {}).await {
            Ok(response) => {
                let mut messages = response.into_inner();
                while let Ok(Some(message)) = messages.message().await {
                    let paths = message.paths.into_iter().map(PathBuf::from).collect();
                    tell(folders, Folders { paths, chosen: message.chosen, user: message.user_id });
                    wait = first_retry;
                }
            }
            // An older daemon, with nothing to choose.
            Err(status) if status.code() == Code::Unimplemented => {
                tell(folders, Folders { paths: Vec::new(), chosen: true, user: None });
            }
            Err(_) => {}
        }
        tokio::time::sleep(wait).await;
        wait = MAX_RETRY.min(wait * 2);
    }
}

/// Wakes whoever watches, but only for something new.
fn tell<T: PartialEq>(watchers: &watch::Sender<Option<T>>, news: T) {
    let news = Some(news);
    watchers.send_if_modified(|last| {
        let new = *last != news;
        *last = news;
        new
    });
}

impl From<proto::Session> for Session {
    fn from(session: proto::Session) -> Self {
        use proto::{SignInFailure, session::State as Proto};
        let state = match session.state {
            Some(Proto::SignedOut(_)) => State::SignedOut,
            Some(Proto::SigningIn(_)) => State::SigningIn,
            Some(Proto::SignedIn(signed_in)) => State::SignedIn(signed_in.user.unwrap_or_default().into()),
            Some(Proto::Unavailable(unavailable)) => State::Unavailable(unavailable.user.map(User::from)),
            // Something that only a newer daemon knows.
            None => State::Unavailable(None),
        };
        let failure = match SignInFailure::try_from(session.failure) {
            Ok(SignInFailure::Unspecified) => None,
            Ok(SignInFailure::Cancelled) => Some(Failure::Cancelled),
            Ok(SignInFailure::EmailNotVerified) => Some(Failure::EmailNotVerified),
            Ok(SignInFailure::TimedOut) => Some(Failure::TimedOut),
            Ok(SignInFailure::Other) | Err(_) => Some(Failure::Other),
        };
        Self { state, failure }
    }
}

impl From<proto::User> for User {
    fn from(user: proto::User) -> Self {
        Self {
            id: user.id,
            name: user.name,
            email: user.email,
            picture: user.picture,
            own_picture: user.own_picture,
        }
    }
}

#[cfg(all(test, unix))]
pub mod tests {
    use std::sync::{
        Arc, Mutex,
        atomic::{AtomicU32, Ordering},
    };

    use tokio::{net::UnixListener, sync::mpsc, time::timeout};
    use tokio_stream::wrappers::{ReceiverStream, UnixListenerStream};
    use tonic::{Request, transport::Server};

    use super::{
        proto::{
            CheckFolderRequest, CheckFolderResponse, GetPictureRequest, GetPictureResponse, SetFoldersRequest,
            SetFoldersResponse, SetNameRequest, SetNameResponse, SetPictureRequest, SetPictureResponse,
            SignInFailure, SignOutRequest, SignOutResponse, StartSignInRequest, StartSignInResponse,
            WatchFoldersRequest, WatchFoldersResponse, WatchSessionRequest, WatchSessionResponse,
            folder_service_server::{FolderService, FolderServiceServer},
            history_service_server::HistoryServiceServer,
            library_service_server::LibraryServiceServer,
            session,
            file_service_server::FileServiceServer,
            session_service_server::{SessionService, SessionServiceServer},
            sync_service_server::SyncServiceServer,
        },
        files::tests::Disk,
        sync::tests::Account,
        *,
    };

    type Watcher = mpsc::Sender<Result<WatchSessionResponse, Status>>;

    type FolderWatcher = mpsc::Sender<Result<WatchFoldersResponse, Status>>;

    /// Says that Ada is signed in, and keeps whoever watches.
    #[derive(Clone, Default)]
    pub struct Fake {
        watchers: Arc<Mutex<Vec<Watcher>>>,
        folder_watchers: Arc<Mutex<Vec<FolderWatcher>>>,
        pub user: Arc<Mutex<Ada>>,
        /// What syncs, and what was asked about it.
        pub account: Arc<Mutex<Account>>,
        /// The files in the folders that sync, and what was done with them.
        pub disk: Arc<Mutex<Disk>>,
        /// Nobody has chosen folders on this computer yet.
        new_here: bool,
    }

    /// What she changed, and what the daemon was asked to do.
    #[derive(Default)]
    pub struct Ada {
        pub name: Option<String>,
        pub picture: Vec<u8>,
        pub pictures: u32,
        pub folders: Option<Vec<String>>,
        /// The daemon can't do anything for now.
        pub stuck: bool,
    }

    impl Ada {
        fn proto(&self) -> proto::User {
            let picture = if self.picture.is_empty() { String::new() } else { format!("picture {}", self.pictures) };
            let name = self.name.clone().unwrap_or("Ada".into());
            proto::User { name, picture, own_picture: self.pictures > 0, ..proto_ada() }
        }

        fn works(&self) -> Result<(), Status> {
            if self.stuck { Err(Status::internal("internal error")) } else { Ok(()) }
        }
    }

    /// The folder that the daemon isn't allowed into.
    const LOCKED: &str = "Locked";

    #[tonic::async_trait]
    impl SessionService for Fake {
        type WatchSessionStream = ReceiverStream<Result<WatchSessionResponse, Status>>;

        async fn start_sign_in(
            &self,
            request: Request<StartSignInRequest>,
        ) -> Result<Response<StartSignInResponse>, Status> {
            let provider = request.into_inner().provider().as_str_name();
            Ok(Response::new(StartSignInResponse { url: format!("https://example.com/{provider}") }))
        }

        async fn sign_out(&self, _: Request<SignOutRequest>) -> Result<Response<SignOutResponse>, Status> {
            Ok(Response::new(SignOutResponse { ended_on_server: true }))
        }

        async fn watch_session(
            &self,
            _: Request<WatchSessionRequest>,
        ) -> Result<Response<Self::WatchSessionStream>, Status> {
            let (sender, receiver) = mpsc::channel(1);
            let session = self.session();
            sender.try_send(Ok(WatchSessionResponse { session: Some(session) })).unwrap();
            self.watchers.lock().unwrap().push(sender);
            Ok(Response::new(ReceiverStream::new(receiver)))
        }

        async fn set_name(&self, request: Request<SetNameRequest>) -> Result<Response<SetNameResponse>, Status> {
            {
                let mut user = self.user.lock().unwrap();
                user.works()?;
                user.name = Some(request.into_inner().name);
            }
            self.tell_watchers().await;
            Ok(Response::new(SetNameResponse {}))
        }

        async fn set_picture(
            &self,
            request: Request<SetPictureRequest>,
        ) -> Result<Response<SetPictureResponse>, Status> {
            {
                let mut user = self.user.lock().unwrap();
                user.works()?;
                user.picture = request.into_inner().image;
                user.pictures += 1;
            }
            self.tell_watchers().await;
            Ok(Response::new(SetPictureResponse {}))
        }

        async fn get_picture(&self, _: Request<GetPictureRequest>) -> Result<Response<GetPictureResponse>, Status> {
            Ok(Response::new(GetPictureResponse { image: self.user.lock().unwrap().picture.clone() }))
        }
    }

    #[tonic::async_trait]
    impl FolderService for Fake {
        type WatchFoldersStream = ReceiverStream<Result<WatchFoldersResponse, Status>>;

        async fn check_folder(
            &self,
            request: Request<CheckFolderRequest>,
        ) -> Result<Response<CheckFolderResponse>, Status> {
            Ok(Response::new(CheckFolderResponse { can_open: !request.into_inner().path.ends_with(LOCKED) }))
        }

        async fn set_folders(
            &self,
            request: Request<SetFoldersRequest>,
        ) -> Result<Response<SetFoldersResponse>, Status> {
            let paths = request.into_inner().paths;
            self.user.lock().unwrap().works()?;
            if let Some(locked) = paths.iter().find(|path| path.ends_with(LOCKED)) {
                return Ok(Response::new(SetFoldersResponse { cant_open: locked.clone() }));
            }
            {
                let mut account = self.account.lock().unwrap();
                account.lists.push(paths.clone());
                for library in &mut account.libraries {
                    library.folder.take_if(|folder| !paths.iter().any(|path| folder.to_str() == Some(path)));
                }
            }
            self.sync_only(paths).await;
            Ok(Response::new(SetFoldersResponse::default()))
        }

        async fn watch_folders(
            &self,
            _: Request<WatchFoldersRequest>,
        ) -> Result<Response<Self::WatchFoldersStream>, Status> {
            let (sender, receiver) = mpsc::channel(1);
            let user_id = Some(proto_ada().id);
            sender.try_send(Ok(WatchFoldersResponse { paths: Vec::new(), chosen: !self.new_here, user_id })).unwrap();
            self.folder_watchers.lock().unwrap().push(sender);
            Ok(Response::new(ReceiverStream::new(receiver)))
        }
    }

    impl Fake {
        /// Remembers which folders sync, and tells whoever watches.
        pub async fn sync_only(&self, paths: Vec<String>) {
            self.user.lock().unwrap().folders = Some(paths.clone());
            let watchers = self.folder_watchers.lock().unwrap().clone();
            for watcher in watchers {
                let user_id = Some(proto_ada().id);
                _ = watcher.send(Ok(WatchFoldersResponse { paths: paths.clone(), chosen: true, user_id })).await;
            }
        }

        pub fn on_a_new_computer() -> Self {
            Self { new_here: true, ..Self::default() }
        }

        fn session(&self) -> proto::Session {
            let user = Some(self.user.lock().unwrap().proto());
            proto_session(session::State::SignedIn(proto::SignedIn { user }), SignInFailure::Unspecified)
        }

        async fn tell_watchers(&self) {
            let watchers = self.watchers.lock().unwrap().clone();
            for watcher in watchers {
                _ = watcher.send(Ok(WatchSessionResponse { session: Some(self.session()) })).await;
            }
        }

        /// Runs until the runtime is dropped.
        pub fn serve(&self, socket: &Path) -> Runtime {
            _ = std::fs::remove_file(socket);
            let runtime = Runtime::new().unwrap();
            let listener = runtime.block_on(async { UnixListener::bind(socket).unwrap() });
            let server = Server::builder()
                .add_service(SessionServiceServer::new(self.clone()))
                .add_service(FolderServiceServer::new(self.clone()))
                .add_service(LibraryServiceServer::new(self.clone()))
                .add_service(SyncServiceServer::new(self.clone()))
                .add_service(HistoryServiceServer::new(self.clone()))
                .add_service(FileServiceServer::new(self.clone()));
            runtime.spawn(server.serve_with_incoming(UnixListenerStream::new(listener)));
            runtime
        }
    }

    /// A daemon from before folders could be chosen.
    pub fn serve_old(socket: &Path) -> Runtime {
        let runtime = Runtime::new().unwrap();
        let listener = runtime.block_on(async { UnixListener::bind(socket).unwrap() });
        let server = Server::builder().add_service(SessionServiceServer::new(Fake::default()));
        runtime.spawn(server.serve_with_incoming(UnixListenerStream::new(listener)));
        runtime
    }

    /// A folder for a socket, with a space in its name like the real one on a
    /// Mac. The usual temporary folder's path is too long for a socket.
    pub struct Folder(PathBuf);

    impl Folder {
        pub fn new() -> Self {
            static NEXT: AtomicU32 = AtomicU32::new(0);
            let next = NEXT.fetch_add(1, Ordering::Relaxed);
            let path = PathBuf::from(format!("/tmp/renao test {}-{next}", std::process::id()));
            std::fs::create_dir(&path).unwrap();
            Self(path)
        }

        pub fn socket(&self) -> PathBuf {
            self.0.join("daemon.sock")
        }

        pub fn daemon(&self) -> Daemon {
            Daemon { first_retry: Duration::from_millis(10), ..Daemon::new(self.socket()) }
        }
    }

    impl Drop for Folder {
        fn drop(&mut self) {
            _ = std::fs::remove_dir_all(&self.0);
        }
    }

    fn ada() -> User {
        proto_ada().into()
    }

    fn proto_ada() -> proto::User {
        proto::User {
            id: "1".into(),
            name: "Ada".into(),
            email: "ada@example.com".into(),
            ..proto::User::default()
        }
    }

    fn signed_in() -> session::State {
        session::State::SignedIn(proto::SignedIn { user: Some(proto_ada()) })
    }

    fn proto_session(state: session::State, failure: SignInFailure) -> proto::Session {
        proto::Session { state: Some(state), failure: failure.into() }
    }

    /// Waits for the session to get to `state`.
    fn expect(sessions: &mut watch::Receiver<Option<Session>>, state: State) {
        let runtime = Runtime::new().unwrap();
        let arrives = sessions.wait_for(|s| s.as_ref().is_some_and(|s| s.state == state));
        runtime
            .block_on(async { timeout(Duration::from_secs(5), arrives).await.map(|s| s.is_ok()) })
            .unwrap_or_else(|_| panic!("never got to {state:?}"));
    }

    #[test]
    fn socket_path_matches_the_daemon() {
        let (home, run) = (Path::new("/home/ada"), Some(Path::new("/run/user/1")));
        let mac = "/home/ada/Library/Application Support/Renao/daemon.sock";
        assert_eq!(default_path(true, home, None), Path::new(mac));
        assert_eq!(default_path(true, home, run), Path::new(mac));
        assert_eq!(default_path(false, home, run), Path::new("/run/user/1/renao/daemon.sock"));
        assert_eq!(default_path(false, home, None), Path::new("/home/ada/.config/renao/daemon.sock"));
    }

    #[test]
    fn reads_every_state() {
        let unavailable = |user| session::State::Unavailable(proto::Unavailable { user });
        for (state, want) in [
            (session::State::SignedOut(proto::SignedOut {}), State::SignedOut),
            (session::State::SigningIn(proto::SigningIn {}), State::SigningIn),
            (signed_in(), State::SignedIn(ada())),
            (unavailable(None), State::Unavailable(None)),
            (unavailable(Some(proto_ada())), State::Unavailable(Some(ada()))),
        ] {
            let session = Session::from(proto_session(state, SignInFailure::Unspecified));
            assert_eq!(session, Session { state: want, failure: None });
        }
        for (failure, want) in [
            (SignInFailure::Cancelled, Failure::Cancelled),
            (SignInFailure::EmailNotVerified, Failure::EmailNotVerified),
            (SignInFailure::TimedOut, Failure::TimedOut),
            (SignInFailure::Other, Failure::Other),
        ] {
            let session = Session::from(proto_session(signed_in(), failure));
            assert_eq!(session.failure, Some(want));
        }
    }

    /// A newer daemon may say things that this app doesn't know.
    #[test]
    fn reads_unknown_values() {
        let session = Session::from(proto::Session { state: None, failure: 99 });
        assert_eq!(session, Session { state: State::Unavailable(None), failure: Some(Failure::Other) });
    }

    // `gpui::block_on` isn't part of tokio, and neither is the app.
    #[test]
    fn signs_in_and_out() {
        let folder = Folder::new();
        let daemon = folder.daemon();
        assert_eq!(gpui::block_on(daemon.sign_out()), Err(Error::NotRunning));

        let _server = Fake::default().serve(&folder.socket());
        let github = gpui::block_on(daemon.start_sign_in(Provider::GitHub));
        assert_eq!(github.as_deref(), Ok("https://example.com/PROVIDER_GITHUB"));
        let google = gpui::block_on(daemon.start_sign_in(Provider::Google));
        assert_eq!(google.as_deref(), Ok("https://example.com/PROVIDER_GOOGLE"));
        assert_eq!(gpui::block_on(daemon.sign_out()), Ok(true));

        let mut sessions = daemon.watch();
        gpui::block_on(sessions.changed()).unwrap();
        let session = sessions.borrow().clone();
        assert_eq!(session, Some(Session { state: State::SignedIn(ada()), failure: None }));
    }

    #[test]
    fn changes_the_user_and_the_folders() {
        let folder = Folder::new();
        let daemon = folder.daemon();
        assert_eq!(gpui::block_on(daemon.set_name("Countess".into())), Err(Error::NotRunning));

        let _server = Fake::on_a_new_computer().serve(&folder.socket());
        let mut sessions = daemon.watch();
        expect(&mut sessions, State::SignedIn(ada()));
        assert_eq!(gpui::block_on(daemon.set_name("Countess".into())), Ok(()));
        assert_eq!(gpui::block_on(daemon.set_picture(Some(b"pixels".to_vec()))), Ok(()));
        let countess =
            User { name: "Countess".into(), picture: "picture 1".into(), own_picture: true, ..ada() };
        expect(&mut sessions, State::SignedIn(countess.clone()));
        assert_eq!(gpui::block_on(daemon.picture()).as_deref(), Ok(b"pixels".as_slice()));
        assert_eq!(gpui::block_on(daemon.set_picture(None)), Ok(()));
        expect(&mut sessions, State::SignedIn(User { picture: String::new(), ..countess }));

        let mut folders = daemon.watch_folders();
        gpui::block_on(folders.changed()).unwrap();
        assert_eq!(*folders.borrow_and_update(), Some(Folders { paths: Vec::new(), chosen: false, user: Some("1".into()) }));
        let (fine, locked) = (PathBuf::from("/a/Projects"), PathBuf::from("/a/Locked"));
        assert_eq!(gpui::block_on(daemon.can_open(&fine)), Ok(true));
        assert_eq!(gpui::block_on(daemon.can_open(&locked)), Ok(false));
        assert_eq!(gpui::block_on(daemon.set_folders(&[fine.clone(), locked.clone()])), Ok(Some(locked)));
        assert_eq!(gpui::block_on(daemon.set_folders(std::slice::from_ref(&fine))), Ok(None));
        gpui::block_on(folders.changed()).unwrap();
        assert_eq!(*folders.borrow_and_update(), Some(Folders { paths: vec![fine], chosen: true, user: Some("1".into()) }));
    }

    #[test]
    fn an_older_daemon_has_nothing_to_choose() {
        let folder = Folder::new();
        let _server = serve_old(&folder.socket());
        let daemon = folder.daemon();
        let mut folders = daemon.watch_folders();
        gpui::block_on(folders.changed()).unwrap();
        assert_eq!(*folders.borrow_and_update(), Some(Folders { paths: Vec::new(), chosen: true, user: None }));
    }

    #[test]
    fn daemon_comes_back() {
        let folder = Folder::new();
        let daemon = folder.daemon();
        let mut sessions = daemon.watch();
        for _ in 0..2 {
            expect(&mut sessions, State::NotRunning);
            let server = Fake::default().serve(&folder.socket());
            expect(&mut sessions, State::SignedIn(ada()));
            drop(server);
        }
        expect(&mut sessions, State::NotRunning);
    }

    #[test]
    fn stops_when_nobody_watches() {
        let folder = Folder::new();
        let fake = Fake::default();
        let server = fake.serve(&folder.socket());
        let daemon = folder.daemon();
        let mut sessions = daemon.watch();
        expect(&mut sessions, State::SignedIn(ada()));

        drop(sessions);
        let watcher = fake.watchers.lock().unwrap().pop().unwrap();
        server.block_on(async { timeout(Duration::from_secs(5), watcher.closed()).await }).unwrap();
    }
}
