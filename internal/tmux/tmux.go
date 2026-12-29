// Package tmux drives orchestra's own tmux server (tmux -L <socket>), where
// the TUI lives in window 0 and each owned Claude session gets a window.
package tmux

import (
	"bytes"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// Session is the tmux session that holds every orchestra window.
const Session = "orchestra"

// Runner runs one tmux command and returns its stdout. Locally it execs tmux;
// remote hosts (v3) will run it over ssh.
type Runner interface {
	Run(args ...string) ([]byte, error)
}

// Exec runs tmux on this machine against server Socket (tmux -L).
type Exec struct {
	Socket string
	Config string // -f file, used when the server starts; empty for none
}

// Run implements Runner.
func (e Exec) Run(args ...string) ([]byte, error) { return e.RunInput(nil, args...) }

// RunInput is Run with stdin, for commands that read it (load-buffer -).
func (e Exec) RunInput(stdin []byte, args ...string) ([]byte, error) {
	full := []string{"-L", e.Socket}
	if e.Config != "" {
		full = append(full, "-f", e.Config)
	}
	full = append(full, args...)
	var out, errb bytes.Buffer
	cmd := exec.Command("tmux", full...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("tmux %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// Driver is the set of tmux operations orchestra uses.
type Driver struct{ R Runner }

// HasSession reports whether the orchestra tmux session exists.
func (d Driver) HasSession() bool {
	_, err := d.R.Run("has-session", "-t", "="+Session)
	return err == nil
}

// Start creates the orchestra session with window 0 running argv (the TUI).
func (d Driver) Start(argv []string, env map[string]string) error {
	args := []string{"new-session", "-d", "-s", Session, "-n", "orchestra", "-x", "200", "-y", "50"}
	args = append(args, envArgs(env)...)
	args = append(args, argv...)
	_, err := d.R.Run(args...)
	return err
}

// EnsureUI makes sure window 0 exists and runs argv, recreating it if the TUI exited.
func (d Driver) EnsureUI(argv []string, env map[string]string) error {
	if !d.HasSession() {
		return d.Start(argv, env)
	}
	if _, err := d.R.Run("list-panes", "-t", "="+Session+":0"); err == nil {
		return nil
	}
	args := []string{"new-window", "-d", "-t", "=" + Session + ":0", "-n", "orchestra"}
	args = append(args, envArgs(env)...)
	args = append(args, argv...)
	_, err := d.R.Run(args...)
	return err
}

// NewWindow starts argv in a new background window and returns its window id (@N).
// argv is run directly, without a shell.
func (d Driver) NewWindow(name, cwd string, env map[string]string, argv []string) (string, error) {
	args := []string{"new-window", "-d", "-P", "-F", "#{window_id}", "-t", "=" + Session + ":", "-n", name}
	if cwd != "" {
		args = append(args, "-c", cwd)
	}
	args = append(args, envArgs(env)...)
	args = append(args, argv...)
	out, err := d.R.Run(args...)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(out))
	if !strings.HasPrefix(id, "@") {
		return "", fmt.Errorf("tmux new-window: unexpected output %q", id)
	}
	return id, nil
}

// SelectWindow makes win the current window, which is how the TUI "attaches".
func (d Driver) SelectWindow(win string) error {
	_, err := d.R.Run("select-window", "-t", win)
	return err
}

// KillServer closes orchestra's tmux server and every window in it. No server is not an error.
func (d Driver) KillServer() error {
	_, err := d.R.Run("kill-server")
	if err != nil {
		if _, lerr := d.R.Run("list-sessions"); lerr != nil {
			return nil // nothing was running
		}
	}
	return err
}

// Capture returns the visible text of win's active pane.
func (d Driver) Capture(win string) (string, error) {
	out, err := d.R.Run("capture-pane", "-p", "-t", win)
	return string(out), err
}

// CaptureStyled is Capture with the colour and style codes kept.
func (d Driver) CaptureStyled(win string) (string, error) {
	out, err := d.R.Run("capture-pane", "-e", "-p", "-t", win)
	return string(out), err
}

// PaneWindows maps the process each window started to that window.
func (d Driver) PaneWindows() (map[int]string, error) {
	out, err := d.R.Run("list-panes", "-s", "-t", "="+Session, "-F", "#{pane_pid} #{window_id}")
	if err != nil {
		return nil, err
	}
	m := map[int]string{}
	for _, l := range strings.Split(string(out), "\n") {
		pid, win, ok := strings.Cut(strings.TrimSpace(l), " ")
		if n, err := strconv.Atoi(pid); ok && err == nil {
			m[n] = win
		}
	}
	return m, nil
}

// UIWindow is the id of window 0, where the list runs.
func (d Driver) UIWindow() (string, error) {
	out, err := d.R.Run("display-message", "-p", "-t", "="+Session+":0", "#{window_id}")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(out))
	if !strings.HasPrefix(id, "@") {
		return "", fmt.Errorf("tmux display-message: unexpected output %q", id)
	}
	return id, nil
}

// Windows returns the ids of every live window in the orchestra session.
func (d Driver) Windows() (map[string]bool, error) {
	out, err := d.R.Run("list-windows", "-t", "="+Session, "-F", "#{window_id}")
	if err != nil {
		if !d.HasSession() {
			return map[string]bool{}, nil
		}
		return nil, err
	}
	ws := map[string]bool{}
	for _, l := range strings.Fields(string(out)) {
		ws[l] = true
	}
	return ws, nil
}

// ServerID identifies the running tmux server: it changes when the server is
// restarted. It is empty when no server holds the orchestra session; an error
// means tmux could not tell.
func (d Driver) ServerID() (string, error) {
	out, err := d.R.Run("list-sessions", "-F", "#{session_name}\t#{pid}-#{start_time}")
	if err != nil {
		if m := err.Error(); strings.Contains(m, "no server running") || strings.Contains(m, "error connecting") {
			return "", nil
		}
		return "", err
	}
	for _, l := range strings.Split(string(out), "\n") {
		if name, id, ok := strings.Cut(strings.TrimSpace(l), "\t"); ok && name == Session {
			return id, nil
		}
	}
	return "", nil
}

// SendKeys presses tmux keys (Enter, Escape, Down, a digit…) in win.
func (d Driver) SendKeys(win string, keys ...string) error {
	_, err := d.R.Run(append([]string{"send-keys", "-t", win}, keys...)...)
	return err
}

// SendText types text literally, without pressing Enter.
func (d Driver) SendText(win, text string) error {
	_, err := d.R.Run("send-keys", "-t", win, "-l", "--", text)
	return err
}

// stdinRunner is a Runner that can feed stdin to tmux; Exec is one.
type stdinRunner interface {
	RunInput(stdin []byte, args ...string) ([]byte, error)
}

// Paste pastes text into win as one bracketed paste (the app asked for it:
// Claude does), so newlines don't submit early. Without stdin support in the
// runner, the text goes on the command line, which tmux limits to about 16 KB.
func (d Driver) Paste(win, text string) error {
	const buf = "orchestra-reply"
	var err error
	if r, ok := d.R.(stdinRunner); ok {
		_, err = r.RunInput([]byte(text), "load-buffer", "-b", buf, "-")
	} else {
		_, err = d.R.Run("set-buffer", "-b", buf, "--", text)
	}
	if err != nil {
		return err
	}
	_, err = d.R.Run("paste-buffer", "-p", "-d", "-b", buf, "-t", win)
	return err
}

// KillWindow closes win and the program in it.
func (d Driver) KillWindow(win string) error {
	_, err := d.R.Run("kill-window", "-t", win)
	return err
}

// RenameWindow changes the name win has in the status line.
func (d Driver) RenameWindow(win, name string) error {
	_, err := d.R.Run("rename-window", "-t", win, name)
	return err
}

// SetOption sets a user option (@name): on window win, or globally if win is empty.
func (d Driver) SetOption(win, name, value string) error {
	args := []string{"set-option", "-g", name, value}
	if win != "" {
		args = []string{"set-option", "-w", "-t", win, name, value}
	}
	_, err := d.R.Run(args...)
	return err
}

// ActiveWindow is the window the orchestra session shows, and whether a
// terminal is attached to it, i.e. what the user can be looking at.
func (d Driver) ActiveWindow() (win string, attached bool) {
	out, err := d.R.Run("display-message", "-p", "-t", "="+Session, "#{window_id} #{session_attached}")
	if err != nil {
		return "", false
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return "", false
	}
	return f[0], f[1] != "0"
}

// Window is one session window as tmux sees it.
type Window struct {
	ID      string   // @N
	Name    string   // the session name (orchestra turns automatic renaming off)
	Cwd     string   // the folder it started in
	Tag     string   // @orchestra_id, set at spawn by orchestra; empty on older windows
	Command []string // the argv it started with
}

// SessionWindows lists every window except the TUI's (window 0).
func (d Driver) SessionWindows() ([]Window, error) {
	out, err := d.R.Run("list-windows", "-t", "="+Session, "-F",
		"#{window_index}\t#{window_id}\t#{window_name}\t#{pane_start_path}\t#{@orchestra_id}\t#{pane_start_command}")
	if err != nil {
		if !d.HasSession() {
			return nil, nil
		}
		return nil, err
	}
	var ws []Window
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		f := strings.SplitN(line, "\t", 6)
		if len(f) < 6 || f[0] == "0" {
			continue
		}
		ws = append(ws, Window{ID: f[1], Name: f[2], Cwd: f[3], Tag: f[4], Command: SplitCommand(f[5])})
	}
	return ws, nil
}

// Tag records orchestra's session id on a window, so a restarted daemon finds it.
func (d Driver) Tag(win, id string) error {
	_, err := d.R.Run("set-option", "-w", "-t", win, "@orchestra_id", id)
	return err
}

// RespawnUI restarts window 0 with argv, killing whatever runs there (the old TUI).
func (d Driver) RespawnUI(argv []string, env map[string]string) error {
	if !d.HasSession() {
		return d.Start(argv, env)
	}
	args := []string{"respawn-pane", "-k", "-t", "=" + Session + ":0.0"}
	args = append(args, envArgs(env)...)
	args = append(args, argv...)
	_, err := d.R.Run(args...)
	return err
}

// SplitCommand undoes tmux's quoting of #{pane_start_command}: words separated
// by spaces, "double quoted" with backslash escapes, or 'single quoted'.
func SplitCommand(s string) []string {
	var out []string
	var cur strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		case c == '"':
			in = true
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				cur.WriteByte(s[i])
			}
		case c == '\'':
			in = true
			for i++; i < len(s) && s[i] != '\''; i++ {
				cur.WriteByte(s[i])
			}
		case c == '\\' && i+1 < len(s):
			in = true
			i++
			cur.WriteByte(s[i])
		default:
			in = true
			cur.WriteByte(c)
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

func envArgs(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var args []string
	for _, k := range keys {
		args = append(args, "-e", k+"="+env[k])
	}
	return args
}

// Config is orchestra's tmux.conf. It never reads the user's own config.
const Config = `# written by orchestra; changes are overwritten
set -g focus-events on
set -g escape-time 10
set -g history-limit 50000
set -g base-index 0
set -g renumber-windows off
set -g allow-rename off
set -g automatic-rename off
set -g remain-on-exit off
set -g status-style "bg=colour236,fg=colour250"
set -g status-left " orchestra "
set -g status-left-length 20
set -g status-interval 2
set -g status-right "#{@orchestra_badge} F12 back to list "
set -g status-right-length 60
set -g window-status-format " #{@orchestra_glyph}#W "
set -g window-status-current-format " #{@orchestra_glyph}#W "
set -g window-status-current-style "bg=colour239,fg=colour255,bold"
bind -n F12 select-window -t =orchestra:0

# Mouse: the wheel scrolls the session's own history (tmux keeps 50000 lines
# per window). Without this the terminal scrolls its own buffer, which mixes
# every window tmux ever drew. Up in a session enters copy mode (q or
# scrolling back down leaves it); on the list (alternate screen) it moves the
# selection. Option-drag still selects text the terminal's way.
set -g mouse on
bind -n WheelUpPane if -F "#{||:#{pane_in_mode},#{mouse_any_flag}}" { send-keys -M } { if -F "#{alternate_on}" { send-keys Up } { copy-mode -e } }
bind -n WheelDownPane if -F "#{||:#{pane_in_mode},#{mouse_any_flag}}" { send-keys -M } { if -F "#{alternate_on}" { send-keys Down } }
# A drag copies to the clipboard and leaves copy mode.
if-shell "command -v pbcopy" {
  bind -T copy-mode MouseDragEnd1Pane send-keys -X copy-pipe-and-cancel "pbcopy"
  bind -T copy-mode-vi MouseDragEnd1Pane send-keys -X copy-pipe-and-cancel "pbcopy"
}
`
