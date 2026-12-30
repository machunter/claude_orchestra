// Package state is the per-session state machine. It is pure: Apply takes a
// session and an event and returns the new session, with no I/O.
package state

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"orchestra/internal/proto"
)

// State is a session's single attention state.
type State int

const (
	Starting State = iota
	Working
	Blocked
	Asking
	Done
	Stalled
	Idle
	Ended
	Background // the turn ended, but background shells or agents it started are still running
)

var names = [...]string{"starting", "working", "blocked", "asking", "done", "stalled", "idle", "ended", "background"}

// Parse returns the state named name (as String gives it); unknown names are Idle.
func Parse(name string) State {
	for i, n := range names {
		if n == name {
			return State(i)
		}
	}
	return Idle
}

func (s State) String() string {
	if int(s) < len(names) {
		return names[s]
	}
	return "unknown"
}

// Urgency orders the inbox: lower sorts first.
func (s State) Urgency() int {
	switch s {
	case Blocked:
		return 0
	case Asking:
		return 1
	case Done:
		return 2
	case Stalled:
		return 3
	case Working, Starting:
		return 4
	case Background:
		return 5
	case Idle:
		return 6
	default:
		return 7
	}
}

// Kind is the type of an event fed to Apply.
type Kind int

const (
	SessionStart Kind = iota
	PromptSubmit
	PreTool
	PostTool
	PermissionRequest // a hook is holding a request (Pending set on the event)
	PermissionClosed  // the shim's connection closed: answered on screen, or Claude moved on
	PermissionReleased
	Notification
	Stop
	StopFailure
	SessionEnd
	Interrupted // transcript: "[Request interrupted by user]"
	Ack         // user marked the session seen
	Tick        // timer, for stall detection
	TrustPrompt // the pane shows Claude's folder trust dialog (F5); no hook fires until answered
	BackgroundStarted
	BackgroundDone
)

// BackgroundMaxAge is when a background task with no word of finishing is
// forgotten: its notification can be lost if Claude restarted meanwhile.
const BackgroundMaxAge = 24 * time.Hour

// Task is a background shell or agent the session launched.
type Task struct {
	ID    string
	What  string // "shell" or "agent"
	Label string // agent description
	Since time.Time
}

// TrustTool is the Pending.Tool of the folder trust dialog.
const TrustTool = "TrustFolder"

// ScreenTool is the Pending.Tool of a permission prompt found on screen when
// the daemon restarted: its hook is gone, so it is answered in the session.
const ScreenTool = "ScreenPrompt"

// RecentMax is how many finished tool calls Session.Recent keeps.
const RecentMax = 5

// Pending is a held permission request or AskUserQuestion.
type Pending struct {
	ID        string
	Tool      string
	Key       string // InputKey of the request
	Summary   string
	Questions []proto.Question
	Since     time.Time
	Released  bool // approval timeout passed; the shim has exited

	Detail      string          // the full command or path, for the detail pane
	Risky       bool            // D3: approve only by attaching or with an override
	Why         string          // what makes it risky
	Suggestions json.RawMessage // Claude's permission_suggestions, for "always allow"
}

// IsQuestion reports whether this pending item is an AskUserQuestion.
func (p Pending) IsQuestion() bool { return p.Tool == "AskUserQuestion" || p.Tool == TrustTool }

// Event is one input to the state machine.
type Event struct {
	Kind             Kind
	At               time.Time
	Tool             string
	Key              string // InputKey, for PostTool
	Summary          string // one-line activity summary for tool events
	Text             string // prompt, or last assistant message on Stop
	NotificationType string
	Pending          *Pending // for PermissionRequest
	RequestID        string   // for PermissionClosed / PermissionReleased
	Source           string   // SessionStart: startup, resume, clear or compact
	Task             *Task    // BackgroundStarted / BackgroundDone (ID only)
	Running          []string // Stop: ids of the tasks Claude says still run; nil if it didn't say
}

// Config holds tunables.
type Config struct {
	StallAfter time.Duration
}

// DefaultConfig is used when nothing is configured.
var DefaultConfig = Config{StallAfter: 5 * time.Minute}

