<div align="center">

# dom

**Bring every model family into the coding agent you're already using — powered by your existing local subscriptions.**

<img src="https://media.giphy.com/media/amg2hcfGDkKt4Q3DpF/giphy.gif" width="420" alt="Dominic Toretto — Family" />

Named after Dom because your coding agent shouldn't be stuck with just one model **family**.<br />
Let **Claude**, **Gemini (Antigravity)**, and **Codex** work together as one crew — right from your current session.

**macOS & Linux** · **Single Go Binary** · **Zero Extra API Keys** · **No Repo Clutter**

</div>

---

## Why `dom`?

Start a session in Claude Code and you're locked into Claude. Start one in Antigravity and subagents are locked to your active Gemini model and effort. Whenever you want a second opinion from another provider — or want to pair models with different strengths — you end up copy-pasting between terminals or paying for extra pay-per-token API keys.

**`dom` removes that wall.** Stay in whichever coding tool you already have open (CLI, Desktop app, IDE, or Remote Control) and ask naturally for another model family to review, verify, debate, or take over a task — powered entirely by the local `claude`, `agy`, and `codex` logins you already have.

| Where you start | Stays native | Routes through `dom` |
|---|---|---|
| **Claude Code** *(CLI, Desktop, Remote Control)* | Claude models | Antigravity (`agy`) & Codex (`codex`) |
| **Antigravity** *(CLI, Desktop/IDE, Remote Control)* | Active Gemini model + effort | Different Gemini model/effort, Claude, or Codex |
| **Codex** *(manual setup)* | Codex / OpenAI models | Claude & Antigravity (`agy`) |

### What you get day-to-day

- **Your existing subscriptions:** Runs your local `claude`, `agy`, and `codex` CLIs directly — no API keys, no proxies, no extra billing.
- **Natural model & effort control:** Ask in plain English (*"ask Neon on medium"*, *"have Codex double-check this"*) using friendly aliases or exact provider model IDs.
- **Real multi-turn conversations:** Keep talking to the same delegated session across follow-up rounds instead of starting cold every time.
- **Zero extra UI:** Works right inside Claude Code and Antigravity — locally, in Desktop/IDE, or from your phone over Remote Control.
- **Safe by default:** Delegated tasks start `read-only` unless file edits are needed, and per-folder write locks prevent parallel writers from colliding.
- **Smart native routing:** Never gets in the way when your current tool can already handle the request natively.

---

## See It in Action

### 1. Get a fast second opinion

You're in Claude Code on Opus (at your desk or on Remote Control) and you say:

> *"Review this design doc and extract the checklist, then launch Neon on medium to verify every item against the codebase."*

```text
You (Claude Code · Opus)
  ├── 1. Opus reads the doc and pulls out the checklist
  ├── 2. Delegates verification to Antigravity (Neon · medium · read-only) via dom
  ├── 3. Waits in the background while Neon inspects the repo
  └── 4. Reports Neon's findings right back inside your Claude Code session
```

### 2. Run a multi-model crew across rounds

Multi-agent workflows can treat `dom` as a simple building block without baking workflow logic into `dom` itself:

```text
Orchestrator (Claude Code · Sonnet)
  ├── Architect     ──▶ Antigravity (Neon · medium)     [reused across revision rounds]
  ├── Plan Reviewer ──▶ Codex (medium)                  [independent model family]
  └── Implementer   ──▶ Native Claude subagent (Sonnet) [stays native]
```

### 3. Watch live progress from your terminal

Longer turns stream sanitized milestones (first file edits, test/build runs, failures, child turns, assistant progress messages) without dumping noisy tool output:

```bash
$ dom wait sess_01abc-1
▶ architect · agy gemini-3-pro medium · turn sess_01abc-1
  edited internal/engine/start.go
  ran go test ./...
  ✓ completed in 42s · 8 tools · 1 file edited · tests passed
```

---

## Quick Start

### Prerequisites

- **macOS or Linux** *(clean OS seams are kept for future Windows support)*
- **Go 1.27+** to build from source
- At least one signed-in local coding CLI: `claude`, `agy`, or `codex`

### 1. Build and place the binary

Put `dom` in a stable location (like `~/.local/bin/dom`). `dom install` records its absolute path so Desktop and IDE apps—which start with a minimal `PATH`—can always find it.

```bash
git clone https://github.com/kshitijskumar/Dom.git
cd Dom
go build -o ~/.local/bin/dom ./cmd/dom
```

