package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"orchestra/internal/proto"
)

func TestLinksInRowAndDetail(t *testing.T) {
	links := []proto.Link{{Label: "eval-order-1", State: "running", Detail: "step 2"}, {Label: "soundness-2", State: "waiting"}}
	m, _ := actModel(t, "d1", func(s *proto.Snapshot) { s.Sessions[2].Links = links })
	s, _ := m.selected()
	if row := m.row(s, 140); !strings.Contains(row, "⟳ eval-order-1 · step 2 +1") || !strings.Contains(row, "Shipped it") {
		t.Errorf("row: %s", row)
	}
	for _, w := range []int{40, 90, 100, 140} {
		if got := lipgloss.Width(m.row(s, w)); got > w {
			t.Errorf("row is %d wide in a window of %d", got, w)
		}
	}
	if d := m.detailView(120); !strings.Contains(d, "⟳ eval-order-1 · step 2") || !strings.Contains(d, "⟳ soundness-2 · waiting") {
		t.Errorf("detail: %s", d)
	}
}
