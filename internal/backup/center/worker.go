package center

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/backup/database"
	"github.com/tayga/tms/internal/backup/mailfiles"
	"github.com/tayga/tms/internal/backup/rotation"
	"github.com/tayga/tms/internal/reliability"
	"github.com/tayga/tms/internal/storage"
)

// Isolate retention from offline backups registered directly under backup_dir.
const series = "tayga-mail-v1"

func (t Target) directory(create bool) (string, error) {
	if t.path == "" || !filepath.IsAbs(t.path) || filepath.Dir(t.path) == t.path {
		return "", ErrUnavailable
	}
	path := t.path
	if runtime.GOOS == "darwin" && (strings.HasPrefix(path, "/var/") || strings.HasPrefix(path, "/tmp/")) {
		path = "/private" + path
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return "", ErrUnavailable
	}
	base, err := os.OpenRoot(path)
	if err != nil {
		return "", err
	}
	defer base.Close()
	if fi, err := base.Lstat("."); err != nil || fi.Mode().Perm()&0022 != 0 {
		return "", ErrUnavailable
	}
	// Never auto-create an absent mount or write to the bare mount point.
	if t.Kind == "mounted" {
		info, err := base.Lstat(".tayga-target-" + t.ID)
		if err != nil || !info.Mode().IsRegular() {
			return "", ErrUnavailable
		}
	}
	const sub = "tayga-center"
	if create {
		if err := base.Mkdir(sub, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	info, err := base.Lstat(sub)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", ErrUnavailable
	}
	return filepath.Join(path, sub), nil
}

func (c *Center) execute(l ledger, t Target, sourceDigest string) {
	base, cancel := context.WithTimeout(c.ctx, 12*time.Hour)
	defer cancel()
	ctx, stop := context.WithCancelCause(base)
	defer stop(nil)
	j := &l.History[0]
	dir, err := t.directory(j.Kind == "create" && c.reason == "")
	if err == nil && c.reason == "" && c.policy.BackupDir != "" && t.Kind != "local" {
		local, _ := c.target("local")
		_, err = local.directory(true)
	}
	if err == nil && c.reason == "" {
		go c.watchSpace(ctx, dir, stop)
	}
	switch {
	case err != nil || c.reason != "":
		j.Error = "storage"
	case !c.space(dir):
		j.Error = "space"
	case j.Kind == "verify":
		if err := c.verify(ctx, dir, j.SourceID, sourceDigest); err != nil {
			j.Error = "verification"
		} else {
			j.Verified = true
		}
	default:
		if l.Digests == nil {
			l.Digests = map[string]string{}
		}
		digest, code := c.create(ctx, dir, j)
		j.Error = code
		if code == "" {
			l.Digests[j.ID] = digest
			j.Verified, j.CanVerify = true, true
		}
	}
	if j.Error != "" && errors.Is(context.Cause(ctx), errSpace) {
		j.Error = "space"
	}
	if !c.finish(l) || j.State != "ok" || j.Kind != "create" || j.Trigger != "schedule" || !l.Schedule.Rotate || ctx.Err() != nil {
		return
	}
	r := Job{ID: storage.NewID(), Target: t.ID, Kind: "rotate", Trigger: "schedule", State: "running", StartedAt: time.Now().UTC(), SourceID: j.ID}
	l.add(r)
	if err := c.save(ctx, l); err != nil {
		c.log.Error("cannot record backup rotation start")
		return
	}
	policy := rotation.Policy{KeepLast: l.Schedule.KeepLast, KeepDays: l.Schedule.KeepDays}
	if current, err := t.directory(false); err != nil || current != dir {
		l.History[0].Error = "storage"
	} else {
		report, err := rotation.RotateAfter(ctx, dir, policy, series, j.ID)
		l.History[0].Removed = report.Removed
		if err != nil {
			l.History[0].Error = "rotation"
		} else {
			l.History[0].Bytes = report.Bytes
		}
		for _, id := range report.Names[:report.Removed] {
			for i, h := range l.History {
				if h.ID == id && h.Target == t.ID {
					l.History[i].CanVerify = false
				}
			}
		}
	}
	c.finish(l)
}

func (c *Center) finish(l ledger) bool {
	j := &l.History[0]
	end := time.Now().UTC()
	j.FinishedAt = &end
	switch {
	case j.Error == "":
		j.State = "ok"
	case c.ctx.Err() != nil:
		j.State, j.Error = "interrupted", "interrupted"
	default:
		j.State = "failed"
	}
	// Runtime shutdown cancels dump/restore work but the store is still open.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), 10*time.Second)
	defer cancel()
	if err := c.save(ctx, l); err != nil {
		c.log.Error("cannot persist backup status", "id", j.ID)
		return false
	}
	c.report(ctx, *j)
	return true
}

// Local scratch must hold both a dump and a restored database. /tmp is
// often a small tmpfs. Never run PostgreSQL on a network mount.
func (c *Center) workDir() string {
	if c.policy.BackupDir != "" {
		return filepath.Join(c.policy.BackupDir, "tayga-center")
	}
	return os.TempDir()
}

var errSpace = errors.New("backup volume reserve reached")

func (c *Center) watchSpace(ctx context.Context, dir string, stop context.CancelCauseFunc) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !c.space(dir) {
				stop(errSpace)
				return
			}
		}
	}
}

