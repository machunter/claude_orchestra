# claude-orchestra — MVP architecture (v0.1)

Scope: the MVP from `ux-spec.md`. That means local, owned sessions only, but with a design that adopted sessions (v2) and remote hosts (v3) extend rather than replace.

Checked against the local install: Claude Code 2.1.346 has `--settings <file-or-json>`, `--session-id <uuid>`, and the hook events `PermissionRequest`, `SessionEnd`, the `idle_prompt` notification and the `AskUserQuestion` tool. tmux 3.7c, Go 1.23.

## Overview

```
          ┌──────────── tmux server  (-L orchestra) ────────────┐
          │ win 0: orchestra TUI     win N: claude (session N)  │
          └──────┬───────────────────────────▲──────────┬───────┘
                 │ client protocol            │ send-keys│ hooks run
                 ▼                            │ new-win  ▼
   ┌───────────────────────────────────────────────┐   orchestra hook <event>
   │ orchestrad (daemon)                           │◄── (stdin JSON → socket,
   │  ingest · state machine · approvals · risk    │     waits for decision)
   │  tmux driver · transcript tailer · notifier   │
   │  store (SQLite)                               │──► macOS notifications,
   └───────────────────────────────────────────────┘    tmux status badge
          ▲ reads ~/.claude/projects/**/<session>.jsonl
```

One Go binary, `orchestra`, with subcommands:

| Command | Role |
|---------|------|
| `orchestra` | Ensure daemon + tmux server are running, then attach to the TUI window |
| `orchestra daemon` | The long-running daemon (auto-started; launchd optional) |
| `orchestra hook <event>` | Hook shim that Claude Code calls |
| `orchestra ui` | The TUI itself (runs in tmux window 0) |
| `orchestra status --short` | For the tmux status line: `🔴1 🟠1` |

**Why the daemon is separate from the TUI:** closing the UI doesn't stop tracking, approvals or notifications. More than one UI can connect, and remote hosts later become another event source.

**Language: Go + Bubble Tea.** It ships as a single static binary, which matters because the hook shim must start in milliseconds. Goroutines suit holding many approval requests open at once, and Bubble Tea and Lip Gloss are mature for this kind of TUI. Rust with ratatui would also work; Python with Textual is ruled out for the shim because it starts too slowly.

## Components

### 1. Hook shim: `orchestra hook <event>`
- Reads the hook JSON from stdin, adds `ORCHESTRA_SESSION` from the environment, sends it to `~/.local/state/orchestra/orchestra.sock`, and waits for the reply only on `PermissionRequest`.
- **Fail-open to normal Claude behavior:** if the daemon is unreachable, it gets an error, or the decision is "none", it exits 0 with no output, so Claude shows its normal prompt. It **never** emits allow on any error path.
- Non-blocking events are fire-and-forget (≤ 50 ms budget).

### 2. Session launch (owned)
For a new session the daemon:
1. Picks a UUID. The hooks live in one shared `settings.json` in the state directory, written when the daemon starts.
2. Runs `tmux -L orchestra new-window -d -P -n <name> -c <cwd> -e ORCHESTRA_SESSION=<id> -e ORCHESTRA_HOME=… claude --session-id <id> --settings <file> [--model …] [--permission-mode …] -- "<first prompt>"`. The arguments go to tmux as an argv, never through a shell, so prompt text cannot inject commands.

This approach has three advantages:
- **No edits to `~/.claude/settings.json`.** Hooks from `--settings` merge with the user's own settings.
- **No mapping needed.** `--session-id` makes the Claude session id and the orchestra id the same.
- **The transcript path comes in hook input.** The `transcript_path` field arrives with the first event.

Hooks registered: `SessionStart, UserPromptSubmit, PreToolUse, PostToolUse, PostToolUseFailure, PermissionRequest, Notification, Stop, StopFailure, SessionEnd`. `PermissionRequest` gets `timeout` = approval_timeout + 60 s.

### 3. State machine (daemon)
Per session, driven by events and timers:

