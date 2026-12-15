package daemon

import (
	"os"
	"testing"
)

// TestMain clears orchestra's own environment. When these tests run inside an
// orchestra session (go test from an owned Claude), the hook shim would read
// that session's ORCHESTRA_SESSION and file every test event under it.
func TestMain(m *testing.M) {
	for _, k := range []string{"ORCHESTRA_SESSION", "ORCHESTRA_HOME", "ORCHESTRA_TMUX"} {
		os.Unsetenv(k)
	}
	os.Exit(m.Run())
}
