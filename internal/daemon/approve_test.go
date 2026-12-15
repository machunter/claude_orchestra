package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orchestra/internal/proto"
)

// blocked starts a held request for command in /w/api and returns the hook's
// output channel and the request id.
func blocked(t *testing.T, srv *Server, sock, command string, suggestions any) (chan string, string) {
	t.Helper()
	send(t, sock, "UserPromptSubmit", map[string]any{"cwd": "/w/api"})
	fields := map[string]any{"cwd": "/w/api", "tool_name": "Bash", "tool_input": map[string]any{"command": command}}
	if suggestions != nil {
		fields["permission_suggestions"] = suggestions
	}
	done := holdAsync(sock, fields)
	s := waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "blocked" })
	return done, s.Pending[0].ID
}

func decide(t *testing.T, sock string, d proto.Decision) proto.Result {
	t.Helper()
	d.Session = "sess-1"
	return request(t, sock, proto.Msg{Type: proto.TypeDecide, Decide: &d})
}

func output(t *testing.T, done chan string) string {
	t.Helper()
	select {
	case out := <-done:
		return out
	case <-time.After(3 * time.Second):
		t.Fatal("hook still waiting")
		return ""
	}
}

var npmTestRule = []map[string]any{
	{"type": "addRules", "rules": []map[string]any{{"toolName": "Bash", "ruleContent": "npm test:*"}}, "behavior": "allow", "destination": "localSettings"},
	{"type": "setMode", "mode": "bypassPermissions", "destination": "session"},
	{"type": "addRules", "rules": []map[string]any{{"toolName": "Bash"}}, "behavior": "deny", "destination": "session"},
}

func TestApproveNormalOnce(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	srv, sock := start(t, Config{AuditLog: audit})
	done, req := blocked(t, srv, sock, "npm test", nil)
	v := session(t, srv, "sess-1").Pending[0]
	if v.Risky || v.Detail != "npm test" || v.CanAlways {
		t.Fatalf("pending view = %+v", v)
	}
	if res := decide(t, sock, proto.Decision{Request: req, Behavior: proto.Allow}); !res.OK {
		t.Fatalf("allow: %+v", res)
	}
	out := output(t, done)
	if !strings.Contains(out, `"behavior":"allow"`) || strings.Contains(out, "updatedPermissions") {
		t.Fatalf("hook output %q", out)
	}
	b, _ := os.ReadFile(audit)
	var rec auditRecord
	if json.Unmarshal(b, &rec) != nil || rec.Decision != "allow" || rec.Scope != "once" || rec.Detail != "npm test" {
		t.Fatalf("audit = %s", b)
	}
}

func TestRiskyNeedsOverride(t *testing.T) {
	srv, sock := start(t, Config{})
	done, req := blocked(t, srv, sock, "git push --force origin main", npmTestRule)
	v := session(t, srv, "sess-1").Pending[0]
	if !v.Risky || !strings.Contains(v.Why, "force-push") {
		t.Fatalf("pending view = %+v", v)
	}
	for _, d := range []proto.Decision{
		{Request: req, Behavior: proto.Allow},
		{Request: req, Behavior: proto.Allow, Scope: proto.ScopeSession},
		{Request: req, Behavior: proto.Allow, Scope: proto.ScopeRepo, Override: true},
	} {
		if res := decide(t, sock, d); res.OK {
			t.Fatalf("daemon approved risky request with %+v", d)
		}
	}
	if st := session(t, srv, "sess-1").State; st != "blocked" {
		t.Fatalf("refusals changed state: %s", st)
	}
	if res := decide(t, sock, proto.Decision{Request: req, Behavior: proto.Allow, Override: true}); !res.OK {
		t.Fatalf("override: %+v", res)
	}
	if out := output(t, done); !strings.Contains(out, `"behavior":"allow"`) {
		t.Fatalf("hook output %q", out)
	}
}