*(Make sure `~/.local/bin` is on your `PATH`.)*

### 2. Wire `dom` into your coding tools

```bash
dom install
```

This auto-detects Claude Code and Antigravity, registers the `dom mcp` server through their own CLIs, installs the `dom-routing` skill for each, and creates a commented starter `~/.config/dom/config.toml` (without overwriting an existing one).

> Want to preview first? Run `dom install --dry-run`. Target a single harness with `--claude` or `--agy`.

### 3. Check your setup

```bash
dom doctor
```

`dom doctor` verifies the binary, config, data directories, harness registrations, routing skills, and each provider CLI's install & sign-in status.

### 4. Try it out

Open Claude Code or Antigravity and try a prompt:

- *"Ask Codex to review my latest diff for edge cases."*
- *"Launch Neon on medium to verify the API contract in `internal/mcpserver`."*
- *"Ask Claude Sonnet to suggest a simpler structure for this package."*

---

## Configuration & Aliases

`dom` works out of the box with zero configuration. Models are discovered dynamically from local CLIs (`agy models`, `codex debug models`) with a 1-hour cache in `~/.local/share/dom/models-cache.json` that automatically invalidates when a CLI binary changes.

Resolution order:
1. Explicit `provider` or `provider:model` prefix (e.g. `agy:claude-opus-5-5`)
2. User `[aliases.*]` entries in `~/.config/dom/config.toml`
3. Evergreen CLI-native aliases (`opus`, `sonnet`, `haiku`, `fable` for `claude`; `codex` for `codex`)
4. Discovered catalog exact IDs and dynamically derived short names (e.g. `neon`, `carbon`, `hydrogen`, `helium`, `astra`, `sol`, `terra`, `luna`)
5. Prefix conventions (`claude-*` → `claude`, `gemini-*` → `agy`, `gpt-*`/`o1*`/`o3*`/`o4*`/`codex*` → `codex`)
6. One rate-limited live catalog refresh (60s per-provider cooldown)

Cross-provider overlap (such as `claude-*` models also listed by `agy`) always routes to the native provider unless you explicitly pass `provider`, use `provider:model`, or define a `[aliases.*]` entry. Run `dom models` or call the `list_models` MCP tool to inspect available models and supported effort tiers.

To customize defaults or define personal aliases, edit `~/.config/dom/config.toml`:

```toml
# Effort when a request doesn't specify one: low, medium, high, or max
default_effort = "medium"

# Wait before returning a running handle (seconds)
default_wait_seconds = 25

# Hard limit per turn (seconds)
default_timeout_seconds = 900

# Max dom-in-dom nesting depth
max_depth = 3

# Retention window for idle sessions (days)
retention_days = 30

# Friendly model aliases — e.g. "ask neon on medium"
[aliases.neon]
provider = "agy"
model = "gemini-3-pro"
effort = "medium"

# Optional: pin a specific CLI binary instead of searching PATH
# [providers.claude]
# binary = "/path/to/claude"
```

---

## CLI Reference

`dom` is a single binary that serves both as the MCP server (`dom mcp`, started by your harness) and as an ops CLI for humans:

| Command | What it does |
|---|---|
| `dom install [--claude] [--agy] [--dry-run]` | Register `dom mcp` and install routing skills for detected harnesses |
| `dom uninstall [--claude] [--agy] [--dry-run] [--purge]` | Remove registrations & skills (`--purge` also deletes session data; keeps `config.toml`) |
| `dom doctor [--json]` | Check binary, config, harness registrations, and provider CLI logins |
| `dom models [--refresh] [--json]` | List configured aliases, evergreen aliases, discovered models/efforts, and prefix conventions |
| `dom sessions [--cwd DIR] [--status S] [--provider P] [--json]` | List delegated sessions |
| `dom logs <session-id> [--turn N] [--offset B --max-bytes B] [--raw]` | Read clean turn output (or `--raw` CLI output) with optional slicing |
| `dom wait [--all \| --any] [--timeout D] [--json] <id>...` | Block until one or more sessions/turns finish, with a live activity feed |
| `dom cancel <session-id\|turn-id> [--no-cascade]` | Stop a running turn (and its child turns by default) |
| `dom prune [--older-than D \| --session ID] [--dry-run]` | Clean up old or specific idle sessions |
| `dom version` | Print the installed version |

---

## Under the Hood

