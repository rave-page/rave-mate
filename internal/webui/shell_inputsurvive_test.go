package webui

import (
	"strings"
	"testing"
)

// TestPatchKeepsTypedInput pins the __patch input-survival wiring (no JS engine in-repo; behaviour
// verified via ctl + a browser harness): typing marks dirty, submit/change clear it (a sent password
// is never resurrected), the swap saves before innerHTML and restores after.
func TestPatchKeepsTypedInput(t *testing.T) {
	for _, want := range []string{
		"if(__isText(el)) el.__rd=1;",
		"f.elements[i].__rd=0;",
		"el.__rd=0;",
		"keep=__inSave(n);\n    n.innerHTML = html;",
		"__inLoad(n, keep);",
		"f.defaultValue===r.dv",
	} {
		if !strings.Contains(runtimeJS, want) {
			t.Errorf("runtimeJS is missing input-survival wiring %q", want)
		}
	}
	for _, bad := range []string{"localStorage.setItem('rp-in", "sessionStorage"} {
		if strings.Contains(runtimeJS, bad) {
			t.Errorf("typed values must stay in the DOM only, found %q", bad)
		}
	}
}
