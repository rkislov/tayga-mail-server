package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const archiveAPI = vks + "recordings/"
const archiveRange int64 = 8 << 20
const archiveIdle = time.Minute

var badArchive = errors.New("Не удалось проверить файл записи. Обновите список записей.")

type recordingFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}
type recordingEntry struct {
	Salvaged   bool            `json:"salvaged,omitempty"`
	ID         string          `json:"id"`
	GroupID    string          `json:"group_id"`
	Part       int             `json:"part"`
	Automatic  bool            `json:"automatic"`
	Replica    string          `json:"replica"`
	Started    time.Time       `json:"started"`
	DurationMS int64           `json:"duration_ms"`
	Files      []recordingFile `json:"files"`
}
type recordingIndex struct {
	Recordings []recordingEntry `json:"recordings"`
	Partial    bool             `json:"partial"`
}

func archiveUUID(id string) bool {
	v, err := uuid.Parse(id)
	return err == nil && v != uuid.Nil && id == v.String()
}
func (f recordingFile) valid() bool {
	if f.Size <= 0 {
		return false
	}
	switch f.Name {
	case "conference.mp4", "screen.mp4", "mix.wav", "mix.m4a", "transcript.txt", "minutes.txt":
		return true
	}
	mic, ok := strings.CutPrefix(f.Name, "mic-")
	ext := filepath.Ext(mic)
	return ok && (ext == ".wav" || ext == ".m4a") && archiveUUID(strings.TrimSuffix(mic, ext))
}
func (c *client) recordingList(ctx context.Context, room string) (recordingIndex, error) {
	var index recordingIndex
	if !roomID.MatchString(room) {
		return index, badArchive
	}
	// Never put this per-organizer list in the offline cache.
	raw, err := c.authorizedContext(ctx, http.MethodGet, archiveAPI+room, nil)
	if err != nil {
		return index, err
	}
	if err = json.Unmarshal(raw, &index); err != nil {
		return recordingIndex{}, badArchive
	}
	seen := map[string]bool{}
	latest := map[string]time.Time{}
	valid := index.Recordings[:0]
	for _, entry := range index.Recordings {
		if !archiveUUID(entry.ID) || !archiveUUID(entry.GroupID) || entry.Part < 1 || entry.Part > 1024 || entry.Started.IsZero() || entry.DurationMS < 1 || len(entry.Files) > 505 || seen[entry.ID] {
			index.Partial = true
			continue
		}
		files := entry.Files[:0]
		names := map[string]bool{}
		for _, f := range entry.Files {
			if !f.valid() || names[f.Name] {
				index.Partial = true
				continue
			}
			names[f.Name] = true
			files = append(files, f)
		}
		if len(files) == 0 {
			index.Partial = true
			continue
		}
		entry.Files = files
		seen[entry.ID] = true
		if entry.Started.After(latest[entry.GroupID]) {
			latest[entry.GroupID] = entry.Started
		}
		valid = append(valid, entry)
	}
	index.Recordings = valid
	// Keep every group's parts in playback order, newest groups first.
	slices.SortFunc(valid, func(a, b recordingEntry) int {
		if a.GroupID == b.GroupID {
			return a.Part - b.Part
		}
		if x := latest[b.GroupID].Compare(latest[a.GroupID]); x != 0 {
			return x
		}
		return strings.Compare(a.GroupID, b.GroupID)
	})
	return index, nil
}

type recordingTransfer struct {
	offset, total int64
	etag          string
	report        func(int64)
	buffer        []byte
}

