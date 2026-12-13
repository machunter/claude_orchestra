package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"orchestra/internal/paths"
	"orchestra/internal/proto"
	"orchestra/internal/tmux"
	"orchestra/internal/ui"
)

func selfExe() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func writeTmuxConf() error {
	if err := os.MkdirAll(paths.Home(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(paths.TmuxConf(), []byte(tmux.Config), 0o600)
}

func tmuxDriver() tmux.Driver {
	return tmux.Driver{R: tmux.Exec{Socket: paths.TmuxSocket(), Config: paths.TmuxConf()}}
}

// sessionEnv is passed to every window, so hooks and the TUI find this daemon
// even when the tmux server was started from another environment.
func sessionEnv() map[string]string {
	return map[string]string{"ORCHESTRA_HOME": paths.Home(), "ORCHESTRA_TMUX": paths.TmuxSocket()}
}

// insideOurTmux reports whether this process runs in orchestra's tmux server.
func insideOurTmux() bool {
	t := os.Getenv("TMUX") // socket-path,pid,session
	if t == "" {
		return false
	}
	sock, _, _ := strings.Cut(t, ",")
	return filepath.Base(sock) == paths.TmuxSocket()
}

func daemonUp() bool {
	c, err := net.DialTimeout("unix", paths.Socket(), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// ensureDaemon starts `orchestra daemon` in the background unless one answers.
func ensureDaemon(exe string) error {
	if daemonUp() {
		return nil
	}
	if err := os.MkdirAll(paths.Home(), 0o700); err != nil {
		return err
	}
	logf, err := os.OpenFile(paths.DaemonLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(exe, "daemon")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	for i := 0; i < 50; i++ {
		if daemonUp() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not start; see %s", paths.DaemonLog())
}

// runLaunch is plain `orchestra`: daemon + tmux + TUI, then attach to it.
func runLaunch() int {
	fail := func(err error) int { fmt.Fprintln(os.Stderr, "orchestra:", err); return 1 }
	if _, err := exec.LookPath("tmux"); err != nil {
		return fail(errors.New("tmux is required (brew install tmux)"))
	}
	exe, err := selfExe()
	if err != nil {
		return fail(err)
	}
	if err := ensureDaemon(exe); err != nil {
		return fail(err)
	}
	if err := writeTmuxConf(); err != nil {
		return fail(err)
	}
	d := tmuxDriver()
	if err := d.EnsureUI([]string{exe, "ui"}, sessionEnv()); err != nil {
		return fail(err)
	}
	_, _ = d.R.Run("source-file", paths.TmuxConf()) // pick up config changes on a running server
	_ = d.SelectWindow("=" + tmux.Session + ":0")
	if insideOurTmux() {
		return 0
	}
	if os.Getenv("TMUX") != "" {
		fmt.Fprintln(os.Stderr, "orchestra: opening inside your tmux (nested); F12 returns to the list, your prefix + d detaches")
	}
	bin, _ := exec.LookPath("tmux")
	argv := []string{"tmux", "-L", paths.TmuxSocket(), "attach-session", "-t", "=" + tmux.Session}
	env := make([]string, 0, len(os.Environ()))
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "TMUX=") {
			env = append(env, e)
		}
	}
	return fail(syscall.Exec(bin, argv, env))
}

func runUI() int {
	cwd, _ := os.Getwd()
	err := ui.Run(ui.Options{Socket: paths.Socket(), TmuxSocket: paths.TmuxSocket(), InTmux: insideOurTmux(), Cwd: cwd})
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	return 0
}

func runNew(args []string) int {
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	cwd := fs.String("cwd", ".", "folder to run Claude in")
	name := fs.String("name", "", "session name (default: from the prompt)")
	model := fs.String("model", "", "Claude model")
	mode := fs.String("mode", "", "permission mode (default, acceptEdits, plan, auto, …)")
	_ = fs.Parse(args)
	dir, err := filepath.Abs(*cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	exe, err := selfExe()
	if err == nil {
		err = ensureDaemon(exe)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	req := proto.SpawnReq{Cwd: dir, Name: *name, Model: *model, PermissionMode: *mode, Prompt: strings.Join(fs.Args(), " ")}
	c, err := net.DialTimeout("unix", paths.Socket(), time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	defer c.Close()
	_ = json.NewEncoder(c).Encode(proto.Msg{Type: proto.TypeSpawn, Spawn: &req})
	var res proto.Result
	if err := json.NewDecoder(c).Decode(&res); err != nil {
		fmt.Fprintln(os.Stderr, "orchestra:", err)
		return 1
	}
	if !res.OK {
		fmt.Fprintln(os.Stderr, "orchestra:", res.Error)
		return 1
	}
	fmt.Println(res.ID)
	return 0
}
