package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"rave.page/mate/internal/api"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/shared/auth"
	"rave.page/mate/internal/stream"
)

// apiPub is a livePublisher over the real api.Client (CreateStream only), so the 401 runs through
// api.decode as in production; the error is flattened to text like the stream child's IPC hop.
type apiPub struct{ c *api.Client }

func (p apiPub) Start(ctx context.Context, a stream.StartArgs) (stream.Status, error) {
	if _, err := p.c.CreateStream(ctx, a.UserToken, api.CreateStreamReq{Title: a.Title, Kind: "dj_set"}); err != nil {
		return stream.Status{}, errors.New(err.Error())
	}
	return stream.Status{IsLive: true}, nil
}
func (apiPub) End(context.Context) (stream.Status, error) { return stream.Status{}, nil }

// fakeAPI: POST /streams accepts only Bearer <valid>; POST /auth/refresh rotates r1 -> r2 when refreshOK.
type fakeAPI struct {
	valid     atomic.Value // string
	refreshOK atomic.Bool
	streams   atomic.Int32
	refreshes atomic.Int32
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/streams":
		f.streams.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+f.valid.Load().(string) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"error","message":"Token expired","details":{"code":"UNAUTHORIZED"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"stream_id":"s1","publish_token":"p1"}`))
	case "/auth/refresh":
		f.refreshes.Add(1)
		var in struct {
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if !f.refreshOK.Load() || in.RefreshToken != "r1" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"error","details":{"code":"REFRESH_TOKEN_REUSE_DETECTED"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"fresh","refresh_token":"r2"}`))
	default:
		http.NotFound(w, r)
	}
}

type nopAuthLog struct{}

func (nopAuthLog) Info(string, string, map[string]any)  {}
func (nopAuthLog) Warn(string, string, map[string]any)  {}
func (nopAuthLog) Error(string, string, map[string]any) {}

type liveRig struct {
	api    *fakeAPI
	auth   *auth.Manager
	d      *autoLiveDriver
	log    *logbus.Bus
	clk    time.Time
	toasts int
}

func newLiveRig(t *testing.T, refreshOK bool) *liveRig {
	t.Helper()
	r := &liveRig{api: &fakeAPI{}, clk: time.Unix(1_700_000_000, 0), log: logbus.New(512)}
	r.api.valid.Store("fresh")
	r.api.refreshOK.Store(refreshOK)
	srv := httptest.NewServer(r.api)
	t.Cleanup(srv.Close)
	c := api.New(srv.URL, r.log)
	r.auth = auth.NewManager(c, nopAuthLog{}, srv.URL, nil)
	r.auth.SetTokens("stale", "r1") // restored session, access token already expired
	r.d = &autoLiveDriver{pub: apiPub{c}, log: r.log, refresh: r.auth.RefreshAccess,
		authNotify: func() { r.toasts++ }, now: func() time.Time { return r.clk }}
	return r
}

func (r *liveRig) tick() { r.d.tick(context.Background(), true, true, false, r.auth.Token(), "X") }

func countLogs(b *logbus.Bus, msg string) int {
	n := 0
	for _, e := range b.Snapshot() {
		if e.Source == "autolive" && e.Msg == msg {
			n++
		}
	}
	return n
}

// 401 "Token expired" -> exactly one refresh -> one retry with the fresh token -> live.
func TestAutoLive401RefreshRetry(t *testing.T) {
	r := newLiveRig(t, true)
	r.tick()
	if !r.d.live {
		t.Fatal("not live after refresh+retry")
	}
	if r.api.refreshes.Load() != 1 || r.api.streams.Load() != 2 {
		t.Fatalf("refreshes=%d streams=%d, want 1 and 2", r.api.refreshes.Load(), r.api.streams.Load())
	}
	if r.auth.Token() != "fresh" || r.auth.Refresh() != "r2" {
		t.Fatal("rotated pair not stored")
	}
	if r.toasts != 0 || countLogs(r.log, "auto go-live failed") != 0 {
		t.Fatalf("recovered path must not warn/toast (toasts=%d)", r.toasts)
	}
}