| Input | → State | Notes |
|-------|---------|-------|
| SessionStart / UserPromptSubmit | Working | |
| PreToolUse | Working | `activity` = one-line summary of the tool and its input |
| PermissionRequest `AskUserQuestion` | Asking | options parsed for `1`–`9` reply keys |
| PermissionRequest (other tools) | Blocked | held; see Approvals |
| transcript `[Request interrupted by user]` | Done | Escape or a native "No" fire **no** Stop (F4) |
| no SessionStart ~3 s after spawn + pane shows trust dialog | Asking ("Trust folder?") | F5, F12; answered only with your explicit OK |
| Working, no event for 5 s, pane lacks "esc to interrupt" twice in a row | Done ("interrupted") | F10/F11: interrupted before any output |
| UserPromptSubmit not sent by you | Working | Claude starts turns itself after background jobs (F6) |
| PostToolUse | Working | digest counters; error-streak counter for stall detection |
| Stop | Done, or Asking | Asking if the last assistant message ends in a question or numbered choices (heuristic, from the transcript) |
| Notification `permission_prompt` | (no change) | confirms the native prompt is visible |
| Notification `idle_prompt` | (hint only) | unreliable, fired before Stop once (F7) |
| transcript: background shell (`backgroundTaskId`) or agent (`async_launched`) result | (adds a task) | Done/Idle → Background |
| Stop with background tasks running | Background | unless it ends in a question (Asking). Tasks missing from the hook's `background_tasks` are dropped first |
| transcript `<task-notification>` for the task id, or a `TaskStop` result naming it | (drops it) | last one → Done; Claude then starts a turn itself (F6) |
| SessionStart `startup`/`resume` | (drops all tasks) | a new Claude process; `compact` keeps them. Tasks with no news for 24 h are dropped |
| SessionEnd / tmux window gone | Ended | |
| timer: no events for N min while Working, error-streak ≥ 5, ctx ≥ 90% | Stalled | |
| user `m` or detaching from a Done session | Idle | D6 |

Transitions are pure functions (`state, event → state, effects`) so they can be table-tested without tmux or Claude.

### 4. Approvals
Verified in the spikes (see `spike-results.md` F1–F3). Claude shows its own permission prompt in the pane *while* the hook waits, and the first answer wins.
```
hook ──PermissionRequest──► daemon: classify risk, hold connection, state=Blocked
   user a/A/R (normal)   → reply allow  (+ rule from permission_suggestions for A/R)
   user d + reason       → reply deny{message}; Claude reads the reason
   user ⏎ attach         → nothing to release: the native prompt is already on screen
   user ! + "yes"        → reply allow  (risky override, logged)
   approval_timeout (D5) → shim exits with no output; row label "waiting in session"
   shim socket closes    → answered in the pane (or interrupted); clear Blocked
```
- **Risky requests disable `a`/`A`/`R`, both in the TUI and in the daemon.** The daemon rejects them too, so a UI bug can't bypass the rule. Deny still works from the list.
- **`AskUserQuestion` also arrives here,** with its options. The row becomes 🟠 Asking, the options appear in the detail pane, and `1`–`9` send the digit to the pane.
- Hook `timeout` = approval_timeout + 60 s (holding 95 s was verified). If Claude kills the hook, its late answer is ignored, which is safe.

### 5. Risk classifier
`(tool_name, tool_input, cwd) → normal | risky (reason)`.
- Bash: tokenize the command, including `&&`, `;`, pipes and `sh -c`, and match against patterns from the default list plus `[risk]` config.
- Write/Edit: risky if the path is outside the cwd or worktree, or matches the secrets globs.
- Overrides from `[[risk.override]]` are checked last and flag the row 🔓.
- **Unparseable means risky.** This is a pure package with a large test table.

### 6. tmux driver
Runs commands through a `Runner` interface (`exec` locally, `ssh host` in v3):
- Spawn: `new-window`
- Attach: `select-window`, since the TUI lives in the same tmux server
- Reply: `send-keys -l <text>` then `Enter`
- Interrupt: `send-keys Escape`
- Kill: `kill-window`
- Liveness: `list-windows -F`

Orchestra's tmux server uses its own config, which binds **`F12` → back to the TUI window** (and shows the status badge). The user's own tmux config is not touched.

### 7. Transcript tailer
Follows each session's JSONL file. It provides:
- the activity log for the detail pane
- the last assistant text (for Stop → Asking)
- token usage, giving cost and context %
- the files edited (for the "since you last looked" digest and, later, conflict detection)

It must tolerate unknown record types, because the transcript format isn't a stable API.

### 8. Store
SQLite at `~/.local/state/orchestra/orchestra.db`. Tables:
- **sessions:** id, host, name, goal, cwd, branch, owned, state, state_since, acked_at, cost
- **events:** append-only and trimmed
- **audit:** every approval, deny and override, with who and when

On daemon restart, it reconciles the database with `tmux list-windows`. Held approvals are lost, but their hooks get the fail-open path, so Claude shows its own prompt.

### 9. Client protocol (TUI ↔ daemon)
Newline-delimited JSON over the same unix socket.
- `subscribe` → snapshot + deltas
- Commands: `approve{id,scope}`, `deny{id,reason}`, `override{id}`, `reply{session,text}`, `interrupt`, `kill`, `spawn{cwd,name,prompt,model,worktree}`, `ack`, `rename`
- Every session is keyed `(host, id)` from day one (D4).

### 10. Notifier
On entering Blocked or Asking, events are batched in a 10 s window and sent via `osascript -e 'display notification …'`, which needs no extra install. It also refreshes the tmux status line.

### 11. Links from other tools
A tool that runs work for a session can have it shown on that session's row. It keeps one file per piece of work, `$ORCHESTRA_HOME/links/<tool>-<name>.json`:

