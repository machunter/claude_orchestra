package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"orchestra/internal/paths"
	"orchestra/internal/proto"
)

const msgLogUsage = `usage: orchestra msg log [--follow] [--short] [-n 20] [session]

  --follow, -f   keep showing messages, and what becomes of them, as they come
  --short, -s    one line per message
  -n 20          how many messages to show; 0 shows all
  session        only messages from or to this session`

// logStep is one line of the message log: something that happened to a message.
type logStep struct {
	At      time.Time     `json:"at"`
	Event   string        `json:"event"`
	Message proto.Message `json:"message"`
}

// first reports whether the step is a message's first, not something that
// happened to it later.
func (s logStep) first() bool {
	return s.Event == "held" || s.Event == "sent freely" || s.Event == "sender told"
}

// logEntry is a message and the last thing that happened to it.
type logEntry struct {
	at   time.Time // when it was written
	last logStep
	free bool
}

// msgLog reads the log step by step. A line still being written is left for
// the next read.
type msgLog struct {
	r       *bufio.Reader
	partial string
}

func (l *msgLog) next() (logStep, bool) {
	for {
		line, err := l.r.ReadString('\n')
		l.partial += line
		if err != nil {
			return logStep{}, false
		}
		var s logStep
		bad := json.Unmarshal([]byte(l.partial), &s)
		l.partial = ""
		if bad == nil && s.Message.ID != "" { // not a mode change
			return s, true
		}
	}
}

func about(m proto.Message, session string) bool {
	return session == "" || strings.EqualFold(m.From, session) || strings.EqualFold(m.ToName, session)
}

func (e logEntry) String() string {
	m, status := e.last.Message, e.last.Event
	if e.free && status == "read" {
		status = "read, sent freely"
	}
	kind := ""
	if m.Kind != "" {
		kind = "  " + m.Kind
	}
	return fmt.Sprintf("%s  %s  %s → %s%s  (%s)", e.at.Local().Format("2006-01-02 15:04"), m.ID, m.From, m.ToName, kind, status)
}

func (e logEntry) print(w io.Writer, short bool) {
	if short {
		fmt.Fprintf(w, "%s  %s\n", e, oneLine(e.last.Message.Text, 100))
		return
	}
	fmt.Fprintf(w, "%s\n    %s\n\n", e, strings.ReplaceAll(strings.TrimSpace(e.last.Message.Text), "\n", "\n    "))
}

// showLog prints the last n messages, oldest first, and says which sessions
// the log knows if there is none to print.
func showLog(w io.Writer, l *msgLog, session string, n int, short bool) {
	var entries []*logEntry
	byID := map[string]*logEntry{}
	var names []string
	for s, ok := l.next(); ok; s, ok = l.next() {
		for _, name := range []string{s.Message.From, s.Message.ToName} {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		if !about(s.Message, session) {
			continue
		}
		e := byID[s.Message.ID]
		if e == nil || s.first() {
			e = &logEntry{at: s.Message.At}
			byID[s.Message.ID] = e
			entries = append(entries, e)
		}
		e.last, e.free = s, e.free || s.Event == "sent freely"
	}
	if len(entries) == 0 {
		fmt.Fprintln(w, "No messages yet.")
		if session != "" && len(names) > 0 {
			slices.Sort(names)
			fmt.Fprintln(w, "The log has messages from or to: "+strings.Join(names, ", "))
		}
		return
	}
	if n > 0 && len(entries) > n {
		fmt.Fprintf(w, "… %d earlier (-n 0 shows all)\n\n", len(entries)-n)
		entries = entries[len(entries)-n:]
	}
	for _, e := range entries {
		e.print(w, short)
	}
}

// followStep prints a step as it happens: the message once, then only what
// becomes of it.
func followStep(w io.Writer, s logStep, short bool) {
	if s.first() {
		logEntry{at: s.At, last: s}.print(w, short)
		return
	}
	fmt.Fprintf(w, "%s  %s  %s → %s  %s\n", s.At.Local().Format("2006-01-02 15:04"), s.Message.ID, s.Message.From, s.Message.ToName, s.Event)
	if !short {
		fmt.Fprintln(w)
	}
}

// runMsgLog shows the messages between sessions. It reads the log file, so it
// works without the daemon.
func runMsgLog(args []string) int {
	fs := flag.NewFlagSet("msg log", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var follow, short bool
	for _, name := range []string{"follow", "f"} {
		fs.BoolVar(&follow, name, false, "")
	}
	for _, name := range []string{"short", "s"} {
		fs.BoolVar(&short, name, false, "")
	}
	n := fs.Int("n", 20, "")
	session := ""
	for err := fs.Parse(args); ; err = fs.Parse(fs.Args()[1:]) { // flags may follow the name
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println(msgLogUsage)
			return 0
		}
		if err != nil || fs.NArg() > 0 && session != "" {
			fmt.Fprintln(os.Stderr, msgLogUsage)
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		session = fs.Arg(0)
	}
	flags := os.O_RDONLY
	if follow {
		flags |= os.O_CREATE // so there is something to follow
	}
	f, err := os.OpenFile(paths.MessageLog(), flags, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("No messages yet.")
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	defer f.Close()
	l := &msgLog{r: bufio.NewReader(f)}
	showLog(os.Stdout, l, session, *n, short)
	for follow { // until ctrl+c
		time.Sleep(300 * time.Millisecond)
		for s, ok := l.next(); ok; s, ok = l.next() {
			if about(s.Message, session) {
				followStep(os.Stdout, s, short)
			}
		}
	}
	return 0
}
