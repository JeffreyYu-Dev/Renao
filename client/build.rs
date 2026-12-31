//! Makes the Rust side of the daemon's API. Needs `protoc`.

fn main() -> std::io::Result<()> {
    tonic_prost_build::configure()
        // Only the tests pretend to be the daemon.
        .server_mod_attribute(".", "#[cfg(test)]")
        .compile_protos(&["../api/renao/daemon/v1/session.proto", "../api/renao/daemon/v1/folders.proto"], &["../api"])
}
