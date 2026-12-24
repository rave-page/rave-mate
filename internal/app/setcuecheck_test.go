package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"rave.page/mate/internal/automation"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/session/sinks/recorder"
	"rave.page/mate/internal/setcue"
)

func TestSetcueCheckLoopback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	feed := setcue.New()
	raw := fmt.Sprintf(`{"version":1,"events":[{"title":"Orbit","start":%d,"status":"accepted","end":null}]}`, time.Now().Add(48*time.Hour).Unix())
	feed.Receive("synthetic", []byte(raw))
	c := &appControl{autoMgr: automation.NewManager(nil, nil, nil, nil), rec: recorder.New(logbus.New(32), nil, nil, 10)}
	c.autoMgr.SetBookings(feed)
	c.rec.SetBookingTitle(feed.Title)
	if got := ctlRoundTrip(t, c, "SETCUE-CHECK {}"); !strings.Contains(got, "local booking check only") {
		t.Fatal("non-loopback accepted")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	orig := lockAddr
	defer func() { lockAddr = orig }()
	lockAddr = l.Addr().String()
	go func() {
		if conn, err := l.Accept(); err == nil {
			handleConn(conn, c)
		}
	}()
	var dst bytes.Buffer
	if err := CheckSetcue(strings.NewReader(raw), &dst); err != nil {
		t.Fatal(err)
	}
	var result automation.BookingReport
	if err := json.Unmarshal(dst.Bytes(), &result); err != nil || len(result.Slots) != 1 || result.Slots[0].Exact != 3 || result.Slots[0].Peer != 3 || result.Slots[0].DefaultFiles != 4 || result.Slots[0].RecorderTitles != 3 || c.rec.Active() != nil {
		t.Fatal("unexpected live check")
	}
	for _, key := range []string{"Orbit", "accepted", "Nonce", "Start", "Filename", "Event"} {
		if strings.Contains(dst.String(), key) {
			t.Fatal("private detail in CLI response")
		}
	}
	lockAddr = "192.0.2.1:1"
	if err := CheckSetcue(strings.NewReader(raw), &dst); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatal("non-local target accepted")
	}
}
