//go:build !darwin && !linux

package daemon

import (
	"errors"
	"net"
)

var errNoPeer = errors.New("can't tell who is calling on this system")

// PeerPID is unsupported here: every caller is refused the list's commands.
func PeerPID(net.Conn) (int, error) { return 0, errNoPeer }

// ParentPID is unsupported here.
func ParentPID(int) (int, error) { return 0, errNoPeer }
