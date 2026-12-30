// Package daemon is orchestra's long-running service: it receives hook events,
// runs the state machine, holds permission requests and serves snapshots.
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"orchestra/internal/proto"
	"orchestra/internal/risk"
	"orchestra/internal/state"
	"orchestra/internal/tmux"
	"orchestra/internal/transcript"
)

// Config configures a Server.
type Config struct {
	Socket          string
	EventLog        string        // raw hook events, appended; empty disables
	ApprovalTimeout time.Duration // D5: after this, hand the request to Claude's own prompt
	TickEvery       time.Duration
	TranscriptPoll  time.Duration
	State           state.Config
	Host            string
	Now             func() time.Time

	// Owned sessions (nil Tmux disables spawn, attach and pane checks).
	Tmux         Tmux
	ClaudeBin    string            // claude executable
	SettingsFile string            // --settings file with orchestra's hooks
	Env          map[string]string // extra environment for session windows
	UIArgv       []string          // the TUI, run in window 0 if the tmux session is missing
	TrustAfter   time.Duration     // no hook this long after spawn: look for the trust dialog (F5)
	QuietAfter   time.Duration     // Working and silent this long: check the pane for an interrupt (F10)
	ClosedFile   string            // sessions a shutdown or crash closed, for restore; empty keeps them in memory only
	AuditLog     string            // every approve, deny and override, appended as JSON lines; empty disables
	Self         string            // how a session runs orchestra (hook.Command)
	MessageFile  string            // messages not yet read; empty keeps them in memory only
	MessageLog   string            // every message and what became of it, appended; empty disables
	InboxFile    string            // messages the shim saved while no daemon answered
	StateFile    string            // owned sessions, saved as they change and recovered on start; empty disables

	LinksDir string // files from other tools about work they run for sessions; empty disables

	// PeerPID names the process behind a connection, so the list's commands
	// are taken only from window 0 (F26). Nil turns the checks off (tests).
	PeerPID   func(net.Conn) (int, error)
	ParentPID func(int) (int, error) // nil: the system's (ParentPID)

	// Notify shows a desktop notification when sessions start needing you
	// (nil disables). Calls are batched: at most one per NotifyEvery.
	Notify      func(title, body string)
	NotifyEvery time.Duration
}

// Tmux is what the daemon needs from the tmux driver.
type Tmux interface {
	EnsureUI(argv []string, env map[string]string) error
	NewWindow(name, cwd string, env map[string]string, argv []string) (string, error)
	SelectWindow(win string) error
	Capture(win string) (string, error)
	CaptureStyled(win string) (string, error)
	PaneWindows() (map[int]string, error) // process id → window
	UIWindow() (string, error)            // window 0, the list's
	Windows() (map[string]bool, error)
	ServerID() (string, error) // empty: no server
	KillServer() error
	SessionWindows() ([]tmux.Window, error)
	Tag(win, id string) error
	SendKeys(win string, keys ...string) error
	SendText(win, text string) error
	Paste(win, text string) error
	KillWindow(win string) error
	RenameWindow(win, name string) error
	SetOption(win, name, value string) error
	ActiveWindow() (win string, attached bool)
}

// Shutdown closes orchestra's tmux server, and with it the TUI and every owned
// Claude session, then stops the daemon. The open owned sessions are saved to
// ClosedFile first, so the next daemon can offer to restore them (their
// transcripts stay, so `claude --resume <id>` works). Held hooks see the
// socket close and fall back to Claude's own prompt.
func (s *Server) Shutdown() {
	s.saveClosed()
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	if s.cfg.Tmux != nil {
		_ = s.cfg.Tmux.KillServer()
	}
	if s.stop != nil {
		s.stop()
	}
}

