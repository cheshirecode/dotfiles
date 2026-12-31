# Set up development skills

[Prerequisites](#prerequisites) · [First use](#first-use) · [Verify](#check-the-installation) · [Upgrade](#upgrade) · [Platforms](#platforms)

## Prerequisites

Clone to a stable path. Run `bin/install.sh --core` to prepare the baseline
tools and default skills. For package, venv, or release installation in a
noninteractive shell, set `INSTALL_RUNTIME_DEPS_YES=1` when invoking that
command. Use `--skip-deps` with existing prerequisites. A preview requires
a working Python 3.10+ with PyYAML and performs no provisioning.

Setup reuses the Python on your `PATH` when it meets the requirements. When an isolated
Python is needed, setup uses `$HOME/.local/share/dotfiles/python/bin/python3`. Skill
installation, doctor and Worklog use this path when the managed runtime exists.
To fix a Python or PyYAML error, run `bin/install-runtime-deps.sh`. On macOS,
if setup cannot find usable Homebrew Python, run `brew install python` first.

If a terminal or agent cannot find commands installed to `~/.local/bin`, add
this line to its shell configuration and open a new shell.

```bash
export PATH="$HOME/.local/bin:$PATH"
```

## First use

| Task | Check and setup |
| --- | --- |
| Install, preview or diagnose skills, or use Worklog YAML helpers | Run `bin/install-skills.sh --dry-run <name>` to check the Python selection and target paths. Run `bin/install-runtime-deps.sh` to prepare prerequisites. |
| Use the Worklog CLI | Check `command -v worklog`. With Go 1.24+, run `bin/install-worklog.sh --cli-only` if absent or after moving the checkout. Check `worklog help`, then use Worklog’s setup to select or join a vault separately. |
| Manage Fleet sessions or use Fleet-backed routing | Check `command -v fleet`. With Go 1.24+, run `bin/install-herdr.sh` if absent. Use `fleet doctor` to check the user-installed herdr-core and chosen harness. Configure client login and hooks when needed. |
| Review, digest, ship or push | Use the project’s forge CLI (`gh` or `glab`) and verify the account for the target clone. Runtime setup provides Git, gh, jq, rg, direnv and gitleaks. Run `bin/install-hooks.sh --write` to configure clone hooks. Forge login and project identity are user-managed. |
| Browser setup, form filling or LinkedIn sourcing | Check `browser-use --version`. Run `skills/browser-use-setup/bin/install-browser-use.sh`, adding `--bootstrap-uv` if you choose to install uv. The browser, CDP URL, profile, login and vendor skill registration are separate. |
| Bulk or rendered crawling | Run `python3 skills/fast-crawl/bin/fcrawl.py doctor`. Run `skills/fast-crawl/bin/install-fast-crawl.sh` for the default engines or pass `--engines crawl4ai` after setting up uv. |
| Job application using a Google Drive source | Check `gws --version`. Run `bin/install-gws.sh` if needed and complete OAuth separately, or use the manual PDF path. Public job boards use Python and HTTP. |
| Artifact checks and other script-backed skills | Follow the invoked helper’s prerequisites. For artifact-gate design review, preview with `bin/install-impeccable.sh` and pass `--write` to apply. Follow the loop driver, optional MCP server and provider setup guides when needed. Slack and model accounts, API keys and project-specific Go tooling are user-managed. |

## Check the installation

Run these checks from this repository.

```bash
for root in ~/.claude/skills ~/.agents/skills ~/.cursor/skills; do
  cmp skills/karpathy-guidelines/SKILL.md "$root/karpathy-guidelines/SKILL.md" || printf 'missing or different in %s\n' "$root"
done
```

No output means all three copies match.

In Claude Code select karpathy-guidelines from the skill menu. In Codex request
`$karpathy-guidelines`. In OpenCode ask the agent to load karpathy-guidelines with the skill
tool. Ask for a scoped code-change plan and verify that it names a check.
This tests discovery beyond comparing the installed files.

If the skill is missing, check for a project override or a disabled skill.
Inspect links with `ls -ld` before replacing anything. Preserve user-owned
directories. Run the installer again from the intended checkout after a move.
Use `bin/doctor.sh` to inspect the full environment.

[OpenCode agents](.config/opencode/agents/) are separate from skills.
Use `bin/install-opencode.sh` for those agents. Keep provider settings local.
For additional tools see [MCP setup](docs/mcp-servers.md).

## Upgrade

Pull in the same checkout. For a host upgrade, preview with
`bin/install-skills.sh --dry-run` and run `bin/install-skills.sh` without a
skill name. This installs the default set and prunes the dangling managed
`agentic-dev` link. If you only install one skill, inspect the old link
separately. Coder prunes dangling links into its checkout on a normal rerun.

User-owned copies and links to other locations stay in place. The installer
reports each refused skill and finishes other eligible installs. To use the
bundled skill in an occupied location, move the existing entry out of the
host’s skill roots and rerun setup. Use `CLAUDE_SKILLS_DIR` for a custom default
Claude skill directory.

If setup, doctor or Worklog reports a Python error after a Homebrew upgrade,
rerun `bin/install-runtime-deps.sh`. Setup preserves any directory at the
runtime path that it cannot verify it created. Inspect that directory and move
it aside if setup reports an ownership conflict.

When a vault has a `people/<namespace>/guards/` directory, Worklog can wire a
guard to run before every Claude Code tool call. The guard uses Python 3.10+
without requiring PyYAML. If its interpreter fails, every Claude Code tool
call is blocked until the interpreter is repaired. Run
`bin/install-runtime-deps.sh` from a terminal outside Claude Code.

## Platforms

| Environment | Verification for the developer setup refactor |
| --- | --- |
| macOS arm64 | Native Bash 3.2 fixtures and isolated Python setup and repair using an existing Homebrew Python. Fresh Homebrew package provisioning remains unverified. |
| Ubuntu 24.04 arm64 | Native-architecture Linux guests covered apt and the pinned gitleaks release, plus network-isolated fresh, upgrade and rerun checks. |
| Ubuntu amd64 | Unverified for this change. The PR CI workflow uses an Ubuntu amd64 runner. |
| Intel macOS, WSL, dnf, pacman and apk | Package provisioning remains unverified. |

Proprietary client sign-in and production Coder mounts remain unverified.
For Windows, run setup inside WSL2.
