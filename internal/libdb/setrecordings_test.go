package libdb

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestSetRecordingsUpsertAndQuery(t *testing.T) {
	d := openTmp(t)
	start := time.Date(2026, 6, 5, 22, 0, 0, 0, time.UTC)

	// Insert (capture start: no end/bytes yet, unlinked).
	if err := d.SaveSetRecording(SetRecording{
		ID: "set_1", Path: "/sets/a.ogg", Format: "ogg", Mount: "/stream", StartedAt: start,
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	// Upsert (capture end: link to a recording + final end/bytes).
	end := start.Add(90 * time.Minute)
	if err := d.SaveSetRecording(SetRecording{
		ID: "set_1", RecordingID: "rec_42", Path: "/sets/a.ogg", Format: "ogg", Mount: "/stream",
		StartedAt: start, EndedAt: end, Bytes: 12345,
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	got, err := d.SetRecordingsFor("rec_42")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 linked, got %d", len(got))
	}
	s := got[0]
	if s.ID != "set_1" || s.Bytes != 12345 || s.EndedAt.IsZero() || !s.StartedAt.Equal(start) {
		t.Fatalf("upserted row wrong: %+v", s)
	}
	if s.EndedAt.Sub(s.StartedAt) != 90*time.Minute {
		t.Fatalf("window = %v want 90m", s.EndedAt.Sub(s.StartedAt))
	}

	all, err := d.ListSetRecordings(10)
	if err != nil || len(all) != 1 {
		t.Fatalf("list: %v len=%d", err, len(all))
	}
}

func TestSetRecordingsKindUnlinkedRelinkDelete(t *testing.T) {
	d := openTmp(t)
	start := time.Date(2026, 6, 6, 21, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	// Default kind = icecast; obs kind round-trips.
	if err := d.SaveSetRecording(SetRecording{ID: "ice_1", Path: "/sets/a.ogg", StartedAt: start, EndedAt: end}); err != nil {
		t.Fatalf("save ice: %v", err)
	}
	if err := d.SaveSetRecording(SetRecording{
		ID: "obs_1", Path: "/videos/a.mkv", Format: "mkv", Mount: "obs", Kind: SetKindOBS,
		StartedAt: start, EndedAt: end, Bytes: 99,
	}); err != nil {
		t.Fatalf("save obs: %v", err)
	}
	all, _ := d.ListSetRecordings(10)
	kinds := map[string]string{}
	for _, s := range all {
		kinds[s.ID] = s.Kind
	}
	if kinds["ice_1"] != SetKindIcecast || kinds["obs_1"] != SetKindOBS {
		t.Fatalf("kinds wrong: %+v", kinds)
	}

	// Both finished + unlinked → orphans; relink one → only the other remains.
	orphans, err := d.UnlinkedSetRecordings()
	if err != nil || len(orphans) != 2 {
		t.Fatalf("orphans: %v len=%d", err, len(orphans))
	}
	if err := d.RelinkSetRecording("obs_1", "rec_7"); err != nil {
		t.Fatalf("relink: %v", err)
	}
	orphans, _ = d.UnlinkedSetRecordings()
	if len(orphans) != 1 || orphans[0].ID != "ice_1" {
		t.Fatalf("after relink orphans=%+v", orphans)
	}
	linked, _ := d.SetRecordingsFor("rec_7")
	if len(linked) != 1 || linked[0].ID != "obs_1" || linked[0].Kind != SetKindOBS {
		t.Fatalf("linked=%+v", linked)
	}

	// Delete removes the row.
	if err := d.DeleteSetRecording("ice_1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	all, _ = d.ListSetRecordings(10)
	if len(all) != 1 || all[0].ID != "obs_1" {
		t.Fatalf("after delete all=%+v", all)
	}
}

func TestSetRecordingsNilSafe(t *testing.T) {
	var d *DB
	if err := d.SaveSetRecording(SetRecording{ID: "x"}); err != nil {
		t.Fatalf("nil save: %v", err)
	}
	if got, err := d.ListSetRecordings(5); err != nil || got != nil {
		t.Fatalf("nil list: %v %+v", err, got)
	}
	if got, err := d.SetRecordingsFor("y"); err != nil || got != nil {
		t.Fatalf("nil for: %v %+v", err, got)
	}
}

func pathOf(t *testing.T, d *DB, id string) string {
	t.Helper()
	all, err := d.ListSetRecordings(0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, s := range all {
		if s.ID == id {
			return s.Path
		}
	}
	t.Fatalf("row %s missing", id)
	return ""
}

func TestRelocateSetRecording(t *testing.T) {
	d := openTmp(t)
	start := time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	oldP := filepath.Join("sets", "2026-12-25 03-58-17.mp4")
	newP := filepath.Join("sets", "2026-12-25_venue_event.mp4")
	other := filepath.Join("sets", "other.mp4")
	for id, p := range map[string]string{"obs_1": oldP, "obs_2": other} {
		if err := d.SaveSetRecording(SetRecording{ID: id, Path: p, Kind: SetKindOBS, StartedAt: start}); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	v0 := d.SetRecVersion()
	n, err := d.RelocateSetRecording(oldP, newP)
	if err != nil || n != 1 {
		t.Fatalf("relocate = %d, %v; want 1 row", n, err)
	}
	if got := pathOf(t, d, "obs_1"); got != newP {
		t.Fatalf("obs_1 path = %q, want %q", got, newP)
	}
	if got := pathOf(t, d, "obs_2"); got != other {
		t.Fatalf("obs_2 touched: %q", got)
	}
	if d.SetRecVersion() == v0 {
		t.Fatal("relocate must bump SetRecVersion")
	}
	// No match: not an error.
	if n, err := d.RelocateSetRecording(filepath.Join("sets", "gone.mp4"), newP); err != nil || n != 0 {
		t.Fatalf("no-match = %d, %v; want 0, nil", n, err)
	}
	// Unclean spelling of the stored path still matches.
	n, err = d.RelocateSetRecording(filepath.Join("sets", ".", "2026-12-25_venue_event.mp4"), oldP)
	if err != nil || n != 1 {
		t.Fatalf("clean-form relocate = %d, %v; want 1", n, err)
	}
}

func TestRelocateSetRecordingWindowsFold(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("NTFS case/separator folding")
	}
	d := openTmp(t)
	if err := d.SaveSetRecording(SetRecording{ID: "obs_1", Path: `E:\Media\Rec\Set.MP4`, StartedAt: time.Now()}); err != nil {
		t.Fatalf("save: %v", err)
	}
	n, err := d.RelocateSetRecording(`e:/media/rec/set.mp4`, `E:\Media\Rec\Named.mp4`)
	if err != nil || n != 1 {
		t.Fatalf("relocate = %d, %v; want 1", n, err)
	}
	if got := pathOf(t, d, "obs_1"); got != `E:\Media\Rec\Named.mp4` {
		t.Fatalf("path = %q", got)
	}
}

func TestSetRecordingPathResolver(t *testing.T) {
	d := openTmp(t)
	d.SetRecordingPathResolver(func(p string) string {
		if p == "/sets/a.mp4" {
			return "/sets/b.mp4"
		}
		return p
	})
	if err := d.SaveSetRecording(SetRecording{ID: "obs_1", Path: "/sets/a.mp4", StartedAt: time.Now()}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if got := pathOf(t, d, "obs_1"); got != "/sets/b.mp4" {
		t.Fatalf("resolver not applied: %q", got)
	}
	d.SetRecordingPathResolver(nil)
	if err := d.SaveSetRecording(SetRecording{ID: "obs_2", Path: "/sets/a.mp4", StartedAt: time.Now()}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if got := pathOf(t, d, "obs_2"); got != "/sets/a.mp4" {
		t.Fatalf("cleared resolver still applied: %q", got)
	}
}
