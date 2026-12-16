package rotation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func write(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func check(t *testing.T, dir, name, want string) {
	t.Helper()
	if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
		t.Fatalf("%q = %q, %v, want %q", name, got, err, want)
	}
}

func frozen(at time.Time) func() time.Time {
	return func() time.Time { return at }
}

func enroll(t *testing.T, dir, name, series string, stamp time.Time) {
	t.Helper()
	if err := register(t.Context(), dir, name, series, nil, frozen(stamp)); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionBySeriesAndRegistration(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	today := frozen(now)
	for i, entry := range []struct {
		name, series, path, data string
		days                     int
	}{
		{"z.dump", "db", "z.dump", "old", 90},
		{"snapshot.old", "full", "snapshot.old/main.dump", "old-dir", 80},
		{"a.dump", "db", "a.dump", "older", 70},
		{"snapshot.2", "full", "snapshot.2/main.dump", "full2", 60},
		{"snapshot.3", "full", "snapshot.3/data/main.dump", "full3", 50},
		{"b.dump", "db", "b.dump", "middle", 3},
		{"c.dump", "db", "c.dump", "recent", 2},
		{"d.dump", "db", "d.dump", "new", 1},
	} {
		write(t, dir, entry.path, entry.data)
		if i == 1 {
			write(t, dir, "snapshot.old/files/cert", "pem")
			write(t, dir, "snapshot.old/empty", "")
		}
		enroll(t, dir, entry.name, entry.series, now.AddDate(0, 0, -entry.days))
	}
	write(t, dir, "older-unregistered.dump", "keep")
	write(t, dir, "snapshot.1/main.dump", "keep-dir")
	if err := os.Chtimes(filepath.Join(dir, "d.dump"), time.Time{}, now.AddDate(-5, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := register(ctx, dir, "z.dump", "db", nil, today); err != nil {
		t.Fatal(err)
	}
	if err := Register(ctx, dir, "z.dump", "other"); err == nil {
		t.Fatal("changed series of a registered copy")
	}
	policy := Policy{KeepLast: 2, KeepDays: 30}
	want := Report{Managed: 8, Candidates: 3, Names: []string{"z.dump", "snapshot.old", "a.dump"}, Bytes: 18}
	for _, apply := range []bool{false, true} {
		check(t, dir, "z.dump", "old")
		check(t, dir, "snapshot.old/main.dump", "old-dir")
		if apply {
			want.Removed = want.Candidates
		}
		got, err := run(ctx, dir, policy, apply, today)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("apply=%t: got %+v, %v, want %+v", apply, got, err, want)
		}
	}
	for _, name := range want.Names {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q was not removed: %v", name, err)
		}
	}
	check(t, dir, "older-unregistered.dump", "keep")
	check(t, dir, "snapshot.1/main.dump", "keep-dir")
	check(t, dir, "snapshot.2/main.dump", "full2")
	check(t, dir, "b.dump", "middle")
	check(t, dir, "d.dump", "new")
	if got, err := run(ctx, dir, policy, true, today); err != nil || got.Managed != 5 || got.Candidates != 0 {
		t.Fatalf("rerun %+v, %v", got, err)
	}
}

func TestPreflightBlocksOnAnyDamagedBackup(t *testing.T) {
	for _, tc := range []string{"same-size", "same-bytes-new-file", "added", "removed", "missing", "symlink", "old", "new-hardlink", "registry", "interrupted"} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now().Add(-time.Hour)
			for i, name := range []string{"old", "middle", "new"} {
				write(t, dir, name+"/a", "data")
				enroll(t, dir, name, "pg", now.Add(time.Duration(i)*time.Minute))
			}
			target := filepath.Join(dir, "new", "a")
			var err error
			switch tc {
			case "same-size":
				write(t, dir, "new/a", "evil")
			case "same-bytes-new-file":
				err = os.Rename(target, filepath.Join(dir, "moved"))
				write(t, dir, "new/a", "data")
			case "added":
				write(t, dir, "new/other", "more")
			case "removed":
				err = os.Remove(target)
			case "missing":
				err = os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "other"))
			case "symlink":
				if err = os.Remove(target); err == nil {
					makeLink(t, write(t, dir, "outside", "data"), target)
				}
			case "old":
				write(t, dir, "middle/a", "evil")
			case "new-hardlink":
				err = os.Link(target, filepath.Join(dir, "outside"))
			case "registry":
				list, e := filepath.Glob(filepath.Join(dir, stateDir, "*.json"))
				if e != nil || len(list) == 0 {
					t.Fatalf("metadata: %v, %v", list, e)
				}
				err = os.WriteFile(list[0], []byte("{}"), 0600)
			case "interrupted":
				write(t, dir, stateDir+"/deleting", "pending")
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, apply := range []bool{true, false} {
				got, err := Run(t.Context(), dir, Policy{KeepLast: 1}, apply)
				if err == nil || got.Removed != 0 {
					t.Fatalf("damaged backup accepted: %+v, %v", got, err)
				}
				check(t, dir, "old/a", "data")
			}
		})
	}
}