// Session is everything the state machine tracks for one session.
type Session struct {
	ID              string
	Name            string
	Goal            string // first prompt, for owned sessions
	Window          string // tmux window id, for owned sessions
	Server          string // the tmux server Window is in; window ids repeat across servers
	StartCwd        string // folder Claude started in, where restore reopens it
	Cwd             string // folder it works in now
	TranscriptPath  string
	PermissionMode  string
	Model           string
	Owned           bool
	State           State
	Since           time.Time // when State last changed
	LastEventAt     time.Time // last sign of life from Claude
	Activity        string
	LastMessage     string
	AskingHeuristic bool // Asking came from "ends with ?", not from a real question
	Pending         []Pending
	Recent          []string // last finished tool calls, newest last
	Background      []Task   // background work still running
}

// Apply returns the session after event e.
func Apply(s Session, e Event, cfg Config) Session {
	s.Pending = append([]Pending(nil), s.Pending...) // never alias the caller's slices
	s.Recent = append([]string(nil), s.Recent...)
	s.Background = append([]Task(nil), s.Background...)
	if e.Kind != Ack && e.Kind != Tick && e.Kind != TrustPrompt && e.Kind != BackgroundStarted && e.Kind != BackgroundDone {
		s.LastEventAt = e.At
	}
	switch e.Kind {
	case SessionStart:
		if e.Source == "startup" || e.Source == "resume" {
			s.Background = nil // a new Claude process: earlier background work died with the old one
		}
		before := len(s.Pending)
		s.Pending = dropTool(s.Pending, TrustTool)
		trusted := len(s.Pending) != before
		if s.State == Starting || s.State == Ended || trusted && s.State == Asking && len(s.Pending) == 0 {
			s.Activity = ""
			s = setState(s, Idle, e.At)
		}
	case TrustPrompt:
		if s.State == Starting && len(s.Pending) == 0 {
			s.Pending = append(s.Pending, Pending{
				ID: "trust", Tool: TrustTool, Summary: "Trust this folder?", Since: e.At,
				// As on screen (2.1.346): the default, highlighted, is "No, exit".
				Questions: []proto.Question{{Question: "Do you trust this folder?", Options: []string{"No, exit", "Yes, I trust this folder"}}},
			})
			s.Activity = "Trust folder?"
			s = settle(s, e.At)
		}
	case PromptSubmit:
		s.Pending = nil
		s.AskingHeuristic = false
		s.LastMessage = ""
		s.Activity = "thinking"
		s = setState(s, Working, e.At)
	case PreTool:
		s.Activity = e.Summary
		if len(s.Pending) == 0 {
			s = setState(s, Working, e.At)
		}
	case PostTool:
		s.Activity = "✓ " + e.Summary
		s.Recent = append(s.Recent, e.Summary)
		if len(s.Recent) > RecentMax {
			s.Recent = s.Recent[len(s.Recent)-RecentMax:]
		}
		// The tool ran, so its request was granted, possibly on screen. Answering
		// "Yes" on screen does not kill the shim (live test), so clear it here.
		s.Pending = dropRan(s.Pending, e.Tool, e.Key)
		s.Pending = dropTool(s.Pending, ScreenTool) // a tool ran, so that prompt was answered
		s = settle(s, e.At)
	case PermissionRequest:
		if e.Pending != nil {
			s.Pending = append(s.Pending, *e.Pending)
		}
		s = settle(s, e.At)
	case PermissionClosed:
		before := len(s.Pending)
		s.Pending = dropID(s.Pending, e.RequestID)
		if len(s.Pending) != before {
			s = settle(s, e.At)
		}
	case PermissionReleased:
		for i := range s.Pending {
			if s.Pending[i].ID == e.RequestID {
				s.Pending[i].Released = true
			}
		}
	case Notification:
		// permission_prompt only confirms the native dialog is up; idle_prompt is
		// unreliable (spike F7). Neither changes state.
	case Stop:
		s.Pending = nil
		s.LastMessage = e.Text
		s.Activity = ""
		if e.Running != nil {
			s.Background = keepTasks(s.Background, e.Running)
		}
		if LooksLikeQuestion(e.Text) {
			s.AskingHeuristic = true
			s = setState(s, Asking, e.At)
		} else if len(s.Background) > 0 {
			s.AskingHeuristic = false
			s = setState(s, Background, e.At)
		} else {
			s.AskingHeuristic = false
			s = setState(s, Done, e.At)
		}
	case StopFailure:
		s.Pending = nil
		s.Activity = "turn failed"
		s = setState(s, Stalled, e.At)
	case Interrupted:
		s.Pending = nil
		s.Activity = "interrupted"
		if len(s.Background) > 0 && s.State != Ended {
			s = setState(s, Background, e.At) // Escape stops the turn, not its background work
		} else if s.State != Ended && s.State != Idle {
			s = setState(s, Done, e.At)
		}
	case BackgroundStarted:
		if e.Task != nil && !hasTask(s.Background, e.Task.ID) {
			s.Background = append(s.Background, *e.Task)
		}
		if s.State == Done || s.State == Idle {
			s = setState(s, Background, e.At)
		}
	case BackgroundDone:
		if e.Task != nil {
			s.Background = dropTask(s.Background, e.Task.ID)
		}
		s = backgroundSettled(s, e.At)
	case SessionEnd:
		s.Background = nil
		s.Pending = nil
		s = setState(s, Ended, e.At)
	case Ack:
		if (s.State == Done || s.State == Asking) && len(s.Pending) == 0 {
			s = setState(s, Idle, e.At)
		}
	case Tick:
		kept := s.Background[:0]
		for _, t := range s.Background {
			if e.At.Sub(t.Since) < BackgroundMaxAge {
				kept = append(kept, t)
			}
		}
		s.Background = kept
		s = backgroundSettled(s, e.At)
		if s.State == Working && len(s.Pending) == 0 && cfg.StallAfter > 0 &&
			e.At.Sub(s.LastEventAt) >= cfg.StallAfter {
			s.Activity = "no progress for " + cfg.StallAfter.String()
			s = setState(s, Stalled, e.At)
		}
	}
	return s
}

