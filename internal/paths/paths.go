// Package paths locates orchestra's state directory and socket.
package paths

import (
	"os"
	"path/filepath"
)

// Home is orchestra's state directory: $ORCHESTRA_HOME, else ~/.local/state/orchestra.
func Home() string {
	if h := os.Getenv("ORCHESTRA_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/tmp"
	}
	return filepath.Join(home, ".local", "state", "orchestra")
}

// Socket is the daemon's unix socket.
func Socket() string { return filepath.Join(Home(), "orchestra.sock") }

// EventLog is the append-only log of raw hook events.
func EventLog() string { return filepath.Join(Home(), "events.jsonl") }

// Settings is the --settings file with orchestra's hooks, passed to every owned session.
func Settings() string { return filepath.Join(Home(), "settings.json") }

// TmuxConf is the config orchestra's tmux server starts with.
func TmuxConf() string { return filepath.Join(Home(), "tmux.conf") }

// DaemonLog receives the output of a daemon started in the background.
func DaemonLog() string { return filepath.Join(Home(), "daemon.log") }

// AuditLog records every approve, deny and override made in orchestra.
func AuditLog() string { return filepath.Join(Home(), "audit.jsonl") }

// State holds the daemon's sessions across a restart (orchestra upgrade).
func State() string { return filepath.Join(Home(), "sessions.json") }

// Messages holds messages between sessions that were not read yet.
func Messages() string { return filepath.Join(Home(), "messages.json") }

// MessageLog records every message between sessions and what became of it.
func MessageLog() string { return filepath.Join(Home(), "messages.jsonl") }

// Closed lists the sessions the last shutdown closed, for restore.
func Closed() string { return filepath.Join(Home(), "closed.json") }

// Links is where other tools say which of their work belongs to which session.
func Links() string { return filepath.Join(Home(), "links") }

// TmuxSocket names orchestra's tmux server (tmux -L): $ORCHESTRA_TMUX, else "orchestra".
func TmuxSocket() string {
	if s := os.Getenv("ORCHESTRA_TMUX"); s != "" {
		return s
	}
	return "orchestra"
}
