package rotation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	stateDir = ".tayga-rotation"
	lockName = "lock"
)

type record struct {
	Name       string
	Series     string
	Registered time.Time
	fingerprint
	manifest string
}

// The checksum covers the retention metadata as well as the content digest.
// This detects accidental corruption; the registry is trusted operator state.
func manifestName(data []byte) string {
	return fmt.Sprintf("%x.json", sha256.Sum256(data))
}

type store struct {
	root    *os.Root
	meta    *os.Root
	lock    *os.File
	records []record
}

func (s *store) close() {
	if s.lock != nil {
		s.lock.Close()
	}
	if s.meta != nil {
		s.meta.Close()
	}
	s.root.Close()
}

func openStore(ctx context.Context, dir string, create bool) (_ *store, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir = filepath.FromSlash(dir)
	clean := filepath.Clean(dir)
	if !filepath.IsAbs(dir) || filepath.Dir(clean) == clean ||
		strings.TrimRight(dir, string(filepath.Separator)) != clean {
		return nil, errors.New("backup directory must be an absolute clean path below the filesystem root")
	}
	// macOS exposes temporary and system data through these system aliases.
	if runtime.GOOS == "darwin" && (strings.HasPrefix(clean, "/var/") || strings.HasPrefix(clean, "/tmp/")) {
		clean = "/private" + clean
	}
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return nil, err
	}
	if real != clean && !(runtime.GOOS == "windows" && strings.EqualFold(real, clean)) {
		return nil, errors.New("symbolic links are not allowed in the backup directory path")
	}
	root, err := os.OpenRoot(clean)
	if err != nil {
		return nil, err
	}
	s := &store{root: root}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	info, err := root.Lstat(".")
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("backup directory must not be writable by group or others")
	}
	if create {
		if err := root.Mkdir(stateDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err = root.Lstat(stateDir)
	if !create && errors.Is(err, os.ErrNotExist) {
		return s, nil // no registrations
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("invalid or non-private rotation registry directory")
	}
	s.meta, err = root.OpenRoot(stateDir)
	if err != nil {
		return nil, err
	}
	if create {
		s.lock, err = s.meta.OpenFile(lockName, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	if s.lock == nil {
		s.lock, err = s.openRegular(lockName, os.O_RDWR)
		if err != nil {
			return nil, err
		}
	}
	if err := lock(s.lock); err != nil {
		return nil, fmt.Errorf("cannot acquire exclusive backup rotation lock: %w", err)
	}
	if err := s.checkBinding(); err != nil {
		return nil, err
	}
	if err := s.load(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// Fail if the configured pathname, metadata directory or lock was swapped
// while backups were being verified using previously opened handles.
func (s *store) checkBinding() error {
	root, err := s.root.Lstat(".")
	if err != nil {
		return err
	}
	dir, err := os.Lstat(s.root.Name())
	if err != nil {
		return err
	}
	meta, err := s.meta.Lstat(".")
	if err != nil {
		return err
	}
	state, err := s.root.Lstat(stateDir)
	if err != nil {
		return err
	}
	held, err := s.lock.Stat()
	if err != nil {
		return err
	}
	current, err := s.meta.Lstat(lockName)
	if err != nil {
		return err
	}
	if !os.SameFile(root, dir) || !os.SameFile(meta, state) || !os.SameFile(held, current) {
		return errors.New("backup directory, registry or lock was replaced")
	}
	return nil
}

func (s *store) openRegular(name string, flags int) (*os.File, error) {
	before, err := s.meta.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid rotation metadata file %q", name)
	}
	f, err := s.meta.OpenFile(name, flags, 0)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err == nil && !unchanged(before, after) {
		err = fmt.Errorf("rotation metadata %q changed while opening", name)
	}
	if err == nil {
		_, _, err = fileID(f, after)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (s *store) load(ctx context.Context) error {
	entries, err := fs.ReadDir(s.meta.FS(), ".")
	if err != nil {
		return err
	}
	names, ids := make(map[string]bool), make(map[uint64]bool)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Name() == lockName {
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".json") {
			return fmt.Errorf("unexpected entry %s/%s; check for interrupted rotation", stateDir, entry.Name())
		}
		f, err := s.openRegular(entry.Name(), os.O_RDONLY)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(f, 4097))
		f.Close()
		if err != nil {
			return err
		}
		var r record
		if len(data) > 4096 || json.Unmarshal(data, &r) != nil ||
			manifestName(data) != entry.Name() ||
			!validName(r.Name) || !seriesLabel.MatchString(r.Series) || r.Registered.IsZero() ||
			names[strings.ToLower(r.Name)] || ids[r.ID] {
			return fmt.Errorf("corrupt or conflicting rotation record %q", entry.Name())
		}
		names[strings.ToLower(r.Name)], ids[r.ID] = true, true
		r.manifest = entry.Name()
		s.records = append(s.records, r)
	}
	slices.SortFunc(s.records, func(a, b record) int {
		return a.Registered.Compare(b.Registered)
	})
	for i := 1; i < len(s.records); i++ {
		if s.records[i-1].Registered.Equal(s.records[i].Registered) {
			return errors.New("ambiguous backup registration order")
		}
	}
	return nil
}

func (s *store) save(r record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	name := manifestName(data)
	f, err := s.meta.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return errors.Join(err, s.meta.Remove(name))
	}
	return nil
}
