# dom

**Use Claude, Gemini, and Codex models from whichever coding tool you're already in—powered by your existing local subscriptions.**

Normally, starting a session in Claude Code or Antigravity locks you into that tool's own model family or subagent defaults. `dom` removes that lock-in so you can ask one model to consult, verify, debate, or hand off work to another provider's model across multiple turns without leaving your terminal, Desktop app, IDE, or Remote Control session—and without buying extra pay-per-token API keys.

> **Status:** v1 specification finalized and tracked in [GitHub issues](#roadmap) (macOS and Linux in v1; clean OS seams kept for future Windows support).

```text
Before dom:
  Claude Code session ──▶ stuck on Claude models only
  Antigravity session ──▶ subagents locked to the session's active Gemini model & effort

With dom:
  Claude Code or Antigravity session
    ├── same model & effort ──▶ stays native inside your harness
    └── another provider or different model/effort ──▶ delegates via dom to Claude / Antigravity (agy) / Codex
```

---

## What You Can Do With It

### 1. Get a fast second opinion (ad-hoc, anywhere you code)

Open Claude Code on Opus (locally or via mobile/web Remote Control) and say:

> *"Review this document and identify the checklist, then launch a Neon on medium to verify the checklist items."*

```text
You (Claude Code / Opus)
  1. Opus reviews the document and extracts the checklist
  2. Hands verification to Neon at medium effort (read-only)
  3. Waits while Neon checks every item in your workspace
  4. Reports Neon's findings right back inside your Claude Code session
```

### 2. Run a multi-model team across rounds (generic primitive for workflows)

Structured multi-agent plugins can treat `dom` as a simple building block without baking workflow logic into `dom` itself:

```text
Workflow Manager (Claude Code / Sonnet)
  ├── Architect      ──▶ Antigravity (Neon, medium effort)   [kept across revision rounds]
  ├── Plan Council   ──▶ Codex (medium effort)               [independent model family]
  └── Developer      ──▶ Native Claude subagent (Sonnet)     [stays native for Claude]
```

---

## What It Gives You Day-to-Day

- **Your existing subscriptions:** Runs against your local `claude`, `agy`, and `codex` logins—no separate API-key setup.
- **Model & effort control:** Ask naturally (like *"Neon on medium"*) via configurable aliases or pass any exact provider model ID directly.
- **Real multi-turn conversations:** Continue talking with the same delegated model session across follow-up turns instead of starting cold every time.
- **Works where you already code:** Supports Claude Code (CLI, Desktop Code tab, Remote Control) and Antigravity (CLI, Desktop/IDE, Remote Control)—with no extra UI or dashboard to manage.
- **Safe by default:** Delegated sessions start `read-only` unless a task needs file edits, and two active write tasks never collide in the same folder.
- **Smart native routing:** Stays native whenever your current tool already supports what you asked for, and uses `dom` only when crossing providers or changing model/effort:

| Where you start | Stays native | Routes through `dom` |
|---|---|---|
| **Claude Code** | Claude models | Antigravity (`agy`) & Codex (`codex`) |
| **Antigravity** | Same Gemini model + effort as your active session | Different Gemini model/effort, Claude, or Codex |

---

## Under the Hood

```mermaid
flowchart LR
    H["Initiating Harness (Claude Code / Antigravity)"] --> R["Global Routing Skill"]
    R -->|"Native match"| N["Native Subagent"]
    R -->|"Cross-provider or custom model/effort"| M["dom mcp (stdio MCP Server)"]
    M --> W["Detached Turn Runner"]
    W --> C["claude / agy / codex"]
    W --> S["User Store (~/.local/share/dom/)"]
```

- **Single Go binary + global skills:** One static binary exposes both the local stdio MCP server (`start_session`, `continue_session`, `wait_turn`, `cancel_turn`, `list_sessions`, `get_session` with byte-offset pagination for large outputs) and the human ops CLI (`dom install`, `dom doctor`, `dom sessions`, `dom logs`, `dom wait`, `dom cancel`, `dom prune`).
- **Resilient async execution & wake-up:** Each turn runs in a detached subprocess so long-running turns survive client restarts and Remote Control reconnects with zero always-on daemon. Fast turns return in one call; for longer turns, interactive Claude Code and Antigravity sessions can launch `dom wait` as a background shell task so the harness is expected to wake the calling model when the turn finishes (see [wake-up matrix](#wake-up-across-surfaces)), while non-interactive surfaces fall back to `wait_turn` polling.
- **Permissions & multi-layer nesting:** Supports `read-only` (fail-closed default), `workspace-write` (guarded by an active-turn-only per-folder write lock; callers pass worktrees for parallel writers), and config-gated `full-access`. Supports nested workflows up to 3 hops (`max_depth = 3`) with explicit child permission ceilings so read-only orchestrators can launch writable workers while leaf reviewers stay boxed in.
- **Zero repo clutter & strict compliance:** Configuration lives in `~/.config/dom/config.toml` (with zero-config defaults) and session transcripts live in `~/.local/share/dom/` (30-day TTL)—nothing is written to your repositories. Invokes only **unmodified official local CLI binaries**, never reading or exporting OAuth tokens or proxying APIs.
- **v1 boundaries:** Claude Code and Antigravity are v1 callers (Codex-as-caller plugs in post-v1 via config only); macOS and Linux are verified in v1; no custom UI, non-coding chat tabs, or workflow-specific coupling.

## Install & operate

`dom` is one binary. Put it somewhere stable (the path is recorded in the harness configs), then:

```text
dom install   [--claude] [--agy] [--dry-run]
dom uninstall [--claude] [--agy] [--dry-run] [--purge]
dom doctor    [--json]
dom sessions  [--cwd DIR] [--status S] [--provider P] [--json]
dom logs      <session-id> [--turn N] [--offset B --max-bytes B] [--raw]
dom wait      [--all | --any] [--timeout D] [--json] <session-id|turn-id>...
dom cancel    <session-id|turn-id> [--no-cascade]
dom prune     [--older-than D | --session ID] [--dry-run]
dom version
```

- **install** registers `dom mcp` with Claude Code (`claude mcp add-json --scope user`) and Antigravity (`agy mcp add`) and installs one routing skill (`dom-routing`) for each. It writes the **absolute** path of the running `dom`, because Desktop and IDE apps start with a minimal `PATH`. Without `--claude` / `--agy` it acts on the harnesses it detects and reports the others as skipped. Re-running is safe: unchanged steps are reported as such. It also creates a fully commented `~/.config/dom/config.toml` if none exists and never overwrites an existing one. `--dry-run` shows the exact commands and paths and changes nothing.
- **Requirements:** install needs the `claude` / `agy` CLI on the machine, because dom registers itself through those CLIs and never edits their config files. `[providers.<name>] binary` in `config.toml` also selects which `claude` / `agy` install runs.
- **Where things go:** Claude Code skills in `~/.claude/skills/dom-routing` (`$CLAUDE_CONFIG_DIR` is honoured when set); Antigravity skills in `~/.gemini/config/skills/dom-routing`; Antigravity MCP in `~/.gemini/config/mcp_config.json`.
- **uninstall** removes only the `dom` MCP entries and the `dom-routing` skill directories. `--purge` also removes the data directory; it refuses while any turn is running (run `dom cancel` first, and stop running turns before purging) and never removes `config.toml`.
- **doctor** checks the binary, config, directories, each detected harness (registration and skill) and each provider CLI (installed, signed in). A missing or signed-out provider is a warning; a broken config, an unusable directory or a missing or broken registration for a detected harness is a failure (exit 1).
- **sessions / logs / wait / cancel / prune** work on the same store the MCP server uses. `logs` prints every turn's full clean output (or `--raw` for the CLI's raw log); `--offset` / `--max-bytes` read one slice of one turn. `wait` blocks until all given sessions/turns finish (or the first finishes with `--any`) and prints a live activity feed (a `▶ <identity> · turn <id>` header, one line per milestone such as a first edit to a file, a test or build run, a failure, a subagent or child turn, folded summaries of routine reads and commands at most every 15 seconds, and a `still running` line after two quiet minutes), then a footer with status, duration, tool uses, files edited and test result, followed by the capped output (with `--json` for structured output, which has no live lines but adds `label` and `identity`, and `--timeout` to bound waiting). The feed is built from `activity.jsonl` in the turn directory: tool names, paths relative to the turn's cwd (the file name only when outside it) and short command prefixes, never tool output or file contents; if a target is pruned mid-wait, `dom wait` fails fast with exit 1 while other finished sessions remain readable via `dom logs` / `get_session`. `prune` never removes a session with a running turn.

### Wake-up across surfaces

`dom` never sends MCP completion notifications. Instead, interactive harnesses are expected to wake the calling model when a background `dom wait` shell task exits (unverified in live sessions; see matrix below).

Every turn response carries an `identity` (`<label> · <provider> <model> <effort>`, or the same with the first 40 characters of the prompt when the session has no label). In Claude Code the caller is told to pass it as the background task's description (the `Bash` `description`), so the collapsed task row shows who is working (unverified in live sessions). Antigravity `run_command` has no description field, so there the first line of `dom wait` output names the turn.

| Surface | Background `dom wait` wakes caller? | Guidance |
|---|---|---|
| Claude Code CLI | Unverified (expected Yes via `Bash` `run_in_background: true`) | Launch `<dom> wait` in background and end turn |
| Claude Code Desktop (Code tab) | Unverified (expected Yes via `Bash` `run_in_background: true`) | Launch `<dom> wait` in background and end turn |
| Claude Code Remote Control | Unverified (expected Yes via `Bash` `run_in_background: true`) | Launch `<dom> wait` in background and end turn |
| Antigravity CLI | Unverified (expected Yes via `run_command` backgrounding) | Launch `<dom> wait` in background and end turn |
| Antigravity Desktop / IDE | Unverified (expected Yes via `run_command` backgrounding) | Launch `<dom> wait` in background and end turn |
| Antigravity Remote Control | Unverified (expected Yes via `run_command` backgrounding) | Launch `<dom> wait` in background and end turn |
| Print modes (`claude -p`, `agy -p`), Codex, shell-restricted | No | Keep polling `wait_turn` until terminal |

**Mechanisms considered:** `dom wait` as a harness background shell task was chosen because both harnesses are expected to wake the model when a backgrounded shell command exits (unverified; see matrix) and require no harness config-file edits. `Stop` hooks were rejected because a `Stop` hook blocks the model from ending its turn while delegated turns run rather than letting the caller end its turn and waking it later (and neither `claude` nor `agy` provides a dedicated hook install subcommand without bundling a plugin). MCP notifications / resource subscriptions were rejected because they are passive over stdio and do not start a new model turn. Orphan-stopping options (owner lease and cancel-on-disconnect) were deferred so detached turns continue to outlive caller disconnects and restarts by default.

## Using dom from Codex (post-v1, manual)

Codex is a target in v1, not an installed caller. To call dom from Codex, add to `~/.codex/config.toml`:

```toml
[mcp_servers.dom]
command = "/absolute/path/to/dom"
args = ["mcp"]
env_vars = ["DOM_DEPTH", "DOM_PARENT_SESSION_ID", "DOM_MAX_CHILD_PERMISSION"]
```

`env_vars` forwards dom's nesting variables so depth and permission ceilings survive a Codex hop. Then add routing rules to Codex's global instructions: keep Codex / OpenAI work native, and route Claude and Gemini / Antigravity work through the `dom` tools (the routing skills dom installs for Claude Code and Antigravity have the same calling guidance). Use `read-only` by default, always pass the absolute workspace path as `cwd`, page truncated output with `get_session` `offset` / `max_bytes`, and reuse `continue_session` with the stored `session_id` for follow-ups. Also add the no-wake-up rule: dom never notifies Codex when a turn finishes and nothing wakes it later, so it must keep calling `wait_turn` until the status is `completed`, `failed`, `timed_out` or `cancelled` before it ends its turn, or else hand back listing the running `session_id` / `turn_id` and how to collect them (`wait_turn`, or `dom logs <session-id>` in a terminal).

## v1 acceptance checklist (manual)

Automated tests cover the CLI surfaces with mock CLIs, and `go test -tags live ./internal/cli -run Live` smoke-tests install, doctor and uninstall against the real `claude` and `agy` in an isolated `HOME`. The surfaces below need a signed-in session and a person. For each row, run `dom install`, start the surface, send the prompt, and verify the result and that the routing skill is offered.

| Surface | Prompt | Verify |
|---|---|---|
| Claude Code CLI | "Launch a Neon on medium to review README.md" | `dom` tool is called with the agy alias at medium, read-only; result returned; `dom sessions` lists it |
| Claude Code CLI | "Ask Codex to review README.md" | the turn runs on Codex |
| Claude Code, `CLAUDE_CONFIG_DIR` set | same as above | skill and MCP entry come from `$CLAUDE_CONFIG_DIR` and are loaded |
| Claude Code Desktop, Code tab | same as the first row | dom tools are available and the skill is offered |
| Claude Code Remote Control | same as the first row | same result from a phone or browser |
| Antigravity CLI | "Use a different Gemini model on high to review README.md" | routed through `dom`, not a native subagent |
| Antigravity CLI | "Ask Claude Sonnet to review README.md" | the turn runs on Claude |
| Antigravity Desktop / IDE | same as the previous rows | dom tools are available and the skill is offered |
| Antigravity Remote Control | same as the previous rows | same result remotely |
| Any harness | a prompt that delegates to a child that delegates again (3 layers) | depth is enforced at `max_depth` and ceilings hold |
| Any harness | two `workspace-write` turns in one folder | the second is rejected as write-locked; a worktree works |
| Claude Code CLI | ask for a long delegated turn started with `wait_seconds: 0`, and fan out 2+ turns | the model launches background `dom wait <turn_id>` (and `<id1> <id2>` / `--any` for fan-out) using the absolute `dom` path, ends its turn, and wakes automatically to read every result |
| Claude Code Desktop, Code tab | same as above | same background `dom wait` wake-up and fan-out collection in Desktop Code tab |
| Claude Code Remote Control | same as above | same background `dom wait` wake-up and fan-out collection from Remote Control |
| Antigravity CLI | same as above | the model launches background `dom wait <turn_id>` (and fan-out) via `run_command`, ends its turn, and wakes automatically to read every result |
| Antigravity Desktop / IDE | same as above | same background `dom wait` wake-up and fan-out collection in Desktop / IDE |
| Antigravity Remote Control | same as above | same background `dom wait` wake-up and fan-out collection from Remote Control |
| Print mode (`claude -p` / `agy -p`) | ask for a long delegated turn started with `wait_seconds: 0` | the model falls back to `wait_turn` polling until the turn finishes, or ends its turn listing the running `session_id` / `turn_id` |
| Any harness | start a long turn, disconnect and reconnect | the turn survives; `dom logs <session-id>` and `wait_turn` show it |

## Roadmap

1. [#1 — Core engine, configuration, persistent session store, locks, and detached turn runner](https://github.com/kshitijskumar/Dom/issues/1)
2. [#2 — Provider CLI adapters for Claude Code, Antigravity, and Codex](https://github.com/kshitijskumar/Dom/issues/2) *(depends on #1)*
3. [#3 — Local stdio MCP server with hybrid async execution and paginated output](https://github.com/kshitijskumar/Dom/issues/3) *(depends on #1, #2)*
4. [#4 — Ops CLI (install, doctor, session management) and global per-harness routing skills](https://github.com/kshitijskumar/Dom/issues/4) *(depends on #2, #3)*
