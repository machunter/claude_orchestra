// Package hook is the shim Claude Code runs for every hook event.
//
// Safety rule: on any failure the shim prints nothing and exits 0, so Claude
// behaves exactly as if orchestra were not installed. It prints an allow
// decision only when the daemon replied with exactly "allow".
//
// The shim also tells each orchestra session, at SessionStart, how to message
// the others (Guidance).
//
// One exception: a message from another Claude session is always blocked, even
// with no daemon. Claude Code would otherwise hand it straight to the session,
// and the user decides first (D9). It is kept for the list, never dropped.
package hook

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"orchestra/internal/proto"
)

const dialTimeout = 300 * time.Millisecond

// Run forwards one hook event to the daemon at sock. It always returns exit code 0.
func Run(event string, stdin io.Reader, stdout io.Writer, sock string) int {
	payload, err := io.ReadAll(io.LimitReader(stdin, 8<<20))
	if err != nil || !json.Valid(payload) {
		return 0
	}
	if event == "SessionStart" && os.Getenv("ORCHESTRA_SESSION") != "" {
		defer writeGuidance(stdout) // even with no daemon: it only describes commands
	}
	if event == "UserPromptSubmit" && os.Getenv("ORCHESTRA_SESSION") != "" {
		var p proto.HookPayload
		if json.Unmarshal(payload, &p) == nil && strings.HasPrefix(strings.TrimSpace(p.Prompt), proto.CrossSessionTag) {
			blockMessage(p.Prompt, stdout, sock)
			return 0
		}
	}
	conn, err := net.DialTimeout("unix", sock, dialTimeout)
	if err != nil {
		return 0 // daemon not running: stay out of the way
	}
	defer conn.Close()

	msg := proto.Msg{
		Type:        proto.TypeHook,
		Event:       event,
		OrchestraID: os.Getenv("ORCHESTRA_SESSION"),
		Payload:     payload,
	}
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := json.NewEncoder(conn).Encode(msg); err != nil {
		return 0
	}
	if event != "PermissionRequest" {
		// Wait briefly for the daemon's ack so this session's events stay in order.
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = bufio.NewReader(conn).ReadBytes('\n')
		return 0
	}

	// Wait for a decision with no deadline of our own: Claude's hook timeout
	// kills us, and the user answering on screen kills us too (spike F1).
	_ = conn.SetWriteDeadline(time.Time{})
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return 0
	}
	var reply proto.HookReply
	if json.Unmarshal(line, &reply) != nil {
		return 0
	}
	if out := render(reply); out != nil {
		_, _ = stdout.Write(out)
	}
	return 0
}

// InboxFile holds messages caught while no daemon answered, one JSON Incoming
// per line. The daemon picks them up.
func InboxFile(sock string) string { return filepath.Join(filepath.Dir(sock), "inbox.jsonl") }

// blockMessage stops a message from another session and files it with the
// daemon, or in the inbox file if the daemon doesn't confirm it.
func blockMessage(prompt string, stdout io.Writer, sock string) {
	var k [8]byte
	_, _ = rand.Read(k[:])
	in := proto.Incoming{Key: hex.EncodeToString(k[:]), To: os.Getenv("ORCHESTRA_SESSION"), Prompt: prompt, At: time.Now()}
	reason := "orchestra: a message from another session is held. Send or drop it from the list (F12)."
	if !fileMessage(in, sock) {
		if err := spoolMessage(in, InboxFile(sock)); err != nil {
			reason = "orchestra: blocked a message from another session, but could not save it: " + err.Error()
		}
	}
	out, _ := json.Marshal(map[string]any{"decision": "block", "reason": reason})
	_, _ = stdout.Write(append(out, '\n'))
}

func fileMessage(in proto.Incoming, sock string) bool {
	conn, err := net.DialTimeout("unix", sock, dialTimeout)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if json.NewEncoder(conn).Encode(proto.Msg{Type: proto.TypeMsgIn, In: &in}) != nil {
		return false
	}
	var res proto.Result
	return json.NewDecoder(conn).Decode(&res) == nil && res.OK
}

func spoolMessage(in proto.Incoming, file string) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(in)
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// render turns a daemon reply into Claude's PermissionRequest output, or nil.
func render(r proto.HookReply) []byte {
	var decision map[string]any
	switch r.Decision {
	case proto.DecisionAllow:
		decision = map[string]any{"behavior": "allow"}
		if len(r.Permissions) > 0 && json.Valid(r.Permissions) {
			decision["updatedPermissions"] = r.Permissions
		}
	case proto.DecisionDeny:
		msg := r.Message
		if msg == "" {
			msg = "Denied in orchestra."
		}
		decision = map[string]any{"behavior": "deny", "message": msg}
	default:
		return nil
	}
	out, err := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName": "PermissionRequest",
			"decision":      decision,
		},
	})
	if err != nil {
		return nil
	}
	return append(out, '\n')
}
