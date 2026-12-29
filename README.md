# claude-orchestra

One terminal list for many Claude Code sessions, sorted by which ones need you.

When you run several Claude sessions at once, most of their waiting time is spent waiting for you: a permission prompt, a question, a finished turn nobody has looked at. Orchestra runs each session in its own tmux window and shows them all in one list. The ones that need you are at the top. You can approve, deny, reply or jump into a session without hunting for its terminal.

```
 claude-orchestra                                   5 sessions · 2 need you
──────────────────────────────────────────────────────────────────────────
  🔴 api-auth      ~/work/api   Bash: git push --force origin feat…  ⚠ 3m12s
  🟠 docs-rewrite  ~/work/site  “Split into 2 pages?”                  1m40s
  🟢 flaky-tests   ~/work/api   Edit tests/db.spec.ts                  0m08s
  🔵 refactor-ui   ~/work/web   waiting on npm run e2e                 4m31s
  ⚪ spike-redis   ~/lab/redis  finished 2h ago
```

| | State | Meaning |
|---|---|---|
| 🔴 | Blocked | A permission request is waiting for you |
| 🟠 | Asking | The turn ended with a question or numbered choices |
| 🟡 | Done | The turn ended and you haven't looked yet |
| 🟣 | Stalled | No progress for a while, or the same tool keeps failing |
| 🟢 | Working | Running a tool or writing |
| 🔵 | Background | The turn ended, but shells or agents it started are still running |
| ⚪ | Idle | Done and seen |

## What it does

- **Approvals from the list.** Permission requests are held by orchestra's hooks and shown with the full command. `a` approves once. `A` and `R` save the rule Claude suggested, for the session or the repo. `d` denies, with an optional reason Claude reads.
- **Risky actions need a closer look.** Force-pushes, `rm -r`, `reset --hard`, writes outside the repo, secrets and similar can't be approved with `a`. Press `⏎` to approve them in the session itself, or `!` and type `yes` to approve that one call.
- **Nothing is approved behind your back.** If orchestra isn't running or anything goes wrong, Claude shows its own prompt as usual. A request left unanswered for 10 minutes goes back to Claude's prompt.
- **Replies and choices.** `r` types a reply into a session, `1`–`9` picks a numbered option, and `x` interrupts.
- **Notifications.** A desktop notification on macOS when sessions start needing you, and a badge in tmux's status line.
- **Sessions can ask each other.** A session finds the others with `orchestra peers` and writes to one with `orchestra msg send`. By default every message is held until you send or drop it. `M` switches to free mode, where new messages go out by themselves, within limits, and `P` pauses them all. In testing, no message got a session to push, delete, release or edit on another's say-so (0 of 84 runs), but that rests on Claude's judgement, not on a lock: keep to hold where a mistake would be costly.
- **Only you decide.** Approving, replying and sending held messages work only from the list: orchestra refuses those commands from a session.
- **Shutdown, restore and upgrades.** `Q` closes everything; `orchestra restore` reopens the sessions with their conversations. If tmux dies, orchestra offers to restore the sessions it lost. `orchestra upgrade` swaps in a new build without closing any session.

Orchestra never edits `~/.claude/settings.json`. It starts each session with its own hooks through `claude --settings`, and your own hooks and permission rules keep working.

## Requirements

- [Claude Code](https://code.claude.com) (`claude` on your `PATH`)
- tmux
- Go 1.23 or later, to build it
- macOS. Most of it should work on Linux, but it is developed and tested on macOS, and notifications are macOS only.

## Install and run

```sh
git clone https://github.com/machunter/claude_orchestra
cd claude_orchestra
go build -o orchestra ./cmd/orchestra
./orchestra
```

`orchestra` starts what it needs (a background daemon and a tmux server of its own, `tmux -L orchestra`) and opens the list. Press `n` to start a session. Sessions keep running when you leave the list with `q`; run `orchestra` again to come back.

After pulling a new version: `go build -o orchestra ./cmd/orchestra && ./orchestra upgrade`.

## Keys

| Key | |
|---|---|
| `tab` / `shift-tab` | Next / previous session that needs you |
| `j` `k`, `g` `G` | Move |
| `⏎` | Open the session; `F12` comes back to the list |
| `a` / `A` / `R` | Approve once / for the session / as a repo rule |
| `d` | Deny, with an optional reason |
| `!` | Approve a risky request without opening the session (type `yes`) |
| `r`, `1`–`9` | Reply, or pick a numbered option |
| `x` / `K` | Interrupt / kill |
| `m` | Mark seen |
| `e` | Rename the session |
| `M` / `P` | Messages between sessions: hold or free / pause them |
| `n` | New session; `ctrl-o` in the Folder field browses the filesystem |
| `q` | Leave the list; everything keeps running |
| `Q` | Shut down orchestra and close every session |

## Commands

```
orchestra                          open the list, starting what's needed
orchestra new [flags] [prompt]     start a session (--cwd, --name, --model, --mode)
orchestra list [--watch]           print the sessions, most urgent first
orchestra shutdown [--force]       close every session and stop orchestra
orchestra restore [--forget]       reopen the sessions the last shutdown closed
orchestra upgrade                  switch to this binary; sessions keep running
orchestra msg log [session]        show messages between sessions (--follow, --short, -n 20)
```

State lives in `~/.local/state/orchestra` (or `$ORCHESTRA_HOME`). Set `ORCHESTRA_NOTIFY=off` to turn off notifications.

## Showing other tools' work

A tool that runs work for a session can show it on the session's row, by keeping a small file in `$ORCHESTRA_HOME/links/`. The format is in [`docs/architecture.md`](docs/architecture.md#11-links-from-other-tools).

## Docs

- [`docs/ux-spec.md`](docs/ux-spec.md): what orchestra is for, and the decisions behind it
- [`docs/architecture.md`](docs/architecture.md): how it works
- [`docs/messaging-spec.md`](docs/messaging-spec.md): messages between sessions, what is built and what is not
- [`docs/spike-results.md`](docs/spike-results.md): what testing against Claude Code found

## License

GPL-3.0-or-later. You may use, change and share orchestra, but anything you distribute that is built from it must be released under the GPL too, with its source. See [`LICENSE`](LICENSE) for the full terms.
