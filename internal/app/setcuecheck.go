package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"

	"rave.page/mate/internal/automation"
)

const maxCheckBytes = 128 << 10

// CheckSetcue accepts a private reference on stdin. The reference never
// travels to the daemon or appears in the process arguments or output.
func CheckSetcue(in io.Reader, out io.Writer) error {
	host, _, err := net.SplitHostPort(lockAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("loopback required")
	}
	q, err := automation.PrepareBookingCheck(in, time.Now())
	if err != nil {
		return err
	}
	raw, err := json.Marshal(q)
	if err != nil || len(raw) > maxCheckBytes-len("SETCUE-CHECK ") {
		return errors.New("invalid request")
	}
	response, err := Send("SETCUE-CHECK " + string(raw))
	if err != nil {
		return err
	}
	// Only a validated, typed counts-only response can reach the console.
	var result automation.BookingReport
	if len(response) > maxCheckBytes || json.Unmarshal([]byte(response), &result) != nil || len(result.Slots) != len(q.Slots) {
		return errors.New("invalid check response")
	}
	return json.NewEncoder(out).Encode(result)
}

func (c *appControl) SetcueCheck(request string) string {
	var q automation.BookingCheck
	if len(request) > maxCheckBytes || json.Unmarshal([]byte(request), &q) != nil {
		return "error: invalid check"
	}
	// Leave room inside Send's 5s deadline to report a failed API lookup.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var local automation.CheckContext
	if c.cfg != nil {
		local.APIBase = c.cfg.APIBaseURL
		local.RecorderEnabled = c.cfg.Features.Recorder.Enabled
	}
	if c.auth != nil {
		local.AccountToken = c.auth.Token
	}
	if c.rec != nil {
		local.RecorderTitle = c.rec.PreviewBookingTitle
	}
	result, err := c.autoMgr.CheckBookings(ctx, q, local)
	if err != nil {
		return "error: check unavailable"
	}
	data, err := json.Marshal(result)
	if err != nil {
		return "error: check unavailable"
	}
	return string(data)
}
