package ui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// browser picks the new session's folder by walking the filesystem. Row 0 is
// the open folder itself; the rows after it are its subfolders.
type browser struct {
	dir    string   // the open folder, absolute
	subs   []string // its subfolders, sorted
	filter string   // typed so far; a leading "." also shows hidden folders
	cur    int      // selected row
}

// newBrowser opens at the typed folder, or at its closest parent that can be read.
func newBrowser(typed, base string) (*browser, error) {
	dir, err := absDir(typed, base)
	if err != nil {
		dir = base
	}
	b := &browser{}
	for {
		err := b.open(dir)
		if err == nil {
			return b, nil
		}
		up := filepath.Dir(dir)
		if up == dir {
			return nil, err
		}
		dir = up
	}
}

// open lists dir. On an error the browser stays where it was.
func (b *browser) open(dir string) error {
	list, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var subs []string
	for _, e := range list {
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			fi, err := os.Stat(filepath.Join(dir, e.Name()))
			isDir = err == nil && fi.IsDir()
		}
		if isDir {
			subs = append(subs, e.Name())
		}
	}
	sort.Slice(subs, func(i, j int) bool { return strings.ToLower(subs[i]) < strings.ToLower(subs[j]) })
	b.dir, b.subs, b.filter, b.cur = dir, subs, "", 0
	return nil
}

// shown is the subfolders that match the filter.
func (b *browser) shown() []string {
	var out []string
	for _, s := range b.subs {
		if strings.HasPrefix(s, ".") && !strings.HasPrefix(b.filter, ".") {
			continue
		}
		if strings.Contains(strings.ToLower(s), strings.ToLower(b.filter)) {
			out = append(out, s)
		}
	}
	return out
}

// selected is the folder under the cursor.
func (b *browser) selected() string {
	if list := b.shown(); b.cur > 0 && b.cur <= len(list) {
		return filepath.Join(b.dir, list[b.cur-1])
	}
	return b.dir
}

func (b *browser) setFilter(s string) {
	b.filter, b.cur = s, 0
	if s != "" && len(b.shown()) > 0 {
		b.cur = 1
	}
}

// up opens the parent with the cursor on the folder it came from.
func (b *browser) up() error {
	from := filepath.Base(b.dir)
	if err := b.open(filepath.Dir(b.dir)); err != nil {
		return err
	}
	for i, s := range b.shown() {
		if s == from {
			b.cur = i + 1
		}
	}
	return nil
}

func (m model) updateBrowse(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	f := m.form
	b := f.browse
	m.setStatus("", false)
	var err error
	switch k.String() {
	case "esc", "ctrl+c":
		f.browse = nil
	case "up", "ctrl+p":
		b.cur = max(b.cur-1, 0)
	case "down", "ctrl+n":
		b.cur = min(b.cur+1, len(b.shown()))
	case "pgup":
		b.cur = max(b.cur-m.browseRows(), 0)
	case "pgdown":
		b.cur = min(b.cur+m.browseRows(), len(b.shown()))
	case "home":
		b.cur = 0
	case "end":
		b.cur = len(b.shown())
	case "right", "tab":
		if b.cur > 0 {
			err = b.open(b.selected())
		}
	case "left", "shift+tab":
		err = b.up()
	case "backspace":
		if r := []rune(b.filter); len(r) > 0 {
			b.setFilter(string(r[:len(r)-1]))
		} else {
			err = b.up()
		}
	case "enter":
		if b.filter != "" && b.cur == 0 {
			m.setStatus("no folder matches "+b.filter, true)
			return m, nil
		}
		f.inputs[fFolder].SetValue(b.selected())
		f.inputs[fFolder].CursorEnd()
		f.browse = nil
		f.inputs[f.focus].Blur()
		f.focus = fPrompt
		return m, f.inputs[f.focus].Focus()
	default:
		if (k.Type == tea.KeyRunes || k.Type == tea.KeySpace) && !k.Alt {
			b.setFilter(b.filter + printable(string(k.Runes)))
		}
	}
	if err != nil {
		m.setStatus(err.Error(), true)
	}
	return m, nil
}

// browseRows is how many rows fit: the screen less the header, the title, the
// filter, the hints and the status.
func (m model) browseRows() int { return max(m.h-9, 3) }

func (m model) browseView(w int) string {
	b := m.form.browse
	var s strings.Builder
	title := " " + stTitle.Render("Choose a folder") + "  "
	// Keep the end of a long path: that is the part that tells folders apart.
	path := printable(b.dir)
	if over := lipgloss.Width(path) - (w - lipgloss.Width(title) - 1); over > 0 {
		path = ansi.TruncateLeft(path, over+1, "…")
	}
	s.WriteString(title + path + "\n")
	filter := stDim.Render("type to filter")
	if b.filter != "" {
		filter = b.filter + "█"
	}
	s.WriteString(ansi.Truncate(" "+stKey.Render("/")+" "+filter, w, "…") + "\n\n")

	list, rows := b.shown(), m.browseRows()
	first := max(b.cur-rows+1, 0)
	for i := first; i <= len(list) && i < first+rows; i++ {
		name := "·  this folder"
		if i > 0 {
			name = "   " + printable(list[i-1]) + "/"
		}
		line := pad("  "+name, w)
		if i == b.cur {
			line = stSel.Render(line)
		}
		s.WriteString(line + "\n")
	}
	hint := " ⏎ choose · → open · ← parent · ↑/↓ move · . hidden · esc back"
	s.WriteString("\n" + stDim.Render(ansi.Truncate(hint, w, "…")) + "\n")
	if m.status != "" {
		st := printable(m.status)
		if m.statusErr {
			st = stErr.Render(st)
		}
		s.WriteString(ansi.Truncate(" "+st, w, "…") + "\n")
	}
	return s.String()
}

// printable drops control characters: a folder name may hold any byte but / and NUL.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
