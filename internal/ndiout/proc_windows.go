//go:build windows

package ndiout

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"rave.page/mate/internal/appdir"
	"rave.page/mate/internal/sysexec"
)

type winProc struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out io.Reader
}

func (p *winProc) Stdin() io.WriteCloser { return p.in }
func (p *winProc) Stdout() io.Reader     { return p.out }
func (p *winProc) Kill()                 { sysexec.KillTree(p.cmd.Process) }
func (p *winProc) Wait() int {
	_ = p.cmd.Wait() // exit status read below; a non-zero exit is an *ExitError here, not a failure to wait
	if p.cmd.ProcessState == nil {
		return -1
	}
	return p.cmd.ProcessState.ExitCode()
}

// Spawn starts rave-mate-ndi in control mode (hidden console, frame-path CPU class, reaped with
// the parent's job). The NDI runtime env (NDI_RUNTIME_DIR_V6/V5) is inherited.
func Spawn() (Proc, error) {
	exe, err := exePath()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	sysexec.Hide(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	sysexec.AssignToJobClass(cmd.Process, sysexec.JobRealtime) // live frame path; dies with the media child
	return &winProc{cmd: cmd, in: in, out: out}, nil
}

var (
	stagedOnce sync.Once
	stagedPath string
)

// exePath: RAVE_MATE_NDI_EXE override, else the extracted EMBED (version-exact, survives
// self-updates), else the sidecar in the install dir, else the in-repo zig-out (dev/test runs).
func exePath() (string, error) {
	if p := os.Getenv("RAVE_MATE_NDI_EXE"); p != "" {
		return p, nil
	}
	stagedOnce.Do(func() { stagedPath = stageEmbedded(embeddedNDI) })
	if stagedPath != "" {
		return stagedPath, nil
	}
	if p := appdir.SidecarPath(ExeName); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if wd, err := os.Getwd(); err == nil {
		for d := wd; ; d = filepath.Dir(d) {
			p := filepath.Join(d, "native", "zigndi", "zig-out", "bin", ExeName)
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
			if filepath.Dir(d) == d {
				break
			}
		}
	}
	return "", errors.New(ExeName + " not found (build native/zigndi or set RAVE_MATE_NDI_EXE)")
}

// stageEmbedded extracts b to <cache>/rave-mate/proc/rave-mate-ndi-<hash>.exe ("" on failure or an
// empty embed); superseded versions are pruned best-effort (a running one refuses removal).
func stageEmbedded(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return stageInto(filepath.Join(base, "rave-mate", "proc"), b)
}

func stageInto(dir string, b []byte) string {
	if os.MkdirAll(dir, 0o755) != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	dst := filepath.Join(dir, "rave-mate-ndi-"+hex.EncodeToString(sum[:6])+".exe")
	current := func() bool {
		fi, err := os.Stat(dst)
		return err == nil && fi.Size() == int64(len(b))
	}
	if !current() {
		tmp := dst + ".tmp"
		if os.WriteFile(tmp, b, 0o755) != nil {
			return ""
		}
		if os.Rename(tmp, dst) != nil {
			_ = os.Remove(tmp) // lost a race with a sibling extract, or dst in use
			if !current() {
				return ""
			}
		}
	}
	if old, err := filepath.Glob(filepath.Join(dir, "rave-mate-ndi-*.exe")); err == nil {
		for _, f := range old {
			if f != dst {
				_ = os.Remove(f) // in-use ones refuse removal: fine
			}
		}
	}
	return dst
}
