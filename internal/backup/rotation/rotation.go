// Package rotation manages completed backups in a private, local backup
// directory. Its owner must keep the registered copies immutable and restrict
// write access to trusted backup operators. The lock coordinates Register and
// Run, not external backup writers or administrators.
package rotation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Policy always protects at least KeepLast copies per series, as well as
// everything registered within KeepDays 24-hour periods. Zero days disables
// only the age condition.
type Policy struct {
	KeepLast int
	KeepDays int
}

// Report describes the plan before application. Removed is the number of
// backups actually removed, even if a later removal failed.
type Report struct {
	Managed    int
	Candidates int
	Removed    int
	Bytes      int64
	Names      []string
}

var seriesLabel = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$")

func validName(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") &&
		filepath.IsLocal(name) && !strings.ContainsAny(name, "/\\:") &&
		utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) == -1 &&
		strings.TrimSpace(name) == name && !strings.HasSuffix(name, ".") && !unfinished(name)
}

func unfinished(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".partial", ".part", ".tmp", ".temp", ".incomplete", ".inprogress":
		return true
	}
	return false
}

// Register records a completed, independently verified backup. It cannot
// determine whether an opaque dump or encrypted archive is restorable. The
// caller must establish that before registration. Repeating registration
// without changes does not renew retention or move a copy between series.
func Register(ctx context.Context, dir, name, series string) error {
	return register(ctx, dir, name, series, nil, time.Now)
}

// RegisterVerified runs the caller's format-specific verification under the
// rotation lock. The verified object must match the same identity and digest
// both before and after verification, including on repeated registration.
func RegisterVerified(ctx context.Context, dir, name, series string, verify func() error) error {
	if verify == nil {
		return errors.New("backup verifier is required")
	}
	return register(ctx, dir, name, series, verify, time.Now)
}

