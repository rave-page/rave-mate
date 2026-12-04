//go:build zigui && windows

package webui

import (
	"os"
	"os/exec"
	"testing"

	"rave.page/mate/internal/sysexec"
)

// TestZigShellWindowedSmoke is the B6 real-window gate: genuine WebView2 window in the Zig child,
// spawned hidden exactly as production does, captures asserted >1% non-black (never "non-empty
// PNG" - a solid-black file passes that; ZIG_UI_GUIDE.md §5).
func TestZigShellWindowedSmoke(t *testing.T) {
	if os.Getenv(smokeEnv) == "" {
		t.Skip("set " + smokeEnv + "=1 to run the real windowed smoke (opens a WebView2 window)")
	}
	exe := zigShellTestExe(t)
	runWindowedSmoke(t, func() *exec.Cmd {
		cmd := exec.Command(exe, "feature", procFeatureName)
		cmd.Env = os.Environ()
		sysexec.Hide(cmd) // production parity: the child's first window inherits SW_HIDE
		return cmd
	})
}