```mermaid
flowchart LR
    H["Harness (Claude Code / Antigravity)"] --> R["Global Routing Skill"]
    R -->|"Native match"| N["Native Subagent"]
    R -->|"Cross-provider or custom model/effort"| M["dom mcp (stdio MCP)"]
    M --> W["Detached Turn Runner"]
    W --> C["claude / agy / codex"]
    W --> S["Local Store (~/.local/share/dom/)"]
```

- **Single binary, shared store:** One static Go binary runs both the local stdio MCP server (`start_session`, `continue_session`, `wait_turn`, `cancel_turn`, `list_sessions`, `get_session` with byte-offset pagination, `list_models`) and the human CLI against the same local store.
- **Detached turns, zero daemon:** Every turn executes in its own detached subprocess. Long-running work survives client restarts and Remote Control disconnects without running an always-on background daemon.
- **Hybrid async & background wake-up:** Fast turns finish and return in a single MCP call. For longer turns, `dom` returns a running handle (`session_id`, `turn_id`, `identity`); interactive Claude Code and Antigravity sessions can background `dom wait <turn_id>` so the harness wakes the calling model when the turn finishes, while non-interactive surfaces (`claude -p`, `agy -p`, Codex) poll `wait_turn`.
- **Live activity feed:** The runner records sanitized milestones (tool names, relative paths, short command prefixes, and single-line truncated assistant progress messages — never file-read contents or raw tool output) to `activity.jsonl`, powering `dom wait`'s live progress feed and summary footer.
- **Permissions, write locks & nesting:**
  - `read-only` is the fail-closed default. On **Claude** and **Antigravity (`agy`)**, `read-only` disables shell access (so commands like `git diff`, `git log`, or `ls` are unavailable); use `workspace-write` when a task needs shell commands (remembering that only one active `dom` writer can hold a folder's write lock at a time — use separate git worktrees for parallel or nested writers) or include the command output in the prompt. **Codex** uses `--sandbox read-only`, so read-only shell commands work there.
  - `workspace-write` acquires an active-turn-only per-folder write lock so two writers never clobber the same directory (give parallel writers separate git worktrees).
  - `full-access` is disabled unless explicitly enabled via `allow_full_access = true`.
  - Nested delegation works up to `max_depth = 3` with explicit `max_child_permission` ceilings, so a read-only orchestrator can spawn writable workers while keeping leaf reviewers boxed in.
- **Clean boundaries & strict compliance:** Config lives in `~/.config/dom/config.toml` and session transcripts in `~/.local/share/dom/` (30-day TTL) — nothing is ever written into your repositories. `dom` invokes only **unmodified official local CLI binaries** and never reads OAuth tokens or proxies provider APIs.

<details>
<summary><strong>Where <code>dom install</code> puts files</strong></summary>

`dom install` never hand-edits harness config files — it registers itself using each tool's own CLI (`claude mcp add-json --scope user` and `agy mcp add`):

- **Claude Code skill:** `~/.claude/skills/dom-routing` (`$CLAUDE_CONFIG_DIR` is honored when set)
- **Antigravity skill:** `~/.gemini/config/skills/dom-routing`
- **Antigravity MCP config:** `~/.gemini/config/mcp_config.json` (managed via `agy mcp add`)
- **`dom` config:** `~/.config/dom/config.toml`
- **`dom` session store:** `~/.local/share/dom/`

</details>

<details>
<summary><strong>Using <code>dom</code> from Codex (manual setup)</strong></summary>

Codex is a built-in target in v1 and can also call `dom` with a small manual config. Add the following to `~/.codex/config.toml`:

```toml
[mcp_servers.dom]
command = "/absolute/path/to/dom"
args = ["mcp"]
env_vars = ["DOM_DEPTH", "DOM_PARENT_SESSION_ID", "DOM_MAX_CHILD_PERMISSION"]
```

`env_vars` preserves `dom`'s nesting depth and permission ceilings across a Codex hop. Then add routing guidance to your Codex global instructions: keep Codex/OpenAI work native, route Claude and Gemini/Antigravity requests through `dom` (`read-only` by default, absolute `cwd`, reuse `continue_session` for follow-ups, page truncated outputs with `get_session`), and keep polling `wait_turn` until a terminal status (`completed`, `failed`, `timed_out`, `cancelled`) since nothing wakes Codex automatically after its turn ends.

</details>

---

## Development

```bash
# Run unit and integration tests (uses mock CLIs)
go test ./...

# Live smoke test against real local claude & agy CLIs in an isolated HOME
go test -tags live ./internal/cli -run Live
```
