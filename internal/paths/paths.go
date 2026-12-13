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
