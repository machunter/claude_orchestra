package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"orchestra/internal/proto"
)

var now = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func sample() proto.Snapshot {
	return proto.Snapshot{At: now, Sessions: []proto.SessionView{
		{ID: "b1", Name: "api-auth", Cwd: "/w/api", State: "blocked", Since: now.Add(-3 * time.Minute), Window: "@1", Owned: true,
			Pending: []proto.PendingView{{ID: "r1", Tool: "Bash", Summary: "Bash: git push --force", Since: now.Add(-3 * time.Minute)}}},
		{ID: "a1", Name: "docs", Cwd: "/w/site", State: "asking", Since: now.Add(-time.Minute), Window: "@2", Owned: true,
			Pending: []proto.PendingView{{ID: "q1", Tool: "AskUserQuestion", Summary: "AskUserQuestion",
				Questions: []proto.Question{{Question: "Split into 2 pages?", Options: []string{"Yes", "No"}}}}}},
		{ID: "d1", Name: "tests", Cwd: "/w/api", State: "done", Since: now, LastMessage: "All green.\n\nShipped it.", Window: "@3", Owned: true},
		{ID: "w1", Name: "refactor", Cwd: "/w/web", State: "working", Since: now, Activity: "Edit ui.go", Recent: []string{"Read a.go", "Bash go test"}},
		{ID: "i1", Name: "spike", Cwd: "/w/lab", State: "idle", Since: now.Add(-3 * time.Hour)},
	}}
}

func loaded(w, h int) model {
	m := newModel(Options{Cwd: "/"})
	m.now = now
	next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	next, _ = next.(model).Update(snapMsg(sample()))
	return next.(model)
}

func TestViewFitsWidth(t *testing.T) {
	for _, w := range []int{40, 80, 160} {
		m := loaded(w, 30)
		for i, l := range strings.Split(m.View(), "\n") {
			if lw := lipgloss.Width(l); lw > max(w, 40) {
				t.Fatalf("width %d: line %d is %d wide: %q", w, i, lw, l)
			}
		}
	}
	v := loaded(120, 30).View()
	for _, want := range []string{"5 sessions · 3 need you", "Bash: git push --force", "Split into 2 pages?", "“Shipped it.”", "Edit ui.go"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q", want)
		}
	}
}

