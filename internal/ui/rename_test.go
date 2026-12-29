package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"orchestra/internal/proto"
)

func TestRenameFromTheList(t *testing.T) {
	m, got := actModel(t, "d1", nil)
	m, _ = keys(m, runes("e"))
	if m.ask == nil || m.ask.input.Value() != "tests" || !strings.Contains(m.footer(120), "Rename tests") {
		t.Fatalf("e should open the prompt with the current name; footer: %s", m.footer(120))
	}
	m, cmd := keys(m, runes("-db"), enter)
	if cmd == nil || m.ask != nil {
		t.Fatal("enter should send the new name")
	}
	cmd()
	if msg := received(t, got); msg.Type != proto.TypeRename || msg.ID != "d1" || msg.Text != "tests-db" {
		t.Fatalf("sent %+v", msg)
	}
	next, _ := m.Update(resultMsg{action: "rename", id: "d1", res: proto.Result{OK: true, Text: "tests-db"}})
	if s := next.(model).status; s != "renamed to tests-db" {
		t.Fatalf("status %q", s)
	}
}

func TestRenameCancelled(t *testing.T) {
	for _, k := range []tea.KeyMsg{enter, {Type: tea.KeyEsc}} { // unchanged, and esc
		m, _ := actModel(t, "d1", nil)
		if m, cmd := keys(m, runes("e"), k); cmd != nil || m.ask != nil {
			t.Fatalf("%s should close the prompt and send nothing", k)
		}
	}
}
