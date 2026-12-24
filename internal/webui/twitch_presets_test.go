package webui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/setcue"
	"rave.page/mate/internal/twitch"
	"rave.page/mate/internal/ui"
)

func titleTestUI(t *testing.T) (*UI, *setcue.Source) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("RAVE_MATE_CONFIG_DIR", home)
	s := setcue.New()
	cfg := config.Default()
	cfg.Features.Twitch = config.TwitchFeature{Enabled: true, Presets: []config.TitlePreset{
		{Name: "Club", Template: "{genre} at {event}", Vars: map[string]string{"genre": "House", "event": "Legacy"}},
		{Name: "Guest", Template: "Live at {event}"},
	}}
	return &UI{svc: ui.Services{Cfg: &cfg, TitleAutomation: twitch.NewTitleAutomation(s, nil)}, active: "twitch"}, s
}

func TestTwitchPresetPreviewOfflineAndManual(t *testing.T) {
	u, source := titleTestUI(t)
	f := &u.svc.Cfg.Features.Twitch
	v := u.twitchState()
	if !v.ShowPresets || v.Presets.Auto.On || !strings.Contains(v.Presets.Preview, "{event}") || strings.Contains(u.twitchApplyModal(0), "Legacy") {
		t.Fatalf("missing slot must allow manual entry and never reuse a stale booking: %+v", v.Presets)
	}
	source.Receive("fixture", []byte(fmt.Sprintf(`{"version":1,"events":[{"title":"Guest & <Co>","start":%d,"status":"accepted"}]}`, time.Now().Add(time.Hour).Unix())))
	got := u.twPresetsState()
	if got.Preview != "House at Guest & <Co>" || !strings.Contains(twitchPresetsHTML(got), "Guest &amp; &lt;Co&gt;") {
		t.Fatalf("peer preview = %+v", got)
	}
	review := u.twitchApplyModal(0)
	if !strings.Contains(review, `name="var.event" value="Guest &amp; &lt;Co&gt;"`) || !strings.Contains(review, `data-act="tw-apply-do"`) {
		t.Fatal(review)
	}
	_, draft, ok := u.titleDraft(map[string]string{"__idx": "0", "var.event": "Manual", "var.genre": "Breaks"}, true)
	if title, err := twitch.ValidateTitle(draft); !ok || err != nil || title != "Breaks at Manual" {
		t.Fatalf("manual preview = %q, %v", title, err)
	}
	if f.Presets[0].Vars["event"] != "Legacy" || f.Presets[0].Vars["genre"] != "House" {
		t.Fatal("review mutated saved defaults")
	}
	source.Connections(nil)
	if !strings.Contains(u.twPresetsState().Preview, "{event}") {
		t.Fatal("stale peer booking survived disconnect")
	}
}

func TestTwitchPresetSelectionPersistence(t *testing.T) {
	u, _ := titleTestUI(t)
	f := &u.svc.Cfg.Features.Twitch
	u.onActMsg(actMsg{Act: "tw-auto:0", Val: "true"})
	if f.AutoTitleIndex() != -1 {
		t.Fatal("armed while signed out")
	}
	if !u.selectAutoTitle(1, "synthetic-broadcaster") {
		t.Fatal("could not enable booking preset ahead of slot")
	}
	restored, err := config.Load()
	if err != nil || restored.Features.Twitch.AutoTitleIndex() != 1 || restored.Features.Twitch.AutoTitleBroadcaster != "synthetic-broadcaster" || !u.twPresetsState().Auto.On {
		t.Fatalf("lost saved automatic selection: %v, %v", err, restored.Features.Twitch)
	}
	u.onActMsg(actMsg{Act: "tw-pick", Val: "0"})
	st := u.twPresetsState()
	if f.AutoTitleIndex() != 1 || st.Auto.On || st.Picker.CurLabel != "Club" || !strings.Contains(st.Status, "Guest") {
		t.Fatalf("preview changed the automation or hid its target: %+v", st)
	}
	u.onActMsg(actMsg{Act: "tw-delete:0"})
	if f.AutoTitleIndex() != 0 || f.Presets[0].Name != "Guest" {
		t.Fatal("lost stable identity after deletion")
	}
	u.onActMsg(actMsg{Act: "tw-auto:0", Val: "false"})
	if f.AutoTitleIndex() != -1 || f.AutoTitleBroadcaster != "" {
		t.Fatal("could not disable while signed out")
	}
	if !u.selectAutoTitle(0, "synthetic-broadcaster") {
		t.Fatal("re-enable failed")
	}
	u.saveTitle(map[string]string{"__idx": "0", "name": "Edited", "template": "{event} with {guest}", "var.event": "Stale"})
	if f.AutoTitleIndex() != -1 || f.Presets[0].Name != "Edited" || f.Presets[0].Vars["event"] != "" || u.selectAutoTitle(0, "synthetic-broadcaster") {
		t.Fatal("manual preset must save without optional defaults, reject automation, and forget dynamic values")
	}
	u.saveTitle(map[string]string{"__idx": "0", "name": "Edited", "template": "{event} with {guest}", "var.guest": "DJ"})
	if !u.selectAutoTitle(0, "synthetic-broadcaster") {
		t.Fatal("custom default not saved")
	}
	u.onActMsg(actMsg{Act: "tw-delete:0"})
	if f.AutoTitleIndex() != -1 || f.AutoTitlePresetID != "" || u.twPresetsState().Picker.ID != "" {
		t.Fatal("delete did not clear armed preset")
	}
}

func TestTwitchPresetInvalidEdits(t *testing.T) {
	u, _ := titleTestUI(t)
	u.onActMsg(actMsg{Act: "tw-preset-add"})
	u.saveTitle(map[string]string{"name": "X", "template": "invalid {", "__idx": "0"})
	u.saveTitle(map[string]string{"name": "X", "template": "OK", "__idx": "bogus"})
	u.onActMsg(actMsg{Act: "tw-delete:bad"})
	if presets := u.svc.Cfg.Features.Twitch.Presets; len(presets) != 2 || presets[0].Name != "Club" {
		t.Fatal("opening an editor, invalid edits or malformed actions mutated config")
	}
	u.saveTitle(map[string]string{"name": "Third", "template": "{__idx} & {game} {event}", "__idx": "-1", "var.__idx": "123", "var.game": "Arcade", "game": "Music"})
	last := u.svc.Cfg.Features.Twitch.Presets[2]
	if last.GameName != "Music" || last.Vars["__idx"] != "123" || last.Vars["game"] != "Arcade" || u.twPresetsState().Picker.CurLabel != "Third" {
		t.Fatalf("namespaced variables or new selection lost: %+v", last)
	}
}
