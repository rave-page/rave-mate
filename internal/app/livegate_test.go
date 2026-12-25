package app

import (
	"testing"

	"rave.page/mate/internal/audiorec"
	"rave.page/mate/internal/featurehost"
	"rave.page/mate/internal/governor"
	"rave.page/mate/internal/icecast"
	"rave.page/mate/internal/obscontrol"
	"rave.page/mate/internal/stream"
)

func TestLiveSources(t *testing.T) {
	inst := func(st obscontrol.Status) func() []obscontrol.Instance {
		return func() []obscontrol.Instance {
			return []obscontrol.Instance{{Status: obscontrol.Status{ID: "idle", Connected: true}}, {Status: st}}
		}
	}
	cases := []struct {
		name string
		src  liveSources
		want string // "" = not live
	}{
		{"all nil", liveSources{}, ""},
		{"zero states", liveSources{
			obsAll: inst(obscontrol.Status{}), obsLocal: func() featurehost.ObsStatus { return featurehost.ObsStatus{} },
			governor: func() governor.Signals { return governor.Signals{} }, audioRec: func() audiorec.Status { return audiorec.Status{} },
			icecast: func() icecast.Status { return icecast.Status{Listening: true} }, publisher: func() stream.Status { return stream.Status{} },
		}, ""},
		{"remote OBS recording", liveSources{obsAll: inst(obscontrol.Status{ID: "obs@pc2:4455", Label: "pc2", Connected: true, Recording: true})}, "OBS recording on pc2"},
		{"remote OBS streaming, no label", liveSources{obsAll: inst(obscontrol.Status{ID: "obs@pc2:4455", Connected: true, Streaming: true})}, "OBS streaming on obs@pc2:4455"},
		{"disconnected OBS ignored", liveSources{obsAll: inst(obscontrol.Status{ID: "x", Recording: true})}, ""},
		{"local OBS recording", liveSources{obsLocal: func() featurehost.ObsStatus { return featurehost.ObsStatus{Connected: true, Recording: true} }}, "OBS recording"},
		{"governor stream confirmed", liveSources{governor: func() governor.Signals { return governor.Signals{Streaming: true} }}, "OBS streaming"},
		{"governor stream assumed only", liveSources{governor: func() governor.Signals { return governor.Signals{Streaming: true, StreamAssumed: true} }}, ""},
		{"audio capture", liveSources{audioRec: func() audiorec.Status { return audiorec.Status{Recording: true} }}, "audio capture"},
		{"icecast connected", liveSources{icecast: func() icecast.Status { return icecast.Status{Connected: true} }}, "Icecast set capture"},
		{"icecast reconnect grace", liveSources{icecast: func() icecast.Status { return icecast.Status{Reconnecting: true} }}, "Icecast set capture"},
		{"publisher live", liveSources{publisher: func() stream.Status { return stream.Status{IsLive: true} }}, "rave.page live stream"},
	}
	for _, tc := range cases {
		reason, live := tc.src.live()
		if live != (tc.want != "") || reason != tc.want {
			t.Errorf("%s: got %q,%v want %q", tc.name, reason, live, tc.want)
		}
	}
}