// backgroundSettled ends the Background state once nothing runs any more.
// Claude starts a turn by itself to report the result (F6), so Done is brief.
func backgroundSettled(s Session, at time.Time) Session {
	if s.State == Background && len(s.Background) == 0 {
		return setState(s, Done, at)
	}
	return s
}

func hasTask(ts []Task, id string) bool {
	for _, t := range ts {
		if t.ID == id {
			return true
		}
	}
	return false
}

func dropTask(ts []Task, id string) []Task {
	out := ts[:0]
	for _, t := range ts {
		if t.ID != id {
			out = append(out, t)
		}
	}
	return out
}

// keepTasks drops the tasks Claude no longer lists. It never adds one: Claude
// also lists monitors it starts by itself, which are not work to wait for.
func keepTasks(ts []Task, running []string) []Task {
	out := ts[:0]
	for _, t := range ts {
		if slices.Contains(running, t.ID) {
			out = append(out, t)
		}
	}
	return out
}

// settle derives the state from what is pending, after a request opens or closes.
func settle(s Session, at time.Time) Session {
	if len(s.Pending) == 0 {
		// Only states that were waiting on a request resume; a late close after
		// Stop must not wake a finished session.
		if s.State == Blocked || s.State == Stalled || s.State == Asking && !s.AskingHeuristic {
			return setState(s, Working, at)
		}
		return s
	}
	for _, p := range s.Pending {
		if !p.IsQuestion() {
			return setState(s, Blocked, at)
		}
	}
	s.AskingHeuristic = false
	return setState(s, Asking, at)
}

func setState(s Session, st State, at time.Time) Session {
	if s.State != st {
		s.State = st
		s.Since = at
	}
	return s
}

func dropTool(ps []Pending, tool string) []Pending {
	out := ps[:0]
	for _, p := range ps {
		if p.Tool != tool {
			out = append(out, p)
		}
	}
	return out
}

func dropID(ps []Pending, id string) []Pending {
	out := ps[:0]
	for _, p := range ps {
		if p.ID != id {
			out = append(out, p)
		}
	}
	return out
}

// dropRan clears the request for a tool call that has now run: the one with
// the same input if there is one, else the oldest for the same tool.
func dropRan(ps []Pending, tool, key string) []Pending {
	at := -1
	for i, p := range ps {
		if key != "" && p.Key == key {
			at = i
			break
		}
		if at < 0 && p.Tool == tool {
			at = i
		}
	}
	if at < 0 {
		return ps
	}
	return append(ps[:at:at], ps[at+1:]...)
}

// LooksLikeQuestion is the Stop → Asking heuristic: the last non-empty line
// ends with "?" once markdown emphasis is stripped (spike S5).
func LooksLikeQuestion(text string) bool {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimRight(strings.TrimSpace(lines[i]), "*_` ")
		if l == "" {
			continue
		}
		return strings.HasSuffix(l, "?")
	}
	return false
}
