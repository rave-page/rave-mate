package automation

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestMoveFileBusySrcNoCopy: the 2026-12-25 incident. Rename of a file another handle holds open
// fails with a sharing violation; moveFile must return that error and NOT fall back to copying
// (it used to copy the growing recording, fail the remove, and leave the copy behind).
func TestMoveFileBusySrcNoCopy(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs Windows share-mode semantics (open handle blocks rename)")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "rec.mp4")
	dst := filepath.Join(dir, "renamed.mp4")
	if err := os.WriteFile(src, []byte("recording"), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := os.OpenFile(src, os.O_RDWR, 0) // Go's default share mode omits FILE_SHARE_DELETE
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()

	if err := moveFile(src, dst); err == nil {
		t.Fatal("moveFile succeeded on a held-open src")
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dst left behind after failed move (stat err=%v)", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("src gone: %v", err)
	}
}

// TestMoveFileFallbackCleanup: the copy+remove fallback runs only on cross-device errors, and a
// fallback whose remove fails takes its dst copy back out - a failed move never leaves a duplicate.
func TestMoveFileFallbackCleanup(t *testing.T) {
	xdev := &os.LinkError{Op: "rename", Err: crossDeviceErr()}
	denied := &os.LinkError{Op: "rename", Err: os.ErrPermission}
	removeFail := func(string) error { return errors.New("in use") }
	cases := []struct {
		name      string
		renameErr error
		remove    func(string) error
		wantErr   bool
		wantDst   bool
		wantSrc   bool
	}{
		{"rename ok", nil, os.Remove, false, true, false},
		{"non-xdev error: no copy", denied, os.Remove, true, false, true},
		{"xdev: copy+remove", xdev, os.Remove, false, true, false},
		{"xdev, remove fails: dst cleaned", xdev, removeFail, true, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "a.mp4")
			dst := filepath.Join(dir, "b.mp4")
			if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			rename := func(s, d string) error {
				if tc.renameErr != nil {
					return tc.renameErr
				}
				return os.Rename(s, d)
			}
			err := moveFileWith(src, dst, rename, tc.remove)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
			if _, e := os.Stat(dst); (e == nil) != tc.wantDst {
				t.Fatalf("dst exists=%v, want %v", e == nil, tc.wantDst)
			}
			if _, e := os.Stat(src); (e == nil) != tc.wantSrc {
				t.Fatalf("src exists=%v, want %v", e == nil, tc.wantSrc)
			}
		})
	}
}

// TestMoveFileCopyFailRemovesPartial: a fallback copy that fails leaves no partial dst.
func TestMoveFileCopyFailRemovesPartial(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "missing.mp4") // open src fails inside copyFile
	dst := filepath.Join(dir, "b.mp4")
	xdev := func(string, string) error { return &os.LinkError{Op: "rename", Err: crossDeviceErr()} }
	if err := moveFileWith(src, dst, xdev, os.Remove); err == nil {
		t.Fatal("want error")
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial dst left: %v", err)
	}
}
