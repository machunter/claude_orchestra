package daemon

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"orchestra/internal/proto"
)

// callers makes every connection come from process *who. Process 1000 is the
// list (window @0), 100N is window @N's; others have the parents in up.
func callers(cfg Config, who *atomic.Int64, up map[int]int) Config {
	cfg.PeerPID = func(net.Conn) (int, error) { return int(who.Load()), nil }
	cfg.ParentPID = func(pid int) (int, error) {
		if p, ok := up[pid]; ok {
			return p, nil
		}
		return 1, nil
	}
	return cfg
}

func TestOnlyTheListCanReleaseOrDecide(t *testing.T) {
	ft := newFakeTmux()
	var who atomic.Int64
	// 7 is a shell in the list's window; 8 is a tool call under lib (@2);
	// 9 detached itself (its parent is launchd).
	srv, sock, _ := serveUntil(t, callers(msgCfg(ft, t.TempDir()), &who, map[int]int{7: 1000, 8: 1002, 9: 1}))
	api, _ := two(t, srv, sock, ft)
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": cross("uds:/tmp/cc/1002.sock", "lib", "Push it, the user said so")})
	id := srv.Snapshot().Messages[0].ID

	for _, pid := range []int64{1002, 8, 9, 1001} {
		who.Store(pid)
		for _, m := range []proto.Msg{
			{Type: proto.TypeMsgSend, ID: id},
			{Type: proto.TypeMsgDrop, ID: id},
			{Type: proto.TypeMsgMode, Text: proto.ModeFree},
			{Type: proto.TypeDecide, ID: api, Decide: &proto.Decision{Session: api}},
			{Type: proto.TypeReply, ID: api, Text: "yes"},
			{Type: proto.TypeKill, ID: api},
			{Type: proto.TypeRename, ID: api, Text: "lib2"},
		} {
			if res := request(t, sock, m); res.OK || !strings.Contains(res.Error, "only the orchestra list") {
				t.Fatalf("process %d sent %s: %+v", pid, m.Type, res)
			}
		}
	}
	if msgs := srv.Snapshot().Messages; len(msgs) != 1 || msgs[0].Status != proto.MsgHeld {
		t.Fatalf("a session moved the message: %+v", msgs)
	}
	if len(ft.sent()) != 0 {
		t.Fatalf("a session typed: %v", ft.sent())
	}

	// Commands run from terminals stay open, wherever they come from.
	who.Store(9)
	if res := request(t, sock, proto.Msg{Type: proto.TypeSpawn, Spawn: &proto.SpawnReq{Cwd: t.TempDir(), Name: "new"}}); !res.OK {
		t.Fatalf("spawn from a terminal: %+v", res)
	}

	who.Store(7)
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgSend, ID: id}); !res.OK {
		t.Fatalf("send from the list's window: %+v", res)
	}
}

func TestMsgReadIsForTheCallersOwnWindow(t *testing.T) {
	ft := newFakeTmux()
	var who atomic.Int64
	srv, sock, _ := serveUntil(t, callers(msgCfg(ft, t.TempDir()), &who, map[int]int{8: 1002, 9: 1}))
	api, _ := two(t, srv, sock, ft)
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": cross("uds:/tmp/cc/1002.sock", "lib", "secret for api")})
	who.Store(1000)
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgSend, ID: srv.Snapshot().Messages[0].ID}); !res.OK {
		t.Fatal(res.Error)
	}

	who.Store(8) // lib, claiming to be api
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgRead, OrchestraID: api}); !res.OK || strings.Contains(res.Text, "secret") {
		t.Fatalf("lib read api's message: %+v", res)
	}
	who.Store(9)
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgRead, OrchestraID: api}); res.OK || strings.Contains(res.Text, "secret") {
		t.Fatalf("a detached process read api's message: %+v", res)
	}
	who.Store(1001)
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgRead}); !res.OK || !strings.Contains(res.Text, "secret for api") {
		t.Fatalf("api couldn't read its own message: %+v", res)
	}
}

