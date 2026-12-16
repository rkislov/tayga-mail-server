package mailfiles

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const archive = "mail.tar.gz"

// SnapshotDB writes dir/mail.tar.gz in a fresh private backup directory.
// db must be an isolated restore of the matching dump. Maildir publishes
// immutable files by rename. If a referenced file disappears before open,
// fail the backup instead of substituting a later revision at a new path.
func SnapshotDB(ctx context.Context, root, dir string, db *sql.DB) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	source, err := openDir(root)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := openDir(dir)
	if err != nil {
		return err
	}
	defer target.Close()
	// The caller publishes the staging directory after verification.
	// Exclusive creation also works on mounts without hard-link support.
	out, err := target.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		if !complete {
			out.Close()
			target.Remove(archive)
		}
	}()
	gz, err := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	h := sha256.New()
	buf := make([]byte, 128<<10)
	// Adjacent messages typically share a parent directory.
	var parent *os.Root
	var parentName string
	defer func() {
		if parent != nil {
			parent.Close()
		}
	}()
	err = references(ctx, db, root, func(name string, size int64) error {
		folder, base := path.Dir(name), path.Base(name)
		if folder != parentName {
			if parent != nil {
				parent.Close()
			}
			next, openErr := subdir(source, filepath.FromSlash(folder))
			if openErr != nil {
				parent = nil
				return openErr
			}
			parent, parentName = next, folder
		}
		f, info, err := openRegular(parent, base)
		if err != nil {
			return err
		}
		defer f.Close()
		if info.Size() != size {
			return errors.New("Maildir file size differs from restored database")
		}
		if err := tw.WriteHeader(&tar.Header{Name: "mail/" + name, Typeflag: tar.TypeReg, Mode: 0600, Size: size, ModTime: info.ModTime()}); err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %d\n", name, size)
		n, err := io.CopyBuffer(io.MultiWriter(tw, h), contextReader{ctx, f}, buf)
		if err != nil {
			return err
		}
		// Check the opened inode. Removing or moving a file after open
		// does not invalidate its original, still readable contents.
		after, err := f.Stat()
		if err != nil {
			return err
		}
		if n != size || !unchanged(info, after) {
			return errors.New("Maildir file changed while copying")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("snapshot mail: %w", err)
	}

	// A fixed-size final entry seals the ordered paths, sizes and stored
	// bytes, including an explicit digest for a database with no messages.
	sum := hex.EncodeToString(h.Sum(nil)) + "\n"
	if err := tw.WriteHeader(&tar.Header{Name: "mail.sha256", Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(sum))}); err != nil {
		return err
	}
	if _, err := io.WriteString(tw, sum); err != nil {
		return err
	}
	for _, finish := range []func() error{tw.Close, gz.Close, out.Sync, out.Close, ctx.Err} {
		if err := finish(); err != nil {
			return err
		}
	}
	complete = true
	return nil
}

// VerifyDB checks every SQL reference and every stored byte without
// extracting files or opening the live mailstore. root is the original
// configured path, used only to normalize legacy absolute references.
func VerifyDB(ctx context.Context, root, dir string, db *sql.DB) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := openDir(dir)
	if err != nil {
		return err
	}
	defer target.Close()
	f, before, err := openRegular(target, archive)
	if err != nil {
		return err
	}
	defer f.Close()
	input := bufio.NewReader(contextReader{ctx, f})
	gz, err := gzip.NewReader(input)
	if err != nil {
		return err
	}
	defer gz.Close()
	gz.Multistream(false)
	tr := tar.NewReader(contextReader{ctx, gz})
	h := sha256.New()
	body := bufio.NewReader(nil)
	var unpack gzip.Reader
	err = references(ctx, db, root, func(name string, size int64) error {
		if err := expect(tr, "mail/"+name, size); err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %d\n", name, size)
		body.Reset(io.TeeReader(tr, h))
		// Match mailstore.Open: archived mail can lose its .gz suffix
		// during a flags rename, so check both filename and magic.
		magic, _ := body.Peek(2)
		if strings.HasSuffix(strings.ToLower(name), ".gz") || bytes.Equal(magic, []byte{0x1f, 0x8b}) {
			if err := unpack.Reset(body); err != nil {
				return err
			}
			defer unpack.Close()
			_, err := io.Copy(io.Discard, contextReader{ctx, &unpack})
			return err
		}
		_, err := io.Copy(io.Discard, body)
		return err
	})
	if err != nil {
		return fmt.Errorf("verify mail: %w", err)
	}
	sum := hex.EncodeToString(h.Sum(nil)) + "\n"
	if err := expect(tr, "mail.sha256", int64(len(sum))); err != nil {
		return err
	}
	got, err := io.ReadAll(tr)
	if err != nil {
		return err
	}
	if string(got) != sum {
		return errors.New("mail checksum mismatch")
	}
	// tar.Reader accepts missing end markers. Read through the exact
	// padding and two terminating blocks ourselves, then to gzip EOF so
	// a missing/invalid CRC, another gzip member or trailing data fails.
	padding := 3*512 - len(sum)
	tail, err := io.ReadAll(io.LimitReader(gz, int64(padding+1)))
	if err != nil {
		return err
	}
	if !bytes.Equal(tail, make([]byte, padding)) {
		return errors.New("invalid or incomplete mail tar trailer")
	}
	if _, err := input.ReadByte(); err != io.EOF {
		return errors.New("unexpected data after mail gzip stream")
	}
	after, err := target.Lstat(archive)
	if err != nil {
		return err
	}
	if !unchanged(before, after) || !singleLink(f, after) {
		return errors.New("mail archive changed while verifying")
	}
	return ctx.Err()
}

func expect(tr *tar.Reader, name string, size int64) error {
	h, err := tr.Next()
	if err != nil {
		return err
	}
	if h.Typeflag != tar.TypeReg || h.Name != name || h.Size != size || h.Linkname != "" || h.Mode != 0600 {
		return errors.New("unexpected mail archive member, type, mode or size")
	}
	return nil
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
