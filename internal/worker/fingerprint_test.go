package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestParseFpcalc(t *testing.T) {
	type tc struct {
		name        string
		input       string
		wantFP      string
		wantDur     float64
		wantErrFrag string
	}
	cases := []tc{
		{
			name:    "valid",
			input:   `{"duration":183.5,"fingerprint":"AQAAZ0mkUUmY5lGSRIk"}`,
			wantFP:  "AQAAZ0mkUUmY5lGSRIk",
			wantDur: 183.5,
		},
		{
			name:        "empty fingerprint",
			input:       `{"duration":10,"fingerprint":""}`,
			wantErrFrag: "empty fingerprint",
		},
		{
			name:        "invalid JSON",
			input:       `not json`,
			wantErrFrag: "unexpected output",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fp, dur, err := parseFpcalc([]byte(c.input))
			if c.wantErrFrag != "" {
				if err == nil {
					t.Fatalf("expected error, got nil (fp=%q dur=%v)", fp, dur)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if fp != c.wantFP {
				t.Errorf("fingerprint: got %q want %q", fp, c.wantFP)
			}
			if dur != c.wantDur {
				t.Errorf("duration: got %v want %v", dur, c.wantDur)
			}
		})
	}
}

func TestFpcalcErrorCarriesStderrTail(t *testing.T) {
	err := fpcalcError(errors.New("exit status 2"),
		"ERROR: Error decoding audio frame (Invalid data found when processing input)\r\nERROR: Not enough audio data\r\n")
	want := "fpcalc: exit status 2: ERROR: Error decoding audio frame (Invalid data found when processing input) | ERROR: Not enough audio data"
	if err.Error() != want {
		t.Fatalf("got %q\nwant %q", err.Error(), want)
	}
	if got := fpcalcError(errors.New("exit status 2"), "  \n").Error(); got != "fpcalc: exit status 2" {
		t.Fatalf("empty stderr: %q", got)
	}
	if got := stderrTail(strings.Repeat("x", 500)); len(got) != 300 {
		t.Fatalf("tail not capped: %d", len(got))
	}
}

// A handler-reported failure must surface as *HandlerError so the pool keeps the process
// (discarding respawned a worker exe per failed file).
func TestCallHandlerErrorIsTyped(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_ = serve(map[string]Handler{"boom": func(json.RawMessage, EmitFunc) (json.RawMessage, error) {
			return nil, errors.New("fpcalc: exit status 2")
		}}, inR, outW)
		_ = outW.Close()
	}()
	w := &proc{stdin: inW, dec: json.NewDecoder(outR)}
	_, err := w.call(context.Background(), "boom", nil, nil)
	var he *HandlerError
	if !errors.As(err, &he) || he.Msg != "fpcalc: exit status 2" {
		t.Fatalf("err = %#v, want *HandlerError", err)
	}
	_ = inW.Close()
}
