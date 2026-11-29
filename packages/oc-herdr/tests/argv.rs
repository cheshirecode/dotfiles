//! The fixture mocks `hc` and `opencode` on PATH (same approach as
//! skills/oc-herdr/tests/test_harness.sh) and pins the argv shapes the
//! ported commands must produce. Nothing here talks to a real core.

use std::process::Command;
use std::sync::atomic::{AtomicU32, Ordering};

static SANDBOX_SEQ: AtomicU32 = AtomicU32::new(0);

fn write_mock(dir: &std::path::Path, name: &str, body: &str) {
    let path = dir.join(name);
    std::fs::write(&path, body).unwrap();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o755)).unwrap();
    }
}

fn with_sandbox(f: impl FnOnce(std::path::PathBuf)) {
    let n = SANDBOX_SEQ.fetch_add(1, Ordering::SeqCst);
    let dir = std::env::temp_dir().join(format!("oc-herdr-rust-{}-{}", std::process::id(), n));
    std::fs::create_dir_all(&dir).unwrap();
    write_mock(
        &dir,
        "hc",
        r#"#!/usr/bin/env bash
MOCKDIR="$(dirname "$0")"
echo "hc $*" >> "$MOCKDIR/calls.log"
case "${1:-}" in
  templates) echo '{"templates":[{"name":"oc-coder"},{"name":"oc-mechanic"},{"name":"oc-reviewer"},{"name":"oc-orchestrator"}]}' ;;
  get) cat "$MOCKDIR/get.json" 2>/dev/null || echo '{"labels":{}}' ;;
  server) echo '{"version":"0.0.0-mock"}' ;;
  *) : ;;
esac
"#,
    );
    write_mock(&dir, "opencode", "#!/usr/bin/env bash\nexit 0\n");
    write_mock(&dir, "oc-opencode", "#!/usr/bin/env bash\nexit 0\n");
    f(dir.clone());
    std::fs::remove_dir_all(&dir).unwrap();
}

fn run_oc(dir: &std::path::Path, args: &[&str]) -> (String, Option<i32>) {
    let exe = std::path::PathBuf::from(env!("CARGO_BIN_EXE_oc-herdr"));
    let out = Command::new(&exe)
        .args(args)
        .env_clear()
        .env("PATH", format!("{}:{}", dir.to_str().unwrap(), std::env::var("PATH").unwrap_or_default()))
        .output()
        .unwrap();
    (
        String::from_utf8_lossy(&out.stdout).to_string(),
        out.status.code(),
    )
}

#[test]
fn doctor_passes_when_all_ground_is_present() {
    with_sandbox(|dir| {
        let (out, code) = run_oc(&dir, &["doctor"]);
        assert_eq!(code, Some(0), "doctor failed: {out}");
        assert!(out.contains("oc-herdr: ok"), "{out}");
    });
}

#[test]
fn doctor_fails_when_a_template_is_missing() {
    with_sandbox(|dir| {
        // Rebuild the mock without oc-reviewer in the template list.
        let hc = dir.join("hc");
        std::fs::write(
            &hc,
            "#!/usr/bin/env bash\necho '{\"templates\":[{\"name\":\"oc-coder\"}]}'\n",
        )
        .unwrap();
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            std::fs::set_permissions(&hc, std::fs::Permissions::from_mode(0o755)).unwrap();
        }
        let exe = std::path::PathBuf::from(env!("CARGO_BIN_EXE_oc-herdr"));
        let out = Command::new(&exe)
            .args(["doctor"])
            .env_clear()
            .env("PATH", format!("{}:{}", dir.to_str().unwrap(), std::env::var("PATH").unwrap_or_default()))
            .output()
            .unwrap();
        assert_eq!(out.status.code(), Some(1));
        let text = String::from_utf8_lossy(&out.stdout);
        assert!(text.contains("missing template: oc-reviewer"), "{text}");
    });
}

#[test]
fn gen_prints_zero_outside_herdr() {
    with_sandbox(|dir| {
        let (out, code) = run_oc(&dir, &["gen"]);
        assert_eq!(code, Some(0));
        assert_eq!(out.trim(), "0");
    });
}

#[test]
fn gen_reads_the_label_from_its_terminal_record() {
    with_sandbox(|dir| {
        std::fs::write(
            dir.join("get.json"),
            r#"{"address":"t7","labels":{"oc.gen":"2"}}"#,
        )
        .unwrap();
        let exe = std::path::PathBuf::from(env!("CARGO_BIN_EXE_oc-herdr"));
        let out = Command::new(&exe)
            .args(["gen"])
            .env_clear()
            .env("PATH", format!("{}:{}", dir.to_str().unwrap(), std::env::var("PATH").unwrap_or_default()))
            .env("HC_TERMINAL_ID", "t7")
            .output()
            .unwrap();
        let text = String::from_utf8_lossy(&out.stdout);
        assert_eq!(text.trim(), "2");
    });
}
