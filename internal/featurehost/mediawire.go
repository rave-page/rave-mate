package featurehost

// Wire contract for the "media" feature child (issue #44): the medialink route plane +
// mediaroute receive manager + webcam manager run in ONE isolated subprocess so a media
// RAM/CPU runaway or cgo fault (Spout/DirectShow/ffmpeg) can never starve the daemon host.
//
// Only the three Phase-1 control interfaces cross this boundary (medialink.MediaControl,
// mediaroute.ReceiveControl, webcam.CamControl) - their return types already JSON-marshal, so
// telemetry is mirrored up as whole snapshots and the UI's frequent polls become local reads.
// Frame-bearing internals (Register*/Offer/Close callbacks, Spout handles, raw frames) never
// appear here; they stay in-proc INSIDE the child (mediaroute/webcam call the router directly).
//
// Two hazards the plain-forward model can't handle, addressed below:
//   - The media clock is disciplined child-side (that's where the sync probes live) but the
//     timecode plane reads it daemon-side → the child mirrors its offset up (evMediaClockOffset)
//     and the daemon slews its own mediaClock to match.
//   - The per-peer AEAD MediaSecret is dynamic (peers connect/disconnect at runtime), not a single
//     spawn-time token → secrets are pushed per peer (evMediaSecret) and re-sent in full on every
//     respawn via the Host Init snapshot (mediaInit.Secrets).

import (
	"encoding/json"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/medialink"
	"rave.page/mate/internal/mediaroute"
	"rave.page/mate/internal/ndiout"
	"rave.page/mate/internal/testcard"
	"rave.page/mate/internal/webcam"
)

// ── parent → child ──────────────────────────────────────────────────────────

// mediaInit is the spawn snapshot, re-evaluated on every (re)spawn so a restarted child rebuilds
// full desired state without waiting for live events. Secrets carries ALL currently-known peers.
type mediaInit struct {
	Self     string                  `json:"self"`
	Label    string                  `json:"label,omitempty"` // human label (hostname) for cam Status
	MediaCfg config.MediaLinkFeature `json:"mediaCfg"`
	CamCfg   config.WebcamFeature    `json:"camCfg"`
	Secrets  []peerSecret            `json:"secrets,omitempty"`
	Encoders []string                `json:"encoders,omitempty"` // codec caps from the async probe
	Decoders []string                `json:"decoders,omitempty"`
	SyncPeer string                  `json:"syncPeer,omitempty"` // TC-elected clock master ("" = none)
	// MemLimitMB is the child's job-object RAM cap (0 = uncapped). The child sets its own Go soft
	// memory limit below it so the GC fights a frame-buffer runaway BEFORE the OS kills the process.
	MemLimitMB int `json:"memLimitMb,omitempty"`
	// NDI is the daemon-computed set of destination senders to republish as NDI (rave-mate-ndi).
	NDI []ndiout.Want `json:"ndi,omitempty"`
}

// peerSecret is one peer's media AEAD key + the metadata the enc-mode resolver needs. Secret==nil
// drops the peer (disconnect). Addr/EncMode let the isolated child evaluate the §-auto media-plane
// decision (same-subnet + preference) locally - it runs on the same host, so its interfaces match.
type peerSecret struct {
	Node    string `json:"node"`
	Secret  []byte `json:"secret,omitempty"`
	Addr    string `json:"addr,omitempty"`    // peer link "host:port" (same-subnet input for enc=auto)
	EncMode string `json:"encMode,omitempty"` // "auto"/"on"/"off" ("" = auto)
}

// Parent→child event names.
const (
	evMediaSecret   = "secret"   // peerSecret: upsert (Secret set) or drop (Secret nil)
	evMediaSyncPeer = "syncPeer" // syncPeerEvent
	evMediaCodecs   = "codecs"   // codecCaps
	evMediaAdvert   = "advert"   // no payload - trigger a re-advertise
	evMediaSrcOff   = "srcOff"   // disabledSources: the full set of user-disabled source ids
	evMediaBus      = "busDown"  // busEvent: a daemon mesh-bus event forwarded to the child
	evMediaNDI      = "ndiOut"   // ndiSet: the full wanted NDI republish set (declarative)
)

// ndiSet replaces the set of destination senders republished as NDI (empty = child stopped).
type ndiSet struct {
	Senders []ndiout.Want `json:"senders"`
}

// disabledSources replaces the set of sources switched off on this machine.
type disabledSources struct {
	IDs []string `json:"ids"`
}

// syncPeerEvent pins the clock-sync master ("" = measure-only / authoritative here).
type syncPeerEvent struct {
	Node string `json:"node"`
}

// codecCaps carries the async probe result (which encoders/decoders to advertise).
type codecCaps struct {
	Encoders []string `json:"encoders,omitempty"`
	Decoders []string `json:"decoders,omitempty"`
}