// Refresh rejected: backoff instead of a 3 s loop, one warn per state, ONE toast; re-sign-in resets.
func TestAutoLiveRefreshFailBacksOff(t *testing.T) {
	r := newLiveRig(t, false)
	for i := 0; i < 400; i++ { // 20 min of 3 s sampler ticks (old code: 400 POSTs)
		r.tick()
		r.clk = r.clk.Add(3 * time.Second)
	}
	if r.d.live {
		t.Fatal("live with a dead session")
	}
	// 15s,30s,60s,120s,240s, then every 300s over 1200 s => ~8 attempts.
	if n := r.api.streams.Load(); n < 5 || n > 10 {
		t.Fatalf("POST /streams = %d over 20 min, want backoff-bounded (5..10)", n)
	}
	if r.api.refreshes.Load() != r.api.streams.Load() {
		t.Fatalf("one refresh per attempt: refreshes=%d streams=%d", r.api.refreshes.Load(), r.api.streams.Load())
	}
	if w := countLogs(r.log, "auto go-live failed"); w != 1 {
		t.Fatalf("warns = %d, want 1 (once per state change)", w)
	}
	if r.toasts != 1 {
		t.Fatalf("toasts = %d, want 1", r.toasts)
	}
	// User signs in again (new token): tried at once, no backoff wait.
	r.api.valid.Store("new")
	r.auth.SetTokens("new", "r9")
	before := r.api.streams.Load()
	r.tick()
	if !r.d.live || r.api.streams.Load() != before+1 {
		t.Fatalf("re-sign-in not retried immediately (live=%v)", r.d.live)
	}
	if countLogs(r.log, "auto go-live recovered") != 1 {
		t.Fatal("recovery not logged")
	}
}

// Any non-2xx (here 500) backs off too, without a token refresh.
func TestAutoLiveServerErrorBacksOff(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	log := logbus.New(128)
	clk := time.Unix(1_700_000_000, 0)
	refreshCalls := 0
	d := &autoLiveDriver{pub: apiPub{api.New(srv.URL, log)}, log: log, now: func() time.Time { return clk },
		refresh: func(context.Context, string) (string, error) { refreshCalls++; return "", nil }}
	for i := 0; i < 100; i++ { // 5 min of ticks
		d.tick(context.Background(), true, true, false, "t", "X")
		clk = clk.Add(3 * time.Second)
	}
	if n := hits.Load(); n > 6 {
		t.Fatalf("500 retried %d times in 5 min", n)
	}
	if refreshCalls != 0 {
		t.Fatal("500 must not trigger a token refresh")
	}
	if countLogs(log, "auto go-live failed") != 1 {
		t.Fatal("want exactly one warn")
	}
}

// RefreshAccess single-flights: a caller holding an already-rotated stale token gets the current one
// without a second refresh (reusing a rotated refresh token revokes the session).
func TestRefreshAccessSingleFlight(t *testing.T) {
	r := newLiveRig(t, true)
	if tok, err := r.auth.RefreshAccess(context.Background(), "stale"); err != nil || tok != "fresh" {
		t.Fatalf("first refresh: %q %v", tok, err)
	}
	if tok, err := r.auth.RefreshAccess(context.Background(), "stale"); err != nil || tok != "fresh" {
		t.Fatalf("second caller: %q %v", tok, err)
	}
	if r.api.refreshes.Load() != 1 {
		t.Fatalf("refreshes = %d, want 1", r.api.refreshes.Load())
	}
}

func TestIPCStatusParse(t *testing.T) {
	for in, want := range map[string]int{
		`/streams -> 401: {"message":"Token expired"}`: 401,
		`/streams -> 500: `:                            500,
		`feature not running`:                          0,
		`x -> 40: y`:                                   0,
	} {
		if got := ipcStatus(errors.New(in)); got != want {
			t.Errorf("%q -> %d, want %d", in, got, want)
		}
	}
}
