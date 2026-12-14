// Package sessionenv carries a desktop session's display environment from a launching process to
// the headless service that opens the UI window for it (Linux attach, ATTACH ctl command). Only an
// allow-list of variable NAMES crosses, each value shape-checked: the service applies them to the
// window child's environment only, never its own, and nothing else a caller sends can reach that
// child (no LD_PRELOAD, GTK_MODULES, GIO_EXTRA_MODULES, PATH, ...). See
// .devnotes/LINUX_SHELL_ATTACH_2026-12-04.md.
package sessionenv

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Keys is the allow-list, in wire order.
var Keys = []string{
	"WAYLAND_DISPLAY",
	"DISPLAY",
	"XAUTHORITY",
	"XDG_RUNTIME_DIR",
	"DBUS_SESSION_BUS_ADDRESS",
	"XDG_CURRENT_DESKTOP",
	"XDG_SESSION_TYPE",
	"XDG_ACTIVATION_TOKEN",
}

// maxValue bounds one value; maxWire bounds the encoded request (a ctl line).
const (
	maxValue = 1024
	maxWire  = 16 << 10
)

// Vars is a validated name → value set (subset of Keys).
type Vars map[string]string

// Collect reads the allow-listed variables from getenv (os.Getenv); empty values are omitted.
func Collect(getenv func(string) string) Vars {
	v := Vars{}
	for _, k := range Keys {
		if s := getenv(k); s != "" {
			v[k] = s
		}
	}
	return v
}

// Validate rejects unknown names, oversize/control-char values, malformed shapes, and a set with
// no display to open.
func (v Vars) Validate() error {
	if v["WAYLAND_DISPLAY"] == "" && v["DISPLAY"] == "" {
		return errors.New("no WAYLAND_DISPLAY or DISPLAY")
	}
	for k, s := range v {
		if !allowed(k) {
			return fmt.Errorf("variable %q not allowed", k)
		}
		if err := checkValue(k, s); err != nil {
			return fmt.Errorf("%s: %w", k, err)
		}
	}
	return nil
}

func allowed(k string) bool {
	for _, a := range Keys {
		if a == k {
			return true
		}
	}
	return false
}

func checkValue(k, s string) error {
	if s == "" || len(s) > maxValue {
		return errors.New("empty or too long")
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == 0x7f {
			return errors.New("control character")
		}
	}
	switch k {
	case "XAUTHORITY", "XDG_RUNTIME_DIR":
		if !strings.HasPrefix(s, "/") || strings.Contains(s, "/../") || strings.HasSuffix(s, "/..") {
			return errors.New("must be a clean absolute path")
		}
	case "WAYLAND_DISPLAY":
		// A socket name under XDG_RUNTIME_DIR, or an absolute socket path.
		if strings.HasPrefix(s, "/") {
			if strings.Contains(s, "/../") {
				return errors.New("must be a clean absolute path")
			}
		} else if strings.ContainsAny(s, "/ ") || s == "." || s == ".." {
			return errors.New("must be a socket name or absolute path")
		}
	case "DISPLAY":
		// [host]:display[.screen]
		i := strings.LastIndexByte(s, ':')
		if i < 0 {
			return errors.New("must look like [host]:N[.S]")
		}
		num, scr, hasScr := strings.Cut(s[i+1:], ".")
		if !isDigits(num) || hasScr && !isDigits(scr) || !hostChars(s[:i]) {
			return errors.New("must look like [host]:N[.S]")
		}
	case "XDG_CURRENT_DESKTOP", "XDG_SESSION_TYPE":
		if !hostChars(strings.ReplaceAll(s, ":", "")) {
			return errors.New("unexpected character")
		}
	case "XDG_ACTIVATION_TOKEN", "DBUS_SESSION_BUS_ADDRESS":
		if strings.ContainsAny(s, " \t") {
			return errors.New("whitespace")
		}
	}
	return nil
}

// hostChars: [A-Za-z0-9._-]* (empty ok).
func hostChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Encode renders v as one ctl-line token (base64url JSON, no whitespace).
func (v Vars) Encode() (string, error) {
	raw, err := json.Marshal(map[string]string(v))
	if err != nil {
		return "", err
	}
	out := base64.RawURLEncoding.EncodeToString(raw)
	if len(out) > maxWire {
		return "", errors.New("session environment too large")
	}
	return out, nil
}

// Decode parses + validates an Encode token.
func Decode(tok string) (Vars, error) {
	if len(tok) > maxWire {
		return nil, errors.New("session environment too large")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(tok))
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	var v Vars
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if err := v.Validate(); err != nil {
		return nil, err
	}
	return v, nil
}

// Overlay returns base ("K=V" list, e.g. os.Environ()) with EVERY allow-listed name removed and
// v's values added - a stale display var of the service's own env never leaks into the child.
func Overlay(base []string, v Vars) []string {
	out := make([]string, 0, len(base)+len(v))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !allowed(k) {
			out = append(out, kv)
		}
	}
	keys := make([]string, 0, len(v))
	for k := range v {
		if allowed(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+v[k])
	}
	return out
}

// FromEnviron collects the allow-listed variables from "K=V" lines (`systemctl --user
// show-environment`: the desktop session imports its display variables there at login). Lines the
// manager shell-quoted ($'...') are skipped - no allow-listed value needs quoting. The one-shot
// XDG_ACTIVATION_TOKEN is never taken from there.
func FromEnviron(lines []string) Vars {
	m := map[string]string{}
	for _, kv := range lines {
		k, val, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if ok && !strings.HasPrefix(val, "$'") {
			m[k] = val
		}
	}
	delete(m, "XDG_ACTIVATION_TOKEN")
	return Collect(func(k string) string { return m[k] })
}
