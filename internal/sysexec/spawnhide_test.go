package sysexec

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// spawnVisibleMark opts one spawn out of the hide gate (same or previous line); state why.
const spawnVisibleMark = "spawn:visible"

// TestSpawnSitesHidden fails when a Windows-reachable exec.Command / exec.CommandContext /
// os.StartProcess site's enclosing func neither calls a hide helper (sysexec.Hide, auth.hideCmd, or
// any *exec.Cmd func that transitively calls one, e.g. worker.prepareCmd) nor sets HideWindow. The daemon and every
// `rave-mate worker|feature` child are -H windowsgui: they own no console, so an unhidden console
// child (fpcalc, ffmpeg, ffprobe, taskkill, ...) gets a NEW visible console window that takes the
// foreground (2026-12-03 live-set focus steal, .devnotes/FOCUS_STEAL_2026-12-04.md).
// Heuristic: per-func, not per-cmd dataflow.
func TestSpawnSitesHidden(t *testing.T) {
	type src struct {
		path  string
		fset  *token.FileSet
		f     *ast.File
		lines []string
	}
	var files []src
	err := filepath.WalkDir(filepath.Join("..", ".."), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "zig-out", ".zig-cache", "testdata", "tools", "dist":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if !windowsFile(p, string(b)) {
			return nil
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, p, b, 0)
		if perr != nil {
			return perr
		}
		files = append(files, src{p, fset, f, strings.Split(string(b), "\n")})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fixpoint: a FuncDecl taking an *exec.Cmd whose body calls a hide helper is itself one.
	hide := map[string]bool{"Hide": true, "hideCmd": true}
	for changed := true; changed; {
		changed = false
		for _, s := range files {
			for _, d := range s.f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if ok && fd.Body != nil && !hide[fd.Name.Name] && takesCmd(fd) && callsAny(fd.Body, hide) {
					hide[fd.Name.Name] = true
					changed = true
				}
			}
		}
	}

	sites := 0
	for _, s := range files {
		for _, pos := range spawns(s.f, hide, &sites) {
			ln := s.fset.Position(pos).Line
			if strings.Contains(s.lines[ln-1], spawnVisibleMark) || (ln >= 2 && strings.Contains(s.lines[ln-2], spawnVisibleMark)) {
				continue
			}
			t.Errorf("spawn without sysexec.Hide (console flash = focus steal on Windows): %s:%d", filepath.ToSlash(s.path), ln)
		}
	}
	if sites < 30 { // scanner self-check: the tree has ~100 spawn sites
		t.Fatalf("scanner found only %d spawn sites - walker broken?", sites)
	}
}

// spawns returns the spawn calls whose innermost enclosing func never calls a hide helper.
func spawns(f *ast.File, hide map[string]bool, count *int) []token.Pos {
	var out []token.Pos
	var walk func(body ast.Node)
	walk = func(body ast.Node) {
		var here []token.Pos
		ast.Inspect(body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok && n != body {
				walk(fl.Body)
				return false
			}
			if ce, ok := n.(*ast.CallExpr); ok && isSpawn(ce) {
				here = append(here, ce.Pos())
			}
			return true
		})
		*count += len(here)
		if len(here) > 0 && !callsAny(body, hide) && !setsHideWindow(body) {
			out = append(out, here...)
		}
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			walk(fd.Body)
		}
	}
	return out
}

func isSpawn(ce *ast.CallExpr) bool {
	sel, ok := ce.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return (x.Name == "exec" && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext")) ||
		(x.Name == "os" && sel.Sel.Name == "StartProcess")
}

// setsHideWindow reports whether body hand-rolls SysProcAttr{HideWindow: ...} (DETACHED spawns).
func setsHideWindow(body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "HideWindow" {
			found = true
		}
		return !found
	})
	return found
}

// takesCmd reports whether fd has an *exec.Cmd parameter.
func takesCmd(fd *ast.FuncDecl) bool {
	for _, p := range fd.Type.Params.List {
		if st, ok := p.Type.(*ast.StarExpr); ok {
			if sel, ok := st.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Cmd" {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "exec" {
					return true
				}
			}
		}
	}
	return false
}

// callsAny reports whether body (nested func literals included) calls a name in set.
func callsAny(body ast.Node, set map[string]bool) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		ce, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		switch fn := ce.Fun.(type) {
		case *ast.SelectorExpr:
			found = set[fn.Sel.Name]
		case *ast.Ident:
			found = set[fn.Name]
		}
		return !found
	})
	return found
}

var offTags = map[string]bool{
	"linux": true, "darwin": true, "freebsd": true, "openbsd": true, "netbsd": true, "android": true,
	"ios": true, "js": true, "wasm": true, "wasip1": true, "plan9": true, "solaris": true, "unix": true,
	"arm64": true, "386": true, "arm": true, "nocgo": true,
}

// windowsFile reports whether a file builds for windows/amd64 with every feature tag on.
func windowsFile(p, src string) bool {
	base := strings.TrimSuffix(filepath.Base(p), ".go")
	for tag := range offTags {
		if strings.HasSuffix(base, "_"+tag) || strings.Contains(base, "_"+tag+"_") {
			return false
		}
	}
	for _, l := range strings.Split(src, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "package ") {
			break
		}
		if constraint.IsGoBuild(l) {
			x, err := constraint.Parse(l)
			if err != nil {
				return true
			}
			return x.Eval(func(tag string) bool { return !offTags[tag] })
		}
	}
	return true
}