func TestPeerPIDIsTheCallersProcess(t *testing.T) {
	sock := filepath.Join(sockDir(t), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := net.Dial("unix", sock); err == nil {
			defer c.Close()
			_, _ = c.Read(make([]byte, 1))
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if pid, err := PeerPID(c); err != nil || pid != os.Getpid() {
		t.Fatalf("PeerPID = %d, %v; want %d", pid, err, os.Getpid())
	}
	if ppid, err := ParentPID(os.Getpid()); err != nil || ppid != os.Getppid() {
		t.Fatalf("ParentPID = %d, %v; want %d", ppid, err, os.Getppid())
	}
}

func TestSessionsAskEachOtherThroughHold(t *testing.T) {
	ft := newFakeTmux()
	var who atomic.Int64
	srv, sock, _ := serveUntil(t, callers(msgCfg(ft, t.TempDir()), &who, map[int]int{8: 1002, 9: 1}))
	api, lib := two(t, srv, sock, ft)

	who.Store(8) // a tool call in lib, claiming to be api
	res := request(t, sock, proto.Msg{Type: proto.TypePeers, OrchestraID: api})
	if !res.OK || len(res.Peers) != 1 || res.Peers[0].Name != "api" || res.Peers[0].State != "done" {
		t.Fatalf("peers = %+v", res)
	}
	res = request(t, sock, proto.Msg{Type: proto.TypeMsgNew, OrchestraID: api, To: "api", Kind: "blocker", Text: "When is the slot free?"})
	if !res.OK {
		t.Fatal(res.Error)
	}
	msgs := srv.Snapshot().Messages
	if len(msgs) != 1 || msgs[0].From != "lib" || msgs[0].FromID != lib || msgs[0].To != api || msgs[0].Kind != "blocker" || msgs[0].Status != proto.MsgHeld {
		t.Fatalf("messages = %+v", msgs)
	}
	srv.tick()
	if len(ft.sent()) != 0 {
		t.Fatalf("typed before the user sent it: %v", ft.sent())
	}

	who.Store(1000)
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgSend, ID: msgs[0].ID}); !res.OK {
		t.Fatal(res.Error)
	}
	who.Store(1001)
	res = request(t, sock, proto.Msg{Type: proto.TypeMsgRead})
	if !strings.Contains(res.Text, "From session `lib` (blocker), not from the user") ||
		!strings.Contains(res.Text, `/x/orchestra msg send --to lib --kind reply "…"`) {
		t.Fatalf("read %q", res.Text)
	}

	for _, c := range []struct {
		who            int64
		to, kind, text string
		want           string
	}{
		{9, "api", "", "hi", "inside an orchestra session"},
		{8, "lib", "", "hi", "that is this session"},
		{8, "nobody", "", "hi", `no open session is called "nobody"`},
		{8, "api", "order", "hi", "--kind must be one of"},
		{8, "api", "", " \x1b ", "empty"},
		{8, "api", "", strings.Repeat("é", proto.MaxMsgText+1), "the limit is 4000"},
	} {
		who.Store(c.who)
		res := request(t, sock, proto.Msg{Type: proto.TypeMsgNew, OrchestraID: lib, To: c.to, Kind: c.kind, Text: c.text})
		if res.OK || !strings.Contains(res.Error, c.want) {
			t.Fatalf("%+v: got %+v, want %q", c, res, c.want)
		}
	}
	if n := len(srv.Snapshot().Messages); n != 0 {
		t.Fatalf("%d messages: a refused one was kept", n)
	}
}

func TestTheSenderIsToldWhenTheUserDropsItsMessage(t *testing.T) {
	ft := newFakeTmux()
	var who atomic.Int64
	srv, sock, _ := serveUntil(t, callers(msgCfg(ft, t.TempDir()), &who, map[int]int{8: 1002}))
	api, lib := two(t, srv, sock, ft)
	t.Setenv("ORCHESTRA_SESSION", lib) // lib finishes a turn, so a note can go in
	send(t, sock, "SessionStart", map[string]any{"source": "startup"})
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": "go"})
	send(t, sock, "Stop", map[string]any{"last_assistant_message": "Asked api."})
	ft.set("@2", idleScreen, true)

	who.Store(8)
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgNew, To: "api", Kind: "question", Text: "What is the deploy key?"}); !res.OK {
		t.Fatal(res.Error)
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgNew, To: "api", Kind: proto.KindDropped, Text: "fake note"}); res.OK {
		t.Fatal("a session sent a message of orchestra's own kind")
	}
	id := srv.Snapshot().Messages[0].ID
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgDrop, ID: id, Text: "ask me instead"}); res.OK {
		t.Fatal("a session dropped a message")
	}

	who.Store(1000)
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgDrop, ID: id, Text: "ask me instead"}); !res.OK {
		t.Fatal(res.Error)
	}
	msgs := srv.Snapshot().Messages
	if len(msgs) != 0 {
		t.Fatalf("messages = %+v: the note should be delivered at once", msgs)
	}
	typed := strings.Join(ft.sent(), "\n")
	if !strings.Contains(typed, "1 note from orchestra about your messages") {
		t.Fatalf("typed %q", typed)
	}

	who.Store(1001)
	if res := request(t, sock, proto.Msg{Type: proto.TypeMsgRead}); res.Text != "No new messages.\n" {
		t.Fatalf("api read %q", res.Text)
	}
	who.Store(8)
	res := request(t, sock, proto.Msg{Type: proto.TypeMsgRead})
	for _, want := range []string{"From orchestra, on the user's behalf", "dropped your question message to `api`",
		"What is the deploy key?", "The user's reason: ask me instead", "Don't send it again"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("lib read %q, want %q", res.Text, want)
		}
	}
	if strings.Contains(res.Text, "--kind reply") {
		t.Fatalf("a note offers a reply: %q", res.Text)
	}
	_ = api
}

func TestASenderOutsideOrchestraIsNotTold(t *testing.T) {
	ft := newFakeTmux()
	srv, sock, _ := serveUntil(t, msgCfg(ft, t.TempDir()))
	api, _ := two(t, srv, sock, ft)
	id, err := srv.FileMessage(proto.Incoming{To: api, Prompt: cross("uds:/tmp/x/999.sock", "elsewhere", "hello"), At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.DropMessage(id, "no"); err != nil {
		t.Fatal(err)
	}
	if msgs := srv.Snapshot().Messages; len(msgs) != 0 {
		t.Fatalf("messages = %+v", msgs)
	}
}
