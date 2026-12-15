# claude-orchestra — UX spec (v0.1)

One TUI to manage many concurrent Claude Code sessions. Built as an **attention inbox**:
the scarce resource is the user's attention, and the worst failure is an agent idling
on a 2-second approval.

## Decisions

| # | Decision | Implication |
|---|----------|-------------|
| D1 | Support both **owned** and **adopted** sessions; owned first | MVP = sessions spawned by orchestra. Adopted = observe + approve via hooks, later. |
| D2 | tmux is an accepted dependency | Owned sessions live in a dedicated tmux server (`tmux -L orchestra`). Attach/reply/interrupt go through tmux. |
| D3 | Risky actions require attaching, unless overridden | Risk classification is a core feature, not a hint. See "Risk policy". |
| D4 | MVP is local; remote later | Session identity includes a `host` field from day one, so remote is an extension and doesn't need a rewrite. |

## Session model

- **Owned**: started from orchestra, so it runs in orchestra's tmux. Full control: watch, approve, reply, interrupt, attach.
- **Adopted** (post-MVP): any `claude` process that has orchestra's hooks installed. Watch and approve/deny (non-risky) only. Its "attach" falls back to "hand the prompt back to Claude's native prompt in its own terminal".

Fields: `id, host, name, goal, cwd, branch/worktree, state, state_since, current_activity, ctx_pct, cost, owned:bool`.

## States (sorted by urgency)

| | State | Trigger |
|---|---|---|
| 🔴 | Blocked | Permission request pending |
| 🟠 | Asking | Turn ended with a question or choices, or a plan awaits approval |
| 🟡 | Done | Turn ended, unacknowledged |
| 🟣 | Stalled | No progress for N min, the same tool failing ≥5×, rate-limited, or ctx ≥ 90% |
| 🟢 | Working | Tool running or generating |
| ⚪ | Idle | Done + acknowledged, or parked |

Time-in-state is always shown; Blocked/Asking rows escalate visually with age.

## Main screen

```
 claude-orchestra                       5 sessions · 2 need you · $4.12 today
─────────────────────────────────────────────────────────────────────────────
  🔴 api-auth      ~/work/api  feat/oauth    Bash: git push --force   ⚠ 3m12s
  🟠 docs-rewrite  ~/work/site main          "Split into 2 pages?"     1m40s
  🟢 flaky-tests   ~/work/api  fix/flaky     Edit tests/db.spec.ts      0m08s  ctx 61%
  🟢 refactor-ui   ~/work/web  wt/ui-ref     Running vitest (42/118)    0m31s
  ⚪ spike-redis   ~/lab/redis               finished 2h ago
─────────────────────────────────────────────────────────────────────────────
 ▸ api-auth · goal: "Add OAuth login with Google"
   ⚠ RISKY  git push --force origin feat/oauth
     why: force-push rewrites remote history
   recent:  ✓ Edit src/auth/google.ts (+84 −3)  ✓ Bash npm test (212 passed)
─────────────────────────────────────────────────────────────────────────────
 [⏎]attach to review  [d]eny  [r]eply  [tab]next-needy  [!]override  [?]
```

## Risk policy (D3)

Three tiers. Claude Code's own allow rules still apply first: anything it allows never reaches orchestra.

| Tier | Examples (defaults, configurable) | In orchestra |
|------|-----------------------------------|--------------|
| **Normal** | edits inside the repo, test/build commands, git commit, reads | `a` approve once · `A` always (session) · `R` always (repo rule) · `d` deny + reason |
| **Risky** | `rm -r`, `git push` (esp. `--force`), `reset --hard`, `clean -f`, writes outside cwd, `.env`/secrets/keys, `sudo`, package publish, migrations/DB writes, `curl`/`wget` with POST or piped to sh, `docker system prune`, deleting branches | `a` disabled. `⏎` attaches with the request in view; approve there. `d` deny always available from the list. |
| **Override** | user-defined | `!` then type `yes` to approve a risky action without attaching (one-off). Persistent overrides live in config (per repo + pattern), shown with a 🔓 marker on the row. |

Built so far (step 4):
- The detail pane shows the full command or path under the request. Risky requests show `⚠ RISKY <why>`. The footer lists only the keys that work for the selected request: `A`/`R` appear only when Claude offered a rule.
- `A`/`R` use the rule Claude itself suggested (`permission_suggestions`), written to the session or to the repo's `.claude/settings.local.json`. They never carry over mode changes. If Claude offered no rule, the list says so and suggests `a`.
- `d` asks for an optional reason in the footer. Claude receives it as `The user denied this in orchestra. Their reason: “…”` (F14).
- `!` on a risky request asks you to type `yes`, and approves that one call only.
- After a decision, if that session has nothing else held, the selection moves to the next session that needs you.
- A request past `approval_timeout` can't be answered from the list. Keys explain "waiting in the session: ⏎ to answer it there".

Adopted sessions: risky requests are passed through to Claude's native prompt in its own terminal, and orchestra shows "approve in its terminal".

Config sketch (`~/.config/orchestra/config.toml`):

```toml
[risk]
extra_risky = ["terraform apply*", "kubectl delete*"]

[[risk.override]]
repo = "~/lab/*"
allow = ["git push*"]   # sandbox repos: push without attaching
```

## Keys

