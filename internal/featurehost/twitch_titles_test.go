package featurehost

import (
	"encoding/json"
	"testing"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/eventbus"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/remotectl"
	"rave.page/mate/internal/twitch"
)

func TestAutomaticTitlesLocalOnly(t *testing.T) {
	bus := eventbus.New(logbus.New(32), "test")
	p := &TwitchProxy{bus: bus}
	p.SetFederated(&remotectl.Client{}, "via", twitch.User{ID: "10"})
	if err := p.ApplyLocalTitle(t.Context(), "10", config.TitlePreset{Template: "Live"}); err == nil {
		t.Fatal("automatic title routed over federation")
	}
	p.onState([]byte(`{"connected":true,"signedIn":true,"self":{"id":"11"}}`))
	if err := p.ApplyLocalTitle(t.Context(), "10", config.TitlePreset{Template: "Live"}); err == nil {
		t.Fatal("wrong local account")
	}
	var shared twitch.ViewerInfo
	bus.Subscribe(twitch.TopicViewers, func(e eventbus.Event) {
		if err := json.Unmarshal(e.Data, &shared); err != nil {
			t.Error(err)
		}
	})
	p.onViewers([]byte(`{"live":true,"viewerCount":4,"streamId":"test","broadcaster":"11"}`))
	if !shared.Live || shared.ViewerCount != 4 || shared.StreamID != "" || shared.Broadcaster != "" || p.LiveInfo() != shared {
		t.Fatal("local control identifiers leaked onto the bus")
	}
}
