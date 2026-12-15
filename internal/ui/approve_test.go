package ui

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"orchestra/internal/proto"
)

// fakeDaemon answers every request with res and records what it was sent.
func fakeDaemon(t *testing.T, res proto.Result) (string, chan proto.Msg) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "orcui")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "o.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan proto.Msg, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var m proto.Msg
			_ = json.NewDecoder(c).Decode(&m)
			got <- m
			_ = json.NewEncoder(c).Encode(res)
			c.Close()
		}
	}()
	return sock, got
}

// approvalModel has b1 (blocked on a normal request) selected, talking to sock.
func approvalModel(t *testing.T, sock string, edit func(*proto.PendingView)) model {
	t.Helper()
	snap := sample()
	p := &snap.Sessions[0].Pending[0]
	p.Summary, p.Detail, p.CanAlways = "Bash: npm test", "npm test", true
	if edit != nil {
		edit(p)
	}
	m := newModel(Options{Socket: sock, Cwd: "/"})
	m.now = now
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	next, _ = next.(model).Update(snapMsg(snap))
	return next.(model)
}

// run executes cmd and feeds its message back, as Bubble Tea would.
func run(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command")
	}
	next, _ := m.Update(cmd())
	return next.(model)
}

func sent(t *testing.T, got chan proto.Msg) proto.Decision {
	t.Helper()
	select {
	case m := <-got:
		if m.Type != proto.TypeDecide || m.Decide == nil {
			t.Fatalf("sent %+v", m)
		}
		return *m.Decide
	case <-time.After(2 * time.Second):
		t.Fatal("nothing sent")
		return proto.Decision{}
	}
}

func TestApproveKeys(t *testing.T) {
	for _, c := range []struct{ key, scope, status string }{
		{"a", proto.ScopeOnce, "approved: Bash: npm test"},
		{"A", proto.ScopeSession, "approved for this session"},
		{"R", proto.ScopeRepo, "approved for this repo"},
	} {
		sock, got := fakeDaemon(t, proto.Result{OK: true})
		m, cmd := keys(approvalModel(t, sock, nil), runes(c.key))
		m = run(t, m, cmd)
		d := sent(t, got)
		if d.Session != "b1" || d.Request != "r1" || d.Behavior != proto.Allow || d.Scope != c.scope || d.Override {
			t.Fatalf("%s sent %+v", c.key, d)
		}
		if !strings.Contains(m.status, c.status) {
			t.Fatalf("%s status %q", c.key, m.status)
		}
		if m.sel != "a1" {
			t.Fatalf("%s: did not move on to the next session that needs you (sel %s)", c.key, m.sel)
		}
	}
}

func TestApproveFooterShowsTheKeys(t *testing.T) {
	m := approvalModel(t, "", nil)
	if f := m.footer(200); !strings.Contains(f, "approve") || !strings.Contains(f, "always (repo)") || strings.Contains(f, "override") {
		t.Fatalf("footer %q", f)
	}
	m = approvalModel(t, "", func(p *proto.PendingView) { p.CanAlways = false })
	if f := m.footer(200); strings.Contains(f, "always") {
		t.Fatalf("footer offers always with no rule: %q", f)
	}
	if m, cmd := keys(m, runes("A")); cmd != nil || !m.statusErr {
		t.Fatal("A without a rule should explain, not send")
	}
}

