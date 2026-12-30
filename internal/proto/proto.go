// Package proto defines the newline-delimited JSON messages on the daemon socket.
package proto

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Message types a client sends as its first line.
const (
	TypeHook      = "hook"      // from the hook shim
	TypeList      = "list"      // one snapshot, then close
	TypeSubscribe = "subscribe" // snapshot now and after every change
	TypeSpawn     = "spawn"     // start a new owned session; replies Result
	TypeAttach    = "attach"    // show session ID's tmux window; replies Result
	TypeAck       = "ack"       // mark session ID seen (Done → Idle); replies Result
	TypeShutdown  = "shutdown"  // close the tmux server and stop the daemon; replies Result first
	TypeRestore   = "restore"   // resume the sessions the last shutdown closed; replies Result
	TypeForget    = "forget"    // drop the sessions the last shutdown closed; replies Result
	TypeDecide    = "decide"    // approve or deny a held request; replies Result
	TypeReply     = "reply"     // type Text into session ID's prompt and press Enter; replies Result
	TypePick      = "pick"      // choose Option (1-based) in session ID's question; replies Result
	TypeInterrupt = "interrupt" // press Escape in session ID; replies Result
	TypeMsgIn     = "msg-in"    // from the hook shim: a message another session sent to OrchestraID; replies Result
	TypeMsgSend   = "msg-send"  // deliver held message ID; replies Result
	TypeMsgDrop   = "msg-drop"  // discard message ID, Text the reason for its sender; replies Result
	TypeMsgRead   = "msg-read"  // OrchestraID's delivered messages, as Result.Text; they are then gone
	TypeKill      = "kill"      // close session ID's window, or drop an ended session; replies Result
	TypeRename    = "rename"    // call session ID Text; replies Result with the name it got as Text
	TypePeers     = "peers"     // the other open sessions, as Result.Peers
	TypeMsgNew    = "msg-new"   // the calling session writes Text to session To (a name); replies Result with the id, and what became of it as Text
	TypeMsgMode   = "msg-mode"  // set the message controls to Text, a Mode constant; replies Result
)

// Msg is the first line every connection sends.
type Msg struct {
	Type        string          `json:"type"`
	Event       string          `json:"event,omitempty"`        // hook event name
	OrchestraID string          `json:"orchestra_id,omitempty"` // $ORCHESTRA_SESSION, if set
	Payload     json.RawMessage `json:"payload,omitempty"`      // hook stdin, verbatim
	ID          string          `json:"id,omitempty"`           // session, for attach/ack
	Spawn       *SpawnReq       `json:"spawn,omitempty"`
	Decide      *Decision       `json:"decide,omitempty"`
	Text        string          `json:"text,omitempty"`   // reply, rename
	Option      int             `json:"option,omitempty"` // pick, 1-based
	In          *Incoming       `json:"in,omitempty"`     // msg-in
	To          string          `json:"to,omitempty"`     // msg-new: the receiver's name
	Kind        string          `json:"kind,omitempty"`   // msg-new: one of MsgKinds
}

// Incoming is a message Claude Code was about to hand to a session, caught by
// the hook shim. Key makes filing it twice harmless.
type Incoming struct {
	Key    string    `json:"key"`
	To     string    `json:"to"` // orchestra session id
	Prompt string    `json:"prompt"`
	At     time.Time `json:"at"`
}

// CrossSessionTag starts a prompt that is really a message from another Claude
// session on this machine (F22).
const CrossSessionTag = "<cross-session-message"

// Message statuses.
const (
	MsgHeld      = "held"      // waiting for you
	MsgQueued    = "queued"    // sent, by you or by Free; waiting for the receiver to be between turns
	MsgDelivered = "delivered" // the receiver was told to read it
)

// Settings of the message controls (TypeMsgMode).
const (
	ModeHold   = "hold"   // every new message waits for the user
	ModeFree   = "free"   // new messages go out by themselves, within limits
	ModePause  = "pause"  // nothing goes in, in either mode
	ModeResume = "resume" // end a pause
)

// Messaging is the message controls, and what was delivered lately.
type Messaging struct {
	Mode   string    `json:"mode"` // ModeHold or ModeFree
	Paused bool      `json:"paused,omitempty"`
	Recent []Message `json:"recent,omitempty"` // oldest first, text shortened; lost on a restart
}

// MsgKinds are what a message can be. They help you scan; the rules are the same.
var MsgKinds = []string{"question", "blocker", "handoff", "reply"}

// KindDropped marks orchestra's note to a sender that the user dropped its
// message. Sessions can't send this kind.
const KindDropped = "dropped"

// MaxMsgText is the longest message; longer material goes in a file it points to.
const MaxMsgText = 4000