func (c *Config) defaults() {
	if c.ApprovalTimeout == 0 {
		c.ApprovalTimeout = 10 * time.Minute
	}
	if c.TickEvery == 0 {
		c.TickEvery = 2 * time.Second
	}
	if c.TrustAfter == 0 {
		c.TrustAfter = 3 * time.Second
	}
	if c.QuietAfter == 0 {
		c.QuietAfter = 5 * time.Second
	}
	if c.NotifyEvery == 0 {
		c.NotifyEvery = 10 * time.Second
	}
	if c.ClaudeBin == "" {
		c.ClaudeBin = "claude"
	}
	if c.TranscriptPoll == 0 {
		c.TranscriptPoll = 500 * time.Millisecond
	}
	if c.State == (state.Config{}) {
		c.State = state.DefaultConfig
	}
	if c.Host == "" {
		c.Host = "local"
	}
	if c.Now == nil {
		c.Now = time.Now
	}
}

// Server is the daemon.
type Server struct {
	cfg Config

	mu       sync.Mutex
	sessions map[string]state.Session
	tailers  map[string]context.CancelFunc
	waiters  map[string]*waiter // request id → held hook
	subs     map[chan proto.Snapshot]struct{}
	quiet    map[string]int // session → pane checks in a row with no "esc to interrupt"
	spawnMu  sync.Mutex     // one spawn at a time, so names stay unique
	nextReq  int
	logMu    sync.Mutex
	log      *os.File
	ctx      context.Context
	stop     context.CancelFunc
	closed   []proto.Closed       // closed by a shutdown or crash, not yet restored
	died     map[string]time.Time // session → when it ended without the user asking (see crash.go)
	saveMu   sync.Mutex           // one saveState at a time
	saved    []byte               // what StateFile holds, to skip writes that change nothing
	messages []proto.Message      // held, queued or delivered but unread; oldest first
	nextMsg  int
	mode     msgMode                 // hold or free, paused, and what the limits counted
	recent   []proto.Message         // the last messages delivered, shortened, for the list
	waits    map[string]string       // receiver ready for its messages → why they are not in yet (deliver)
	anyway   map[string]time.Time    // message → start of the question you said to deliver it over
	sendMu   sync.Mutex              // one round of deliveries at a time
	keepFile bool                    // recover could not read tmux: leave StateFile for the next start
	closing  bool                    // Shutdown closed tmux: no sessions to save
	escAt    map[string]time.Time    // session → last interrupt, to space out Escapes
	removed  map[string]time.Time    // killed sessions: their late hooks are ignored
	links    map[string][]proto.Link // session → work other tools run for it (LinksDir)
	present  chan proto.Snapshot     // latest snapshot for the badge and notifications
}

// waiter is a held PermissionRequest hook.
type waiter struct {
	session string
	tool    string
	key     string
	seq     int // arrival order, for oldest-first release
	ch      chan proto.HookReply
}

// New returns a server; call Serve to run it.
func New(cfg Config) *Server {
	cfg.defaults()
	return &Server{
		cfg:      cfg,
		sessions: map[string]state.Session{},
		tailers:  map[string]context.CancelFunc{},
		waiters:  map[string]*waiter{},
		subs:     map[chan proto.Snapshot]struct{}{},
		quiet:    map[string]int{},
		closed:   loadClosed(cfg.ClosedFile),
		escAt:    map[string]time.Time{},
		anyway:   map[string]time.Time{},
		removed:  map[string]time.Time{},
		died:     map[string]time.Time{},
		present:  make(chan proto.Snapshot, 1),
	}
}

// ErrAlreadyRunning means another daemon answers on the socket.
var ErrAlreadyRunning = errors.New("orchestra daemon already running")

// Listen claims the socket, removing a stale one left by a dead daemon.
func Listen(sock string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.DialTimeout("unix", sock, 300*time.Millisecond); err == nil {
		c.Close()
		return nil, ErrAlreadyRunning
	}
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(sock, 0o600)
	return ln, nil
}

