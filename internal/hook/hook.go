// Package hook is the shim Claude Code runs for every hook event.
//
// Safety rule: on any failure the shim prints nothing and exits 0, so Claude
// behaves exactly as if orchestra were not installed. It prints an allow
// decision only when the daemon replied with exactly "allow".
package hook

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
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
