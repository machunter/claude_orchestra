package hook

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestOrchestraSessionsAreToldAtStart(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "none.sock") // no daemon: still told
	for _, owned := range []bool{true, false} {
		id := ""
		if owned {
			id = "s1"
		}
		t.Setenv("ORCHESTRA_SESSION", id)
		var out bytes.Buffer
		Run("SessionStart", strings.NewReader(`{"session_id":"x","source":"compact"}`), &out, sock)
		if !owned {
			if out.Len() != 0 {
				t.Fatalf("a session orchestra doesn't own was told: %q", out.String())
			}
			continue
		}
		var v struct {
			Out struct {
				Event   string `json:"hookEventName"`
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out.Bytes(), &v); err != nil || v.Out.Event != "SessionStart" {
			t.Fatalf("%q: %v", out.String(), err)
		}
		for _, want := range []string{" peers", " msg send --to <name>", " msg read", "not from the user"} {
			if !strings.Contains(v.Out.Context, want) {
				t.Fatalf("guidance lacks %q: %s", want, v.Out.Context)
			}
		}
	}
}

func TestCommandQuotesOnlyWhenNeeded(t *testing.T) {
	if got := Command("/a/orchestra"); got != "/a/orchestra" {
		t.Fatal(got)
	}
	if got := Command("/a b/orchestra"); got != `"/a b/orchestra"` {
		t.Fatal(got)
	}
}