func makeLink(t *testing.T, source, target string) {
	t.Helper()
	if err := os.Symlink(source, target); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	info, err := os.Lstat(target)
	if runtime.GOOS == "windows" && errors.Is(err, os.ErrNotExist) {
		// Some compatibility layers report successful creation but create no link.
		t.Skip("symlink not materialized by the Windows runtime")
	}
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("unexpected symlink fixture %s: %v, %v", target, info, err)
	}
}

func TestRejectUnsafePathsAndIncompleteBackups(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	target := write(t, dir, "ok.dump", "data")
	for _, name := range []string{"", ".", "..", ".hidden", stateDir, "backup.partial", "backup.PART", "backup.tmp", "../ok.dump", "sub/ok.dump", "sub\\ok.dump", "c:dump", "ok.dump ", "\n", target} {
		if err := Register(ctx, dir, name, "pg"); err == nil {
			t.Errorf("accepted name %q", name)
		}
	}
	for _, series := range []string{"", ".", "..", "../", "foo:bar", "a\nb", " db"} {
		if err := Register(ctx, dir, "ok.dump", series); err == nil {
			t.Errorf("accepted series %q", series)
		}
	}
	for _, bad := range []string{".", "", dir + "/../" + filepath.Base(dir), filepath.VolumeName(dir) + string(filepath.Separator)} {
		if err := Register(ctx, bad, "ok.dump", "pg"); err == nil {
			t.Errorf("accepted directory %q", bad)
		}
	}
	write(t, dir, "empty", "")
	write(t, dir, "empty-dir/a", "")
	write(t, dir, "unfinished/a.tmp", "writing")
	write(t, dir, "nested/"+stateDir+"/marker", "registry")
	if err := os.Link(target, filepath.Join(dir, "hardlink")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"empty", "empty-dir", "missing", "unfinished", "nested", "hardlink"} {
		if err := Register(ctx, dir, name, "pg"); err == nil {
			t.Errorf("accepted unsafe or unfinished backup %q", name)
		}
	}
	check(t, dir, "ok.dump", "data")
}

func TestRejectLinks(t *testing.T) {
	for _, tc := range []string{"base", "parent", "file", "child", "state", "lock"} {
		t.Run(tc, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "backups")
			name := "dump"
			target := write(t, dir, name, "data")
			switch tc {
			case "base", "parent":
				link := filepath.Join(t.TempDir(), "alias")
				if tc == "base" {
					makeLink(t, dir, link)
					dir = link
				} else {
					makeLink(t, parent, link)
					dir = filepath.Join(link, "backups")
				}
			case "file":
				name = "alias"
				makeLink(t, target, filepath.Join(dir, name))
			case "child":
				name = "nested"
				write(t, dir, "nested/other", "data")
				makeLink(t, target, filepath.Join(dir, "nested", "alias"))
			case "state":
				makeLink(t, t.TempDir(), filepath.Join(dir, stateDir))
			case "lock":
				write(t, dir, stateDir+"/placeholder", "")
				makeLink(t, target, filepath.Join(dir, stateDir, lockName))
			}
			if err := Register(t.Context(), dir, name, "pg"); err == nil {
				t.Fatal("accepted link")
			}
			check(t, parent, "backups/dump", "data")
		})
	}
}

