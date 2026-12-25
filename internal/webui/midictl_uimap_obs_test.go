package webui

import (
	"strings"
	"testing"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/ui"
	"rave.page/mate/internal/vrbind"
)

// OBS source mute actions are reachable from the MIDI-tab mappings card (no VR needed).
func TestUmActionOptsListOBSActions(t *testing.T) {
	got := map[string]bool{}
	for _, o := range umActionOpts() {
		got[o.Val] = true
	}
	for _, id := range []vrbind.ActionID{vrbind.ActOBSPushToTalk, vrbind.ActOBSPushToMute, vrbind.ActOBSMute, vrbind.ActOBSUnmute} {
		if !got[string(id)] {
			t.Errorf("picker misses %s", id)
		}
	}
	if got[string(vrbind.ActOBSMic)] {
		t.Error("obs.mic (GroupVR) must stay out of the card")
	}
	if !umIsUIBind(vrbind.Bind{Action: vrbind.ActOBSPushToTalk, MIDI: &vrbind.MIDIKey{Status: 0xB0, Data1: 64}}) {
		t.Error("a learned push-to-talk bind must show in the card's profiles")
	}
}

func TestUmOBSBindRow(t *testing.T) {
	u := &UI{svc: ui.Services{Cfg: &config.Config{}}}
	a, _ := vrbind.ActionByID(vrbind.ActOBSPushToTalk)
	k := vrbind.MIDIKey{Status: 0xB0, Data1: 64, Port: "Komplete Kontrol", Rev: true}

	r := u.umBindRowState(3, a, k, "")
	if len(r.Trail) != 4 || r.Trail[0].Kind != "sel" || r.Trail[0].Sel.ID != "um-tgt-3" {
		t.Fatalf("want [source sel, mode sel, invert, ✕]: %+v", r.Trail)
	}
	if r.Trail[2].Act != "um-rev:3" || r.Trail[2].Var != "secondary" || r.Trail[2].Label == "Reverse" {
		t.Fatalf("hold bind needs an active Invert toggle: %+v", r.Trail[2])
	}
	if !strings.Contains(r.Sub, "CC 64") || !strings.Contains(r.Sub, "no OBS source") {
		t.Fatalf("sub = %q", r.Sub)
	}

	// offline OBS: the current name stays pickable and typed text becomes a free-text option
	r = u.umBindRowState(3, a, k, "SM7B")
	if r.Trail[0].Sel.CurLabel != "SM7B" || strings.Contains(r.Sub, "no OBS source") {
		t.Fatalf("cur=%q sub=%q", r.Trail[0].Sel.CurLabel, r.Sub)
	}
	ssMu.Lock()
	ssSts["um-tgt-3"].filter = "Mic/Aux"
	ssMu.Unlock()
	rows := ssResolve("um-tgt-3").Rows
	if len(rows) != 1 || rows[0].Val != "Mic/Aux" {
		t.Fatalf("typed free-text option missing: %+v", rows)
	}
}

func TestUmSetTarget(t *testing.T) {
	f := config.VROverlayFeature{Binds: []vrbind.Bind{
		{Action: vrbind.ActCEAudition, MIDI: &vrbind.MIDIKey{Status: 0x90, Data1: 40}},
		{Action: vrbind.ActOBSPushToTalk, MIDI: &vrbind.MIDIKey{Status: 0xB0, Data1: 64}},
	}}
	if !umSetTarget(&f, "1:Mic: SM7B ") || f.Binds[1].Target != "Mic: SM7B" {
		t.Fatalf("target = %q", f.Binds[1].Target)
	}
	if umSetTarget(&f, "1:Mic: SM7B") {
		t.Error("unchanged name must not re-save")
	}
	if umSetTarget(&f, "0:Mic") || f.Binds[0].Target != "" {
		t.Error("non-OBS action must not take a source")
	}
	if umSetTarget(&f, "9:Mic") {
		t.Error("out of range")
	}
}
