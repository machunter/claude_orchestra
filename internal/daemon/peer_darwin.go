package daemon

import (
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

// PeerPID is the process that opened conn, as the kernel recorded it.
func PeerPID(conn net.Conn) (int, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a unix socket")
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	pid, serr := 0, error(nil)
	if err := rc.Control(func(fd uintptr) { pid, serr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID) }); err != nil {
		return 0, err
	}
	return pid, serr
}

// ParentPID is pid's parent process.
func ParentPID(pid int) (int, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	if k.Proc.P_pid != int32(pid) {
		return 0, errors.New("no such process")
	}
	return int(k.Eproc.Ppid), nil
}
