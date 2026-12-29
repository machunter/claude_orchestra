package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func browsing(t *testing.T, typed string) (model, string) {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"api/cmd", "web", ".hidden"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "web"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	m := loaded(80, 30)
	m.form = newForm(filepath.Join(root, typed))
	m = press(m, tea.KeyCtrlO)
	if m.form.browse == nil {
		t.Fatalf("ctrl-o should open the browser: %s", m.status)
	}
	return m, root
}

func press(m model, types ...tea.KeyType) model {
	for _, k := range types {
		next, _ := m.Update(tea.KeyMsg{Type: k})
		m = next.(model)
	}
	return m
}

func typeText(m model, s string) model {
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	return next.(model)
}

func TestBrowseListsFoldersAndChooses(t *testing.T) {
	m, root := browsing(t, "")
	if got := strings.Join(m.form.browse.shown(), " "); got != "api link web" {
		t.Fatalf("shown = %q", got)
	}
	m = press(m, tea.KeyDown, tea.KeyRight, tea.KeyDown, tea.KeyEnter)
	if got := m.form.inputs[fFolder].Value(); got != filepath.Join(root, "api", "cmd") {
		t.Fatalf("folder = %q", got)
	}
	if m.form.browse != nil || m.form.focus != fPrompt {
		t.Fatal("choosing should close the browser and move to the prompt")
	}
}

func TestBrowseParentKeepsPlace(t *testing.T) {
	m, root := browsing(t, "web")
	m = press(m, tea.KeyLeft)
	if b := m.form.browse; b.dir != root || b.selected() != filepath.Join(root, "web") {
		t.Fatalf("dir %q, selected %q", b.dir, b.selected())
	}
}

func TestBrowseFilter(t *testing.T) {
	m, root := browsing(t, "")
	m = typeText(m, "WE")
	if got := m.form.browse.selected(); got != filepath.Join(root, "web") {
		t.Fatalf("selected %q", got)
	}
	m = press(m, tea.KeyBackspace, tea.KeyBackspace)
	m = typeText(m, ".")
	if got := m.form.browse.selected(); got != filepath.Join(root, ".hidden") {
		t.Fatalf("selected %q", got)
	}
	m = press(typeText(m, "zzz"), tea.KeyEnter)
	if m.form.browse == nil || !m.statusErr {
		t.Fatal("enter with no match should not choose the open folder")
	}
}

func TestBrowseMissingFolderAndCancel(t *testing.T) {
	m, root := browsing(t, "web/nope/deeper")
	if got := m.form.browse.dir; got != filepath.Join(root, "web") {
		t.Fatalf("dir = %q", got)
	}
	m = press(m, tea.KeyEsc)
	if m.form == nil || m.form.browse != nil {
		t.Fatal("esc should go back to the form")
	}
	if got := m.form.inputs[fFolder].Value(); got != filepath.Join(root, "web/nope/deeper") {
		t.Fatalf("esc changed the folder to %q", got)
	}
}

func TestBrowseViewFits(t *testing.T) {
	m, root := browsing(t, "")
	for i := 0; i < 40; i++ {
		if err := os.Mkdir(filepath.Join(root, "sub"+strings.Repeat("x", i+1)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.form.browse.open(root); err != nil {
		t.Fatal(err)
	}
	m = press(m, tea.KeyEnd)
	for _, w := range []int{40, 80} {
		m.w, m.h = w, 20
		m.setStatus("some error", true)
		v := m.View()
		if n := strings.Count(v, "\n"); n >= m.h {
			t.Errorf("width %d: %d lines on a %d-line screen", w, n+1, m.h)
		}
		for _, l := range strings.Split(v, "\n") {
			if lipgloss.Width(l) > w {
				t.Errorf("width %d: %d wide: %q", w, lipgloss.Width(l), l)
			}
		}
		if !strings.Contains(v, "web/") {
			t.Errorf("width %d: the selected last row is off screen", w)
		}
	}
}
