package featurehost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"rave.page/mate/internal/logbus"
)

// dropOBS is a fake obs-websocket server whose live connection the test can drop; it accepts
// reconnects and logs SetInputMute payloads ("input=muted").
type dropOBS struct {
	muteLog
	mu   sync.Mutex
	drop func() // closes the current connection
	down bool   // refuse connections (OBS closed)
}

func newDropOBS(t *testing.T) (*dropOBS, string, int) {
	t.Helper()
	d := &dropOBS{}
	wj := func(ctx context.Context, ws *websocket.Conn, v any) {
		raw, _ := json.Marshal(v)
		_ = ws.Write(ctx, websocket.MessageText, raw)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		down := d.down
		d.mu.Unlock()
		if down {
			http.Error(w, "obs closed", http.StatusServiceUnavailable)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		d.mu.Lock()
		d.drop = func() { cancel(); _ = ws.CloseNow() }
		d.mu.Unlock()
		defer func() { _ = ws.CloseNow() }()
		wj(ctx, ws, obsEnvelope{Op: 0, Data: obsMarshal(map[string]any{"rpcVersion": 1})})
		if _, _, err := ws.Read(ctx); err != nil {
			return
		}
		wj(ctx, ws, obsEnvelope{Op: 2, Data: obsMarshal(map[string]any{"negotiatedRpcVersion": 1})})
		for {
			_, raw, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var req obsEnvelope
			if json.Unmarshal(raw, &req) != nil || req.Op != 6 {
				continue
			}
			var rf struct {
				RequestType string `json:"requestType"`
				RequestID   string `json:"requestId"`
				RequestData struct {
					InputName  string `json:"inputName"`
					InputMuted bool   `json:"inputMuted"`
				} `json:"requestData"`
			}
			_ = json.Unmarshal(req.Data, &rf)
			if rf.RequestType == "SetInputMute" {
				d.add(rf.RequestData.InputName + "=" + strconv.FormatBool(rf.RequestData.InputMuted))
			}
			wj(ctx, ws, obsEnvelope{Op: 7, Data: obsMarshal(map[string]any{
				"requestType": rf.RequestType, "requestId": rf.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  map[string]any{"outputActive": false},
			})})
		}
	}))
	t.Cleanup(srv.Close)
	h, ps, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	p, _ := strconv.Atoi(ps)
	return d, h, p
}

// setDown closes OBS (drops the live connection, refuses reconnects) or reopens it.
func (d *dropOBS) setDown(down bool) {
	d.mu.Lock()
	d.down = down
	fn := d.drop
	d.mu.Unlock()
	if down && fn != nil {
		fn()
	}
}

// startObsInProc runs the obs feature in-process against host:port with a fast reconnect.
func startObsInProc(t *testing.T, host string, port int) *obsFeature {
	t.Helper()
	old := obsReconnectDelay
	obsReconnectDelay = 50 * time.Millisecond // set before Start: no concurrent writes
	f := &obsFeature{}
	params, _ := json.Marshal(obsInit{Host: host, Port: port})
	if err := f.Init(params, &Runtime{w: newWire(io.Discard), Log: logbus.New(100)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = f.Start(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; obsReconnectDelay = old })
	waitFor(t, "connected", 5*time.Second, func() bool { return f.getCli() != nil })
	return f
}

func setMuteCall(f *obsFeature, input string, muted, hold bool) error {
	p, _ := json.Marshal(obsSetMuteReq{Input: input, Muted: muted, Hold: hold})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := f.Handle(ctx, "setMute", p)
	return err
}

// dropAndWaitDown closes OBS and waits until the child has noticed.
func dropAndWaitDown(t *testing.T, d *dropOBS, f *obsFeature) {
	t.Helper()
	d.setDown(true)
	waitFor(t, "disconnected", 5*time.Second, func() bool { return f.getCli() == nil })
}

// reconnect reopens OBS and waits for the child's retry loop to reconnect.
func reconnect(t *testing.T, d *dropOBS, f *obsFeature) {
	t.Helper()
	d.setDown(false)
	waitFor(t, "reconnected", 5*time.Second, func() bool { return f.getCli() != nil })
}

func pendingLen(f *obsFeature) int {
	f.heldMu.Lock()
	defer f.heldMu.Unlock()
	return len(f.pending)
}

// (1) push-to-talk held, OBS drops, pedal released while disconnected: the mute errors to the
// caller but is applied exactly once on reconnect.
func TestObsMuteMissedWhileDisconnectedAppliedOnReconnect(t *testing.T) {
	d, host, port := newDropOBS(t)
	f := startObsInProc(t, host, port)
	if err := setMuteCall(f, "SM7B", false, true); err != nil {
		t.Fatal(err)
	}
	dropAndWaitDown(t, d, f)
	if err := setMuteCall(f, "SM7B", true, false); err == nil {
		t.Fatal("mute while disconnected must still return an error")
	}
	f.heldMu.Lock()
	held := f.held["SM7B"]
	f.heldMu.Unlock()
	if held {
		t.Fatal("released input must not stay held")
	}
	reconnect(t, d, f)
	waitFor(t, "pending mute applied", 5*time.Second, func() bool {
		return strings.Join(d.snap(), ",") == "SM7B=false,SM7B=true" && pendingLen(f) == 0
	})
	time.Sleep(200 * time.Millisecond)
	if got := strings.Join(d.snap(), ","); got != "SM7B=false,SM7B=true" {
		t.Fatalf("mute must land exactly once: %s", got)
	}
}

// (2) mute then unmute while disconnected -> nothing pending, nothing applied on connect.
func TestObsPendingMuteReplacedByNewerEdge(t *testing.T) {
	d, host, port := newDropOBS(t)
	f := startObsInProc(t, host, port)
	dropAndWaitDown(t, d, f)
	_ = setMuteCall(f, "Mic", true, false)
	_ = setMuteCall(f, "Mic", false, false)
	if n := pendingLen(f); n != 0 { // newer unmute cancels the pending mute; unmutes never go pending
		t.Fatalf("pending = %d", n)
	}
	reconnect(t, d, f)
	time.Sleep(300 * time.Millisecond)
	if got := strings.Join(d.snap(), ","); got != "" {
		t.Fatalf("a stale unmute must not be applied late: %s", got)
	}
}

// (3) a successful setMute leaves nothing pending.
func TestObsSuccessfulMuteLeavesNothingPending(t *testing.T) {
	d, host, port := newDropOBS(t)
	f := startObsInProc(t, host, port)
	if err := setMuteCall(f, "Mic", true, false); err != nil {
		t.Fatal(err)
	}
	if n := pendingLen(f); n != 0 {
		t.Fatalf("pending = %d", n)
	}
	if got := strings.Join(d.snap(), ","); got != "Mic=true" {
		t.Fatalf("calls = %s", got)
	}
}
