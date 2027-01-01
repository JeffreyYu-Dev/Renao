//! Makes the Rust side of the daemon's API. Needs `protoc`.

fn main() -> std::io::Result<()> {
    let files = ["session", "folders", "libraries", "sync", "history", "files"];
    tonic_prost_build::configure()
        // Only the tests pretend to be the daemon.
        .server_mod_attribute(".", "#[cfg(test)]")
        .compile_protos(&files.map(|file| format!("../api/renao/daemon/v1/{file}.proto")), &["../api".into()])
}
