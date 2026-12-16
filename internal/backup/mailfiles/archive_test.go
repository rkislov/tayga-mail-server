package mailfiles

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/mailstore"
	_ "modernc.org/sqlite"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func database(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	check(t, err)
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	_, err = db.Exec("CREATE TABLE messages(file_path TEXT, size INTEGER)")
	check(t, err)
	return db
}

func add(t *testing.T, db *sql.DB, name string, size int64) {
	t.Helper()
	_, err := db.Exec("INSERT INTO messages VALUES (?, ?)", name, size)
	check(t, err)
}

func write(t *testing.T, root, rel string, data []byte) string {
	t.Helper()
	name := filepath.Join(root, rel)
	check(t, os.MkdirAll(filepath.Dir(name), 0700))
	check(t, os.WriteFile(name, data, 0600))
	return name
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	check(t, err)
	return data
}

func inflate(t *testing.T, data []byte) []byte {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(data))
	check(t, err)
	b, err := io.ReadAll(z)
	check(t, err)
	check(t, z.Close())
	return b
}

func compress(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, err := z.Write(data)
	check(t, err)
	check(t, z.Close())
	return b.Bytes()
}

func TestSnapshotMatchesDumpWithoutLiveMail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Tayga's Maildir flag suffix contains a colon")
	}
	db, root, dir := database(t), t.TempDir(), t.TempDir()
	store := mailstore.New(root)
	want := make(map[string][]byte)
	for _, folder := range []string{"INBOX", "Archive", "Папка/" + strings.Repeat("Я", 55)} {
		email := "example@example.test"
		body := []byte("Subject: " + folder + "\r\n\r\n" + strings.Repeat("body ", 50000))
		name, size, err := store.Deliver(email, folder, body)
		check(t, err)
		add(t, db, name, size)
		add(t, db, store.Abs(name), size) // legacy absolute alias
		want["mail/"+name] = read(t, store.Abs(name))
	}
	write(t, root, "example@example.test/new/later", []byte("after dump"))
	write(t, root, "example@example.test/tmp/incomplete", []byte("unpublished"))
	write(t, root, "notes/unrelated", []byte("unrelated"))
	write(t, root, "secrets.key", []byte("synthetic secret"))

	check(t, SnapshotDB(t.Context(), root, dir, db))
	name := filepath.Join(dir, archive)
	info, err := os.Stat(name)
	check(t, err)
	if info.Mode().Perm()&0077 != 0 {
		t.Fatal("archive is accessible by other users")
	}
	check(t, os.Rename(root, filepath.Join(t.TempDir(), "moved")))
	check(t, VerifyDB(t.Context(), root, dir, db))

	tr := tar.NewReader(bytes.NewReader(inflate(t, read(t, name))))
	for {
		hdr, err := tr.Next()
		check(t, err)
		if hdr.Name == "mail.sha256" {
			break
		}
		got, err := io.ReadAll(tr)
		check(t, err)
		if expected, ok := want[hdr.Name]; !ok || !bytes.Equal(expected, got) {
			t.Fatalf("unexpected or changed archive member %q", hdr.Name)
		}
		delete(want, hdr.Name)
	}
	if len(want) != 0 {
		t.Errorf("missing %d messages", len(want))
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Errorf("unexpected extra member: %v", err)
	}
	add(t, db, "example@example.test/new/later", 10)
	if err := VerifyDB(t.Context(), root, dir, db); err == nil {
		t.Fatal("verified against a different database")
	}
}

func TestEmptyAndNoOverwrite(t *testing.T) {
	db, root, dir := database(t), t.TempDir(), t.TempDir()
	check(t, SnapshotDB(t.Context(), root, dir, db))
	check(t, VerifyDB(t.Context(), root, dir, db))
	file := filepath.Join(dir, archive)
	original := read(t, file)
	add(t, db, "a@b/new/message", 3)
	write(t, root, "a@b/new/message", []byte("abc"))
	if err := SnapshotDB(t.Context(), root, dir, db); err == nil || !bytes.Equal(read(t, file), original) {
		t.Fatal("overwrote a previous archive")
	}
	if err := VerifyDB(t.Context(), root, dir, db); err == nil {
		t.Fatal("accepted empty archive with nonempty message database")
	}
}

func TestInvalidReferencesFailWithoutPublication(t *testing.T) {
	for _, test := range []string{"missing", "size", "alias", "null", "symlink", "folder link", "hard link", "directory", "root link"} {
		t.Run(test, func(t *testing.T) {
			db, root, dir := database(t), t.TempDir(), t.TempDir()
			const name = "a@b/new/mail"
			add(t, db, name, 5)
			file := filepath.Join(root, name)
			check(t, os.MkdirAll(filepath.Dir(file), 0700))
			other := write(t, root, "other/mail", []byte("other"))
			switch test {
			case "missing":
				// SQL still references a file removed after the dump.
			case "size":
				write(t, root, name, []byte("shorter than expected"))
			case "alias":
				write(t, root, name, []byte("hello"))
				add(t, db, file, 4)
			case "null":
				write(t, root, name, []byte("hello"))
				_, err := db.Exec("INSERT INTO messages VALUES (NULL, 5)")
				check(t, err)
			case "symlink":
				check(t, os.Symlink("../../other/mail", file))
			case "folder link":
				check(t, os.Remove(filepath.Dir(file)))
				check(t, os.Symlink("../other", filepath.Dir(file)))
			case "root link":
				write(t, root, name, []byte("hello"))
				link := filepath.Join(t.TempDir(), "alias")
				check(t, os.Symlink(root, link))
				root = link
			case "hard link":
				check(t, os.Link(other, file))
			case "directory":
				check(t, os.Mkdir(file, 0700))
			}
			if err := SnapshotDB(t.Context(), root, dir, db); err == nil {
				t.Fatal("accepted invalid file reference")
			}
			entries, err := os.ReadDir(dir)
			check(t, err)
			if len(entries) != 0 {
				t.Fatal("left incomplete archive")
			}
		})
	}
}

