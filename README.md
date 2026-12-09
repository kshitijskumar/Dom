# dom

**Use Claude, Gemini/Neon, and Codex models from whichever coding tool you're already in—powered by your existing local subscriptions.**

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

- **Single Go binary + global skills:** One static binary exposes both the local stdio MCP server (`start_session`, `continue_session`, `wait_turn`, `cancel_turn`, `list_sessions`, `get_session` with byte-offset pagination for large outputs) and the human ops CLI (`dom install`, `dom doctor`, `dom sessions`, `dom logs`, `dom cancel`, `dom prune`).
- **Resilient async execution:** Each turn runs in a detached subprocess so long-running turns survive client restarts and Remote Control reconnects with zero always-on daemon; fast turns return in one call while longer turns poll cleanly.
- **Permissions & multi-layer nesting:** Supports `read-only` (fail-closed default), `workspace-write` (guarded by an active-turn-only per-folder write lock; callers pass worktrees for parallel writers), and config-gated `full-access`. Supports nested workflows up to 3 hops (`max_depth = 3`) with explicit child permission ceilings so read-only orchestrators can launch writable workers while leaf reviewers stay boxed in.
- **Zero repo clutter & strict compliance:** Configuration lives in `~/.config/dom/config.toml` (with zero-config defaults) and session transcripts live in `~/.local/share/dom/` (30-day TTL)—nothing is written to your repositories. Invokes only **unmodified official local CLI binaries**, never reading or exporting OAuth tokens or proxying APIs.
- **v1 boundaries:** Claude Code and Antigravity are v1 callers (Codex-as-caller plugs in post-v1 via config only); macOS and Linux are verified in v1; no custom UI, non-coding chat tabs, or workflow-specific coupling.

## Roadmap

1. [#1 — Core engine, configuration, persistent session store, locks, and detached turn runner](https://github.com/kshitijskumar/Dom/issues/1)
2. [#2 — Provider CLI adapters for Claude Code, Antigravity, and Codex](https://github.com/kshitijskumar/Dom/issues/2) *(depends on #1)*
3. [#3 — Local stdio MCP server with hybrid async execution and paginated output](https://github.com/kshitijskumar/Dom/issues/3) *(depends on #1, #2)*
4. [#4 — Ops CLI (install, doctor, session management) and global per-harness routing skills](https://github.com/kshitijskumar/Dom/issues/4) *(depends on #2, #3)*
