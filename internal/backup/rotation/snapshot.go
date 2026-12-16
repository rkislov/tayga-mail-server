package rotation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// fingerprint binds a name to its filesystem identity and the SHA-256 of a
// canonical tree stream. It does not depend on mtime or the basename used for
// staging. Even empty directories and zero-length members are accounted for.
type fingerprint struct {
	ID     uint64
	Bytes  int64
	SHA256 string
}

type member struct {
	path string
	info os.FileInfo
}

func inspect(ctx context.Context, root *os.Root, name string, list bool) (fingerprint, []member, error) {
	var result fingerprint
	var members []member
	var device uint64
	digest := sha256.New()
	buf := make([]byte, 128*1024)
	var visit func(string) error
	visit = func(rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(name, rel)
		info, err := root.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported file type or link at %q", path)
		}
		f, err := root.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		opened, err := f.Stat()
		if err != nil {
			return err
		}
		if !unchanged(info, opened) {
			return fmt.Errorf("backup member %q changed while opening", path)
		}
		dev, id, err := fileID(f, opened)
		if err != nil {
			return err
		}
		if rel == "" {
			device, result.ID = dev, id
		} else if dev != device {
			return fmt.Errorf("backup crosses a filesystem boundary at %q", path)
		}
		if list {
			members = append(members, member{path, opened})
		}
		fmt.Fprintf(digest, "%q %d %d\n", filepath.ToSlash(rel), id, info.Mode())
		if info.IsDir() {
			entries, err := f.ReadDir(-1)
			if err != nil {
				return err
			}
			slices.SortFunc(entries, func(a, b os.DirEntry) int {
				return strings.Compare(a.Name(), b.Name())
			})
			for _, child := range entries {
				if unfinished(child.Name()) || strings.EqualFold(child.Name(), stateDir) {
					return fmt.Errorf("unfinished or nested backup at %q", filepath.Join(path, child.Name()))
				}
				if err := visit(filepath.Join(rel, child.Name())); err != nil {
					return err
				}
			}
		} else {
			fmt.Fprintf(digest, "%d\n", info.Size())
			n, err := io.CopyBuffer(digest, contextReader{ctx, f}, buf)
			if err != nil {
				return err
			}
			if n != info.Size() {
				return fmt.Errorf("size changed while hashing %q", path)
			}
			result.Bytes += n
		}
		after, err := root.Lstat(path)
		if err != nil {
			return err
		}
		if !unchanged(info, after) {
			return fmt.Errorf("backup member %q changed while hashing", path)
		}
		return nil
	}
	if err := visit(""); err != nil {
		return fingerprint{}, nil, err
	}
	if result.Bytes <= 0 {
		return fingerprint{}, nil, errors.New("empty backup")
	}
	result.SHA256 = hex.EncodeToString(digest.Sum(nil))
	return result, members, nil
}

func unchanged(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() &&
		a.ModTime().Equal(b.ModTime())
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
