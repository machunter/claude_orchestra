package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"orchestra/internal/proto"
)

func TestLinksShowOnTheirSession(t *testing.T) {
	ft := newFakeTmux()
	dir := t.TempDir()
	cfg := msgCfg(ft, dir)
	cfg.LinksDir = filepath.Join(dir, "links")
	srv, sock, _ := serveUntil(t, cfg)
	api, lib := two(t, srv, sock, ft)
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(cfg.LinksDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	put("loop-a.json", fmt.Sprintf(`{"session":%q,"label":"a-waits","state":"waiting"}`, api))
	put("loop-b.json", fmt.Sprintf(`{"session":%q,"label":"b\u001b[31m-runs","state":"running","detail":"step 2","pid":%d}`, api, os.Getpid()))
	put("loop-c.json", fmt.Sprintf(`{"session":%q,"label":"c","state":"running","pid":%d}`, lib, dead.Process.Pid))
	// None of these may show, or stop the others from showing.
	put("bad.json", "{")
	put(".tmp.json", fmt.Sprintf(`{"session":%q,"label":"half"}`, api))
	put("big.json", fmt.Sprintf(`{"session":%q,"label":"big","detail":%q}`, api, strings.Repeat("x", 5000)))
	put("nolabel.json", fmt.Sprintf(`{"session":%q}`, api))
	if err := syscall.Mkfifo(filepath.Join(cfg.LinksDir, "pipe.json"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv.tick()
	want := []proto.Link{{Label: "b[31m-runs", State: "running", Detail: "step 2"}, {Label: "a-waits", State: "waiting"}}
	if got := session(t, srv, api).Links; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("api links = %v, want %v", got, want)
	}
	if got := session(t, srv, lib).Links; len(got) != 1 || got[0].State != "process gone" {
		t.Fatalf("lib links = %+v", got)
	}

	if srv.refreshLinks() {
		t.Error("nothing changed, but refreshLinks says so")
	}
	os.Remove(filepath.Join(cfg.LinksDir, "loop-c.json"))
	srv.tick()
	if got := session(t, srv, lib).Links; len(got) != 0 {
		t.Fatalf("deleted link still shows: %+v", got)
	}
}
