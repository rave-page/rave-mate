package config

// NDIOutputVersion is the current NDIOutputConfig schema version.
const NDIOutputVersion = 1

// NDIOutputMaxSenders caps the republished set (= the child's slot cap and medialink's route cap).
const NDIOutputMaxSenders = 8

// NDIOutputConfig is the global switch for republishing received routes as NDI(R) sources (NDI(R) is
// a registered trademark of Vizrt NDI AB). Which routes: RememberedReceive.NDI. Zero value = off.
type NDIOutputConfig struct {
	V       int  `json:"v,omitempty"` // schema version (NDIOutputVersion); 0 = unset/legacy
	Enabled bool `json:"enabled,omitempty"`
	// FPS fixes the NDI send rate for every route; 0 = per route: its fps cap, else the source's
	// advertised fps, else 60.
	FPS int `json:"fps,omitempty"`
}

// NDISender is one destination to republish: Dest is the RememberedReceive.DestName() suffix (the
// caller prefixes it into the Spout sender name).
type NDISender struct {
	Peer     string
	SourceID string
	Dest     string
	FPS      int // timer-mode pacing rate (fixed, else min(source advert, route cap), else 60)
	SrcFPS   int // route's nominal (advertised) source fps; 0 = unknown
}

// NDISenders returns the routes to republish now: none while NDIOutput is disabled; superseded or
// destination-less entries skipped; capped at NDIOutputMaxSenders (config order).
func (m MediaLinkFeature) NDISenders() []NDISender {
	if !m.NDIOutput.Enabled {
		return nil
	}
	var out []NDISender
	for _, r := range m.RememberedReceives {
		if !r.NDI || r.SupersededBy != "" || r.DestName() == "" {
			continue
		}
		fps := m.NDIOutput.FPS
		if fps <= 0 {
			fps = r.FPS
			if r.MaxFPS > 0 && (fps <= 0 || r.MaxFPS < fps) {
				fps = r.MaxFPS
			}
		}
		if fps <= 0 {
			fps = 60
		}
		out = append(out, NDISender{Peer: r.Peer, SourceID: r.SourceID, Dest: r.DestName(), FPS: fps, SrcFPS: max(r.FPS, 0)})
		if len(out) == NDIOutputMaxSenders {
			break
		}
	}
	return out
}

// ReceiveNDI reports whether a remembered receive is selected for NDI output.
func (m MediaLinkFeature) ReceiveNDI(peer, sourceID string) bool {
	for _, r := range m.RememberedReceives {
		if r.Peer == peer && r.SourceID == sourceID {
			return r.NDI
		}
	}
	return false
}

// SetReceiveNDI selects/deselects one remembered receive for NDI output.
func (m *MediaLinkFeature) SetReceiveNDI(peer, sourceID string, on bool) (changed, found bool) {
	for i := range m.RememberedReceives {
		r := &m.RememberedReceives[i]
		if r.Peer != peer || r.SourceID != sourceID {
			continue
		}
		if r.NDI == on {
			return false, true
		}
		r.NDI = on
		return true, true
	}
	return false, false
}

// SetNDIOutput sets the global switch + fixed fps (fps < 0 = unchanged) and stamps the schema version.
func (m *MediaLinkFeature) SetNDIOutput(enabled bool, fps int) bool {
	n := m.NDIOutput
	n.Enabled = enabled
	if fps >= 0 {
		n.FPS = min(fps, 240)
	}
	n.V = NDIOutputVersion
	if n == m.NDIOutput {
		return false
	}
	m.NDIOutput = n
	return true
}
