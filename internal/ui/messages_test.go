package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"orchestra/internal/proto"
)

func withMessage(status string) func(*proto.Snapshot) {
	return func(s *proto.Snapshot) {
		s.Messages = []proto.Message{{ID: "m1", From: "docs", To: "w1", ToName: "refactor", Text: "Is the parser done?", At: now, Status: status}}
	}
}

func TestHeldMessageRowAndKeys(t *testing.T) {
	m, got := actModel(t, "a1", withMessage(proto.MsgHeld))
	v := m.View()
	if !strings.Contains(v, "docs → refactor") || !strings.Contains(v, "4 need you") {
		t.Fatalf("view:\n%s", v)
	}
	m, _ = keys(m, tea.KeyMsg{Type: tea.KeyTab}) // after the asking session, before the done one
	if m.sel != "msg:m1" {
		t.Fatalf("tab went to %q", m.sel)
	}
	if v := m.View(); !strings.Contains(v, "held for you") || !strings.Contains(v, "a send") {
		t.Fatalf("detail:\n%s", v)
	}
	for _, l := range strings.Split(m.View(), "\n") {
		if lipgloss.Width(l) > 120 {
			t.Fatalf("too wide: %q", l)
		}
	}
	if _, cmd := keys(m, runes("K")); cmd != nil {
		t.Fatal("K on a message must not touch a session")
	}
	for key, typ := range map[string]string{"a": proto.TypeMsgSend, "d": proto.TypeMsgDrop} {
		_, cmd := keys(m, runes(key))
		cmd()
		if r := received(t, got); r.Type != typ || r.ID != "m1" {
			t.Fatalf("%s sent %+v", key, r)
		}
	}
}

func TestSentMessageIsNotSentAgain(t *testing.T) {
	m, _ := actModel(t, "msg:m1", withMessage(proto.MsgQueued))
	if _, cmd := keys(m, runes("a")); cmd != nil {
		t.Fatal("sent twice")
	}
	if v := m.View(); strings.Contains(v, "a send") || !strings.Contains(v, "3 need you") {
		t.Fatalf("view:\n%s", v)
	}
}

func TestDropAsksForAReasonWhenTheSenderCanBeTold(t *testing.T) {
	m, got := actModel(t, "a1", func(s *proto.Snapshot) {
		withMessage(proto.MsgHeld)(s)
		s.Messages[0].FromID = "w9"
	})
	m.sel = "msg:m1"
	m, cmd := keys(m, runes("d"))
	if m.ask == nil || m.ask.kind != askDrop || !strings.Contains(m.View(), "Drop the message from docs") {
		t.Fatalf("d should ask for a reason; footer: %s", m.footer(120))
	}
	_ = cmd
	m, _ = keys(m, runes("use the wiki"))
	m, cmd = keys(m, tea.KeyMsg{Type: tea.KeyEnter})
	cmd()
	if r := received(t, got); r.Type != proto.TypeMsgDrop || r.ID != "m1" || r.Text != "use the wiki" {
		t.Fatalf("enter sent %+v", r)
	}
	if !strings.Contains(m.pendingLabel, "it is told, with your reason") {
		t.Fatalf("label %q", m.pendingLabel)
	}
}

func TestSentMessageSaysWhyItWaits(t *testing.T) {
	m, got := actModel(t, "msg:m1", func(s *proto.Snapshot) {
		withMessage(proto.MsgQueued)(s)
		s.Messages[0].Wait, s.Messages[0].CanForce = "waiting for you to answer refactor", true
	})
	if v := m.View(); strings.Count(v, "sent, waiting for you to answer refactor") != 2 || !strings.Contains(v, "a deliver anyway") {
		t.Fatalf("view:\n%s", v)
	}
	_, cmd := keys(m, runes("a"))
	if cmd == nil {
		t.Fatal("a should deliver it anyway")
	}
	cmd()
	if r := received(t, got); r.Type != proto.TypeMsgSend || r.ID != "m1" {
		t.Fatalf("a sent %+v", r)
	}
}
