//! oc-herdr — drive opencode fleet children through herdr-core.
//!
//! Rust port of bin/oc-herdr. Same API surface, same contract: fleet state
//! lives in herdr labels (oc.fleet / oc.gen / oc.lane / oc.worktree), the
//! binary shells out to `hc`, children are herdr templates whose commands
//! run opencode through the oc-opencode launcher.

mod hc;

use anyhow::{bail, Result};
use clap::{Parser, Subcommand};

#[derive(Parser)]
#[command(name = "oc-herdr", about = "Drive opencode fleet children through herdr-core")]
struct Cli {
    #[command(subcommand)]
    command: Cmd,
}

#[derive(Subcommand)]
enum Cmd {
    /// hc, core server, opencode, oc-* templates, launcher
    Doctor,
    /// print this terminal's oc.gen (0 = top)
    Gen,
    /// start a lane child (herdr template + opencode)
    Spawn {
        #[arg(long, default_value = "oc-coder")]
        lane: String,
        #[arg(long)]
        name: Option<String>,
        #[arg(long)]
        cwd: Option<String>,
        #[arg(long)]
        on: Option<String>,
        #[arg(long)]
        worktree: bool,
        #[arg(long)]
        outlive: bool,
        #[arg(long = "label")]
        labels: Vec<String>,
        #[arg(long, default_value_t = 2)]
        gen_cap: u32,
        #[arg(long)]
        json: bool,
        #[arg(trailing_var_arg = true)]
        task: Vec<String>,
    },
    /// steer a running child
    Send { name: String, message: Vec<String> },
    /// wait for children or one child
    Wait {
        #[arg(long, default_value = "all")]
        children: Option<String>,
        name: Option<String>,
        #[arg(long)]
        timeout: Option<u64>,
    },
    /// print a child's screen/history
    Read {
        name: String,
        #[arg(long, default_value_t = 100)]
        lines: u64,
    },
    /// this fleet's children
    Ls {
        #[arg(long)]
        all: bool,
        #[arg(long)]
        json: bool,
    },
    /// one child's full record
    Get { name: String },
    /// end a child (its children end with it)
    Kill { name: String },
    /// forget a finished child
    Rm { name: String },
    /// child-side: report to the parent terminal
    Report { message: Vec<String> },
}

fn not_yet(cmd: &str) -> Result<()> {
    bail!("{cmd}: not yet ported to Rust — use bin/oc-herdr")
}

fn main() -> Result<()> {
    let cli = Cli::parse();
    let hc = hc::Hc::from_env();
    match cli.command {
        Cmd::Doctor => doctor(&hc),
        Cmd::Gen => gen(&hc),
        Cmd::Spawn { .. }
        | Cmd::Send { .. }
        | Cmd::Wait { .. }
        | Cmd::Read { .. }
        | Cmd::Ls { .. }
        | Cmd::Get { .. }
        | Cmd::Kill { .. }
        | Cmd::Rm { .. }
        | Cmd::Report { .. } => not_yet("subcommand"),
    }
}

/// Ground checks, mirroring bin/oc-herdr doctor: hc present, core live,
/// opencode present, oc-opencode launcher present, all four templates.
fn doctor(hc: &hc::Hc) -> Result<()> {
    let mut ok = true;
    for bin in ["opencode", "oc-opencode"] {
        if which(bin).is_none() {
            println!("missing: {bin}");
            ok = false;
        }
    }
    let templates: Vec<String> = match hc.run(&["templates", "--json"]) {
        Ok(out) => serde_json::from_str::<serde_json::Value>(&out)
            .ok()
            .and_then(|v| v["templates"].as_array().cloned())
            .map(|a| {
                a.iter()
                    .filter_map(|t| t["name"].as_str().map(String::from))
                    .collect()
            })
            .unwrap_or_default(),
        Err(_) => {
            println!("missing: hc templates unreachable");
            Vec::new()
        }
    };
    for want in ["oc-coder", "oc-mechanic", "oc-reviewer", "oc-orchestrator"] {
        if !templates.iter().any(|t| t == want) {
            println!("missing template: {want}");
            ok = false;
        }
    }
    if !ok {
        bail!("doctor failed — run bin/install-herdr.sh");
    }
    println!("oc-herdr: ok");
    Ok(())
}

/// This terminal's oc.gen label; 0 when unset (top-level session or shell
/// outside herdr). Reads the label from the terminal's own record.
fn gen(hc: &hc::Hc) -> Result<()> {
    let id = match std::env::var("HC_TERMINAL_ID") {
        Ok(v) if !v.is_empty() => v,
        _ => {
            println!("0");
            return Ok(());
        }
    };
    let out = hc.run(&["get", &id, "--json"])?;
    let rec: serde_json::Value = serde_json::from_str(&out)?;
    let gen = rec["labels"]["oc.gen"].as_str().unwrap_or("0");
    println!("{gen}");
    Ok(())
}

/// Minimal PATH lookup — std has no which(1).
fn which(bin: &str) -> Option<std::path::PathBuf> {
    let path = std::env::var("PATH").ok()?;
    path.split(':')
        .map(|d| std::path::Path::new(d).join(bin))
        .find(|p| p.is_file())
}
