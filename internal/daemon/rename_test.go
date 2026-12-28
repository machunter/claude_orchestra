package daemon

import (
	"strings"
	"testing"

	"orchestra/internal/proto"
)

func TestRename(t *testing.T) {
	ft := newFakeTmux()
	cfg := msgCfg(ft, t.TempDir())
	srv, sock, _ := serveUntil(t, cfg)
	api, lib := two(t, srv, sock, ft)
	if _, err := srv.NewMessage(api, "lib", "question", "from api"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewMessage(lib, "api", "question", "to api"); err != nil {
		t.Fatal(err)
	}

	res := request(t, sock, proto.Msg{Type: proto.TypeRename, ID: api, Text: " Auth Service "})
	if !res.OK || res.Text != "auth-service" {
		t.Fatalf("rename: %+v", res)
	}
	v := session(t, srv, api)
	if v.Name != "auth-service" || ft.names[v.Window] != "auth-service" {
		t.Fatalf("name %q, window %q", v.Name, ft.names[v.Window])
	}
	if s := loadState(cfg.StateFile)[api]; cfg.StateFile != "" && s.Name != "auth-service" {
		t.Fatalf("saved name %q", s.Name)
	}
	msgs := srv.Snapshot().Messages
	if len(msgs) != 2 || msgs[0].From != "auth-service" || msgs[1].ToName != "auth-service" {
		t.Fatalf("waiting messages kept the old name: %+v", msgs)
	}
	if _, err := srv.NewMessage(lib, "auth-service", "question", "hi"); err != nil {
		t.Fatalf("message to the new name: %v", err)
	}
	if _, err := srv.NewMessage(lib, "api", "question", "hi"); err == nil {
		t.Fatal("the old name still works")
	}

	for name, want := range map[string]string{"LIB": "another session is called lib", "!!!": "needs a letter"} {
		if res := request(t, sock, proto.Msg{Type: proto.TypeRename, ID: api, Text: name}); res.OK || !strings.Contains(res.Error, want) {
			t.Errorf("rename to %q: %+v", name, res)
		}
	}
	if n := session(t, srv, api).Name; n != "auth-service" {
		t.Errorf("a refused rename changed the name to %q", n)
	}
}
