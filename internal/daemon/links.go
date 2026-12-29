package daemon

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"

	"orchestra/internal/proto"
)

// Other tools tell orchestra which work belongs to which session by keeping one
// small JSON file per piece of work in LinksDir (see docs/architecture.md).
// The files are only ever shown: nothing in them is run or acted on.

const (
	maxLinkFiles = 200
	maxLinkBytes = 4096
	maxLinkText  = 60 // characters of each field shown
)

// linkFile is what a tool writes.
type linkFile struct {
	Session string `json:"session"` // orchestra's session id ($ORCHESTRA_SESSION)
	Label   string `json:"label"`
	State   string `json:"state"`
	Detail  string `json:"detail"`
	PID     int    `json:"pid"` // the process doing the work, if there is one
}

// loadLinks reads the link files in dir, by session. Files it can't use are skipped.
func loadLinks(dir string) map[string][]proto.Link {
	out := map[string][]proto.Link{}
	if dir == "" {
		return out
	}
	entries, _ := os.ReadDir(dir) // missing: no links
	n := 0
	for _, e := range entries {
		// Regular files only: opening a named pipe would hang the daemon.
		if !e.Type().IsRegular() || filepath.Ext(e.Name()) != ".json" || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if n++; n > maxLinkFiles {
			break
		}
		f, err := os.Open(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, maxLinkBytes+1))
		f.Close()
		var l linkFile
		if err != nil || len(b) > maxLinkBytes || json.Unmarshal(b, &l) != nil {
			continue
		}
		v := proto.Link{Label: linkText(l.Label), State: linkText(l.State), Detail: linkText(l.Detail)}
		if l.Session == "" || v.Label == "" {
			continue
		}
		if l.PID > 0 && errors.Is(syscall.Kill(l.PID, 0), syscall.ESRCH) {
			v.State = "process gone" // it crashed, or the machine restarted
		}
		out[l.Session] = append(out[l.Session], v)
	}
	for _, ls := range out {
		slices.SortStableFunc(ls, func(a, b proto.Link) int {
			if ar, br := a.State == "running", b.State == "running"; ar != br {
				if ar {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.Label, b.Label)
		})
	}
	return out
}

func linkText(s string) string {
	s = oneLine(s)
	if r := []rune(s); len(r) > maxLinkText {
		s = string(r[:maxLinkText-1]) + "…"
	}
	return s
}

// refreshLinks rereads the link files and reports whether anything changed.
func (s *Server) refreshLinks() bool {
	links := loadLinks(s.cfg.LinksDir)
	s.mu.Lock()
	defer s.mu.Unlock()
	if reflect.DeepEqual(links, s.links) {
		return false
	}
	s.links = links
	return true
}