// busEvent is one media-negotiation event crossing the boundary (advert/offer/answer/tc/cam),
// preserving Origin/Local so "(this PC)" tagging and self-echo suppression survive the hop.
type busEvent struct {
	Topic  string          `json:"topic"`
	Origin string          `json:"origin,omitempty"`
	Local  bool            `json:"local,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// ── child → parent ──────────────────────────────────────────────────────────

// Child→parent event names.
const (
	evMediaTelemetry   = "telemetry"   // mediaTelemetry: mirrored control-surface snapshot (~1 Hz)
	evMediaClockOffset = "clockOffset" // clockOffsetEvent: child-disciplined offset → slew daemon clock
	evMediaBusUp       = "busUp"       // busEvent: a child-produced event to republish on the mesh bus
)

// mediaTelemetry is the whole daemon/UI-facing surface mirrored up so poll-style reads
// (Stats/SyncStats/ClockQuality/RemoteVideoSources/Receives/Instances/Encoders) stay local.
type mediaTelemetry struct {
	Routes       []medialink.RouteStat          `json:"routes,omitempty"`
	Proc         *medialink.ProcRuntimeSnapshot `json:"proc,omitempty"` // STEP-0: media-child Go GC/sched pauses
	Sync         []medialink.SyncStat           `json:"sync,omitempty"`
	Clock        medialink.ClockQuality         `json:"clock"`
	Encoders     []string                       `json:"encoders,omitempty"`
	LocalSources []medialink.SourceDesc         `json:"localSources,omitempty"` // this node's advertised sources (ctl media-sources)
	Remote       []mediaroute.RemoteSource      `json:"remote,omitempty"`
	Receives     []mediaroute.Receive           `json:"receives,omitempty"`
	Cams         []webcam.Instance              `json:"cams,omitempty"`
	CamRunning   bool                           `json:"camRunning,omitempty"` // local cam live → daemon advertises CapCam
	NDI          *ndiout.Status                 `json:"ndi,omitempty"`        // rave-mate-ndi supervisor (nil = off, nothing wanted)
}

// clockOffsetEvent mirrors the child media clock's Now() so the daemon's mediaClock - which the
// timecode plane reads - slews to match. We mirror the VALUE (not just the discipline offset)
// because the child and daemon processes have different monotonic bases; MirrorNow absorbs both the
// base skew and the discipline offset. Both clocks then free-run at real-time rate between mirrors.
type clockOffsetEvent struct {
	NowNs  int64  `json:"nowNs"`
	Tier   string `json:"tier,omitempty"`
	Locked bool   `json:"locked"`
}

// ── methods (request/response, Host.Call) ───────────────────────────────────

// Method names for calls that need a return value or delivery confirmation.
const (
	mStartReceive = "startReceive"      // startReceiveReq → startReceiveResp
	mStopReceive  = "stopReceive"       // stopReceiveReq → (ok)
	mCommand      = "command"           // commandReq → (ok/err)
	mFrameShot    = "frameShot"         // frameShotReq → FrameShotResult
	mTestcard     = "testcard"          // testcardReq → TestcardResult
	mTransportOv  = "transportOverride" // transportOverrideReq → (ok/err)
	mSourceCaps   = "sourceCaps"        // sourceCapsReq → (ok/err)
	mPauseReceive = "pauseReceive"      // stopReceiveReq → (ok): end route, keep destination
	mReleaseDest  = "releaseDest"       // releaseDestReq → (ok): destroy a remembered destination
)

// frameShotReq samples a LOCAL video-share sender's CURRENT content N times and reports whether it
// changed, plus the last frame as a PNG. This is the origin-side oracle: it reads the sender's own
// texture, so its verdict is independent of every stage downstream (encode/network/decode/republish)
// - which is exactly what was missing when a frozen 4K route took hours to attribute.
type frameShotReq struct {
	Sender     string `json:"sender"`
	N          int    `json:"n"`          // grabs (bounded child-side)
	IntervalMs int    `json:"intervalMs"` // spacing between grabs
	Scale      int    `json:"scale"`      // downsample divisor for the returned PNG (0 = default)
	Crop       [4]int `json:"crop"`       // x,y,w,h full-resolution crop; zero = whole frame
}

// FrameShotResult is mediaroute's verdict, aliased so daemon-side callers (ctl, remotectl) name one
// type and the wire shape cannot drift from the implementation.
type FrameShotResult = mediaroute.FrameShot

// testcardReq drives the deterministic diagnostic source in the media child.
type testcardReq struct {
	Op  string `json:"op"` // start|stop|stats|reset
	W   int    `json:"w,omitempty"`
	H   int    `json:"h,omitempty"`
	FPS int    `json:"fps,omitempty"`
}

// TestcardResult aliases testcard.Report for the same no-drift reason as FrameShotResult.
type TestcardResult = testcard.Report

type transportOverrideReq struct {
	Peer     string `json:"peer"`
	SourceID string `json:"sourceId"`
	Mode     string `json:"mode"`
}

// sourceCapsReq sets one received source's live per-source caps (0 = none on that axis).
type sourceCapsReq struct {
	Peer     string `json:"peer"`
	SourceID string `json:"sourceId"`
	Kbps     int    `json:"kbps,omitempty"`
	FPS      int    `json:"fps,omitempty"`
}

type startReceiveReq struct {
	Peer     string `json:"peer"`
	SourceID string `json:"sourceId"`
}

type startReceiveResp struct {
	Session string `json:"session"`
}

type stopReceiveReq struct {
	Session string `json:"session"`
}

// releaseDestReq names the destination sender to destroy (forget / stale identity).
type releaseDestReq struct {
	Sender string `json:"sender"`
}

type commandReq struct {
	Cmd webcam.Cmd `json:"cmd"`
}
