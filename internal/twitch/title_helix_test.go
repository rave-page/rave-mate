package twitch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"rave.page/mate/internal/config"
)

type fakeTitleTransport func(*http.Request) (*http.Response, error)

func (f fakeTitleTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestLivePollToLocalChannel(t *testing.T) {
	auth := &Auth{tok: Token{Access: "test", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	m := &Manager{self: User{ID: "10"}, helix: NewHelix(auth, nil)}
	var writes int
	m.helix.hc.Transport = fakeTitleTransport(func(req *http.Request) (*http.Response, error) {
		if req.Body != nil {
			defer func() { _ = req.Body.Close() }()
		}
		body := ""
		switch req.Method + " " + req.URL.Path {
		case "GET /helix/streams":
			body = `{"data":[{"id":"1234","type":"live","title":"Previous","game_name":"Other"}]}`
		case "GET /helix/games":
			if req.URL.Query().Get("name") != "Music" {
				t.Error("lost category")
			}
			body = `{"data":[{"id":"25","name":"Music"}]}`
		case "PATCH /helix/channels":
			writes++
			var got map[string]string
			if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
				return nil, err
			}
			if req.URL.Query().Get("broadcaster_id") != "10" || got["title"] != "Live Orbit" || got["game_id"] != "25" || len(got) != 2 {
				t.Errorf("unexpected channel update %v", got)
			}
		default:
			return nil, fmt.Errorf("unexpected request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	a := NewTitleAutomation(titleSource(t), nil)
	p := config.TitlePreset{ID: "selected", Template: "Live {event}", GameName: "Music"}
	f := config.TwitchFeature{Enabled: true, Presets: []config.TitlePreset{p}}
	f.SelectAutoTitle(0, m.Self().ID)
	a.Configure(f)
	m.SetOnStats(a.Observe, nil)
	m.pollViewers(t.Context(), m.Self().ID)
	if !a.view.Live || a.view.StreamID != "1234" || a.view.Broadcaster != "10" {
		t.Fatal("missing local poll")
	}
	status := a.step(t.Context(), time.Unix(1800000001, 0), a.preset, a.view, a.revision, func(string) string { return "" }, m.ApplyTitleFor)
	if status != "applied" || writes != 1 {
		t.Fatalf("status %s, writes %d", status, writes)
	}
	if err := m.ApplyTitleFor(context.Background(), "other", p); err == nil || writes != 1 {
		t.Fatal("channel switch allowed")
	}
	if err := m.ApplyTitlePreset(t.Context(), p); err == nil || writes != 1 {
		t.Fatal("unresolved variable published")
	}
}