```json
{"session": "<session id>", "label": "eval-order-1", "state": "running", "detail": "step 2", "pid": 1234}
```

- `session` is `$ORCHESTRA_SESSION`, which orchestra sets in every session it starts and which survives `/clear`. Claude's own `$CLAUDE_CODE_SESSION_ID` is the same id until `/clear`. `session` and `label` are required.
- `state` is any short word; `running` is the normal one and is not spelled out. With a `pid` that no longer exists, the state shows as `process gone`.
- Write to a temporary name (starting with `.`), then rename. Delete the file when the work is no longer of interest. The daemon rereads the folder on every tick (2 s).
- The files are only displayed. They hold at most 4 KB, and the first 200 are read.

For the other direction, `orchestra list --json` (or `{"type":"list"}` and a newline on `orchestra.sock`) gives every session's `id` and `name`.

## Layout

```
cmd/orchestra/        main, subcommands
internal/hook/        shim
internal/daemon/      server, sessions, approvals
internal/state/       pure state machine + tests
internal/risk/        classifier + rule tables + tests
internal/tmux/        Runner, driver
internal/transcript/  JSONL tailer
internal/store/       SQLite
internal/ui/          Bubble Tea views
internal/proto/       wire types
```

## Spikes before building (de-risking) — done, see `spike-results.md`

| # | Question | Method |
|---|----------|--------|
| S1 | Exact `PermissionRequest` input and output: allow, deny with message, and "no decision" falling back to Claude's prompt | Hook that logs stdin and returns each variant |
| S2 | Does a hook `timeout` of ~11 min hold, and what does Claude do when it expires? | Sleeping hook |
| S3 | Do `--settings` hooks merge with the user's hooks rather than replacing them? | Two hooks writing marker files |
| S4 | Are `send-keys` text + Enter and Escape reliable in Claude's TUI, including multi-line text and the AskUserQuestion picker? | Manual tmux test |
| S5 | Stop → Asking heuristic: how often do the transcript's last messages fool it? | Replay existing transcripts in `~/.claude/projects` |

All five are small. S1–S3 decide whether the approval design holds as written.

## Build order

1. ~~Spikes S1–S5.~~ Done.
2. ~~**Shim + daemon + state machine + minimal transcript tailer (interrupt detection, F4), with event logging only.**~~ Done and verified on live sessions; `orchestra list [--watch]` shows state. Not yet built: approvals from clients, and SQLite (state is in memory, plus the `events.jsonl` log).
3. ~~**tmux spawn (with trust-dialog detection), attach and F12 back, plus the TUI list and detail pane.** Add the quiet-pane check for early interrupts (F10).~~ Done and verified live. Running `orchestra` starts the daemon and the tmux server (with its own `tmux.conf`) and attaches; `orchestra new` spawns from the shell. TUI keys so far: `⏎ tab j/k g/G m n q`. Returning from a window acks a Done session (D6, via focus events). A window that closes marks its session Ended. Not yet built: replying to the trust dialog from the list (step 5), and the `/` filter.
4. ~~**Approvals and the risk classifier,** plus the audit log.~~ Done and verified live (F14–F17). `internal/risk` classifies Bash (its own lexer: quotes, `$(…)`, backticks, heredocs, `sh -c`, pipes) and file tools. `decide{session,request,behavior,scope,message,override}` is the client message. The daemon enforces D3, and decisions go to `audit.jsonl` (SQLite still to come). Not yet built: `[risk]` config (`extra_risky`, persistent overrides and their 🔓 marker); the defaults are in code.
4b. ~~**`orchestra upgrade`.**~~ Done and verified live, starting from the `ce94eea` daemon. The daemon saves sessions on exit and recovers them from tmux on start; see the ux-spec "Upgrading" section. The new-session form gained a permission-mode field.
5. ~~**Reply (send-keys; bracketed paste for multi-line), picker digits, interrupt, kill; notifications; status badge.**~~ Done and verified live on 2.1.348 (F18–F21). New client messages: `reply{id,text}`, `pick{id,option}`, `interrupt{id}`, `kill{id}`. The daemon reads the screen before typing and refuses when a dialog is up. A presenter goroutine sets the tmux badge and window dots and sends notifications, so neither tmux nor osascript holds up the daemon. Not yet built: the trust answer for adopted sessions, the bell, and clickable notifications.
6. **Full tailer: cost, context %, digest.**

## Later extension points

- **v2, adopted sessions:** `orchestra install-hooks` adds the same hooks to `~/.claude/settings.json`. Events without `ORCHESTRA_SESSION` register as `owned=false`. Their risky requests are released immediately, and the tmux actions are disabled.
- **v3, remote hosts:** an ssh `Runner`, plus forwarding the event socket back with `ssh -R`. On disconnect, held requests fail open to Claude's own prompt.
