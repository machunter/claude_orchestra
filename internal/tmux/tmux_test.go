package tmux

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

type rec struct {
	calls [][]string
	out   map[string]string // first arg → stdout
	fail  map[string]bool
}

func (r *rec) Run(args ...string) ([]byte, error) {
	r.calls = append(r.calls, args)
	if r.fail[args[0]] {
		return nil, errors.New("fail")
	}
	return []byte(r.out[args[0]]), nil
}

func TestNewWindowArgs(t *testing.T) {
	r := &rec{out: map[string]string{"new-window": "@7\n"}}
	id, err := Driver{r}.NewWindow("api", "/w/api", map[string]string{"B": "2", "A": "1"}, []string{"claude", "--", "fix it; rm -rf /"})
	if err != nil || id != "@7" {
		t.Fatalf("%q %v", id, err)
	}
	want := []string{"new-window", "-d", "-P", "-F", "#{window_id}", "-t", "=orchestra:", "-n", "api", "-c", "/w/api",
		"-e", "A=1", "-e", "B=2", "claude", "--", "fix it; rm -rf /"}
	if !slices.Equal(r.calls[0], want) {
		t.Fatalf("args = %q", r.calls[0])
	}
}

func TestNewWindowBadOutput(t *testing.T) {
	r := &rec{out: map[string]string{"new-window": "oops"}}
	if _, err := (Driver{r}).NewWindow("x", "", nil, []string{"claude"}); err == nil {
		t.Fatal("accepted non-window output")
	}
}

func TestEnsureUI(t *testing.T) {
	// No session: create it.
	r := &rec{fail: map[string]bool{"has-session": true}}
	if err := (Driver{r}).EnsureUI([]string{"/bin/orchestra", "ui"}, nil); err != nil {
		t.Fatal(err)
	}
	if r.calls[1][0] != "new-session" {
		t.Fatalf("calls = %q", r.calls)
	}
	// Session without window 0 (TUI exited): recreate the window.
	r = &rec{fail: map[string]bool{"list-panes": true}}
	_ = Driver{r}.EnsureUI([]string{"/bin/orchestra", "ui"}, nil)
	last := r.calls[len(r.calls)-1]
	if last[0] != "new-window" || !slices.Contains(last, "=orchestra:0") {
		t.Fatalf("calls = %q", r.calls)
	}
	// Both there: nothing to do.
	r = &rec{}
	_ = Driver{r}.EnsureUI(nil, nil)
	if len(r.calls) != 2 {
		t.Fatalf("calls = %q", r.calls)
	}
}

func TestWindows(t *testing.T) {
	r := &rec{out: map[string]string{"list-windows": "@0\n@3\n"}}
	ws, err := Driver{r}.Windows()
	if err != nil || !ws["@0"] || !ws["@3"] || len(ws) != 2 {
		t.Fatalf("%v %v", ws, err)
	}
	r = &rec{fail: map[string]bool{"list-windows": true, "has-session": true}}
	if ws, err := (Driver{r}).Windows(); err != nil || len(ws) != 0 {
		t.Fatal("no server means no windows, not an error")
	}
}

func TestConfigBindsF12(t *testing.T) {
	if !strings.Contains(Config, "bind -n F12 select-window -t =orchestra:0") || !strings.Contains(Config, "focus-events on") {
		t.Fatal(Config)
	}
}

func TestKillServer(t *testing.T) {
	r := &rec{}
	if err := (Driver{r}).KillServer(); err != nil || r.calls[0][0] != "kill-server" {
		t.Fatalf("%q %v", r.calls, err)
	}
	r = &rec{fail: map[string]bool{"kill-server": true, "list-sessions": true}}
	if err := (Driver{r}).KillServer(); err != nil {
		t.Fatal("no server running is not an error")
	}
	r = &rec{fail: map[string]bool{"kill-server": true}}
	if err := (Driver{r}).KillServer(); err == nil {
		t.Fatal("a server that survives is an error")
	}
}