func TestPolicyLockAndCancellation(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	write(t, dir, "old", "data")
	policy := Policy{KeepLast: 1}
	for _, apply := range []bool{false, true} {
		if got, err := Run(ctx, dir, policy, apply); err != nil || got.Managed != 0 {
			t.Fatalf("empty registry: %+v, %v", got, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, stateDir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("created metadata during run: %v", err)
		}
	}
	for _, invalid := range []Policy{{}, {KeepLast: -1}, {1, -1}, {1, 36501}} {
		if _, err := Run(ctx, dir, invalid, true); err == nil {
			t.Errorf("accepted invalid policy %+v", invalid)
		}
	}
	if err := Register(ctx, dir, "old", "pg"); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "new", "data2")
	s, err := openStore(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := Register(ctx, dir, "new", "pg"); err == nil {
		t.Error("overlapping registration allowed")
	}
	if _, err := Run(ctx, dir, policy, true); err == nil {
		t.Error("overlapping run allowed")
	}
	s.close()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Register(cancelled, dir, "new", "pg"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled registration: %v", err)
	}
	if _, err := Run(cancelled, dir, policy, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled run: %v", err)
	}
	if err := Register(ctx, dir, "new", "pg"); err != nil {
		t.Fatal(err)
	}
	if got, err := Run(ctx, dir, policy, true); err != nil || got.Removed != 1 {
		t.Fatalf("after unlock: %+v, %v", got, err)
	}
}

func TestRegisterVerified(t *testing.T) {
	for _, tc := range []string{"absent", "failed", "modified", "replaced", "success"} {
		t.Run(tc, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			target := write(t, dir, "full.age", "original")
			calls := 0
			failure := errors.New("verification failed")
			verify := func() error {
				calls++
				if _, err := Run(ctx, dir, Policy{KeepLast: 1}, false); err == nil {
					t.Error("rotation lock not held by verifier")
				}
				switch tc {
				case "failed":
					return failure
				case "modified":
					write(t, dir, "full.age", "changed!")
				case "replaced":
					if err := os.Rename(target, filepath.Join(dir, "moved")); err != nil {
						t.Fatal(err)
					}
					write(t, dir, "full.age", "original")
				}
				return nil
			}
			if tc == "absent" {
				verify = nil
			}
			err := RegisterVerified(ctx, dir, "full.age", "full", verify)
			want := 0
			if tc == "success" {
				want = 1
				if err != nil {
					t.Fatal(err)
				}
				if err := RegisterVerified(ctx, dir, "full.age", "full", verify); err != nil || calls != 2 {
					t.Fatalf("recheck calls=%d, error=%v", calls, err)
				}
			} else if err == nil || tc == "failed" && !errors.Is(err, failure) {
				t.Fatalf("bad verification result: %v", err)
			}
			if got, err := Run(ctx, dir, Policy{KeepLast: 1}, false); err != nil || got.Managed != want {
				t.Fatalf("registry %+v, %v", got, err)
			}
		})
	}
}

func TestSubstitutionBetweenPlanAndRemoval(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	copy := write(t, dir, "backup", "original")
	if err := Register(ctx, dir, "backup", "pg"); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(copy, filepath.Join(dir, "original")); err != nil {
		s.close()
		t.Fatal(err)
	}
	write(t, dir, "backup", "substituted")
	err = s.remove(ctx, s.records[0])
	s.close()
	if err == nil {
		t.Fatal("removed a substituted copy")
	}
	check(t, dir, "original", "original")
	check(t, dir, stateDir+"/deleting/backup", "substituted")
	if _, err := Run(ctx, dir, Policy{KeepLast: 1}, true); err == nil {
		t.Fatal("continued past an interrupted deletion")
	}
}

func TestOnlyRotateMatchingSeriesAfterVerifiedCopy(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	for _, pair := range [][2]string{{"other1", "other"}, {"other2", "other"}, {"first", "daily"}, {"second", "daily"}} {
		write(t, dir, pair[0], "verified")
		if err := Register(ctx, dir, pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	policy := Policy{KeepLast: 1}
	if _, err := RotateAfter(ctx, dir, policy, "daily", "first"); err == nil {
		t.Fatal("stale registration allowed")
	}
	r, err := RotateAfter(ctx, dir, policy, "daily", "second")
	if err != nil || r.Removed != 1 || !reflect.DeepEqual(r.Names, []string{"first"}) {
		t.Fatal(r, err)
	}
	for _, name := range []string{"other1", "other2", "second"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}
