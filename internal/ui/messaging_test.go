package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"orchestra/internal/proto"
)

func TestMessagingScreenSwitchesTheMode(t *testing.T) {
	m, got := actModel(t, "a1", func(s *proto.Snapshot) {
		s.Messaging.Recent = []proto.Message{{From: "docs", ToName: "refactor", Text: "Done yet?", At: now, Free: true}}
	})
	if v := m.View(); !strings.Contains(v, "✉ hold") {
		t.Fatalf("header:\n%s", v)
	}
	m, _ = keys(m, runes("M"))
	for _, want := range []string{"● h hold", "○ f free", "docs → refactor", "Done yet?"} {
		if v := m.View(); !strings.Contains(v, want) {
			t.Fatalf("no %q in:\n%s", want, v)
		}
	}
	for key, want := range map[string]string{"f": proto.ModeFree, "h": proto.ModeHold, "P": proto.ModePause} {
		_, cmd := keys(m, runes(key))
		cmd()
		if r := received(t, got); r.Type != proto.TypeMsgMode || r.Text != want {
			t.Fatalf("%s sent %+v", key, r)
		}
	}
	if _, cmd := keys(m, runes("K")); cmd != nil {
		t.Fatal("a session key worked on the messaging screen")
	}
	m.w = 40
	for _, l := range strings.Split(m.View(), "\n") {
		if lipgloss.Width(l) > 40 {
			t.Fatalf("too wide: %q", l)
		}
	}
	m, _ = keys(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.messaging {
		t.Fatal("esc did not close it")
	}
}

func TestPauseFromAMessageRowAndLimitReason(t *testing.T) {
	m, got := actModel(t, "msg:m1", func(s *proto.Snapshot) {
		withMessage(proto.MsgHeld)(s)
		s.Messages[0].HeldWhy = "6 messages between these two without you"
		s.Messaging = proto.Messaging{Mode: proto.ModeFree}
	})
	if v := m.View(); !strings.Contains(v, "✉ free") || !strings.Contains(v, "held: 6 messages between these two without you") {
		t.Fatalf("view:\n%s", v)
	}
	_, cmd := keys(m, runes("P"))
	cmd()
	if r := received(t, got); r.Text != proto.ModePause {
		t.Fatalf("P sent %+v", r)
	}
	m.snap.Messaging.Paused = true
	if v := m.View(); !strings.Contains(v, "✉ paused") {
		t.Fatalf("view:\n%s", v)
	}
	_, cmd = keys(m, runes("P"))
	cmd()
	if r := received(t, got); r.Text != proto.ModeResume {
		t.Fatalf("P while paused sent %+v", r)
	}
}

// A line too many scrolls the header, and the mode with it, off the screen.
func TestAStatusLineKeepsTheHeaderOnScreen(t *testing.T) {
	m, _ := actModel(t, "a1", nil)
	for _, status := range []string{"", "messaging paused"} {
		m.setStatus(status, false)
		if n := strings.Count(m.View(), "\n") + 1; n > m.h {
			t.Fatalf("status %q: %d lines on a screen of %d", status, n, m.h)
		}
	}
}