// Serve accepts connections on ln until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	ctx, s.stop = context.WithCancel(ctx)
	defer s.stop()
	s.ctx = ctx
	s.loadMessages()
	if s.cfg.LinksDir != "" {
		if err := os.MkdirAll(s.cfg.LinksDir, 0o700); err != nil {
			s.logf("links: %v", err)
		}
		s.refreshLinks()
	}
	if n := s.recover(); n > 0 {
		s.logf("recovered %d session(s) from tmux", n)
		s.mu.Lock()
		paths := map[string]string{}
		for id, sess := range s.sessions {
			paths[id] = sess.TranscriptPath
		}
		s.mu.Unlock()
		for id, p := range paths {
			s.startTail(id, p)
		}
	}
	s.saveState()
	defer s.saveState() // runs after the accept loop ends: an upgrade's SIGTERM, or Shutdown
	if s.cfg.EventLog != "" {
		f, err := os.OpenFile(s.cfg.EventLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		s.log = f
		defer f.Close()
	}
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	go s.ticker(ctx)
	go s.presenter(ctx)
	s.broadcast()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.handle(conn)
	}
}

func (s *Server) ticker(ctx context.Context) {
	t := time.NewTicker(s.cfg.TickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick()
		}
	}
}

func (s *Server) tick() {
	changed := s.refreshLinks()
	s.mu.Lock()
	now := s.cfg.Now()
	for id, sess := range s.sessions {
		next := state.Apply(sess, state.Event{Kind: state.Tick, At: now}, s.cfg.State)
		if next.State != sess.State || next.Activity != sess.Activity {
			changed = true
		}
		s.sessions[id] = next
	}
	s.mu.Unlock()
	if changed {
		s.broadcast()
	}
	if s.cfg.Tmux != nil {
		s.checkPanes(now)
	}
	s.collectInbox()
	s.deliver()
	s.saveState() // a crash gives no warning, so the file is kept current
}

// Screen text that only shows while Claude is busy (checked on 2.1.346).
const busyMarker = "esc to interrupt"

// checkPanes reads tmux for what hooks can't tell: windows that closed, the
// folder trust dialog (F5) and interrupts before any output (F10).
func (s *Server) checkPanes(now time.Time) {
	wins, err := s.cfg.Tmux.Windows()
	// Asked after Windows: if the server is still the same one, a missing
	// window really was closed on its own.
	if server, serr := s.cfg.Tmux.ServerID(); serr != nil {
		return
	} else if s.collectCrashed(server, now) {
		s.broadcast()
	}
	type probe struct {
		id, win string
		trust   bool
	}
	var gone []string
	var probes []probe
	s.mu.Lock()
	for id, sess := range s.sessions {
		if sess.Window == "" || sess.State == state.Ended {
			continue
		}
		switch {
		case err == nil && !wins[sess.Window]:
			gone = append(gone, id)
		case sess.State == state.Starting && sess.LastEventAt.IsZero() && len(sess.Pending) == 0 &&
			now.Sub(sess.Since) >= s.cfg.TrustAfter:
			probes = append(probes, probe{id, sess.Window, true})
		case sess.State == state.Working && len(sess.Pending) == 0 && now.Sub(sess.LastEventAt) >= s.cfg.QuietAfter:
			probes = append(probes, probe{id, sess.Window, false})
		default:
			delete(s.quiet, id)
		}
	}
	s.mu.Unlock()

	for _, id := range gone {
		s.noteDeath(id, "", now)
		s.apply(id, state.Event{Kind: state.SessionEnd, At: now})
		s.release(id, "", "", true)
	}
	for _, p := range probes {
		text, err := s.cfg.Tmux.Capture(p.win)
		if err != nil {
			continue
		}
		low := strings.ToLower(text)
		if p.trust {
			if strings.Contains(low, "trust") && strings.Contains(low, "folder") {
				s.apply(p.id, state.Event{Kind: state.TrustPrompt, At: now})
			}
			continue
		}
		s.mu.Lock()
		if strings.Contains(low, busyMarker) {
			delete(s.quiet, p.id)
			s.mu.Unlock()
			continue
		}
		s.quiet[p.id]++
		misses := s.quiet[p.id]
		// Re-check under the lock: an event may have arrived during the capture.
		sess := s.sessions[p.id]
		stillQuiet := sess.State == state.Working && len(sess.Pending) == 0 && now.Sub(sess.LastEventAt) >= s.cfg.QuietAfter
		if misses >= 2 || !stillQuiet {
			delete(s.quiet, p.id)
		}
		s.mu.Unlock()
		if misses >= 2 && stillQuiet {
			// Two looks in a row with Claude not busy: the turn ended without a
			// Stop, i.e. it was interrupted before any output (F10).
			s.apply(p.id, state.Event{Kind: state.Interrupted, At: now})
			s.release(p.id, "", "", true)
		}
	}
}

