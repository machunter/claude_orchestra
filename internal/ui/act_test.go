package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"orchestra/internal/proto"
)

// actModel has session id selected, talking to a fake daemon that says OK.
func actModel(t *testing.T, id string, edit func(*proto.Snapshot)) (model, chan proto.Msg) {
	t.Helper()
	sock, got := fakeDaemon(t, proto.Result{OK: true})
	snap := sample()
	if edit != nil {
		edit(&snap)
	}
	m := newModel(Options{Socket: sock, Cwd: "/"})
	m.now = now
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	next, _ = next.(model).Update(snapMsg(snap))
	m = next.(model)
	m.sel = id
	return m, got
}

func received(t *testing.T, got chan proto.Msg) proto.Msg {
	t.Helper()
	select {
	case m := <-got:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("nothing sent")
		return proto.Msg{}
	}
}

var enter = tea.KeyMsg{Type: tea.KeyEnter}

func TestReplyFromTheList(t *testing.T) {
	m, got := actModel(t, "d1", nil)
	m, _ = keys(m, runes("r"))
	if m.ask == nil || m.ask.kind != askReply || !strings.Contains(m.footer(120), "Reply to tests") {
		t.Fatalf("r should open the reply prompt; footer: %s", m.footer(120))
	}
	m, cmd := keys(m, runes("now commit it"), enter)
	m = run(t, m, cmd)
	msg := received(t, got)
	if msg.Type != proto.TypeReply || msg.ID != "d1" || msg.Text != "now commit it" {
		t.Fatalf("sent %+v", msg)
	}
	if m.ask != nil || m.status != "sent to tests" {
		t.Fatalf("after send: ask=%v status=%q", m.ask, m.status)
	}
}

func TestReplyRefusedOverARequestOrQuestion(t *testing.T) {
	for _, id := range []string{"b1", "a1"} {
		m, _ := actModel(t, id, nil)
		m, cmd := keys(m, runes("r"))
		if m.ask != nil || cmd != nil || !m.statusErr {
			t.Fatalf("%s: r opened a reply over a dialog (status %q)", id, m.status)
		}
	}
}

func TestDigitsPickAQuestionOption(t *testing.T) {
	m, got := actModel(t, "a1", nil)
	if !strings.Contains(m.footer(120), "1-2 pick") {
		t.Fatalf("footer: %s", m.footer(120))
	}
	m, cmd := keys(m, runes("2"))
	m = run(t, m, cmd)
	if msg := received(t, got); msg.Type != proto.TypePick || msg.ID != "a1" || msg.Option != 2 {
		t.Fatalf("sent %+v", msg)
	}
	if m.status != "picked “No” in docs" {
		t.Fatalf("status %q", m.status)
	}
	if m, cmd = keys(m, runes("3")); cmd != nil || !strings.Contains(m.status, "no option 3") {
		t.Fatalf("option 3 of 2: %q", m.status)
	}
}

func TestDigitsNeverAnswerAPermissionRequest(t *testing.T) {
	m, got := actModel(t, "b1", nil)
	if _, cmd := keys(m, runes("1")); cmd != nil {
		t.Fatal("a digit on a blocked session sent something")
	}
	select {
	case msg := <-got:
		t.Fatalf("sent %+v", msg)
	default:
	}
}

func TestDigitsAnswerANumberedList(t *testing.T) {
	m, got := actModel(t, "d1", func(s *proto.Snapshot) {
		s.Sessions[2].LastMessage = "Options:\n1. Patch\n2. Rewrite\n\nWhich?"
	})
	if !strings.Contains(m.footer(120), "1-2 pick") {
		t.Fatalf("footer: %s", m.footer(120))
	}
	_, cmd := keys(m, runes("1"))
	run(t, m, cmd)
	if msg := received(t, got); msg.Type != proto.TypePick || msg.Option != 1 {
		t.Fatalf("sent %+v", msg)
	}
}

func TestTrustFolderKeys(t *testing.T) {
	m, got := actModel(t, "a1", func(s *proto.Snapshot) {
		s.Sessions[1].Pending = []proto.PendingView{{ID: "trust", Tool: "TrustFolder", Summary: "Trust this folder?",
			Questions: []proto.Question{{Question: "Do you trust this folder?", Options: []string{"No, exit", "Yes, I trust this folder"}}}}}
	})
	if !strings.Contains(m.footer(120), "2 trust folder") {
		t.Fatalf("footer: %s", m.footer(120))
	}
	_, cmd := keys(m, runes("2"))
	run(t, m, cmd)
	if msg := received(t, got); msg.Type != proto.TypePick || msg.Option != 2 {
		t.Fatalf("sent %+v", msg)
	}
}

func TestInterrupt(t *testing.T) {
	m, got := actModel(t, "d1", func(s *proto.Snapshot) { s.Sessions[2].State = "working" })
	m, cmd := keys(m, runes("x"))
	m = run(t, m, cmd)
	if msg := received(t, got); msg.Type != proto.TypeInterrupt || msg.ID != "d1" {
		t.Fatalf("sent %+v", msg)
	}
	if m.status != "interrupted tests" {
		t.Fatalf("status %q", m.status)
	}
}

func TestKillAsksFirst(t *testing.T) {
	m, got := actModel(t, "d1", nil)
	m, cmd := keys(m, runes("K"))
	if cmd != nil || m.confirm == nil || m.confirm.typed || !strings.Contains(m.footer(120), "Kill tests?") {
		t.Fatalf("K should ask y/n for an idle session; footer: %s", m.footer(120))
	}
	m, cmd = keys(m, runes("y"))
	m = run(t, m, cmd)
	if msg := received(t, got); msg.Type != proto.TypeKill || msg.ID != "d1" {
		t.Fatalf("sent %+v", msg)
	}
	if !strings.Contains(m.status, "claude --resume d1") {
		t.Fatalf("status %q", m.status)
	}

	// Busy: a stray y must not kill it.
	m, _ = actModel(t, "b1", nil)
	m, _ = keys(m, runes("K"))
	if m, cmd = keys(m, runes("y")); cmd != nil || m.confirm == nil || !m.confirm.typed {
		t.Fatal("a lone y killed a busy session")
	}
	if _, cmd = keys(m, runes("es"), enter); cmd == nil {
		t.Fatal("yes + enter should kill")
	}
}
