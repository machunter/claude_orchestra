package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"orchestra/internal/proto"
	"orchestra/internal/state"
)

// Answer applies a decision made in the list to a held permission request.
//
// The risk rule (D3) is enforced here, not only in the TUI: a risky request
// is approved only with Override, and an override approves once. "Always"
// scopes pass on the allow rules Claude itself suggested, never mode changes.
func (s *Server) Answer(d proto.Decision) error {
	s.mu.Lock()
	sess, ok := s.sessions[d.Session]
	var p state.Pending
	found := false
	if ok {
		for _, q := range sess.Pending {
			if q.ID == d.Request {
				p, found = q, true
			}
		}
	}
	s.mu.Unlock()
	if !found {
		return errors.New("that request is no longer pending")
	}
	if p.Released {
		return errors.New("it is waiting in the session now: attach (⏎) to answer it there")
	}
	if p.IsQuestion() {
		return errors.New("this is a question: answer it in the session")
	}

	reply := proto.HookReply{}
	scope := d.Scope
	switch d.Behavior {
	case proto.Allow:
		if scope == "" {
			scope = proto.ScopeOnce
		}
		if scope != proto.ScopeOnce && scope != proto.ScopeSession && scope != proto.ScopeRepo {
			return fmt.Errorf("unknown scope %q", scope)
		}
		if p.Risky && !d.Override {
			return fmt.Errorf("risky (%s): attach to approve it, or override with !", p.Why)
		}
		if d.Override && scope != proto.ScopeOnce {
			return errors.New("an override approves this one call only")
		}
		if scope != proto.ScopeOnce {
			perms := alwaysRules(p.Suggestions, scope)
			if perms == nil {
				return errors.New("Claude offered no rule to remember for this; approve once with a")
			}
			reply.Permissions = perms
		}
		reply.Decision = proto.DecisionAllow
	case proto.Deny:
		scope = ""
		reply.Decision = proto.DecisionDeny
		reply.Message = denyMessage(d.Message)
	default:
		return fmt.Errorf("unknown decision %q", d.Behavior)
	}

	err := s.Decide(d.Request, reply)
	s.audit(auditRecord{
		Session: d.Session, Name: sess.Name, Request: d.Request, Tool: p.Tool, Detail: p.Detail,
		Risky: p.Risky, Why: p.Why, Decision: d.Behavior, Scope: scope, Override: d.Override,
		Message: reply.Message, Rules: reply.Permissions, Error: errString(err),
	})
	return err
}

// alwaysRules turns Claude's permission_suggestions into updatedPermissions for
// scope: only allow rules and added directories, written to the session or to
// the repo's .claude/settings.local.json. Mode changes (which can mean
// bypassPermissions) and anything unrecognised are dropped. nil if none remain.
func alwaysRules(suggestions json.RawMessage, scope string) json.RawMessage {
	if len(suggestions) == 0 {
		return nil
	}
	var in []map[string]any
	if json.Unmarshal(suggestions, &in) != nil {
		return nil
	}
	dest := "session"
	if scope == proto.ScopeRepo {
		dest = "localSettings"
	}
	var out []map[string]any
	for _, e := range in {
		switch e["type"] {
		case "addRules":
			if e["behavior"] != "allow" {
				continue
			}
		case "addDirectories":
		default:
			continue
		}
		e["destination"] = dest
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return b
}

// detail is the full text a reviewer needs: the whole command, or the path.
func detail(tool string, input json.RawMessage) string {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	str := func(k string) string { v, _ := in[k].(string); return v }
	var d string
	switch tool {
	case "Bash":
		d = str("command")
	case "Write", "Edit", "MultiEdit", "Read":
		d = str("file_path")
	case "NotebookEdit":
		d = str("notebook_path")
	case "WebFetch":
		d = str("url")
	case "AskUserQuestion":
		return ""
	default:
		d = string(input)
	}
	if r := []rune(d); len(r) > 2000 {
		d = string(r[:1999]) + "…"
	}
	return d
}

type auditRecord struct {
	At       time.Time       `json:"at"`
	Session  string          `json:"session"`
	Name     string          `json:"name"`
	Request  string          `json:"request"`
	Tool     string          `json:"tool"`
	Detail   string          `json:"detail,omitempty"`
	Risky    bool            `json:"risky,omitempty"`
	Why      string          `json:"why,omitempty"`
	Decision string          `json:"decision"`
	Scope    string          `json:"scope,omitempty"`
	Override bool            `json:"override,omitempty"`
	Message  string          `json:"message,omitempty"`
	Rules    json.RawMessage `json:"rules,omitempty"`
	Error    string          `json:"error,omitempty"` // the hook had gone: the decision did not land
}

// audit appends one decision to AuditLog.
func (s *Server) audit(r auditRecord) {
	if s.cfg.AuditLog == "" {
		return
	}
	r.At = s.cfg.Now()
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	f, err := os.OpenFile(s.cfg.AuditLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	f.Close()
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// denyMessage attributes the reason to the user. Claude reads it as a tool
// result, and bare instructions there look like prompt injection: a live test
// had Claude refuse to act on an unattributed reason.
func denyMessage(reason string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" {
		return "The user denied this in orchestra (no reason given)."
	}
	return "The user denied this in orchestra. Their reason: \u201c" + reason + "\u201d"
}