func (s *Server) handle(conn net.Conn) {
	r := bufio.NewReader(conn)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := r.ReadBytes('\n')
	if err != nil {
		conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	var msg proto.Msg
	if json.Unmarshal(line, &msg) != nil {
		conn.Close()
		return
	}
	switch msg.Type {
	case proto.TypeHook:
		s.handleHook(conn, r, msg)
	case proto.TypeList:
		defer conn.Close()
		_ = json.NewEncoder(conn).Encode(s.Snapshot())
	case proto.TypeSubscribe:
		s.handleSubscribe(conn)
	case proto.TypeShutdown:
		// Answer first: the TUI asking for this runs in a window that is about to go.
		_ = json.NewEncoder(conn).Encode(proto.Result{OK: true})
		conn.Close()
		s.Shutdown()
	case proto.TypeSpawn, proto.TypeAttach, proto.TypeAck, proto.TypeRestore, proto.TypeForget, proto.TypeDecide,
		proto.TypeReply, proto.TypePick, proto.TypeInterrupt, proto.TypeKill, proto.TypeRename,
		proto.TypeMsgIn, proto.TypeMsgSend, proto.TypeMsgDrop, proto.TypeMsgRead, proto.TypePeers, proto.TypeMsgNew, proto.TypeMsgMode:
		defer conn.Close()
		var res proto.Result
		err := s.fromList(msg.Type, conn)
		if err == nil {
			err = s.command(conn, msg, &res)
		}
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		_ = json.NewEncoder(conn).Encode(res)
	default:
		conn.Close()
	}
}

// command runs one of the request-and-result commands.
func (s *Server) command(conn net.Conn, msg proto.Msg, res *proto.Result) error {
	var err error
	switch msg.Type {
	case proto.TypeSpawn:
		if msg.Spawn == nil {
			err = errors.New("spawn: missing request")
			break
		}
		res.ID, err = s.Spawn(*msg.Spawn)
	case proto.TypeAttach:
		err = s.Attach(msg.ID)
	case proto.TypeAck:
		err = s.Ack(msg.ID)
	case proto.TypeRestore:
		res.Count, err = s.Restore()
	case proto.TypeForget:
		err = s.Forget()
	case proto.TypeDecide:
		if msg.Decide == nil {
			err = errors.New("decide: missing decision")
			break
		}
		err = s.Answer(*msg.Decide)
	case proto.TypeReply:
		err = s.Reply(msg.ID, msg.Text)
	case proto.TypePick:
		err = s.Pick(msg.ID, msg.Option)
	case proto.TypeInterrupt:
		err = s.Interrupt(msg.ID)
	case proto.TypeMsgIn:
		if msg.In == nil {
			err = errors.New("msg-in: missing message")
			break
		}
		res.ID, err = s.FileMessage(*msg.In)
	case proto.TypeMsgSend:
		err = s.SendHeld(msg.ID)
	case proto.TypeMsgDrop:
		err = s.DropMessage(msg.ID, msg.Text)
	case proto.TypeKill:
		err = s.Kill(msg.ID)
	case proto.TypeRename:
		res.Text, err = s.Rename(msg.ID, msg.Text)
	case proto.TypeMsgRead:
		res.Text, err = s.ReadMessages(s.callerSession(conn, msg.OrchestraID))
	case proto.TypePeers:
		res.Peers = s.Peers(s.callerSession(conn, msg.OrchestraID))
	case proto.TypeMsgNew:
		var m proto.Message
		if m, err = s.newMessage(s.callerSession(conn, msg.OrchestraID), msg.To, msg.Kind, msg.Text); err == nil {
			res.ID, res.Text = m.ID, s.fate(m)
		}
	case proto.TypeMsgMode:
		err = s.SetMessaging(msg.Text)
	}
	return err
}

func (s *Server) logEvent(msg proto.Msg) {
	if s.log == nil {
		return
	}
	rec, _ := json.Marshal(struct {
		At time.Time `json:"at"`
		proto.Msg
	}{s.cfg.Now(), msg})
	s.logMu.Lock()
	_, _ = s.log.Write(append(rec, '\n'))
	s.logMu.Unlock()
}

// eventKinds maps hook event names to state machine events.
var eventKinds = map[string]state.Kind{
	"SessionStart":       state.SessionStart,
	"UserPromptSubmit":   state.PromptSubmit,
	"PreToolUse":         state.PreTool,
	"PostToolUse":        state.PostTool,
	"PostToolUseFailure": state.PostTool,
	"Notification":       state.Notification,
	"Stop":               state.Stop,
	"StopFailure":        state.StopFailure,
	"SessionEnd":         state.SessionEnd,
}

func (s *Server) handleHook(conn net.Conn, r *bufio.Reader, msg proto.Msg) {
	s.logEvent(msg)
	var p proto.HookPayload
	if json.Unmarshal(msg.Payload, &p) != nil {
		conn.Close()
		return
	}
	id := msg.OrchestraID
	if id == "" {
		id = p.SessionID
	}
	if id == "" {
		conn.Close()
		return
	}
	now := s.cfg.Now()
	s.mu.Lock()
	_, gone := s.removed[id]
	s.mu.Unlock()
	if gone { // killed from the list: its dying hooks must not bring it back
		if msg.Event != "PermissionRequest" {
			_, _ = conn.Write([]byte("{}\n"))
		}
		conn.Close()
		return
	}
	s.touch(id, msg.OrchestraID != "", p)

	if msg.Event == "PermissionRequest" {
		s.holdPermission(conn, r, id, p, now)
		return
	}
	defer conn.Close()
	kind, ok := eventKinds[msg.Event]
	if ok {
		e := state.Event{Kind: kind, At: now, Tool: p.ToolName, NotificationType: p.NotificationType}
		switch kind {
		case state.SessionStart:
			e.Source = p.Source
		case state.PromptSubmit:
			e.Text = p.Prompt
		case state.Stop:
			e.Text = p.LastAssistantMessage
			if p.BackgroundTasks != nil {
				e.Running = make([]string, 0, len(p.BackgroundTasks))
				for _, t := range p.BackgroundTasks {
					e.Running = append(e.Running, t.ID)
				}
			}
		case state.PreTool, state.PostTool:
			e.Summary = state.Summarize(p.ToolName, p.ToolInput)
			e.Key = state.InputKey(p.ToolName, p.ToolInput)
		}
		// Apply first, then release held hooks: the state machine must match
		// the tool call that ran before the released hook's close arrives.
		if kind == state.SessionEnd {
			s.noteDeath(id, p.Reason, now)
		}
		s.apply(id, e)
		switch kind {
		case state.PostTool:
			// The tool ran, so it was granted (maybe on screen, which leaves
			// the shim running): let its held hook exit quietly.
			s.release(id, p.ToolName, e.Key, false)
		case state.Stop, state.StopFailure, state.SessionEnd:
			s.release(id, "", "", true)
		}
	}
	// Ack so the shim exits only after the event is applied: this keeps
	// events from one session in order.
	_, _ = conn.Write([]byte("{}\n"))
}

// touch creates the session if needed and records its metadata.
func (s *Server) touch(id string, owned bool, p proto.HookPayload) {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	if !ok {
		sess = state.Session{ID: id, State: state.Starting, Since: s.cfg.Now(), Owned: owned}
	}
	if p.Cwd != "" {
		sess.Cwd = p.Cwd
	}
	if p.PermissionMode != "" {
		sess.PermissionMode = p.PermissionMode
	}
	if p.Model != "" {
		sess.Model = p.Model
	}
	startTail := false
	if p.TranscriptPath != "" && sess.TranscriptPath != p.TranscriptPath {
		sess.TranscriptPath = p.TranscriptPath
		startTail = true
	}
	s.sessions[id] = sess
	if startTail && s.ctx != nil {
		if cancel, ok := s.tailers[id]; ok {
			cancel()
		}
		ctx, cancel := context.WithCancel(s.ctx)
		s.tailers[id] = cancel
		go transcript.Follow(ctx, p.TranscriptPath, s.cfg.TranscriptPoll, s.onTranscript(id))
	}
	s.mu.Unlock()
}

func (s *Server) holdPermission(conn net.Conn, r *bufio.Reader, id string, p proto.HookPayload, now time.Time) {
	defer conn.Close()
	s.mu.Lock()
	s.nextReq++
	reqID := "r" + strconv.Itoa(s.nextReq)
	decide := make(chan proto.HookReply, 1)
	key := state.InputKey(p.ToolName, p.ToolInput)
	s.waiters[reqID] = &waiter{session: id, tool: p.ToolName, key: key, seq: s.nextReq, ch: decide}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiters, reqID)
		s.mu.Unlock()
	}()

	pend := &state.Pending{ID: reqID, Tool: p.ToolName, Key: key, Summary: state.Summarize(p.ToolName, p.ToolInput), Since: now,
		Detail: detail(p.ToolName, p.ToolInput), Suggestions: p.PermissionSuggestions}
	if p.ToolName == "AskUserQuestion" {
		pend.Questions = state.ParseQuestions(p.ToolInput)
	} else {
		cwd := p.Cwd
		s.mu.Lock()
		if sc := s.sessions[id].Cwd; sc != "" {
			cwd = sc // the session's folder, not wherever its shell has cd'd to
		}
		s.mu.Unlock()
		v := risk.Classify(p.ToolName, p.ToolInput, cwd)
		pend.Risky, pend.Why = v.Risky, v.Why
	}
	s.apply(id, state.Event{Kind: state.PermissionRequest, At: now, Tool: p.ToolName, Pending: pend})

	closed := make(chan struct{})
	go func() { // the shim never sends more; EOF means it exited or was killed
		_, _ = r.ReadByte()
		close(closed)
	}()
	timer := time.NewTimer(s.cfg.ApprovalTimeout)
	defer timer.Stop()

	select {
	case reply := <-decide:
		_ = json.NewEncoder(conn).Encode(reply)
		s.apply(id, state.Event{Kind: state.PermissionClosed, At: s.cfg.Now(), RequestID: reqID})
	case <-timer.C:
		_ = json.NewEncoder(conn).Encode(proto.HookReply{Decision: proto.DecisionNone})
		s.apply(id, state.Event{Kind: state.PermissionReleased, At: s.cfg.Now(), RequestID: reqID})
	case <-closed:
		s.apply(id, state.Event{Kind: state.PermissionClosed, At: s.cfg.Now(), RequestID: reqID})
	case <-s.ctx.Done():
	}
}

