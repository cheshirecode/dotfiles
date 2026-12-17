//! Thin wrapper over the `hc` CLI. The Rust port keeps the bash v1's
//! contract: fleet state lives in herdr labels, the binary shells out to
//! `hc`, and nothing else is a dependency. A direct herdr-core RPC client
//! is a later upgrade, not this port.

use std::process::Command;

use anyhow::{Context, Result};

pub struct Hc {
    bin: String,
}

impl Hc {
    pub fn from_env() -> Self {
        Hc {
            bin: std::env::var("OC_HC_BIN").unwrap_or_else(|_| "hc".to_string()),
        }
    }

    /// Run `hc <args>` and return its stdout. Stderr passes through to the
    /// caller's stderr so core notes stay visible.
    pub fn run(&self, args: &[&str]) -> Result<String> {
        let out = Command::new(&self.bin)
            .args(args)
            .output()
            .with_context(|| format!("running {} {}", self.bin, args.join(" ")))?;
        if !out.stderr.is_empty() {
            eprint!("{}", String::from_utf8_lossy(&out.stderr));
        }
        if !out.status.success() {
            anyhow::bail!(
                "hc {} failed: {}",
                args.join(" "),
                String::from_utf8_lossy(&out.stdout).trim()
            );
        }
        Ok(String::from_utf8_lossy(&out.stdout).to_string())
    }

    /// The exact argv a call will build — exposed for the mocked-CLI tests,
    /// mirroring how the bash fixture asserted shapes.
    pub fn argv(args: &[&str]) -> Vec<String> {
        args.iter().map(|s| s.to_string()).collect()
    }
}
