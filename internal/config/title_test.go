package config

import (
	"encoding/json"
	"testing"
)

func TestTitleSelectionBoundToPreset(t *testing.T) {
	f := TwitchFeature{Presets: []TitlePreset{{Name: "Friday"}, {Name: "Friday"}}}
	if f.AutoTitleIndex() != -1 || f.SelectAutoTitle(1, "") || f.SelectAutoTitle(2, "user") || !f.SelectAutoTitle(1, "user") {
		t.Fatal("invalid opt-in")
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var saved TwitchFeature
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.AutoTitleIndex() != 1 || saved.AutoTitleBroadcaster != "user" {
		t.Fatal("lost selection after save")
	}
	saved.Presets[0], saved.Presets[1] = saved.Presets[1], saved.Presets[0]
	saved.Presets[0].Name = "Renamed"
	if saved.AutoTitleIndex() != 0 {
		t.Fatal("renaming/reordering changed selected preset")
	}
	saved.Presets = append(saved.Presets, saved.Presets[0])
	if saved.AutoTitleIndex() != -1 {
		t.Fatal("ambiguous ID")
	}
	saved.Presets = saved.Presets[1:2]
	if saved.AutoTitleIndex() != -1 || !saved.SelectAutoTitle(-1) || saved.AutoTitlePresetID != "" || saved.AutoTitleBroadcaster != "" {
		t.Fatal("stale selection was not cleared")
	}
}