func register(ctx context.Context, dir, name, series string, verify func() error, now func() time.Time) error {
	if !validName(name) || !seriesLabel.MatchString(series) {
		return errors.New("invalid backup basename or series")
	}
	store, err := openStore(ctx, dir, true)
	if err != nil {
		return err
	}
	defer store.close()
	observed, _, err := inspect(ctx, store.root, name, false)
	if err != nil {
		return fmt.Errorf("register %q: %w", name, err)
	}
	if verify != nil {
		if err := verify(); err != nil {
			return fmt.Errorf("verify %q: %w", name, err)
		}
		if _, err := (record{Name: name, fingerprint: observed}).verify(ctx, store.root, name, false); err != nil {
			return fmt.Errorf("backup changed during verification: %w", err)
		}
	}
	if err := store.checkBinding(); err != nil {
		return err
	}
	for _, old := range store.records {
		if old.Name == name && old.Series == series && old.fingerprint == observed {
			return nil
		}
		if strings.EqualFold(old.Name, name) || old.ID == observed.ID {
			return fmt.Errorf("backup %q already registered under another name, series or digest", name)
		}
	}
	stamp := now().UTC()
	if len(store.records) > 0 && !stamp.After(store.records[len(store.records)-1].Registered) {
		return errors.New("registration clock did not advance")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return store.save(record{Name: name, Series: series, Registered: stamp, fingerprint: observed})
}

// Run verifies all registered backups before applying any removal. Unknown
// files are never adopted or pruned. A preview (apply=false) writes nothing.
func Run(ctx context.Context, dir string, policy Policy, apply bool) (Report, error) {
	return run(ctx, dir, policy, apply, time.Now)
}

func run(ctx context.Context, dir string, policy Policy, apply bool, now func() time.Time) (Report, error) {
	return runBound(ctx, dir, policy, apply, now, "", "")
}

// RotateAfter restricts automatic cleanup to one series, and only if the
// just-verified copy is still newest on this volume under the rotation lock.
func RotateAfter(ctx context.Context, dir string, policy Policy, series, latest string) (Report, error) {
	if !validName(latest) || !seriesLabel.MatchString(series) {
		return Report{}, errors.New("invalid backup series or name")
	}
	return runBound(ctx, dir, policy, true, time.Now, series, latest)
}

func runBound(ctx context.Context, dir string, policy Policy, apply bool, now func() time.Time, series, latest string) (Report, error) {
	var report Report
	if policy.KeepLast < 1 || policy.KeepDays < 0 || policy.KeepDays > 36500 {
		return report, errors.New("require keep-last >= 1 and keep-days in 0..36500")
	}
	store, err := openStore(ctx, dir, false)
	if err != nil {
		return report, err
	}
	defer store.close()
	if series != "" {
		var newest string
		for _, r := range store.records {
			if r.Series == series {
				newest = r.Name
			}
		}
		if newest != latest {
			return report, errors.New("verified backup is no longer newest on this volume")
		}
	}
	report.Managed = len(store.records)
	current := now().UTC()
	cutoff := current.AddDate(0, 0, -policy.KeepDays)
	counts := make(map[string]int)
	for _, entry := range store.records {
		if entry.Registered.After(current) {
			return report, fmt.Errorf("backup %q registered in the future", entry.Name)
		}
		if _, err := entry.verify(ctx, store.root, entry.Name, false); err != nil {
			return report, err
		}
		counts[entry.Series]++
	}

	var plan []record
	for _, entry := range store.records { // oldest first
		counts[entry.Series]--
		if (series == "" || entry.Series == series) && counts[entry.Series] >= policy.KeepLast && !entry.Registered.After(cutoff) {
			plan = append(plan, entry)
			report.Names = append(report.Names, entry.Name)
			report.Bytes += entry.Bytes
		}
	}
	report.Candidates = len(plan)
	if apply {
		for _, entry := range plan {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			if err := store.remove(ctx, entry); err != nil {
				return report, fmt.Errorf("remove %q: %w", entry.Name, err)
			}
			report.Removed++
			if err := store.meta.Remove(entry.manifest); err != nil {
				return report, err
			}
		}
	}
	return report, nil
}

func (entry record) verify(ctx context.Context, root *os.Root, path string, list bool) ([]member, error) {
	got, members, err := inspect(ctx, root, path, list)
	if err != nil {
		return nil, fmt.Errorf("verify backup %q: %w", entry.Name, err)
	}
	if got != entry.fingerprint {
		return nil, fmt.Errorf("backup %q changed since registration", entry.Name)
	}
	return members, nil
}

// Move into private storage and verify again so a replacement at the original
// name cannot be swept up by a recursive delete. If interrupted or verification
// fails, leave the staged object for operator inspection. The next operation
// will refuse to proceed until the inconsistency has been resolved.
func (s *store) remove(ctx context.Context, entry record) error {
	if err := s.checkBinding(); err != nil {
		return err
	}
	const stage = "deleting"
	if err := s.meta.Mkdir(stage, 0700); err != nil {
		return err
	}
	pending := filepath.Join(stage, entry.Name)
	if err := s.root.Rename(entry.Name, filepath.Join(stateDir, pending)); err != nil {
		return errors.Join(err, s.meta.Remove(stage))
	}
	members, err := entry.verify(ctx, s.meta, pending, true)
	if err != nil {
		return fmt.Errorf("inspect staged backup at %s/%s: %w", stateDir, pending, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Finish this one backup once deletion starts. Never use RemoveAll on a
	// path that might now contain new files.
	for i := len(members) - 1; i >= 0; i-- {
		m := members[i]
		info, err := s.meta.Lstat(m.path)
		if err != nil {
			return err
		}
		if !os.SameFile(info, m.info) || (!info.IsDir() && !unchanged(info, m.info)) {
			return fmt.Errorf("staged member %q changed", m.path)
		}
		if err := s.meta.Remove(m.path); err != nil {
			return err
		}
	}
	return s.meta.Remove(stage)
}

// VerifyRegistered checks provenance before handing an existing backup to a
// format reader. A missing registry or an altered dump must never be treated
// as a fresh registration. Hold the rotation lock until the reader returns.
func VerifyRegistered(ctx context.Context, dir, name, series string, verify func() error) error {
	if !validName(name) || verify == nil {
		return errors.New("invalid backup verification")
	}
	s, err := openStore(ctx, dir, false)
	if err != nil {
		return err
	}
	defer s.close()
	for _, entry := range s.records {
		if entry.Name != name || entry.Series != series {
			continue
		}
		if _, err := entry.verify(ctx, s.root, name, false); err != nil {
			return err
		}
		if err := verify(); err != nil {
			return err
		}
		if _, err := entry.verify(ctx, s.root, name, false); err != nil {
			return err
		}
		return s.checkBinding()
	}
	return errors.New("backup is not registered")
}