// A busy transfer can run for hours. Limit *idle* time instead of using the
// small JSON client's deadline. Never forward the bearer token on redirects.
func (t *recordingTransfer) readRange(parent context.Context, h *http.Client, endpoint, token string, dst io.Writer) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	idle := time.AfterFunc(archiveIdle, func() { cancel(context.DeadlineExceeded) })
	defer idle.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return badArchive
	}
	count := min(archiveRange, t.total-t.offset)
	last := t.offset + count - 1
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "TaygaDesktop/"+appVersion)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", t.offset, last))
	if t.etag != "" {
		req.Header.Set("If-Range", t.etag)
	}
	res, err := h.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusPartialContent:
		if res.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", t.offset, last, t.total) {
			return badArchive
		}
	case http.StatusOK:
		// A proxy can ignore Range. Only accept the entire object at offset zero.
		if t.offset != 0 || res.Header.Get("Content-Range") != "" {
			return badArchive
		}
		count = t.total
	default:
		return statusError(res.StatusCode)
	}
	if res.ContentLength >= 0 && res.ContentLength != count || res.Header.Get("Content-Encoding") != "" && res.Header.Get("Content-Encoding") != "identity" {
		return badArchive
	}
	tag := res.Header.Get("ETag")
	if t.etag != "" && tag != t.etag {
		return badArchive
	}
	if t.offset == 0 && strings.HasPrefix(tag, "\"") {
		t.etag = tag
	}
	for {
		n, readErr := res.Body.Read(t.buffer)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if n > 0 {
			idle.Reset(archiveIdle)
			if int64(n) > count {
				return badArchive
			}
			written, err := dst.Write(t.buffer[:n])
			if err != nil {
				return err
			}
			if written != n {
				return io.ErrShortWrite
			}
			count -= int64(n)
			t.offset += int64(n)
			if t.report != nil {
				t.report(t.offset)
			}
		}
		if readErr == io.EOF {
			if count != 0 {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func (c *client) transferRecording(ctx context.Context, path string, total int64, dst io.Writer, report func(int64)) error {
	h := &http.Client{Transport: c.http.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t := recordingTransfer{total: total, report: report, buffer: make([]byte, 128<<10)}
	refreshed, retries := false, 0
	for t.offset < total {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.auth.Lock()
		token := c.Tokens.Access
		c.auth.Unlock()
		if token == "" {
			return statusError(401)
		}
		err := t.readRange(ctx, h, c.Origin+path, token, dst)
		if err == nil {
			refreshed = false
			continue
		}
		if err == statusError(401) && !refreshed {
			if _, err = c.refresh(ctx, token); err != nil {
				return err
			}
			refreshed = true
			continue
		}
		// Bytes already written belong to this immutable recording ID. Resume
		// exactly there, and validate Content-Range before appending anything.
		if t.offset < total && retries < 2 && (disconnected(err) || errors.Is(err, context.DeadlineExceeded) || err == statusError(502) || err == statusError(503) || err == statusError(504)) {
			retries++
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(retries) * 250 * time.Millisecond):
			}
			continue
		}
		var code statusError
		var disk *os.PathError
		if errors.As(err, &code) || errors.As(err, &disk) || errors.Is(err, badArchive) {
			return err
		}
		return connectionFailure(err, false)
	}
	return nil
}

type archiveReader struct {
	ctx context.Context
	r   io.Reader
}

func (r archiveReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

// Export to a newly-created file only. Hard-link publication is atomic and
// cannot replace an existing name (including a symlink). On filesystems with
// no hard links use exclusive creation with the same no-overwrite guarantee.
func publishRecording(ctx context.Context, dir *os.Root, tmp, base string) (string, error) {
	for i := 1; i <= 1000; i++ {
		name := base
		if i > 1 {
			ext := filepath.Ext(base)
			name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(base, ext), i, ext)
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := dir.Link(tmp, name); err == nil {
			return name, nil
		} else if errors.Is(err, os.ErrExist) {
			continue
		}
		dst, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		src, err := dir.Open(tmp)
		if err == nil {
			_, err = io.Copy(dst, archiveReader{ctx, src})
			if err == nil {
				err = ctx.Err()
			}
			_ = src.Close()
		}
		if e := dst.Close(); err == nil {
			err = e
		}
		if err != nil {
			_ = dir.Remove(name)
			return "", err
		}
		return name, nil
	}
	return "", errors.New("Слишком много одноимённых копий. Выберите другую папку.")
}

func (c *client) saveRecording(parent context.Context, room string, entry recordingEntry, file recordingFile, folder string, report func(int64)) (string, error) {
	if !roomID.MatchString(room) || !archiveUUID(entry.ID) || !file.valid() || !slices.Contains(entry.Files, file) || !filepath.IsAbs(folder) {
		return "", badArchive
	}
	if c.offline {
		return "", noCache
	}
	if err := c.ctx.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	defer cancel()
	dir, err := os.OpenRoot(folder)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	tmp := ".tayga-" + uuid.NewString() + ".part"
	f, err := dir.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer dir.Remove(tmp)
	path := archiveAPI + room + "/" + entry.ID + "/" + file.Name
	name := fmt.Sprintf("Tayga-%s-%s-%02d-%s", entry.Started.Local().Format("20060102-150405"), entry.ID[:8], entry.Part, file.Name)
	err = c.transferRecording(ctx, path, file.Size, f, report)
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil {
		err = scanReader(ctx, name, io.LimitReader(f, file.Size), 15*time.Minute)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", err
	}
	return publishRecording(ctx, dir, tmp, name)
}