func TestFirstSessionSelectedAndKeysMove(t *testing.T) {
	m := loaded(100, 30)
	if m.sel != "b1" {
		t.Fatalf("sel = %q", m.sel)
	}
	press := func(m model, k string) model {
		var msg tea.KeyMsg
		switch k {
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "shift+tab":
			msg = tea.KeyMsg{Type: tea.KeyShiftTab}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		next, _ := m.Update(msg)
		return next.(model)
	}
	m = press(m, "j")
	if m.sel != "a1" {
		t.Fatalf("j: %q", m.sel)
	}
	m = press(press(press(m, "j"), "j"), "j") // to i1 (last), extra j stays
	m = press(m, "j")
	if m.sel != "i1" {
		t.Fatalf("bottom: %q", m.sel)
	}
	m = press(m, "tab") // wraps to the first needy
	if m.sel != "b1" {
		t.Fatalf("tab wrap: %q", m.sel)
	}
	m = press(m, "shift+tab") // backwards to the last needy: done
	if m.sel != "d1" {
		t.Fatalf("shift+tab: %q", m.sel)
	}
}

func TestSelectionFollowsSessionAcrossReorder(t *testing.T) {
	m := loaded(100, 30)
	m.sel = "w1"
	snap := sample()
	snap.Sessions[0], snap.Sessions[3] = snap.Sessions[3], snap.Sessions[0]
	next, _ := m.Update(snapMsg(snap))
	if next.(model).sel != "w1" {
		t.Fatal("selection jumped on reorder")
	}
}

func TestEnterWithoutWindowExplains(t *testing.T) {
	m := loaded(100, 30)
	m.sel = "w1" // no window
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || !next.(model).statusErr {
		t.Fatal("attach to a session with no window should explain, not call the daemon")
	}
}

func TestFocusAcksDoneSessionOnce(t *testing.T) {
	m := loaded(100, 30)
	m.attached = "d1"
	next, cmd := m.Update(tea.FocusMsg{})
	if cmd == nil || next.(model).attached != "" {
		t.Fatal("returning from a Done session should ack it")
	}
	m.attached = "w1"
	if _, cmd := m.Update(tea.FocusMsg{}); cmd != nil {
		t.Fatal("a Working session is not acked")
	}
}

func TestExpandDir(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	os.Mkdir(sub, 0o700)
	if got, err := expandDir("sub", base); err != nil || got != sub {
		t.Fatalf("relative: %q %v", got, err)
	}
	if got, err := expandDir(" "+sub+"/ ", "/"); err != nil || got != sub {
		t.Fatalf("absolute: %q %v", got, err)
	}
	home, _ := os.UserHomeDir()
	if got, err := expandDir("~", "/"); err != nil || got != home {
		t.Fatalf("home: %q %v", got, err)
	}
	for _, bad := range []string{"", "nope", filepath.Join(base, "missing")} {
		if _, err := expandDir(bad, base); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestFormSubmitsSpawn(t *testing.T) {
	m := loaded(100, 30)
	dir := t.TempDir()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	m = next.(model)
	if m.form == nil {
		t.Fatal("n should open the form")
	}
	m.form.inputs[fFolder].SetValue(dir)
	m.form.inputs[fPrompt].SetValue("hello")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if next.(model).form != nil || cmd == nil {
		t.Fatal("ctrl-s should close the form and send a spawn")
	}
	m.o.Socket = filepath.Join(dir, "none.sock")
	r := m.request("spawn", proto.Msg{Type: proto.TypeSpawn})().(resultMsg)
	if r.err == nil {
		t.Fatal("expected an error with no daemon")
	}
}

func TestAgo(t *testing.T) {
	cases := map[time.Duration]string{-time.Second: "0s", 5 * time.Second: "5s", 90 * time.Second: "1m30s", 3 * time.Hour: "3h00m", 72 * time.Hour: "3d"}
	for d, want := range cases {
		if got := ago(d); got != want {
			t.Errorf("ago(%v) = %q, want %q", d, got, want)
		}
	}
}

func keys(m model, ks ...tea.KeyMsg) (model, tea.Cmd) {
	var cmd tea.Cmd
	for _, k := range ks {
		var next tea.Model
		next, cmd = m.Update(k)
		m = next.(model)
	}
	return m, cmd
}

func runes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func TestShutdownWithBusySessionsNeedsTypedYes(t *testing.T) {
	m, cmd := keys(loaded(120, 30), runes("Q"))
	if cmd != nil || m.confirm == nil || !strings.Contains(m.View(), "close 5 session(s), 2 still busy?") {
		t.Fatalf("Q should only ask; footer: %s", m.footer(120))
	}
	if m, cmd = keys(m, runes("y")); cmd != nil || m.confirm == nil {
		t.Fatal("a lone y must not shut down busy sessions")
	}
	if m, cmd = keys(m, runes("es"), tea.KeyMsg{Type: tea.KeyEnter}); cmd == nil || m.confirm != nil {
		t.Fatal("yes + enter should send the shutdown")
	}
	if m, cmd = keys(loaded(120, 30), runes("Q"), runes("no"), tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil || m.confirm != nil {
		t.Fatal("anything but yes cancels")
	}
	if m, cmd = keys(loaded(120, 30), runes("Q"), tea.KeyMsg{Type: tea.KeyEsc}); cmd != nil || m.confirm != nil {
		t.Fatal("esc cancels")
	}
}

func TestShutdownWhenIdleTakesY(t *testing.T) {
	m := loaded(120, 30)
	snap := sample()
	snap.Sessions = snap.Sessions[2:3] // one Done session: nothing busy
	next, _ := m.Update(snapMsg(snap))
	m = next.(model)
	if m2, cmd := keys(m, runes("Q"), runes("n")); cmd != nil || m2.confirm != nil {
		t.Fatal("n should cancel without a request")
	}
	if _, cmd := keys(m, runes("Q"), runes("y")); cmd == nil {
		t.Fatal("y should send the shutdown")
	}
}

func TestClosedBannerOffersRestore(t *testing.T) {
	m := loaded(120, 30)
	if _, cmd := keys(m, tea.KeyMsg{Type: tea.KeyCtrlR}); cmd != nil {
		t.Fatal("ctrl+r with nothing closed should do nothing")
	}
	snap := sample()
	snap.Closed = []proto.Closed{{ID: "c1", Name: "old-auth", Cwd: "/w/api"}, {ID: "c2", Name: "old-docs", Cwd: "/w/site"}}
	next, _ := m.Update(snapMsg(snap))
	m = next.(model)
	v := m.View()
	if !strings.Contains(v, "2 closed at last shutdown: old-auth, old-docs") || !strings.Contains(v, "restore") {
		t.Fatalf("no banner:\n%s", v)
	}
	crash := sample()
	crash.Closed = []proto.Closed{{ID: "c1", Name: "old-auth", Crashed: true}}
	if next, _ := m.Update(snapMsg(crash)); !strings.Contains(next.(model).View(), "1 cut off by a crash: old-auth") {
		t.Fatal("no crash banner")
	}
	if n := strings.Count(v, "\n"); n >= 30 {
		t.Fatalf("banner pushed the view past the window: %d lines", n)
	}
	if _, cmd := keys(m, tea.KeyMsg{Type: tea.KeyCtrlR}); cmd == nil {
		t.Fatal("ctrl+r should restore")
	}
	if _, cmd := keys(m, tea.KeyMsg{Type: tea.KeyCtrlX}); cmd == nil {
		t.Fatal("ctrl+x should forget")
	}
}
