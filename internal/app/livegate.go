package app

import (
	"rave.page/mate/internal/audiorec"
	"rave.page/mate/internal/featurehost"
	"rave.page/mate/internal/governor"
	"rave.page/mate/internal/icecast"
	"rave.page/mate/internal/obscontrol"
	"rave.page/mate/internal/stream"
)

// liveSources are the cached live states the automation live gate composes. Every getter reads
// mirrored state only (no network round-trip). A nil getter, a down child (its proxy returns the
// zero status), a disconnected or stale OBS endpoint, or a merely assumed stream counts as NOT
// live: a dead source must never block automations forever.
type liveSources struct {
	obsAll    func() []obscontrol.Instance // every OBS endpoint known: local, direct LAN remotes, peers
	obsLocal  func() featurehost.ObsStatus // local OBS child mirror (RecordStateChanged-driven)
	governor  func() governor.Signals      // local OBS stream (3 s sampler)
	audioRec  func() audiorec.Status       // native audio capture
	icecast   func() icecast.Status        // Icecast set capture
	publisher func() stream.Status         // rave.page now-playing stream publisher
}

// live reports the first live source as a short reason.
func (s liveSources) live() (string, bool) {
	if s.obsAll != nil {
		for _, in := range s.obsAll() {
			if !in.Connected {
				continue
			}
			who := in.Label
			if who == "" {
				who = in.ID
			}
			if in.Recording {
				return "OBS recording on " + who, true
			}
			if in.Streaming {
				return "OBS streaming on " + who, true
			}
		}
	}
	if s.obsLocal != nil {
		if st := s.obsLocal(); st.Connected && st.Recording {
			return "OBS recording", true
		}
	}
	if s.governor != nil {
		if g := s.governor(); g.Streaming && !g.StreamAssumed {
			return "OBS streaming", true
		}
	}
	if s.audioRec != nil && s.audioRec().Recording {
		return "audio capture", true
	}
	if s.icecast != nil {
		if st := s.icecast(); st.Connected || st.Reconnecting {
			return "Icecast set capture", true
		}
	}
	if s.publisher != nil && s.publisher().IsLive {
		return "rave.page live stream", true
	}
	return "", false
}
