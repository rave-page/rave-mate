package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNDIOutputDefaultOffAndRoundTrip(t *testing.T) {
	var m MediaLinkFeature
	m.RememberedReceives = []RememberedReceive{{Peer: "p", SourceID: "webcam", Name: "Webcam HD Pro Webcam C920", FPS: 30, MaxFPS: 15, NDI: true}}
	if got := m.NDISenders(); got != nil {
		t.Fatalf("disabled must yield nothing, got %+v", got)
	}
	b, err := json.Marshal(MediaLinkFeature{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "ndiOutput") {
		t.Fatalf("zero NDIOutput must be omitted: %s", b)
	}
	if !m.SetNDIOutput(true, -1) || m.NDIOutput.V != NDIOutputVersion {
		t.Fatalf("enable: %+v", m.NDIOutput)
	}
	got := m.NDISenders()
	if len(got) != 1 || got[0].Dest != "Webcam HD Pro Webcam C920" || got[0].FPS != 15 || got[0].SrcFPS != 30 {
		t.Fatalf("senders %+v", got)
	}
	m.SetNDIOutput(true, 50)
	if m.NDISenders()[0].FPS != 50 {
		t.Fatal("global fps must win")
	}
	b, _ = json.Marshal(m)
	var back MediaLinkFeature
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !back.NDIOutput.Enabled || back.NDIOutput.FPS != 50 || !back.RememberedReceives[0].NDI {
		t.Fatalf("round trip lost NDI settings: %s", b)
	}
}

func TestSetReceiveNDIAndFilters(t *testing.T) {
	m := MediaLinkFeature{NDIOutput: NDIOutputConfig{Enabled: true}}
	m.RememberedReceives = []RememberedReceive{
		{Peer: "p", SourceID: "a", Dest: "A"},
		{Peer: "p", SourceID: "b", Dest: "B", NDI: true, SupersededBy: "q"},
		{Peer: "p", SourceID: "c"}, // no destination name
	}
	if ch, ok := m.SetReceiveNDI("p", "a", true); !ch || !ok {
		t.Fatal("select a")
	}
	if ch, ok := m.SetReceiveNDI("p", "a", true); ch || !ok {
		t.Fatal("idempotent")
	}
	if _, ok := m.SetReceiveNDI("p", "zz", true); ok {
		t.Fatal("unknown found")
	}
	m.SetReceiveNDI("p", "c", true)
	got := m.NDISenders()
	if len(got) != 1 || got[0].Dest != "A" || got[0].FPS != 60 {
		t.Fatalf("filters: %+v", got)
	}
}