| Key | Action |
|-----|--------|
| `tab` / `shift-tab` | Next / previous session that needs you (Blocked → Asking → Done) |
| `j/k`, `/` | Move, filter |
| `⏎` | Attach (tmux full screen); detach key returns to the list |
| `a` / `A` / `R` | Approve once / session / repo rule (non-risky only) |
| `d` | Deny with a one-line reason (sent to Claude) |
| `space` | Toggle diff preview for edit requests |
| `r` | Inline reply; `1`–`9` picks a numbered option; `ctrl-e` opens `$EDITOR` |
| `x` / `K` | Interrupt (Esc) / kill (with confirmation) |
| `m` | Mark seen (Done → Idle) |
| `n` | New session wizard |
| `e` | Rename / edit goal |
| `!` | Risky override (typed confirmation) |
| `q` | Detach; everything keeps running, `orchestra` brings the list back |
| `Q` | Shut down orchestra and close every session (see "Shutdown and restore") |
| `ctrl-r` / `ctrl-x` | Restore / forget the sessions the last shutdown closed (only while the banner shows) |

## New-session wizard (`n`)

1. Folder (fuzzy over recent repos)
2. Worktree? Defaults to yes if another live session already uses this checkout
3. Name (optional; otherwise auto-named from the prompt)
4. First prompt (inline or `$EDITOR`)
5. Advanced, collapsed: model, permission mode

## Shutdown and restore

`Q` in the list, or `orchestra shutdown`, closes orchestra's tmux server (every owned session) and stops the daemon.

- **Confirmation scales with what you would lose.** Nothing busy: `y/n`. Any session Working, Starting or Blocked: type `yes`, as for the risky override. The CLI refuses busy sessions without `--force`.
- **Not from inside.** `orchestra shutdown` run from a terminal inside orchestra (an owned session, or its tmux) would close itself, so it refuses without `--force` and points to `Q`.
- **Nothing is lost.** Before closing, the daemon saves the open owned sessions (name, goal, folder, model, mode, transcript) to `closed.json`. The next list shows a banner: `↺ 3 closed at last shutdown: api-auth, docs, … ctrl-r restore · ctrl-x forget`. `orchestra restore [--forget]` does the same from the CLI. The CLI shutdown also prints each `claude --resume <id>`.
- Restore uses `claude --resume <id>`, keeping the id. A session with no transcript never got a prompt and cannot be resumed, so it starts fresh with the same name and settings. A session that fails to restore (its folder is gone, for example) stays on the list. An unrestored list survives later shutdowns, which add to it.

## Upgrading without losing sessions

`orchestra upgrade` (after `go build -o orchestra ./cmd/orchestra`) switches to the new binary while every Claude session keeps running:
1. It stops the running daemon (SIGTERM; the daemon is found by who owns the socket and checked to be an orchestra daemon) and waits for the process to exit. On exit the daemon saves its sessions to `sessions.json`.
2. It starts the new daemon. That daemon rebuilds sessions from orchestra's tmux windows (`@orchestra_id`, or the `claude --session-id/--resume` command a window started with), merging in `sessions.json` when present. So it also works from a daemon that saved nothing.
3. It restarts the list in window 0 and prints which sessions are still running.

A request held during the swap falls back to Claude's own prompt and shows as "waiting in session", like after `approval_timeout` (D5). With no saved state, a session showing Claude's permission prompt on screen comes back 🔴 "permission prompt in the session". Without that, the session would look idle while it waits for you.

## Awareness features

- **Goal line** per session (from the first prompt, editable).
- **Since you last looked**: a mechanical digest from tool events (files edited, test result deltas, commits). An LLM summary is opt-in.
- **Conflict warning**: two sessions writing the same file in the same checkout.
- **Stall detection**: see the Stalled state above.
- **Notifications**: a macOS notification on → Blocked/Asking (batched, 10s window), a tmux status badge `🔴1 🟠1`, plus a bell.
- **Cost**: per session + the day's total in the header.

## Remote (post-MVP, D4)

Feasible over tmux + ssh:
- Control: `ssh host tmux -L orchestra send-keys / capture-pane / new-window`; attach = `ssh -t host tmux -L orchestra attach -t <win>`.
- Events: hooks on the remote host write to a local socket that is forwarded back with `ssh -R` (or that orchestra tails over ssh).
- Blocking approvals over the tunnel need a timeout rule. On disconnect, fall back to Claude's native prompt, never auto-approve.
- UI: a host column or grouping; one orchestra view across machines.

## Phases

- **MVP (local, owned)**: tmux-backed spawn, hooks → daemon state machine, inbox list + detail pane, `tab`, approve/deny with risk tiers, attach, reply, interrupt, notifications.
- **v2**: adopted sessions (hooks installer), worktree wizard, conflict + stall detection, cost, digests.
- **v3**: remote hosts, bulk actions, LLM summaries, read-only view of Claude desktop Code-tab sessions.

## Resolved

- **D5 Approval timeout**: a Blocked request with no answer within `approval_timeout` (default 10 min, configurable) falls back to Claude's native prompt in the session. It is never auto-approved or auto-denied. The row stays 🔴 with the label "waiting in session", so attaching is the way to answer it.
- **D7 Shutdown is reversible**: shutdown saves open owned sessions and the next start offers to restore them. A shutdown should never cost you a session's context.
- **D8 Upgrades keep sessions**: shipping a new orchestra must never cost a running session. The daemon's memory is rebuilt from tmux, and only held approvals are handed back to Claude's prompt.
- **D6 Auto-acknowledge**: attaching to a Done session marks it seen (Done → Idle) when you detach.