// Peer is another session, as a session sees it: no transcript, no last message.
type Peer struct {
	Name  string `json:"name"`
	Cwd   string `json:"cwd"`
	State string `json:"state"`
	Goal  string `json:"goal,omitempty"`
}

// Message is one session's message to another.
type Message struct {
	ID       string    `json:"id"`
	Key      string    `json:"key,omitempty"`
	From     string    `json:"from"`                // name to show
	FromID   string    `json:"from_id,omitempty"`   // orchestra session, if it is one
	FromAddr string    `json:"from_addr,omitempty"` // where Claude's SendMessage reaches the sender
	To       string    `json:"to"`                  // orchestra session id
	ToName   string    `json:"to_name"`
	Kind     string    `json:"kind,omitempty"` // empty for a message Claude Code sent
	Text     string    `json:"text"`
	At       time.Time `json:"at"`
	Status   string    `json:"status"`
	Free     bool      `json:"free,omitempty"`     // sent by Free mode, not by the user
	HeldWhy  string    `json:"held_why,omitempty"` // the limit that held it in Free

	// Set in snapshots, for queued messages.
	Wait     string `json:"wait,omitempty"`      // what it waits for, e.g. "waiting for you to answer api"
	CanForce bool   `json:"can_force,omitempty"` // msg-send again delivers it over the receiver's question
}

// Behaviors and scopes of a Decision.
const (
	Allow = "allow"
	Deny  = "deny"

	ScopeOnce    = "once"    // a: this call only
	ScopeSession = "session" // A: allow rule for the rest of the session
	ScopeRepo    = "repo"    // R: allow rule in the repo's .claude/settings.local.json
)

// Decision answers one held permission request from the list.
type Decision struct {
	Session  string `json:"session"`
	Request  string `json:"request"`
	Behavior string `json:"behavior"`           // allow | deny
	Scope    string `json:"scope,omitempty"`    // allow only; default once
	Message  string `json:"message,omitempty"`  // deny: the reason Claude reads
	Override bool   `json:"override,omitempty"` // allow a risky request without attaching (typed yes)
}

// SpawnReq asks the daemon to start a Claude session in its tmux server.
type SpawnReq struct {
	Cwd            string `json:"cwd"` // absolute
	Name           string `json:"name,omitempty"`
	Prompt         string `json:"prompt,omitempty"`
	Model          string `json:"model,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	Goal           string `json:"goal,omitempty"`   // default: the prompt's first line
	Resume         string `json:"resume,omitempty"` // Claude session id to resume (claude --resume)
}

// Closed is an owned session a shutdown closed. Its transcript remains, so it can be resumed.
type Closed struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Goal           string    `json:"goal,omitempty"`
	Cwd            string    `json:"cwd"`
	Model          string    `json:"model,omitempty"`
	PermissionMode string    `json:"permission_mode,omitempty"`
	Transcript     string    `json:"transcript,omitempty"` // none: it never got a prompt, so it restarts fresh
	ClosedAt       time.Time `json:"closed_at"`
	Crashed        bool      `json:"crashed,omitempty"` // tmux died under it, rather than a shutdown
}

// Result answers spawn, attach, ack, restore and forget.
type Result struct {
	OK    bool   `json:"ok"`
	ID    string `json:"id,omitempty"`
	Count int    `json:"count,omitempty"` // restore: sessions resumed
	Error string `json:"error,omitempty"`
	Text  string `json:"text,omitempty"` // msg-read, msg-new, rename
	Peers []Peer `json:"peers,omitempty"`
}

// Decisions the daemon can return for a PermissionRequest.
const (
	DecisionNone  = "none" // no decision: Claude's own prompt handles it
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
)

// HookReply answers a PermissionRequest hook.
type HookReply struct {
	Decision    string          `json:"decision"`
	Message     string          `json:"message,omitempty"`
	Permissions json.RawMessage `json:"permissions,omitempty"` // allow: Claude's updatedPermissions
}

// HookPayload holds the fields orchestra reads from Claude's hook input.
type HookPayload struct {
	SessionID             string          `json:"session_id"`
	TranscriptPath        string          `json:"transcript_path"`
	PermissionSuggestions json.RawMessage `json:"permission_suggestions"`
	Cwd                   string          `json:"cwd"`
	PermissionMode        string          `json:"permission_mode"`
	Model                 string          `json:"model"`
	ToolName              string          `json:"tool_name"`
	ToolInput             json.RawMessage `json:"tool_input"`
	Prompt                string          `json:"prompt"`
	NotificationType      string          `json:"notification_type"`
	Message               string          `json:"message"`
	LastAssistantMessage  string          `json:"last_assistant_message"`
	BackgroundTasks       []struct {
		ID string `json:"id"`
	} `json:"background_tasks"` // Stop: what still runs; empty, not absent, when nothing does
	Source        string `json:"source"`
	Reason        string `json:"reason"`
	ContextWindow struct {
		Size int `json:"context_window_size"`
	} `json:"context_window"`
}

// Question is one AskUserQuestion question.
type Question struct {
	Header   string   `json:"header"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Multi    bool     `json:"multi,omitempty"` // multiSelect: options toggle, then a submit step
}