func (c *Center) space(dir string) bool {
	return reliability.BackupSpaceOK(dir, c.policy) && (dir == c.workDir() || reliability.BackupSpaceOK(c.workDir(), c.policy))
}

func (c *Center) dbFile() string {
	if c.db.Driver == "postgres" {
		return "main.dump"
	}
	return "main.sqlite"
}

// Only execute restores from a private local file. Pin its digest in the live
// SQL ledger independently of the rotation registry on the backup volume.
func copyDump(ctx context.Context, src, dst string) (string, error) {
	f, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	var w io.Writer = h
	if dst != "" {
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return "", err
		}
		defer out.Close()
		w = io.MultiWriter(out, h)
		if _, err := io.Copy(w, reader{ctx, f}); err != nil {
			return "", err
		}
		if err := out.Sync(); err != nil {
			return "", err
		}
	} else if _, err := io.Copy(w, reader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type reader struct {
	ctx context.Context
	r   io.Reader
}

func (r reader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (c *Center) create(ctx context.Context, dir string, j *Job) (string, string) {
	temp, err := os.MkdirTemp(c.workDir(), ".tayga-snapshot-")
	if err != nil {
		return "", "storage"
	}
	defer os.RemoveAll(temp)
	if err := database.Snapshot(ctx, c.db, c.store.DB(), temp); err != nil {
		return "", "snapshot"
	}
	staging, err := os.MkdirTemp(dir, ".incomplete-")
	if err != nil {
		return "", "storage"
	}
	defer os.RemoveAll(staging)
	digest, err := copyDump(ctx, filepath.Join(temp, c.dbFile()), filepath.Join(staging, c.dbFile()))
	if err != nil {
		return "", "storage"
	}
	published := filepath.Join(dir, j.ID)
	code := "verification"
	err = database.VerifyWith(ctx, c.db.Driver, temp, c.workDir(), func(db *sql.DB) error {
		if !c.space(dir) {
			code = "space"
			return ErrUnavailable
		}
		if err := mailfiles.SnapshotDB(ctx, c.mail, staging, db); err != nil {
			code = "snapshot"
			return err
		}
		if !c.space(dir) {
			code = "space"
			return ErrUnavailable
		}
		if err := os.Rename(staging, published); err != nil {
			code = "storage"
			return err
		}
		// Hash the completed directory before and after the content check.
		// Leave an unregistered copy untouched if registration itself fails.
		return rotation.RegisterVerified(ctx, dir, j.ID, series, func() error {
			got, err := copyDump(ctx, filepath.Join(published, c.dbFile()), "")
			if err != nil || got != digest {
				return ErrInvalid
			}
			if err := mailfiles.VerifyDB(ctx, c.mail, published, db); err != nil {
				return err
			}
			for _, name := range []string{c.dbFile(), "mail.tar.gz"} {
				info, err := os.Stat(filepath.Join(published, name))
				if err != nil {
					return err
				}
				j.Bytes += info.Size()
			}
			return nil
		})
	})
	if err != nil {
		return "", code
	}
	return digest, ""
}

func (c *Center) verify(ctx context.Context, dir, id, digest string) error {
	if _, err := uuid.Parse(id); err != nil || len(id) != 36 || digest == "" {
		return ErrInvalid
	}
	return rotation.VerifyRegistered(ctx, dir, id, series, func() error {
		temp, err := os.MkdirTemp(c.workDir(), ".tayga-verify-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(temp)
		src := filepath.Join(dir, id)
		got, err := copyDump(ctx, filepath.Join(src, c.dbFile()), filepath.Join(temp, c.dbFile()))
		if err != nil || got != digest {
			return ErrInvalid
		}
		return database.VerifyWith(ctx, c.db.Driver, temp, c.workDir(), func(db *sql.DB) error {
			return mailfiles.VerifyDB(ctx, c.mail, src, db)
		})
	})
}
