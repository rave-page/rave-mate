package featurehost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"rave.page/mate/internal/logbus"
)

// muteLog records SetInputMute requests seen by the fake OBS server.
type muteLog struct {
	mu  sync.Mutex
	got []string // "input=muted"
}

func (l *muteLog) add(s string) { l.mu.Lock(); l.got = append(l.got, s); l.mu.Unlock() }
func (l *muteLog) snap() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.got...)
}

// fakeOBSMuteServer answers every request with success (GetRecordStatus inactive) and logs
// SetInputMute payloads.
func fakeOBSMuteServer(t *testing.T, ml *muteLog) (string, int) {
	t.Helper()
	wj := func(ctx context.Context, ws *websocket.Conn, v any) {
		raw, _ := json.Marshal(v)
		_ = ws.Write(ctx, websocket.MessageText, raw)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		ctx := r.Context()
		wj(ctx, ws, obsEnvelope{Op: 0, Data: obsMarshal(map[string]any{"rpcVersion": 1})})
		var id obsEnvelope
		if _, raw, err := ws.Read(ctx); err != nil || json.Unmarshal(raw, &id) != nil || id.Op != 1 {
			return
		}
		wj(ctx, ws, obsEnvelope{Op: 2, Data: obsMarshal(map[string]any{"negotiatedRpcVersion": 1})})
		for {
			var req obsEnvelope
			_, raw, err := ws.Read(ctx)
			if err != nil || json.Unmarshal(raw, &req) != nil {
				return
			}
			if req.Op != 6 {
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
				ml.add(rf.RequestData.InputName + "=" + strconv.FormatBool(rf.RequestData.InputMuted))
			}
			wj(ctx, ws, obsEnvelope{Op: 7, Data: obsMarshal(map[string]any{
				"requestType": rf.RequestType, "requestId": rf.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  map[string]any{"outputActive": false},
			})})
		}
	}))
	t.Cleanup(srv.Close)
	h, portStr, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	p, _ := strconv.Atoi(portStr)
	return h, p
}

// TestObsSetMuteHeldRemutedOnStop: a push-to-talk-held unmute is re-muted by the child when the
// host stops gracefully (daemon quit / OBS feature off); a plain unmute is left alone.
func TestObsSetMuteHeldRemutedOnStop(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var ml muteLog
	host, port := fakeOBSMuteServer(t, &ml)
	p, err := NewObsProxy(logbus.New(200), func() ObsConfig { return ObsConfig{Host: host, Port: port} })
	if err != nil {
		t.Fatal(err)
	}
	p.host.command = func() *exec.Cmd {
		cmd := exec.Command(exe)
		cmd.Env = append(os.Environ(), "RAVE_MATE_TEST_FEATURE=obs")
		return cmd
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := p.Host().Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "connected", 10*time.Second, func() bool { return p.Status().Connected })

	cctx, ccancel := context.WithTimeout(ctx, 3*time.Second)
	defer ccancel()
	if err := p.SetMute(cctx, "SM7B", false, true); err != nil { // pedal down, held
		t.Fatal(err)
	}
	if err := p.SetMute(cctx, "Desk", false, false); err != nil { // plain unmute: not held
		t.Fatal(err)
	}
	p.Host().Stop()

	got := ml.snap()
	want := []string{"SM7B=false", "Desk=false", "SM7B=true"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("SetInputMute sequence = %v, want %v", got, want)
	}
}
