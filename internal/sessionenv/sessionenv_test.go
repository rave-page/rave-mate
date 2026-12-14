package sessionenv

import (
	"encoding/base64"
	"strings"
	"testing"
)

func kde() Vars {
	return Vars{
		"WAYLAND_DISPLAY":          "wayland-0",
		"DISPLAY":                  ":1",
		"XAUTHORITY":               "/run/user/1000/xauth_abc",
		"XDG_RUNTIME_DIR":          "/run/user/1000",
		"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus",
		"XDG_CURRENT_DESKTOP":      "KDE",
		"XDG_SESSION_TYPE":         "wayland",
		"XDG_ACTIVATION_TOKEN":     "kwin-123_abc",
	}
}

func TestCollect(t *testing.T) {
	env := map[string]string{"WAYLAND_DISPLAY": "wayland-0", "LD_PRELOAD": "/evil.so", "PATH": "/bin"}
	v := Collect(func(k string) string { return env[k] })
	if len(v) != 1 || v["WAYLAND_DISPLAY"] != "wayland-0" {
		t.Fatalf("Collect = %v, want only WAYLAND_DISPLAY", v)
	}
}

func TestRoundTrip(t *testing.T) {
	tok, err := kde().Encode()
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(tok, " \n\t") {
		t.Fatalf("token not one ctl field: %q", tok)
	}
	got, err := Decode(tok)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(kde()) || got["XDG_ACTIVATION_TOKEN"] != "kwin-123_abc" {
		t.Fatalf("round trip = %v", got)
	}
}

func TestDecodeRejects(t *testing.T) {
	enc := func(js string) string { return base64.RawURLEncoding.EncodeToString([]byte(js)) }
	cases := map[string]string{
		"unknown name":      enc(`{"WAYLAND_DISPLAY":"wayland-0","LD_PRELOAD":"/x.so"}`),
		"gtk module inject": enc(`{"DISPLAY":":0","GTK_MODULES":"evil"}`),
		"no display":        enc(`{"XDG_RUNTIME_DIR":"/run/user/1000"}`),
		"newline":           enc(`{"DISPLAY":":0\nLD_PRELOAD=/x"}`),
		"relative xauth":    enc(`{"DISPLAY":":0","XAUTHORITY":"xauth"}`),
		"dotdot runtime":    enc(`{"DISPLAY":":0","XDG_RUNTIME_DIR":"/run/user/../../etc"}`),
		"bad display":       enc(`{"DISPLAY":"host:abc"}`),
		"wayland subpath":   enc(`{"WAYLAND_DISPLAY":"../wayland-0"}`),
		"desktop shell":     enc(`{"DISPLAY":":0","XDG_CURRENT_DESKTOP":"KDE;rm -rf"}`),
		"token whitespace":  enc(`{"DISPLAY":":0","XDG_ACTIVATION_TOKEN":"a b"}`),
		"not json":          enc(`DISPLAY=:0`),
		"not base64":        "!!!",
		"oversize value":    enc(`{"DISPLAY":":0","XDG_ACTIVATION_TOKEN":"` + strings.Repeat("a", maxValue+1) + `"}`),
		"oversize wire":     strings.Repeat("A", maxWire+1),
	}
	for name, tok := range cases {
		if v, err := Decode(tok); err == nil {
			t.Errorf("%s: accepted %v", name, v)
		}
	}
}

func TestValidShapes(t *testing.T) {
	for _, v := range []Vars{
		{"DISPLAY": ":0"},
		{"DISPLAY": ":0.1"},
		{"DISPLAY": "localhost:10.0"},
		{"WAYLAND_DISPLAY": "/run/user/1000/wayland-1"},
		{"WAYLAND_DISPLAY": "wayland-1", "XDG_CURRENT_DESKTOP": "ubuntu:GNOME"},
	} {
		if err := v.Validate(); err != nil {
			t.Errorf("%v rejected: %v", v, err)
		}
	}
}

func TestOverlay(t *testing.T) {
	base := []string{"HOME=/home/u", "DISPLAY=:9", "XDG_ACTIVATION_TOKEN=stale", "PATH=/usr/bin", "LANG=C"}
	got := Overlay(base, Vars{"WAYLAND_DISPLAY": "wayland-0", "XDG_RUNTIME_DIR": "/run/user/1000"})
	want := []string{"HOME=/home/u", "PATH=/usr/bin", "LANG=C", "WAYLAND_DISPLAY=wayland-0", "XDG_RUNTIME_DIR=/run/user/1000"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Overlay =\n%v\nwant\n%v", got, want)
	}
	// Non-allow-listed names in v never land (defence in depth behind Validate).
	got = Overlay(nil, Vars{"DISPLAY": ":0", "LD_PRELOAD": "/x.so"})
	if len(got) != 1 || got[0] != "DISPLAY=:0" {
		t.Fatalf("Overlay leaked a non-allow-listed var: %v", got)
	}
}

func TestFromEnviron(t *testing.T) {
	v := FromEnviron([]string{
		"HOME=/home/u", "WAYLAND_DISPLAY=wayland-1", "DISPLAY=:1", "XDG_ACTIVATION_TOKEN=stale",
		"XAUTHORITY=$'/run/user/1000/x auth'", "LD_PRELOAD=/evil.so", "garbage", "XDG_RUNTIME_DIR=/run/user/1000",
	})
	if err := v.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(v) != 3 || v["WAYLAND_DISPLAY"] != "wayland-1" || v["DISPLAY"] != ":1" || v["XDG_RUNTIME_DIR"] != "/run/user/1000" {
		t.Fatalf("got %v", v)
	}
	if FromEnviron([]string{"HOME=/home/u"}).Validate() == nil {
		t.Fatal("no display must not validate")
	}
}
