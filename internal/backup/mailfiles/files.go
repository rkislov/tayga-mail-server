// Package mailfiles backs up the local Maildir files referenced by an isolated
// restore of the matching SQL dump. It does not cover object stores or shards.
package mailfiles

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

// references streams rows in archive order. Sort absolute legacy paths with
// their relative equivalents so aliases need only one archive member. Retain
// the raw SQL value for validation, including repeated separators and "..".
func references(ctx context.Context, db *sql.DB, root string, visit func(string, int64) error) error {
	if db == nil || root == "" {
		return errors.New("mailstore root and restored database are required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	prefix := abs + string(filepath.Separator)
	rows, err := db.QueryContext(ctx, `
		SELECT file_path, size FROM messages
		CROSS JOIN (SELECT CAST($1 AS TEXT) AS prefix) AS mail_root
		ORDER BY CASE WHEN substr(file_path,1,length(prefix)) = prefix
			THEN substr(file_path,length(prefix)+1) ELSE file_path END, size`, prefix)
	if err != nil {
		return err
	}
	defer rows.Close()
	var prev string
	var prevSize int64
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var raw string
		var size int64
		if err := rows.Scan(&raw, &size); err != nil {
			return err
		}
		name := filepath.ToSlash(strings.TrimPrefix(raw, prefix))
		if !mailPath(name) || size < 0 {
			return errors.New("invalid Maildir reference in restored database")
		}
		if name == prev {
			if size != prevSize {
				return errors.New("conflicting sizes for the same Maildir file")
			}
			continue
		}
		if err := visit(name, size); err != nil {
			return err
		}
		prev, prevSize = name, size
	}
	return rows.Err()
}

// Match mailstore.Store's INBOX, Maildir++ folders and nested EWS folders.
// Other products also use the configured root. Never archive their data,
// Maildir temporary deliveries, or paths outside an account.
func mailPath(name string) bool {
	if !fs.ValidPath(name) || !filepath.IsLocal(name) || strings.Contains(name, "\\") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) < 3 || len(parts) > 3 && !strings.HasPrefix(parts[1], ".") {
		return false
	}
	local, domain, ok := strings.Cut(parts[0], "@")
	if !ok || local == "" || domain == "" || strings.Contains(parts[0], ":") {
		return false
	}
	folder := parts[len(parts)-2]
	return folder == "cur" || folder == "new"
}

// Open one path component at a time, keeping each parent pinned until the
// child is open. os.Root by itself allows following links within its tree.
func subdir(parent *os.Root, path string) (*os.Root, error) {
	current := parent
	for part := range strings.SplitSeq(path, string(filepath.Separator)) {
		child, err := openChild(current, part)
		if current != parent {
			current.Close()
		}
		if err != nil {
			return nil, err
		}
		current = child
	}
	return current, nil
}

func openChild(parent *os.Root, part string) (*os.Root, error) {
	before, err := parent.Lstat(part)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, errors.New("expected directory without symlinks")
	}
	child, err := parent.OpenRoot(part)
	if err != nil {
		return nil, err
	}
	after, err := child.Lstat(".")
	if err != nil || !os.SameFile(before, after) {
		child.Close()
		return nil, errors.New("directory changed while opening")
	}
	return child, nil
}

func openDir(name string) (*os.Root, error) {
	if name == "" {
		return nil, errors.New("empty directory path")
	}
	abs, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	// macOS exposes temporary files via these system aliases.
	if runtime.GOOS == "darwin" && (strings.HasPrefix(abs, "/var/") || strings.HasPrefix(abs, "/tmp/")) {
		abs = "/private" + abs
	}
	volume := filepath.VolumeName(abs) + string(filepath.Separator)
	if abs == volume {
		return nil, errors.New("cannot use filesystem root for mail or backups")
	}
	top, err := os.OpenRoot(volume)
	if err != nil {
		return nil, err
	}
	defer top.Close()
	return subdir(top, strings.TrimPrefix(abs, volume))
}

func openRegular(dir *os.Root, base string) (*os.File, os.FileInfo, error) {
	before, err := dir.Lstat(base)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, errors.New("expected regular file without links")
	}
	f, err := dir.OpenFile(base, readFlags, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && (!unchanged(before, info) || !singleLink(f, info)) {
		err = fmt.Errorf("linked or changed file while opening %q", base)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func unchanged(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