// PendingView is a held permission request or question.
type PendingView struct {
	ID        string     `json:"id"`
	Tool      string     `json:"tool"`
	Summary   string     `json:"summary"`
	Questions []Question `json:"questions,omitempty"`
	Since     time.Time  `json:"since"`
	Released  bool       `json:"released"` // timed out: waiting in the session's own prompt
	Detail    string     `json:"detail,omitempty"`
	Risky     bool       `json:"risky,omitempty"`
	Why       string     `json:"why,omitempty"`
	CanAlways bool       `json:"can_always,omitempty"` // Claude offered a rule, so A and R work
}

// SessionView is what clients see of a session.
type SessionView struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	Goal            string        `json:"goal,omitempty"`
	Window          string        `json:"window,omitempty"` // tmux window id, owned sessions
	Host            string        `json:"host"`
	Cwd             string        `json:"cwd"`
	State           string        `json:"state"`
	Since           time.Time     `json:"since"`
	Activity        string        `json:"activity"`
	LastMessage     string        `json:"last_message,omitempty"`
	AskingHeuristic bool          `json:"asking_heuristic,omitempty"`
	PermissionMode  string        `json:"permission_mode,omitempty"`
	Model           string        `json:"model,omitempty"`
	Owned           bool          `json:"owned"`
	Pending         []PendingView `json:"pending,omitempty"`
	Recent          []string      `json:"recent,omitempty"`     // last tool calls, newest last
	Background      []TaskView    `json:"background,omitempty"` // background shells and agents still running
	Links           []Link        `json:"links,omitempty"`      // work other tools run for it, running first
}

// Link is work another tool runs for a session, such as a loop.
type Link struct {
	Label  string `json:"label"`
	State  string `json:"state,omitempty"` // the tool's own word; "running" is the normal one
	Detail string `json:"detail,omitempty"`
}

// String is the link on one line: its label, its state unless running, its detail.
func (l Link) String() string {
	s := l.Label
	if l.State != "" && l.State != "running" {
		s += " · " + l.State
	}
	if l.Detail != "" {
		s += " · " + l.Detail
	}
	return s
}

// TaskView is a background shell or agent a session launched.
type TaskView struct {
	What  string    `json:"what"` // shell | agent
	Label string    `json:"label,omitempty"`
	Since time.Time `json:"since"`
}

// Snapshot is the daemon's full state, sent to list/subscribe clients.
type Snapshot struct {
	Type      string        `json:"type"` // "snapshot"
	At        time.Time     `json:"at"`
	Sessions  []SessionView `json:"sessions"`
	Closed    []Closed      `json:"closed,omitempty"`   // closed by the last shutdown, not yet restored
	Messages  []Message     `json:"messages,omitempty"` // held or queued, oldest first
	Messaging Messaging     `json:"messaging"`
}

// IsQuestion reports whether the item asks the user to pick an option
// (AskUserQuestion, folder trust) rather than to approve a tool call.
func (p PendingView) IsQuestion() bool {
	return p.Tool == "AskUserQuestion" || p.Tool == "TrustFolder"
}

// Busy reports whether closing the session now would cut off work in progress.
func (v SessionView) Busy() bool {
	return v.State == "working" || v.State == "starting" || v.State == "blocked" || len(v.Background) > 0
}

// BackgroundLabel says what background work the session waits on ("" if none):
// `background agent “Adversary on step 10”`, or `3 background tasks (2 agents, 1 shell)`.
func (v SessionView) BackgroundLabel() string {
	switch n := len(v.Background); n {
	case 0:
		return ""
	case 1:
		t := v.Background[0]
		what := "background " + t.What
		if t.What == "" {
			what = "background task"
		}
		if t.Label != "" {
			what += " “" + t.Label + "”"
		}
		return what
	default:
		count := map[string]int{}
		for _, t := range v.Background {
			count[t.What]++
		}
		var parts []string
		for _, w := range []string{"agent", "shell"} {
			if c := count[w]; c > 0 {
				s := fmt.Sprintf("%d %s", c, w)
				if c > 1 {
					s += "s"
				}
				parts = append(parts, s)
			}
		}
		return fmt.Sprintf("%d background tasks (%s)", n, strings.Join(parts, ", "))
	}
}
