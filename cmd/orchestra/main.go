// Command orchestra manages many Claude Code sessions from one place.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"orchestra/internal/daemon"
	"orchestra/internal/hook"
	"orchestra/internal/paths"
	"orchestra/internal/proto"
)

const usage = `orchestra — one place to manage many Claude Code sessions

  orchestra                                   open the session list (starts what's needed)
  orchestra new [flags] [prompt]              start a Claude session (--cwd, --name, --model, --mode)
  orchestra daemon [--approval-timeout 10m]   run the background service
  orchestra ui                                the session list itself (runs in tmux window 0)
  orchestra shutdown [--force]                close every session and stop orchestra
  orchestra restore [--forget]                reopen the sessions a shutdown or crash closed
  orchestra upgrade                           switch to this binary; sessions keep running
  orchestra peers                             (inside a session) the other sessions
  orchestra msg send --to <name> "<text>"     (inside a session) ask another session; the user can see it
  orchestra msg read                          (inside a session) read messages from other sessions
  orchestra msg log [--follow] [session]      show the messages between sessions and what became of them
  orchestra hook <Event>                      hook shim (Claude Code runs this)
  orchestra list [--watch]                    show sessions, most urgent first
  orchestra hooks-json                        print --settings JSON with orchestra's hooks

Set ORCHESTRA_NOTIFY=off before starting orchestra to turn off desktop notifications.
`

func main() {
	if len(os.Args) < 2 {
		os.Exit(runLaunch())
	}
	switch os.Args[1] {
	case "ui":
		os.Exit(runUI())
	case "shutdown":
		os.Exit(runShutdown(os.Args[2:]))
	case "restore":
		os.Exit(runRestore(os.Args[2:]))
	case "upgrade":
		os.Exit(runUpgrade(os.Args[2:]))
	case "new":
		os.Exit(runNew(os.Args[2:]))
	case "hook":
		event := ""
		if len(os.Args) > 2 {
			event = os.Args[2]
		}
		os.Exit(hook.Run(event, os.Stdin, os.Stdout, paths.Socket()))
	case "msg":
		os.Exit(runMsg(os.Args[2:]))
	case "peers":
		os.Exit(runPeers(os.Args[2:]))
	case "daemon":
		os.Exit(runDaemon(os.Args[2:]))
	case "list":
		os.Exit(runList(os.Args[2:]))
	case "hooks-json":
		os.Exit(runHooksJSON(os.Args[2:]))
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func runDaemon(args []string) int {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	timeout := fs.Duration("approval-timeout", 10*time.Minute, "hand a request to Claude's own prompt after this long")
	_ = fs.Parse(args)

	ln, err := daemon.Listen(paths.Socket())
	if errors.Is(err, daemon.ErrAlreadyRunning) {
		fmt.Fprintln(os.Stderr, "orchestra: daemon already running")
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	defer os.Remove(paths.Socket())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	exe, err := selfExe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	if err := os.WriteFile(paths.Settings(), daemon.HookSettings(exe, *timeout), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	if err := writeTmuxConf(); err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra: claude not found on PATH; new sessions will fail")
		claude = "claude"
	}
	srv := daemon.New(daemon.Config{
		Socket:          paths.Socket(),
		EventLog:        paths.EventLog(),
		ApprovalTimeout: *timeout,
		Tmux:            tmuxDriver(),
		ClaudeBin:       claude,
		SettingsFile:    paths.Settings(),
		Env:             sessionEnv(),
		UIArgv:          []string{exe, "ui"},
		ClosedFile:      paths.Closed(),
		AuditLog:        paths.AuditLog(),
		StateFile:       paths.State(),
		LinksDir:        paths.Links(),
		Self:            hook.Command(exe),
		MessageFile:     paths.Messages(),
		MessageLog:      paths.MessageLog(),
		InboxFile:       hook.InboxFile(paths.Socket()),
		PeerPID:         daemon.PeerPID,
		Notify:          notifier(),
	})
	fmt.Fprintf(os.Stderr, "orchestra daemon listening on %s\n", paths.Socket())
	if err := srv.Serve(ctx, ln); err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	return 0
}

// notifier is macOS notifications through osascript, unless turned off with
// ORCHESTRA_NOTIFY=off or there is no osascript (not a Mac).
func notifier() func(title, body string) {
	if v := strings.ToLower(os.Getenv("ORCHESTRA_NOTIFY")); v == "off" || v == "0" || v == "false" {
		return nil
	}
	if _, err := exec.LookPath("osascript"); err != nil {
		return nil
	}
	return daemon.MacNotify
}

func runList(args []string) int {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	watch := fs.Bool("watch", false, "keep printing on every change")
	asJSON := fs.Bool("json", false, "print raw snapshots")
	_ = fs.Parse(args)

	conn, err := net.DialTimeout("unix", paths.Socket(), time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra: daemon not running (start it with: orchestra daemon)")
		return 1
	}
	defer conn.Close()
	typ := proto.TypeList
	if *watch {
		typ = proto.TypeSubscribe
	}
	_ = json.NewEncoder(conn).Encode(proto.Msg{Type: typ})
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if err == io.EOF {
				return 0
			}
			return 1
		}
		if *asJSON {
			os.Stdout.Write(line)
			continue
		}
		var snap proto.Snapshot
		if json.Unmarshal(line, &snap) != nil {
			continue
		}
		if *watch {
			fmt.Print("\033[H\033[2J")
		}
		printSnapshot(os.Stdout, snap)
		if !*watch {
			return 0
		}
	}
}

var glyph = map[string]string{
	"blocked": "🔴", "asking": "🟠", "done": "🟡", "stalled": "🟣",
	"working": "🟢", "starting": "🟢", "idle": "⚪", "ended": "⚫", "background": "🔵",
}

func printSnapshot(w io.Writer, snap proto.Snapshot) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "  STATE\tFOR\tSESSION\tFOLDER\tMODE\tACTIVITY\n")
	for _, s := range snap.Sessions {
		state := s.State
		if s.State == "asking" && s.AskingHeuristic {
			state += "?"
		}
		activity := s.Activity
		if s.LastMessage != "" && (s.State == "done" || s.State == "asking") {
			activity = "“" + oneLine(s.LastMessage, 70) + "”"
		}
		if s.State == "background" {
			activity = "waiting on " + s.BackgroundLabel()
		}
		fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\t%s\t%s\n", glyph[s.State], state, ago(snap.At.Sub(s.Since)),
			s.Name, filepath.Base(s.Cwd), s.PermissionMode, activity)
		for _, l := range s.Links {
			fmt.Fprintf(tw, "\t\t\t\t\t  ⟳ %s\n", l)
		}
		for _, p := range s.Pending {
			label := "waiting for you"
			if p.Released {
				label = "waiting in session"
			}
			fmt.Fprintf(tw, "\t\t\t\t\t  ↳ %s (%s, %s)\n", p.Summary, label, ago(snap.At.Sub(p.Since)))
			if p.Risky && !p.Released {
				fmt.Fprintf(tw, "\t\t\t\t\t    ⚠ risky: %s\n", p.Why)
			}
			for _, q := range p.Questions {
				opts := make([]string, len(q.Options))
				for i, o := range q.Options {
					opts[i] = fmt.Sprintf("%d. %s", i+1, o)
				}
				fmt.Fprintf(tw, "\t\t\t\t\t    %s  %s\n", q.Question, strings.Join(opts, "  "))
			}
		}
	}
	tw.Flush()
	if len(snap.Sessions) == 0 {
		fmt.Fprintln(w, "  (no sessions yet)")
	}
}

