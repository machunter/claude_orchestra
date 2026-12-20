package daemon

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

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
			{Type: proto.TypeDecide, ID: api, Decide: &proto.Decision{Session: api}},
			{Type: proto.TypeReply, ID: api, Text: "yes"},
			{Type: proto.TypeKill, ID: api},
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