func TestRiskyNeedsTypedOverride(t *testing.T) {
	sock, got := fakeDaemon(t, proto.Result{OK: true})
	m := approvalModel(t, sock, func(p *proto.PendingView) {
		p.Summary, p.Detail, p.Risky, p.Why = "Bash: git push --force", "git push --force origin main", true, "force-push rewrites remote history"
	})
	v := m.View()
	if !strings.Contains(v, "⚠ RISKY force-push rewrites remote history") || !strings.Contains(v, "$ git push --force origin main") {
		t.Fatalf("detail lacks risk or command:\n%s", v)
	}
	if f := m.footer(200); strings.Contains(f, "a approve") || !strings.Contains(f, "! override") {
		t.Fatalf("footer %q", f)
	}
	for _, k := range []string{"a", "A", "R"} {
		if m2, cmd := keys(m, runes(k)); cmd != nil || !strings.Contains(m2.status, "risky") {
			t.Fatalf("%s on a risky request: cmd %v, status %q", k, cmd != nil, m2.status)
		}
	}
	m2, _ := keys(m, runes("!"), runes("y"), tea.KeyMsg{Type: tea.KeyEnter})
	if m2.ask != nil || !strings.Contains(m2.status, "cancelled") {
		t.Fatalf("y alone should cancel: %q", m2.status)
	}
	m, _ = keys(m, runes("!"))
	if !strings.Contains(m.footer(200), "type yes") {
		t.Fatalf("override prompt: %q", m.footer(200))
	}
	m, cmd := keys(m, runes("yes"), tea.KeyMsg{Type: tea.KeyEnter})
	m = run(t, m, cmd)
	if d := sent(t, got); d.Behavior != proto.Allow || !d.Override || d.Scope != "" {
		t.Fatalf("sent %+v", d)
	}
	if !strings.Contains(m.status, "approved by override") {
		t.Fatalf("status %q", m.status)
	}
}

func TestDenyWithReason(t *testing.T) {
	sock, got := fakeDaemon(t, proto.Result{OK: true})
	m, _ := keys(approvalModel(t, sock, nil), runes("d"))
	if m.ask == nil || !strings.Contains(m.footer(200), "reason") {
		t.Fatal("d should ask for a reason")
	}
	m, cmd := keys(m, runes("use make test"), tea.KeyMsg{Type: tea.KeyEnter})
	m = run(t, m, cmd)
	if d := sent(t, got); d.Behavior != proto.Deny || d.Message != "use make test" {
		t.Fatalf("sent %+v", d)
	}
	if !strings.HasPrefix(m.status, "denied") {
		t.Fatalf("status %q", m.status)
	}
	if m, cmd := keys(approvalModel(t, sock, nil), runes("d"), tea.KeyMsg{Type: tea.KeyEsc}); cmd != nil || m.ask != nil {
		t.Fatal("esc should cancel the deny")
	}
}

func TestDaemonRefusalIsShown(t *testing.T) {
	sock, _ := fakeDaemon(t, proto.Result{OK: false, Error: "that request is no longer pending"})
	m, cmd := keys(approvalModel(t, sock, nil), runes("a"))
	m = run(t, m, cmd)
	if !m.statusErr || !strings.Contains(m.status, "no longer pending") || m.sel != "b1" {
		t.Fatalf("status %q err %v sel %s", m.status, m.statusErr, m.sel)
	}
}

func TestReleasedRequestPointsToTheSession(t *testing.T) {
	m := approvalModel(t, "", func(p *proto.PendingView) { p.Released = true })
	m, cmd := keys(m, runes("a"))
	if cmd != nil || !strings.Contains(m.status, "waiting in the session") {
		t.Fatalf("status %q", m.status)
	}
}

func TestApprovalKeysIgnoreQuestions(t *testing.T) {
	m := approvalModel(t, "", nil)
	m, _ = keys(m, runes("j")) // a1: an AskUserQuestion
	if m.sel != "a1" {
		t.Fatalf("sel %s", m.sel)
	}
	if _, cmd := keys(m, runes("a")); cmd != nil {
		t.Fatal("a answered a question")
	}
}

func TestFormSendsPermissionMode(t *testing.T) {
	sock, got := fakeDaemon(t, proto.Result{OK: true, ID: "new"})
	m, _ := keys(approvalModel(t, sock, nil), runes("n"))
	m.form.inputs[fFolder].SetValue(t.TempDir())
	m.form.inputs[fMode].SetValue("bogus")
	if m2, cmd := keys(m, tea.KeyMsg{Type: tea.KeyCtrlS}); cmd != nil || !strings.Contains(m2.status, "unknown mode") || m2.form == nil {
		t.Fatalf("bad mode: status %q", m2.status)
	}
	m.form.inputs[fMode].SetValue("acceptedits")
	m, cmd := keys(m, tea.KeyMsg{Type: tea.KeyCtrlS})
	run(t, m, cmd)
	if msg := <-got; msg.Spawn == nil || msg.Spawn.PermissionMode != "acceptEdits" {
		t.Fatalf("sent %+v", msg)
	}
}