func TestDenyRiskyWithReason(t *testing.T) {
	srv, sock := start(t, Config{})
	done, req := blocked(t, srv, sock, "rm -rf build", nil)
	if res := decide(t, sock, proto.Decision{Request: req, Behavior: proto.Deny, Message: "  keep build, run make clean  "}); !res.OK {
		t.Fatalf("deny: %+v", res)
	}
	if out := output(t, done); !strings.Contains(out, `"message":"The user denied this in orchestra. Their reason: “keep build, run make clean”"`) {
		t.Fatalf("hook output %q", out)
	}
	waitFor(t, srv, func(s proto.SessionView) bool { return len(s.Pending) == 0 })
	if res := decide(t, sock, proto.Decision{Request: req, Behavior: proto.Deny}); res.OK {
		t.Fatal("decided a request twice")
	}
}

func TestAlwaysPassesOnlyAllowRules(t *testing.T) {
	for _, c := range []struct{ scope, dest string }{{proto.ScopeSession, "session"}, {proto.ScopeRepo, "localSettings"}} {
		t.Run(c.scope, func(t *testing.T) {
			srv, sock := start(t, Config{})
			done, req := blocked(t, srv, sock, "npm test", npmTestRule)
			if !session(t, srv, "sess-1").Pending[0].CanAlways {
				t.Fatal("CanAlways false with an allow rule offered")
			}
			if res := decide(t, sock, proto.Decision{Request: req, Behavior: proto.Allow, Scope: c.scope}); !res.OK {
				t.Fatalf("allow: %+v", res)
			}
			var got struct {
				HookSpecificOutput struct {
					Decision struct {
						Behavior           string           `json:"behavior"`
						UpdatedPermissions []map[string]any `json:"updatedPermissions"`
					} `json:"decision"`
				} `json:"hookSpecificOutput"`
			}
			out := output(t, done)
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("%v: %q", err, out)
			}
			perms := got.HookSpecificOutput.Decision.UpdatedPermissions
			if len(perms) != 1 || perms[0]["type"] != "addRules" || perms[0]["behavior"] != "allow" || perms[0]["destination"] != c.dest {
				t.Fatalf("updatedPermissions = %v", perms)
			}
			if strings.Contains(out, "bypassPermissions") {
				t.Fatal("passed on a mode change")
			}
		})
	}
}

func TestAlwaysWithoutSuggestionIsRefused(t *testing.T) {
	srv, sock := start(t, Config{})
	_, req := blocked(t, srv, sock, "npm test", []map[string]any{{"type": "setMode", "mode": "acceptEdits", "destination": "session"}})
	if session(t, srv, "sess-1").Pending[0].CanAlways {
		t.Fatal("CanAlways true with only a mode change offered")
	}
	res := decide(t, sock, proto.Decision{Request: req, Behavior: proto.Allow, Scope: proto.ScopeSession})
	if res.OK || !strings.Contains(res.Error, "approve once") {
		t.Fatalf("res = %+v", res)
	}
}

func TestReleasedRequestCannotBeDecided(t *testing.T) {
	srv, sock := start(t, Config{ApprovalTimeout: 50 * time.Millisecond})
	done, req := blocked(t, srv, sock, "npm test", nil)
	if out := output(t, done); out != "" {
		t.Fatalf("timeout produced output %q", out)
	}
	waitFor(t, srv, func(s proto.SessionView) bool { return len(s.Pending) == 1 && s.Pending[0].Released })
	res := decide(t, sock, proto.Decision{Request: req, Behavior: proto.Allow})
	if res.OK || !strings.Contains(res.Error, "waiting in the session") {
		t.Fatalf("res = %+v", res)
	}
}

func TestQuestionsAreNotApproved(t *testing.T) {
	srv, sock := start(t, Config{})
	send(t, sock, "UserPromptSubmit", map[string]any{})
	holdAsync(sock, map[string]any{"tool_name": "AskUserQuestion", "tool_input": map[string]any{
		"questions": []map[string]any{{"question": "Pick?", "options": []map[string]any{{"label": "A"}}}}}})
	s := waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "asking" })
	if res := decide(t, sock, proto.Decision{Request: s.Pending[0].ID, Behavior: proto.Allow}); res.OK {
		t.Fatal("approved a question")
	}
}