// sessionCall sends one request from inside a session and returns the result.
func sessionCall(msg proto.Msg) (proto.Result, bool) {
	msg.OrchestraID = os.Getenv("ORCHESTRA_SESSION") // a hint: the daemon goes by the caller's window
	conn, err := net.DialTimeout("unix", paths.Socket(), time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra: daemon not running")
		return proto.Result{}, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_ = json.NewEncoder(conn).Encode(msg)
	var res proto.Result
	if err := json.NewDecoder(conn).Decode(&res); err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return res, false
	}
	if !res.OK {
		fmt.Fprintln(os.Stderr, "orchestra:", res.Error)
		return res, false
	}
	return res, true
}

const msgUsage = `usage: orchestra msg read
       orchestra msg log [--follow] [--short] [-n 20] [session]
       orchestra msg send --to <session> [--kind question|blocker|handoff|reply] "<text>"`

// runMsg is what a session runs to read and write messages, and the user to
// look back at them (log).
func runMsg(args []string) int {
	if len(args) == 1 && args[0] == "read" {
		res, ok := sessionCall(proto.Msg{Type: proto.TypeMsgRead})
		if !ok {
			return 1
		}
		fmt.Print(res.Text)
		return 0
	}
	if len(args) > 0 && args[0] == "log" {
		return runMsgLog(args[1:])
	}
	if len(args) == 0 || args[0] != "send" {
		fmt.Fprintln(os.Stderr, msgUsage)
		return 2
	}
	fs := flag.NewFlagSet("msg send", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	to := fs.String("to", "", "")
	kind := fs.String("kind", "question", "")
	if err := fs.Parse(args[1:]); err != nil || *to == "" || fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, msgUsage)
		return 2
	}
	res, ok := sessionCall(proto.Msg{Type: proto.TypeMsgNew, To: *to, Kind: *kind, Text: strings.Join(fs.Args(), " ")})
	if !ok {
		return 1
	}
	if res.Text == "" { // a daemon from before Free
		res.Text = "held: the user sees it first, and may send or drop it."
	}
	fmt.Printf("%s %s Don't wait or poll for an answer: carry on, or end your turn and say what you asked.\n", res.ID, res.Text)
	return 0
}

// runPeers lists the other sessions, for a session that wants to ask one.
func runPeers(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: orchestra peers")
		return 2
	}
	res, ok := sessionCall(proto.Msg{Type: proto.TypePeers})
	if !ok {
		return 1
	}
	if len(res.Peers) == 0 {
		fmt.Println("No other sessions are open.")
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tFOLDER\tSTATE\tGOAL")
	for _, p := range res.Peers {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.Name, p.Cwd, p.State, oneLine(p.Goal, 80))
	}
	tw.Flush()
	return 0
}

func runHooksJSON(args []string) int {
	fs := flag.NewFlagSet("hooks-json", flag.ExitOnError)
	timeout := fs.Duration("approval-timeout", 10*time.Minute, "must match the daemon's")
	_ = fs.Parse(args)
	exe, err := selfExe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	os.Stdout.Write(daemon.HookSettings(exe, *timeout))
	return 0
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}
