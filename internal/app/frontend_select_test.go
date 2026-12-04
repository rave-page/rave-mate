package app

import (
	"strings"
	"testing"
)

func TestPickFrontend(t *testing.T) {
	never := func(t *testing.T, what string) { t.Helper(); t.Errorf("%s probe ran", what) }
	cases := []struct {
		name       string
		goos       string
		useWebview bool
		compiled   bool
		wv2        bool
		linOK      bool
		linWhy     string
		want       uiChoice
		whyPart    string // "" = no degradation reason
		probeWV2   bool   // the WebView2 probe may run
		probeLin   bool   // the Linux probe may run
	}{
		{"win default", "windows", true, true, true, false, "", uiWebview, "", true, false},
		{"win no runtime", "windows", true, true, false, false, "", uiFyne, "WebView2 runtime", true, false},
		{"win nocgo", "windows", true, false, false, false, "", uiFyne, "not compiled", false, false},
		{"win explicit fyne", "windows", false, true, true, false, "", uiFyne, "", false, false},
		{"linux default", "linux", true, false, false, true, "ok webkitgtk-6.0 2.54.4", uiWebviewLinux, "", false, true},
		{"linux no webkit", "linux", true, false, false, false, "missing: libwebkitgtk-6.0.so.4", uiFyne, "missing: libwebkitgtk-6.0.so.4", false, true},
		{"linux no session", "linux", true, false, false, false, "no desktop session (no DISPLAY)", uiFyne, "no desktop session", false, true},
		{"linux explicit fyne", "linux", false, false, false, true, "ok", uiFyne, "", false, false},
		{"darwin", "darwin", true, false, false, false, "", uiFyne, "no webview host on darwin", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := frontendHost{goos: c.goos, useWebview: c.useWebview, compiled: c.compiled,
				webview2: func() bool {
					if !c.probeWV2 {
						never(t, "WebView2")
					}
					return c.wv2
				},
				linux: func() (string, string, bool) {
					if !c.probeLin {
						never(t, "Linux")
					}
					if c.linOK {
						return "/cache/rave-shell-ab12", c.linWhy, true
					}
					return "", c.linWhy, false
				}}
			got, exe, why := pickFrontend(h)
			if got != c.want {
				t.Fatalf("choice = %d, want %d (why %q)", got, c.want, why)
			}
			if (c.whyPart == "") != (why == "") || !strings.Contains(why, c.whyPart) {
				t.Fatalf("why = %q, want containing %q", why, c.whyPart)
			}
			if (got == uiWebviewLinux) != (exe != "") {
				t.Fatalf("exe = %q for choice %d", exe, got)
			}
		})
	}
}

func TestLinuxWindowProbeNeedsSession(t *testing.T) {
	_, why, ok := linuxWindowProbe(func(string) string { return "" })()
	if ok || !strings.Contains(why, "no desktop session") {
		t.Fatalf("no display env: ok=%v why=%q", ok, why)
	}
}
