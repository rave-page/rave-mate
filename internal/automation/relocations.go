package automation

import (
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Relocations bounds: cap relocMaxEntries entries (drop-oldest), each expiring after relocMaxAge.
// Only covers the race where a capture row is saved after its file was already relocated - that
// window is seconds, so a short memory suffices.
const (
	relocMaxEntries = 64
	relocMaxAge     = 10 * time.Minute
)

// Relocations remembers recent automation relocations (old→new path) so a late writer can map a
// stale path to the file's current location. Safe for concurrent use. Zero value unusable: use
// NewRelocations.
type Relocations struct {
	mu   sync.Mutex
	now  func() time.Time
	list []relocEntry // oldest first; len <= relocMaxEntries
}

type relocEntry struct {
	from string // relocKey of the old path
	to   string // new path, verbatim
	at   time.Time
}

// NewRelocations returns an empty record; now nil = time.Now.
func NewRelocations(now func() time.Time) *Relocations {
	if now == nil {
		now = time.Now
	}
	return &Relocations{now: now, list: make([]relocEntry, 0, relocMaxEntries)}
}

// Record notes oldPath→newPath. No-op for empty or identical paths.
func (r *Relocations) Record(oldPath, newPath string) {
	if oldPath == "" || newPath == "" || relocKey(oldPath) == relocKey(newPath) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expire()
	if len(r.list) >= relocMaxEntries {
		copy(r.list, r.list[1:])
		r.list = r.list[:len(r.list)-1]
	}
	r.list = append(r.list, relocEntry{from: relocKey(oldPath), to: newPath, at: r.now()})
}

// Resolve follows recorded relocations from p (chains A→B→C resolve A to C) and returns the
// final path, or p unchanged when none applies. Only newer hops are followed, so a cycle ends.
func (r *Relocations) Resolve(p string) string {
	if p == "" {
		return p
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expire()
	cur, key := p, relocKey(p)
	for i := 0; i < len(r.list); i++ {
		if r.list[i].from == key {
			cur = r.list[i].to
			key = relocKey(cur)
		}
	}
	return cur
}

// expire drops entries older than relocMaxAge. Caller holds mu.
func (r *Relocations) expire() {
	cut := r.now().Add(-relocMaxAge)
	n := 0
	for n < len(r.list) && r.list[n].at.Before(cut) {
		n++
	}
	if n > 0 {
		r.list = append(r.list[:0], r.list[n:]...)
	}
}

// relocKey folds a path for identity: Clean always; on Windows also `\`→`/` + lower (NTFS).
func relocKey(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path.Clean(strings.ReplaceAll(p, `\`, "/")))
	}
	return filepath.Clean(p)
}