// Decide answers a held request. Approvals are not exposed to clients yet
// (build step 4); this exists for tests and the next step.
func (s *Server) Decide(reqID string, reply proto.HookReply) error {
	s.mu.Lock()
	w, ok := s.waiters[reqID]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("no pending request %s", reqID)
	}
	select {
	case w.ch <- reply:
		return nil
	default:
		return fmt.Errorf("request %s already decided", reqID)
	}
}

// release lets held hooks of a session exit with no decision: all of them, or
// the one for the tool call that just ran (same input, else oldest same tool).
// Claude has already moved past these requests.
func (s *Server) release(session, tool, key string, all bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var exact, oldest *waiter
	for _, w := range s.waiters {
		if w.session != session {
			continue
		}
		if all {
			nonBlockingSend(w.ch, proto.HookReply{Decision: proto.DecisionNone})
			continue
		}
		if w.tool != tool {
			continue
		}
		if w.key == key && (exact == nil || w.seq < exact.seq) {
			exact = w
		}
		if oldest == nil || w.seq < oldest.seq {
			oldest = w
		}
	}
	if exact != nil {
		oldest = exact
	}
	if oldest != nil {
		nonBlockingSend(oldest.ch, proto.HookReply{Decision: proto.DecisionNone})
	}
}

func nonBlockingSend(ch chan proto.HookReply, r proto.HookReply) {
	select {
	case ch <- r:
	default:
	}
}