func TestMailPathScope(t *testing.T) {
	for _, name := range []string{"", ".", "/a@b/new/file", "a@b/new/..", "a@b/../new/file", "a@b//new/file",
		"a@b/new/./file", "a@b/new/..\\other", "a@b/new/bad\x00name", "a@b/tmp/file", "a@b/subdir/new/file",
		"a@b/.Sent/tmp/file", "a@b/new/file/child", "notes/new/foo", "secrets.key", "s3://bucket/new/file"} {
		if mailPath(name) {
			t.Errorf("unsafe path %q", name)
		}
	}
	root, dir, db := t.TempDir(), t.TempDir(), database(t)
	outside := write(t, t.TempDir(), "a@b/new/mail", []byte("secret"))
	add(t, db, outside, 6)
	if err := SnapshotDB(t.Context(), root, dir, db); err == nil {
		t.Fatal("accepted absolute reference outside mailstore root")
	}
}

func TestVerifyRequiresCompleteUnmodifiedArchive(t *testing.T) {
	root, dir, db := t.TempDir(), t.TempDir(), database(t)
	body := []byte("synthetic body")
	const name = "a@b/new/mail"
	write(t, root, name, body)
	add(t, db, name, int64(len(body)))
	check(t, SnapshotDB(t.Context(), root, dir, db))
	file := filepath.Join(dir, archive)
	zipped := read(t, file)
	plain := inflate(t, zipped)
	badCRC := bytes.Clone(zipped)
	badCRC[len(badCRC)-8] ^= 1
	changed := bytes.Replace(plain, body, []byte("synthetic BODY"), 1)
	for test, data := range map[string][]byte{
		"gzip CRC":          badCRC,
		"truncated gzip":    zipped[:len(zipped)-1],
		"concatenated gzip": append(bytes.Clone(zipped), compress(t, nil)...),
		"trailing bytes":    append(bytes.Clone(zipped), 0),
		"tar payload":       compress(t, changed),
		"missing tar block": compress(t, plain[:len(plain)-512]),
		"truncated message": compress(t, plain[:515]),
		"extra member":      compress(t, append(bytes.Clone(plain[:len(plain)-1024]), plain...)),
		"missing checksum":  compress(t, append(bytes.Clone(plain[:1024]), make([]byte, 1024)...)),
	} {
		t.Run(test, func(t *testing.T) {
			write(t, dir, archive, data)
			if err := VerifyDB(t.Context(), root, dir, db); err == nil {
				t.Fatal("verified damaged archive")
			}
		})
	}
}

func TestVerifyChecksNestedGzip(t *testing.T) {
	root, dir, db := t.TempDir(), t.TempDir(), database(t)
	data := compress(t, []byte("synthetic message"))
	data = data[:len(data)-1]
	// mailstore detects gzip by magic even without the suffix.
	write(t, root, "a@b/cur/message", data)
	add(t, db, "a@b/cur/message", int64(len(data)))
	check(t, SnapshotDB(t.Context(), root, dir, db))
	if err := VerifyDB(t.Context(), root, dir, db); err == nil {
		t.Fatal("accepted truncated compressed message")
	}
}

func TestVerifyRejectsUnsafeMembersAndArchiveLink(t *testing.T) {
	root, dir, db := t.TempDir(), t.TempDir(), database(t)
	const name = "a@b/new/message"
	write(t, root, name, nil)
	add(t, db, name, 0)
	check(t, SnapshotDB(t.Context(), root, dir, db))
	file := filepath.Join(dir, archive)
	original := read(t, file)
	plain := inflate(t, original)
	for _, header := range []*tar.Header{
		{Name: "../escape", Typeflag: tar.TypeReg},
		{Name: "mail/" + name, Typeflag: tar.TypeSymlink, Linkname: "other"},
		{Name: "mail/" + name, Typeflag: tar.TypeLink, Linkname: "other"},
		{Name: "mail/" + name, Typeflag: tar.TypeDir},
	} {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		header.Mode = 0600
		check(t, tw.WriteHeader(header))
		check(t, tw.Close())
		// Keep the original payload, checksum and archive terminator.
		changed := append(bytes.Clone(b.Bytes()[:512]), plain[512:]...)
		write(t, dir, archive, compress(t, changed))
		if err := VerifyDB(t.Context(), root, dir, db); err == nil {
			t.Errorf("accepted unsafe member %+v", header)
		}
	}
	check(t, os.Remove(file))
	write(t, dir, "other", original)
	if err := os.Symlink("other", file); err != nil {
		t.Skip("symlinks unavailable")
	}
	if err := VerifyDB(t.Context(), root, dir, db); err == nil {
		t.Error("verified archive through a symlink")
	}
}

func TestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	db, root, dir := database(t), t.TempDir(), t.TempDir()
	if !errors.Is(SnapshotDB(ctx, root, dir, db), context.Canceled) || !errors.Is(VerifyDB(ctx, root, dir, db), context.Canceled) {
		t.Error("did not respect canceled context")
	}
}
