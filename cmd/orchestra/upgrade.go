package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"orchestra/internal/paths"
)

// runUpgrade swaps in this binary without closing any session: it stops the
// running daemon (which saves its sessions), starts a new one (which finds
// them again in tmux), and restarts the list in window 0. Claude sessions keep
// running throughout. A request waiting for approval falls back to Claude's own
// prompt in its session, as when approval_timeout passes (D5).
func runUpgrade(args []string) int {
	fail := func(err error) int { fmt.Fprintln(os.Stderr, "orchestra upgrade:", err); return 1 }
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: orchestra upgrade   (build first: go build -o orchestra ./cmd/orchestra)")
		return 2
	}
	exe, err := selfExe()
	if err != nil {
		return fail(err)
	}
	if daemonUp() {
		pid, err := daemonPID()
		if err != nil {
			return fail(fmt.Errorf("finding the running daemon: %w", err))
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			return fail(fmt.Errorf("stopping daemon %d: %w", pid, err))
		}
		// Wait for the process to exit, not just the socket: on its way out it
		// still saves its sessions and removes the socket file, which must not
		// race the new daemon reading the one and creating the other.
		for i := 0; i < 100 && syscall.Kill(pid, 0) == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if syscall.Kill(pid, 0) == nil {
			return fail(fmt.Errorf("daemon %d did not exit", pid))
		}
		fmt.Printf("stopped daemon %d\n", pid)
	}
	if err := writeTmuxConf(); err != nil {
		return fail(err)
	}
	if err := ensureDaemon(exe); err != nil {
		return fail(err)
	}
	d := tmuxDriver()
	if d.HasSession() {
		_, _ = d.R.Run("source-file", paths.TmuxConf())
		if err := d.RespawnUI([]string{exe, "ui"}, sessionEnv()); err != nil {
			return fail(fmt.Errorf("restarting the list: %w", err))
		}
	}
	snap, err := fetchSnapshot()
	if err != nil {
		return fail(err)
	}
	var names, moved []string
	for _, s := range snap.Sessions {
		names = append(names, s.Name)
		for _, p := range s.Pending {
			if p.Released && !p.IsQuestion() {
				moved = append(moved, s.Name)
				break
			}
		}
	}
	fmt.Printf("orchestra upgraded to %s; %d session(s) still running", exe, len(snap.Sessions))
	if len(names) > 0 {
		fmt.Printf(": %s", strings.Join(names, ", "))
	}
	fmt.Println()
	if len(moved) > 0 {
		fmt.Printf("requests waiting during the swap are now in their session's own prompt: %s (⏎ to answer)\n", strings.Join(moved, ", "))
	}
	return 0
}

// daemonPID asks the kernel who is listening on the socket, then checks it
// really is an orchestra daemon before anyone signals it.
func daemonPID() (int, error) {
	c, err := net.DialTimeout("unix", paths.Socket(), time.Second)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	raw, err := c.(*net.UnixConn).SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var perr error
	if err := raw.Control(func(fd uintptr) { pid, perr = peerPID(int(fd)) }); err != nil {
		return 0, err
	}
	if perr != nil {
		return 0, perr
	}
	if pid <= 0 {
		return 0, errors.New("no peer process")
	}
	out, err := exec.Command("ps", "-ww", "-o", "command=", "-p", fmt.Sprint(pid)).Output()
	if err != nil {
		return 0, fmt.Errorf("process %d: %w", pid, err)
	}
	cmd := strings.Fields(string(out))
	if len(cmd) < 2 || !strings.Contains(cmd[0], "orchestra") || cmd[1] != "daemon" {
		return 0, fmt.Errorf("process %d on the socket is not an orchestra daemon: %s", pid, strings.TrimSpace(string(out)))
	}
	return pid, nil
}
