---
name: dom-routing
description: Use when the user asks for a task to run on a specific model or effort, or on another provider (for example a different Gemini model or effort, a Claude model, Codex or an OpenAI model, or "get a second opinion from another model"). Decides between a native subagent and the dom MCP tools.
---

# Routing work with dom

dom delegates a task to a local provider CLI (claude, agy, codex) in a detached background turn and keeps the conversation so you can continue it.

## Where to run it

- Use a native subagent only when both the requested model and the requested effort equal the active session's.
- A different Gemini model, a different effort, Claude, or Codex / OpenAI: use the dom MCP tools.
- Never silently run on the inherited model when the user asked for another one. If you cannot match the request to a provider, ask.

## Calling dom

- Discovering models: call `list_models` to see configured aliases, evergreen aliases, dynamically discovered provider models (with supported efforts and derived short names), and prefix conventions.
- Model: pass a configured alias or discovered short name (for example `neon`), an evergreen alias (`opus`, `sonnet`, `haiku`, `fable`, `codex`), an exact model ID, or `provider:model` shorthand (for example `agy:claude-opus-5-5`) to route explicitly across providers. You can also pass `provider` separately.
- `cwd`: always the absolute path of the workspace.
- Permissions: `read-only` by default. Use `workspace-write` only when the task must edit files or run tests. Only one writer may use a folder at a time, so give parallel writers separate worktrees. Set `max_child_permission` only when a read-only orchestrator must launch writable children.
- Waiting: the default `wait_seconds` is fine for short work. Pass `wait_seconds: 0` to fan out several turns. Use `wait_turn` for long turns.
- Output: when a result says `truncated`, page the rest with `get_session` using `offset` and `max_bytes`.
- Follow-ups and later rounds: call `continue_session` with the stored `session_id` instead of starting cold.
- Runaway turns: stop them with `cancel_turn`.
- Workflows: a workflow may store and reuse `session_id` across rounds. dom has no workflow-specific behaviour.

## Waiting for results

dom never notifies you over MCP when a turn finishes.

- **Interactive sessions (CLI, Desktop/IDE, Remote Control):** when `start_session` or `continue_session` returns `status: "running"`, launch the exact `<dom> wait <turn_id>` command shown in `running_hint` (or the MCP server instructions, using its absolute path so Desktop/IDE minimal `PATH` works) with `run_command` in the background (short `WaitMsBeforeAsync`, e.g. `500`; `run_command` has no description field, but the first line of `<dom> wait` output names the turn by its `identity`), and then end your turn. Antigravity is expected to wake you when the background task exits; if you are not woken, or if woken with `interrupted` or `wait timed out` (exit 1), relaunch `<dom> wait` or fall back to `wait_turn`.
- **Fan-out:** pass all running IDs to one background command (`<dom> wait <id1> <id2> ...`) to wake when all finish, add `--any` to wake as soon as the first finishes (and after an `--any` wake, relaunch `<dom> wait` for the handles still running), or launch one background `run_command` per handle.
- **Fallback (print mode `agy -p`, or when shell execution is unavailable):** nothing wakes you later — keep calling wait_turn until status is `completed`, `failed`, `timed_out` or `cancelled` before you end your turn (for fan-out, loop `wait_turn` over every running handle).
- **Handing back early:** if you must hand back while turns are still running, list their `session_id` / `turn_id`, say they are still running, and say how to collect them (`wait_turn`, or `dom logs <session-id>` in a terminal).
