package automation

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// sidecarExts are files written next to a capture as <base><ext> that follow it on relocation.
// .cue: internal/audiorec finalize. Lower-case, dot-prefixed.
var sidecarExts = []string{".cue"}

// isSidecar reports whether path is a sidecar an automation must not pick up on its own: it
// follows its media file. A Match that lists the extension explicitly still gets it.
func isSidecar(m Match, path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return slices.Contains(sidecarExts, ext) && !slices.Contains(m.Extensions, ext)
}

// moveSidecars moves <oldBase><ext> beside oldMedia to <newBase><ext> beside newMedia for each
// sidecar ext, rewriting a .cue FILE line that named the old media. Never overwrites an existing
// destination; every failure is a Warn, never an error: the media relocation already happened.
func moveSidecars(log Logger, oldMedia, newMedia string) {
	warn := func(msg string, f map[string]any) {
		if log != nil {
			log.Warn(source, msg, f)
		}
	}
	oldStem := strings.TrimSuffix(oldMedia, filepath.Ext(oldMedia))
	newStem := strings.TrimSuffix(newMedia, filepath.Ext(newMedia))
	for _, ext := range sidecarExts {
		src, dst := oldStem+ext, newStem+ext
		if src == dst {
			continue
		}
		// Lstat: a symlink/reparse point is never followed - the FILE rewrite would write through it.
		if fi, err := os.Lstat(src); err != nil || !fi.Mode().IsRegular() {
			continue // no sidecar
		}
		if _, err := os.Lstat(dst); err == nil || !errors.Is(err, fs.ErrNotExist) {
			warn("sidecar destination exists, left in place", map[string]any{"sidecar": src, "dest": dst})
			continue
		}
		if err := moveFile(src, dst); err != nil {
			warn("sidecar move failed", map[string]any{"sidecar": src, "dest": dst, "error": err.Error()})
			continue
		}
		if ext == ".cue" {
			if err := rewriteCueFile(dst, filepath.Base(oldMedia), filepath.Base(newMedia)); err != nil {
				warn("cue FILE rewrite failed", map[string]any{"sidecar": dst, "error": err.Error()})
			}
		}
	}
}

// rewriteCueFile points the FILE line(s) of cue at newName where they named oldName. Bytes outside
// those lines (BOM, line endings, other commands) are kept as-is.
func rewriteCueFile(path, oldName, newName string) error {
	// Re-check after the move: plain files only, never through a link.
	if li, err := os.Lstat(path); err != nil {
		return err
	} else if !li.Mode().IsRegular() {
		return errors.New("sidecar is not a regular file")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, changed := rewriteCue(b, oldName, newName)
	if !changed {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, fi.Mode().Perm())
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// rewriteCue is rewriteCueFile's pure core. Quoting style follows the line: audiorec writes Go %q;
// a plain "name" is kept plain.
func rewriteCue(b []byte, oldName, newName string) ([]byte, bool) {
	lines := bytes.SplitAfter(b, []byte("\n"))
	changed := false
	for i, ln := range lines {
		bom := 0
		if i == 0 && bytes.HasPrefix(ln, utf8BOM) {
			bom = len(utf8BOM)
		}
		body := ln[bom:]
		trimmed := bytes.TrimLeft(body, " \t")
		indent := body[:len(body)-len(trimmed)]
		if len(trimmed) < 5 || !strings.EqualFold(string(trimmed[:5]), "FILE ") {
			continue
		}
		rest := bytes.TrimLeft(trimmed[5:], " \t")
		if len(rest) == 0 || rest[0] != '"' {
			continue
		}
		end := bytes.LastIndexByte(rest, '"')
		if end <= 0 {
			continue
		}
		quoted := string(rest[:end+1])
		var repl string
		switch {
		case quoted[1:len(quoted)-1] == oldName && !strings.ContainsRune(newName, '"'):
			repl = `"` + newName + `"`
		case quoted[1:len(quoted)-1] == oldName:
			repl = strconv.Quote(newName)
		default:
			if uq, err := strconv.Unquote(quoted); err == nil && uq == oldName {
				repl = strconv.Quote(newName)
			}
		}
		if repl == "" {
			continue
		}
		var nl bytes.Buffer
		nl.Write(ln[:bom])
		nl.Write(indent)
		nl.Write(trimmed[:len(trimmed)-len(rest)])
		nl.WriteString(repl)
		nl.Write(rest[end+1:])
		lines[i] = nl.Bytes()
		changed = true
	}
	return bytes.Join(lines, nil), changed
}
