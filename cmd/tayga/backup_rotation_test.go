package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBackupRotationCLI(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(want bool, command string, args ...string) {
		t.Helper()
		if err := runFullBackup(command, args); (err == nil) != want {
			t.Fatalf("%s %v returned %v", command, args, err)
		}
	}
	for _, name := range []string{"before.dump", "after.dump", "unmanaged.dump"} {
		path := filepath.Join(dir, name)
		if err = os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		run(false, "backup-register", "-dir", dir, "-name", name, "-series", "pg")
		if name != "unmanaged.dump" {
			run(true, "backup-register", "-dir", dir, "-name", name, "-series", "pg", "-verified")
		}
	}
	run(false, "verify-full", "-in", filepath.Join(dir, "unmanaged.dump"), "-identity", filepath.Join(dir, "nonexistent"), "-register-series", "pg", "-scratch", dir)
	run(false, "backup-rotate", "-dir", dir, "-keep-last", "0", "-apply")
	run(true, "backup-rotate", "-dir", dir, "-keep-last", "1", "-keep-days", "0")
	if _, err := os.Stat(filepath.Join(dir, "before.dump")); err != nil {
		t.Fatalf("preview removed backup: %v", err)
	}
	run(true, "backup-rotate", "-dir", dir, "-keep-last", "1", "-keep-days", "0", "-apply")
	if _, err := os.Stat(filepath.Join(dir, "before.dump")); !os.IsNotExist(err) {
		t.Fatal("old backup not removed")
	}
	for _, name := range []string{"after.dump", "unmanaged.dump"} {
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(data) != name {
			t.Errorf("%s unexpectedly changed", name)
		}
	}
}
