package medialink

import "testing"

func TestSetDisabledSourcesMarksAndRemembers(t *testing.T) {
	rm := New(Options{Self: "me"})
	rm.SetDisabledSources([]string{"pw:later", ""})
	rm.RegisterSource(SourceDesc{ID: "pw:later", Name: "Later"}, nil)
	rm.RegisterSource(SourceDesc{ID: "spout:a", Name: "A", Unavailable: "unplugged"}, nil)
	got := rm.LocalSources()
	if len(got) != 2 || !got[0].Disabled || got[0].Unavailable != DisabledReason {
		t.Fatalf("pre-registered disable lost: %+v", got)
	}
	if got[1].Disabled || got[1].Unavailable != "unplugged" {
		t.Fatalf("untouched source changed: %+v", got[1])
	}
	rm.SetDisabledSources([]string{"spout:a"})
	got = rm.LocalSources()
	if got[0].Disabled || got[0].Unavailable != "" {
		t.Fatalf("re-enable did not clear: %+v", got[0])
	}
	if !got[1].Disabled || got[1].Unavailable != "unplugged" {
		t.Fatalf("own reason must survive a disable: %+v", got[1])
	}
}

func TestSetDisabledSourcesEndsSendRoutes(t *testing.T) {
	rm := New(Options{Self: "me"})
	ended := map[string]bool{}
	add := func(sess, dir, src string) {
		rm.active[sess] = &activeRoute{cancel: func() { ended[sess] = true }, conn: &fakeConn{}, dir: dir, sourceID: src, peer: "p"}
	}
	add("s1", "send", "pw:x")
	add("s2", "send", "pw:y")
	add("r1", "recv", "pw:x") // a RECEIVED route of the same id (other node's source) stays
	rm.SetDisabledSources([]string{"pw:x"})
	if !ended["s1"] || ended["s2"] || ended["r1"] {
		t.Fatalf("ended=%v", ended)
	}
	if _, ok := rm.active["s1"]; ok || len(rm.active) != 2 {
		t.Fatalf("active=%v", rm.active)
	}
}