func (s *Server) apply(id string, e state.Event) {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	if !ok {
		if _, gone := s.removed[id]; gone {
			s.mu.Unlock()
			return
		}
		sess = state.Session{ID: id, State: state.Starting, Since: e.At}
	}
	s.sessions[id] = state.Apply(sess, e, s.cfg.State)
	s.mu.Unlock()
	s.broadcast()
}

// Snapshot returns every session, most urgent first.
func (s *Server) Snapshot() proto.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := proto.Snapshot{Type: "snapshot", At: s.cfg.Now(), Sessions: []proto.SessionView{}, Closed: slices.Clone(s.closed), Messaging: s.messaging()}
	for _, m := range s.messages {
		if m.Status != proto.MsgDelivered {
			if m.Status == proto.MsgQueued {
				m.Wait, m.CanForce = s.waitsFor(m)
			}
			snap.Messages = append(snap.Messages, m)
		}
	}
	list := make([]state.Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		list = append(list, sess)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.State.Urgency() != b.State.Urgency() {
			return a.State.Urgency() < b.State.Urgency()
		}
		if !a.Since.Equal(b.Since) {
			return a.Since.Before(b.Since)
		}
		return a.ID < b.ID
	})
	for _, sess := range list {
		name := sess.Name
		if name == "" {
			name = shortID(sess.ID)
		}
		v := proto.SessionView{
			ID: sess.ID, Name: name, Goal: sess.Goal, Window: sess.Window, Recent: sess.Recent, Host: s.cfg.Host, Cwd: sess.Cwd, State: sess.State.String(), Since: sess.Since,
			Activity: sess.Activity, LastMessage: sess.LastMessage, AskingHeuristic: sess.AskingHeuristic,
			PermissionMode: sess.PermissionMode, Model: sess.Model, Owned: sess.Owned,
			Links: s.links[sess.ID],
		}
		for _, t := range sess.Background {
			v.Background = append(v.Background, proto.TaskView{What: t.What, Label: t.Label, Since: t.Since})
		}
		for _, p := range sess.Pending {
			v.Pending = append(v.Pending, proto.PendingView{
				ID: p.ID, Tool: p.Tool, Summary: p.Summary, Questions: p.Questions, Since: p.Since, Released: p.Released,
				Detail: p.Detail, Risky: p.Risky, Why: p.Why, CanAlways: len(alwaysRules(p.Suggestions, proto.ScopeSession)) > 0,
			})
		}
		snap.Sessions = append(snap.Sessions, v)
	}
	return snap
}

func (s *Server) handleSubscribe(conn net.Conn) {
	defer conn.Close()
	ch := make(chan proto.Snapshot, 1)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()
	enc := json.NewEncoder(conn)
	if enc.Encode(s.Snapshot()) != nil {
		return
	}
	for {
		select {
		case snap := <-ch:
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if enc.Encode(snap) != nil {
				return
			}
		case <-s.ctx.Done():
			return
		}
	}
}

// broadcast sends a fresh snapshot to every subscriber, replacing any it hasn't read yet.
func (s *Server) broadcast() {
	snap := s.Snapshot()
	select { // latest wins, like the subscribers below
	case <-s.present:
	default:
	}
	select {
	case s.present <- snap:
	default:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- snap:
		default:
		}
	}
}

// logf writes a line to the daemon's stderr (daemon.log when started in the background).
func (s *Server) logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "orchestra daemon: "+format+"\n", args...)
}