func TestSessionWindows(t *testing.T) {
	r := &rec{out: map[string]string{"list-windows": "0\t@0\torchestra\t/h\t\t/bin/orchestra ui\n" +
		"1\t@1\tapi\t/w/api\t\t/bin/claude --session-id abc --settings /s.json -- \"fix \\\"it\\\" now; rm x\"\n" +
		"2\t@5\tdocs\t/w/docs\tdef\t/bin/claude --resume def --settings '/my dir/s.json'\n"}}
	ws, err := Driver{r}.SessionWindows()
	if err != nil || len(ws) != 2 {
		t.Fatalf("%v %+v", err, ws)
	}
	if w := ws[0]; w.ID != "@1" || w.Name != "api" || w.Cwd != "/w/api" || w.Tag != "" ||
		!slices.Equal(w.Command, []string{"/bin/claude", "--session-id", "abc", "--settings", "/s.json", "--", `fix "it" now; rm x`}) {
		t.Fatalf("api = %+v", w)
	}
	if w := ws[1]; w.Tag != "def" || !slices.Equal(w.Command, []string{"/bin/claude", "--resume", "def", "--settings", "/my dir/s.json"}) {
		t.Fatalf("docs = %+v", w)
	}
}

func TestRespawnUI(t *testing.T) {
	r := &rec{}
	if err := (Driver{r}).RespawnUI([]string{"/bin/orchestra", "ui"}, map[string]string{"A": "1"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"respawn-pane", "-k", "-t", "=orchestra:0.0", "-e", "A=1", "/bin/orchestra", "ui"}
	if !slices.Equal(r.calls[len(r.calls)-1], want) {
		t.Fatalf("args = %q", r.calls[len(r.calls)-1])
	}
}

type stdinRec struct {
	rec
	stdin []byte
}

func (r *stdinRec) RunInput(stdin []byte, args ...string) ([]byte, error) {
	r.stdin = stdin
	return r.Run(args...)
}

func TestPasteUsesStdinWhenItCan(t *testing.T) {
	r := &stdinRec{}
	if err := (Driver{r}).Paste("@3", "line one\nline two"); err != nil {
		t.Fatal(err)
	}
	if string(r.stdin) != "line one\nline two" {
		t.Fatalf("stdin = %q", r.stdin)
	}
	want := [][]string{{"load-buffer", "-b", "orchestra-reply", "-"}, {"paste-buffer", "-p", "-d", "-b", "orchestra-reply", "-t", "@3"}}
	if !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q", r.calls)
	}
}

func TestPasteFallsBackToSetBuffer(t *testing.T) {
	r := &rec{}
	if err := (Driver{r}).Paste("@3", "-x"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.calls[0], []string{"set-buffer", "-b", "orchestra-reply", "--", "-x"}) {
		t.Fatalf("calls = %q", r.calls)
	}
}

func TestSendTextIsLiteral(t *testing.T) {
	r := &rec{}
	_ = Driver{r}.SendText("@3", "-n Enter")
	if !slices.Equal(r.calls[0], []string{"send-keys", "-t", "@3", "-l", "--", "-n Enter"}) {
		t.Fatalf("calls = %q", r.calls)
	}
}

func TestActiveWindow(t *testing.T) {
	r := &rec{out: map[string]string{"display-message": "@4 1\n"}}
	if w, att := (Driver{r}).ActiveWindow(); w != "@4" || !att {
		t.Fatalf("%q %v", w, att)
	}
	r.out["display-message"] = "@0 0\n"
	if _, att := (Driver{r}).ActiveWindow(); att {
		t.Fatal("detached reported as attached")
	}
}

func TestSetOption(t *testing.T) {
	r := &rec{}
	d := Driver{r}
	_ = d.SetOption("", "@orchestra_badge", "🔴1")
	_ = d.SetOption("@2", "@orchestra_glyph", "🟠 ")
	if !slices.Equal(r.calls[0], []string{"set-option", "-g", "@orchestra_badge", "🔴1"}) ||
		!slices.Equal(r.calls[1], []string{"set-option", "-w", "-t", "@2", "@orchestra_glyph", "🟠 "}) {
		t.Fatalf("calls = %q", r.calls)
	}
}
