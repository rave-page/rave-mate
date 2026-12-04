package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeUnit(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, Name+".service")
	if err := os.WriteFile(p, []byte("[Service]\nExecStart=x --service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckUserUnit(t *testing.T) {
	root := t.TempDir()
	etc := filepath.Join(root, "etc", "systemd", "user")
	usr := filepath.Join(root, "usr", "lib", "systemd", "user")
	dirs := []string{etc, usr}
	userUnit := filepath.Join(root, "home", ".config", "systemd", "user", Name+".service")

	// No admin unit: writing the per-user unit is allowed.
	if err := checkUserUnit(dirs, userUnit); err != nil {
		t.Fatalf("no admin unit: want nil, got %v", err)
	}
	if n := shadowNote(dirs, userUnit); n != "" {
		t.Fatalf("no admin unit: want no shadow note, got %q", n)
	}

	// Admin unit in a later dir (package-managed): refused, no shadow yet.
	usrUnit := writeUnit(t, usr)
	var ame *AdminManagedError
	if err := checkUserUnit(dirs, userUnit); !errors.As(err, &ame) || ame.Admin != usrUnit || ame.Shadow != "" {
		t.Fatalf("admin in /usr/lib: want AdminManagedError{%s,\"\"}, got %v", usrUnit, err)
	}

	// /etc wins over /usr/lib (first dir), and an existing per-user unit is reported, never removed.
	etcUnit := writeUnit(t, etc)
	shadow := writeUnit(t, filepath.Dir(userUnit))
	err := checkUserUnit(dirs, userUnit)
	if !errors.As(err, &ame) || ame.Admin != etcUnit || ame.Shadow != shadow {
		t.Fatalf("shadowed: want AdminManagedError{%s,%s}, got %v", etcUnit, shadow, err)
	}
	if !strings.Contains(err.Error(), "shadows") {
		t.Fatalf("error must report the shadow: %q", err.Error())
	}
	if _, serr := os.Stat(shadow); serr != nil {
		t.Fatalf("guard must not delete the per-user unit: %v", serr)
	}
	if n := shadowNote(dirs, userUnit); !strings.Contains(n, "SHADOWED") {
		t.Fatalf("status note: want SHADOWED, got %q", n)
	}
}

func TestAdminUnitIgnoresDirNamedLikeUnit(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, Name+".service"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := adminUnit([]string{root}); got != "" {
		t.Fatalf("directory is not a unit file: got %q", got)
	}
}
