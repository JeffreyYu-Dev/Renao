//! Makes the Rust side of the daemon's API. Needs `protoc`.

fn main() -> std::io::Result<()> {
    if std::env::var_os("CARGO_CFG_UNIX").is_none() {
        return Ok(()); // the daemon only runs on macOS and Linux so far
    }
    tonic_prost_build::configure()
        // Only the tests pretend to be the daemon.
        .server_mod_attribute(".", "#[cfg(test)]")
        .compile_protos(&["../api/renao/daemon/v1/session.proto"], &["../api"])
}
