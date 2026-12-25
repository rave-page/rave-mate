package automation

import (
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// renameVals are the template inputs for one file. date/venue/event derive from the file's mtime
// and the event matched at it; a rename keeps mtime (same-dir os.Rename), so they are stable
// across passes over the renamed file.
type renameVals struct {
	tmpl, date, venue, event, origBase, ext string
}

func renameValues(current string, mtime time.Time, act Action, matched *MatchedEvent) renameVals {
	// No booked event in the window is non-fatal: the event/venue tokens fall back to
	// placeholders so {YYYY-MM-DD}/{originalBasename} templating still renames the file.
	ext := filepath.Ext(current)
	v := renameVals{
		tmpl:     act.Template,
		date:     mtime.UTC().Format("2006-01-02"),
		venue:    noEventSlug,
		event:    noEventSlug,
		origBase: sanitizeBasename(strings.TrimSuffix(filepath.Base(current), ext)),
		ext:      ext,
	}
	if v.tmpl == "" {
		v.tmpl = defaultRenameTemplate
	}
	if matched != nil {
		if matched.StartsAt != nil {
			if ms, ok := parseMs(*matched.StartsAt); ok {
				v.date = time.UnixMilli(ms).UTC().Format("2006-01-02")
			}
		}
		v.venue = slugify(deref(matched.VenueName), "venue")
		v.event = slugify(orStr(deref(matched.Slug), matched.Title), orStr(matched.ID, "event"))
	}
	return v
}

// renameMaxBase mirrors sanitizeBasename's length cap.
const renameMaxBase = 200

// segKind: literal text, {originalBasename} wildcard, or {ext} wildcard.
type segKind uint8

const (
	segLit segKind = iota
	segOrig
	segExt
)

type nameSeg struct {
	kind segKind
	lit  string
}

// templateSegs compiles v.tmpl into what applyTemplate can emit for this file's date/venue/event:
// fixed tokens fold into sanitized literals; {originalBasename} and {ext} stay wildcards because a
// renamed file no longer carries the values the earlier pass filled in. Token values are never
// empty except ext, so sanitizing literals piecewise equals sanitizing the joined name (limit: an
// empty ext between two unsafe literal runs merges them in the real name, not here).
func templateSegs(v renameVals) []nameSeg {
	var segs []nameSeg
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			segs = append(segs, nameSeg{kind: segLit, lit: safeRe.ReplaceAllString(lit.String(), "-")})
			lit.Reset()
		}
	}
	fixed := []struct{ tok, val string }{
		{"{YYYY-MM-DD}", v.date}, {"{venueSlug}", v.venue}, {"{eventSlug}", v.event},
	}
	t := v.tmpl
scan:
	for len(t) > 0 {
		switch {
		case strings.HasPrefix(t, "{originalBasename}"):
			flush()
			segs = append(segs, nameSeg{kind: segOrig})
			t = t[len("{originalBasename}"):]
			continue scan
		case strings.HasPrefix(t, "{ext}"):
			flush()
			segs = append(segs, nameSeg{kind: segExt})
			t = t[len("{ext}"):]
			continue scan
		}
		for _, f := range fixed {
			if strings.HasPrefix(t, f.tok) {
				lit.WriteString(f.val)
				t = t[len(f.tok):]
				continue scan
			}
		}
		lit.WriteByte(t[0])
		t = t[1:]
	}
	flush()
	// sanitizeBasename trims leading '.'/'-'. Origin values never start with one; a leading ext
	// loses its dot, which segExt tolerates.
	for len(segs) > 0 && segs[0].kind == segLit {
		segs[0].lit = strings.TrimLeft(segs[0].lit, ".-")
		if segs[0].lit != "" {
			break
		}
		segs = segs[1:]
	}
	return segs
}

// isTemplateProduct reports whether base (a file name, no dir) already is what v.tmpl produces for
// this file's date/venue/event, with any {originalBasename}, its -<n> dedupe form (n >= 2, no
// leading zero), or a name cut at sanitizeBasename's cap. Applying the rename to its own output is
// then a no-op for any template, without persistent state. Case-insensitive on Windows.
func isTemplateProduct(base string, v renameVals) bool {
	segs := templateSegs(v)
	fold := runtime.GOOS == "windows"
	for _, cand := range dedupeCandidates(base) {
		if matchSegs(cand, segs, fold, false) {
			return true
		}
		if len(cand) == renameMaxBase && matchSegs(cand, segs, fold, true) {
			return true
		}
	}
	return false
}

// dedupeCandidates returns base plus base with a dedupePath -<n> suffix removed, if it has one.
func dedupeCandidates(base string) []string {
	out := []string{base}
	ext := filepath.Ext(base)
	stem := base[:len(base)-len(ext)]
	i := strings.LastIndexByte(stem, '-')
	if i < 0 {
		return out
	}
	n := stem[i+1:]
	if n == "" || n[0] == '0' || n == "1" {
		return out
	}
	for j := 0; j < len(n); j++ {
		if n[j] < '0' || n[j] > '9' {
			return out
		}
	}
	return append(out, stem[:i]+ext)
}

func safeByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

// matchSegs matches all of s against segs. truncated: s may end anywhere inside the expansion
// (sanitizeBasename's cap cut it). Memoized on (pos, seg): O(len(s)^2 * len(segs)) worst case.
func matchSegs(s string, segs []nameSeg, fold, truncated bool) bool {
	eq := func(a, b string) bool { return a == b }
	if fold {
		eq = strings.EqualFold
	}
	type key struct{ pos, seg int }
	memo := map[key]bool{}
	var rec func(pos, si int) bool
	rec = func(pos, si int) bool {
		rest := s[pos:]
		if si == len(segs) {
			return rest == ""
		}
		if rest == "" && truncated {
			return true
		}
		k := key{pos, si}
		if r, ok := memo[k]; ok {
			return r
		}
		r := false
		switch sg := segs[si]; sg.kind {
		case segLit:
			switch {
			case len(rest) >= len(sg.lit):
				r = eq(rest[:len(sg.lit)], sg.lit) && rec(pos+len(sg.lit), si+1)
			case truncated:
				r = eq(rest, sg.lit[:len(rest)])
			}
		case segOrig:
			// sanitized basename: safe bytes, non-empty, no leading '.'/'-'
			if rest == "" || rest[0] == '.' || rest[0] == '-' {
				break
			}
			for n := 1; n <= len(rest) && safeByte(rest[n-1]); n++ {
				if rec(pos+n, si+1) {
					r = true
					break
				}
			}
		case segExt:
			// "", or '.' then safe non-dot bytes: the file's own ext is unknowable once the template
			// moved {ext} away from the end.
			if rec(pos, si+1) {
				r = true
				break
			}
			if rest == "" || (pos > 0 && rest[0] != '.') {
				break // only a leading ext loses its dot (TrimLeft)
			}
			n := 0
			if rest[0] == '.' {
				n = 1
				if rec(pos+n, si+1) {
					r = true
					break
				}
			}
			for ; n < len(rest) && rest[n] != '.' && safeByte(rest[n]); n++ {
				if rec(pos+n+1, si+1) {
					r = true
					break
				}
			}
		}
		memo[k] = r
		return r
	}
	return rec(0, 0)
}
