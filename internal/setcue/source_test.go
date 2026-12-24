package setcue

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sample = `{"version":1,"events":[{"title":"Orbit","start":1800000000,"end":1800003600,"status":"listed","booker":"private","link":"private"},{"title":"Declined","start":1800000000,"status":"declined"}]}`

func isolated(t *testing.T) *Source {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	s := New()
	if s.path != filepath.Join(home, ".local", "share", "setcue", "rave-mate.json") {
		t.Fatal("unexpected home")
	}
	return s
}

func TestFeedAndPeerLease(t *testing.T) {
	s := isolated(t)
	now := time.Unix(1800001800, 0)
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	out := s.refresh()
	if got, src := s.Match(now, 0); got.Title != "Orbit" || src != "local" || bytes.Contains(out, []byte("private")) || bytes.Contains(out, []byte("Declined")) {
		t.Fatalf("invalid projection %s", out)
	}
	if s.Title(now.Add(31*time.Minute)) != "" {
		t.Fatal("end ignored")
	}
	if got, _ := s.Match(now.Add(31*time.Minute), 2); got.Title != "Orbit" {
		t.Fatal("buffer ignored")
	}
	other := isolated(t)
	other.Receive("a", out)
	if got, src := other.Match(now, 0); got.Title != "Orbit" || src != "peer" {
		t.Fatal("missing peer slot")
	}
	if len(decode(other.refresh())) != 0 {
		t.Fatal("re-exported a received slot")
	}
	other.Connections(map[string]bool{"a": true})
	if other.Title(now) == "" {
		t.Fatal("connected peer was lost")
	}
	other.Connections(nil)
	if other.Title(now) != "" {
		t.Fatal("disconnect retained a booking")
	}
	other.Receive("a", out)
	x := other.peers["a"]
	x.until = time.Now().Add(-time.Second)
	other.peers["a"] = x
	if other.Title(now) != "" {
		t.Fatal("stale lease matched")
	}
	other.Receive("a", out)
	if err := os.Remove(s.path); err != nil {
		t.Fatal(err)
	}
	other.Receive("a", s.refresh())
	if other.Title(now) != "" || s.Title(now) != "" {
		t.Fatal("removal did not revoke")
	}
}

func TestBoundsAndPrecedence(t *testing.T) {
	s := isolated(t)
	now := time.Unix(1800001800, 0)
	many, err := json.Marshal(snapshot{Version: 1, Events: make([]Event, maxEvents+1)})
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range [][]byte{many, bytes.Repeat([]byte{' '}, maxBytes+1), []byte("{"),
		[]byte(strings.Replace(sample, `"version":1`, `"version":2`, 1)),
		[]byte(strings.Replace(sample, "Orbit", strings.Repeat("X", 121), 1)),
		[]byte(strings.Replace(sample, "Orbit", `Bad\nTitle`, 1)),
		[]byte(strings.Replace(sample, "1800003600", "1799999999", 1)),
		[]byte(strings.Replace(sample, "listed", "open", 1))} {
		if len(decode(b)) != 0 {
			t.Fatalf("accepted invalid feed %d", i)
		}
	}
	for i := range maxPeers + 2 {
		s.Receive(string(rune('a'+i)), []byte(sample))
	}
	if len(s.peers) != maxPeers {
		t.Fatal("peer cap")
	}
	s.local = []Event{{Title: "Later", Start: 1800004000, Status: "accepted"}, {Title: "Local", Start: 1800000000, Status: "listed"}}
	if got := s.Title(now); got != "Local" {
		t.Fatal(got)
	}
	s.local = s.local[:1]
	if e, _ := s.Match(now, 180); e.Title != "Orbit" {
		t.Fatal("buffered local beat exact peer")
	}
	if s.Title(time.Unix(1800004000+4*3600+1, 0)) != "" {
		t.Fatal("unknown end matched too long")
	}
}

func TestCurrentOrNextAcrossLeases(t *testing.T) {
	s := isolated(t)
	s.local = []Event{{Title: "Later", Start: 1800000999, Status: "accepted"}}
	s.Receive("first", []byte(sample))
	before := time.Unix(1799999000, 0)
	if got, src := s.CurrentOrNext(before); src != "peer" || got.Title != "Orbit" || s.Title(before) != "" {
		t.Fatal("earliest future event should only be visible in preview")
	}
	if got, src := s.CurrentOrNext(time.Unix(1800000001, 0)); src != "peer" || got.Title != "Orbit" {
		t.Fatal("active slot should outrank upcoming")
	}
	s.Connections(nil)
	if got, src := s.CurrentOrNext(before); src != "local" || got.Title != "Later" {
		t.Fatal("dropped peer should disappear")
	}
	if _, src := s.CurrentOrNext(time.Unix(1800090000, 0)); src != "" {
		t.Fatal("ended slot still visible")
	}
}
