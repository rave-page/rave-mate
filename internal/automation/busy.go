package automation

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Busy-file gate. An unattended chain must never start on a file another process is still writing:
// on 2026-12-25 OBS held a 4K recording open for 62 min while rename-from-event fired at it every
// sweep, copy-fell-back over the sharing violation (7 truncated copies, 84 GB, encoder lag on stream).
// Vars, not consts, so tests can shrink them.
var (
	// busySettle: mtime younger than this = still being written. Covers writers that hold no
	// exclusive lock (Linux/macOS have no mandatory share modes).
	busySettle = 10 * time.Second
	// busyRetryDelay: watcher re-check interval for a dispatched path that was busy.
	busyRetryDelay = 15 * time.Second
)

// fileBusy reports whether path is still being written: held open by another process (Windows
// exclusive-open probe) or modified within busySettle. A missing/unstattable path is not busy -
// the chain surfaces that error itself.
func fileBusy(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false
	}
	// age < 0 (mtime in the future: clock skew, foreign fs) is not "being written" - else busy forever.
	if age := time.Since(fi.ModTime()); age >= 0 && age < busySettle {
		return true
	}
	return fileLocked(path)
}

// busyErr fails a hand-picked single-file run fast instead of half-running it on a file still
// being written (RunManual, StartRun). nil = free.
func busyErr(path string) error {
	if !fileBusy(path) {
		return nil
	}
	return fmt.Errorf("%s is still being written (held open by another program or modified in the "+
		"last %s) - run it again once that program has finished with it", filepath.Base(path), busySettle)
}
