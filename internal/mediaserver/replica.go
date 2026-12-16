// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

const (
	replicaPrefix   = "/internal/archive-replica/v1/"
	siteHeader      = "X-Tayga-Archive-Site"
	targetHeader    = "X-Tayga-Archive-Target"
	digestHeader    = meetingmedia.ArchiveDigestHeader
	replicaMarker   = ".tayga-received.json"
	replicaAck      = ".tayga-sent.json"
	completeMarker  = ".tayga-recording-complete"
	maxReplicaIndex = 128 << 10
	maxReplicaSize  = 512 << 30 // bounded even for 500 two-hour PCM tracks and two MP4s
)

var siteID = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,62}$")

type replicaLink struct {
	local, remote, url string
	receiving          chan struct{}
}

func newReplicaLink(o Options) (*replicaLink, error) {
	if o.RecordSite == "" && o.RecordReplicaSite == "" && o.RecordReplicaURL == "" {
		return nil, nil
	}
	if o.RecordDir == "" || !siteID.MatchString(o.RecordSite) || !siteID.MatchString(o.RecordReplicaSite) ||
		o.RecordReplicaSite == o.RecordSite || !meetingmedia.ValidOrigin(o.RecordReplicaURL) {
		return nil, errors.New("archive replication requires a record directory, distinct site IDs and an HTTPS replica origin")
	}
	return &replicaLink{local: o.RecordSite, remote: o.RecordReplicaSite, url: o.RecordReplicaURL, receiving: make(chan struct{}, 2)}, nil
}

type replicaFile struct {
	Name   string
	Size   int64
	SHA256 string
}
type replicaIndex struct {
	Manifest  archiveManifest
	Completed time.Time
	Files     []replicaFile
}
type replicaReceipt struct {
	Site, Digest string
	Checked      time.Time
}

func replicaDigest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func (index replicaIndex) valid(id string, now time.Time) bool {
	m := index.Manifest
	if m.ID != id || !validID(m.Room) || m.State != "ready" || !meetingmedia.ValidArchiveScope(m.Scope) ||
		index.Completed.IsZero() || index.Completed.After(now.Add(5*time.Minute)) || index.Completed.Before(m.Started) ||
		len(index.Files) > meetingmedia.MaxArchiveFiles {
		return false
	}
	p := meetingmedia.ArchivePart{ID: id, GroupID: m.GroupID, Part: m.Part, Started: m.Started, DurationMS: m.DurationMS}
	var total int64
	var mix bool
	mics, docs := 0, 0
	for _, f := range index.Files {
		if !m.allowsFile(f.Name) || f.Size < 1 || f.Size > maxReplicaSize-total || !meetingmedia.ValidArchiveScope(f.SHA256) {
			return false
		}
		total += f.Size
		if f.Name == "transcript.txt" || f.Name == "minutes.txt" {
			docs++
		}
		if strings.HasPrefix(f.Name, "mic-") {
			mics++
		}
		if f.Name == "mix.wav" || f.Name == "mix.m4a" {
			mix = true
		}
		p.Files = append(p.Files, meetingmedia.ArchiveFile{Name: f.Name, Size: f.Size})
	}
	return mix && mics == m.Microphones && (!m.Transcribed || docs == 2) && p.Valid()
}

func readReceipt(d *os.Root, name, site string) (replicaReceipt, bool) {
	var r replicaReceipt
	ok := json.Unmarshal(readMetadata(d, name, 512), &r) == nil && (site == "" || r.Site == site) && !r.Checked.IsZero() && meetingmedia.ValidArchiveScope(r.Digest)
	return r, ok
}
func (n *Node) replicaStatus(root *os.Root, id string) string {
	if n.replica == nil {
		return ""
	}
	d := archiveFolder(root, id)
	if d == nil {
		return "pending"
	}
	defer d.Close()
	if receipt, ok := readReceipt(d, replicaMarker, n.replica.remote); ok && checkedReplica(d, id, receipt, n.recorder.retention) != nil {
		return "verified"
	}
	if r, ok := readReceipt(d, replicaAck, n.replica.remote); ok && time.Since(r.Checked) < 2*time.Hour {
		return "verified"
	}
	return "pending"
}

// Completed directories are the durable outbox. Wake immediately after a
// commit, retry at startup and after outages. One sender per node, never
// hold a room lock or a recording slot for the duration of a transfer.
func (n *Node) replicateArchives() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		n.sendPending()
		select {
		case <-n.ctx.Done():
			return
		case <-n.recorder.wakeReplica:
		case <-t.C:
		}
	}
}

func (n *Node) sendPending() {
	root, err := os.OpenRoot(n.recorder.dir)
	if err != nil {
		return
	}
	defer root.Close()
	entries, err := os.ReadDir(n.recorder.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if n.ctx.Err() != nil {
			return
		}
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), ".replica-incoming-") {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
				// The transfer window is much shorter than one day. Only remove
				// private staging directories bearing our explicit ownership marker.
				if d, err := root.OpenRoot(e.Name()); err == nil {
					own := string(readMetadata(d, ".staging", 128)) == e.Name()
					d.Close()
					if own {
						_ = root.RemoveAll(e.Name())
					}
				}
			}
			continue
		}
		if !validID(e.Name()) {
			continue
		}
		if err := n.sendPart(root, e.Name()); err != nil && n.ctx.Err() == nil {
			log.Printf("recording replica pending (%s -> %s): %v", n.replica.local, n.replica.remote, err)
			if errors.Is(err, errPeerOffline) {
				return
			}
		}
	}
}

var errPeerOffline = errors.New("archive peer unavailable or site mismatch")

func (n *Node) sendPart(root *os.Root, id string) error {
	d := archiveFolder(root, id)
	if d == nil {
		return nil
	}
	defer d.Close()
	// Never echo a received archive, even if a site is later renamed.
	if _, e := d.Lstat(replicaMarker); !os.IsNotExist(e) {
		return nil
	}
	if string(readMetadata(d, completeMarker, 36)) != id {
		return nil
	}
	var m archiveManifest
	if json.Unmarshal(readMetadata(d, "manifest.json", 4096), &m) != nil || m.State != "ready" || m.ID != id || !meetingmedia.ValidArchiveScope(m.Scope) {
		return nil
	}
	marker, err := d.Lstat(completeMarker)
	if err != nil {
		return err
	}
	if ttl := n.recorder.retention; ttl > 0 && time.Since(marker.ModTime()) >= ttl {
		return nil
	}
	prev, acked := readReceipt(d, replicaAck, n.replica.remote)
	if acked && time.Since(prev.Checked) < time.Hour {
		return nil
	}
	ctx, cancel := context.WithTimeout(n.ctx, 4*time.Hour)
	defer cancel()
	// Confirm the configured destination before sharing any archive data.
	status, digest, err := n.replicaRequest(ctx, http.MethodHead, id, nil)
	if err != nil {
		return err
	}
	if acked && (status == http.StatusConflict || status == http.StatusOK && digest != prev.Digest) {
		_ = d.Remove(replicaAck)
	}
	if status != http.StatusNotFound && status != http.StatusOK {
		return fmt.Errorf("archive peer probe returned %d", status)
	}
	if status == http.StatusNotFound || !acked {
		if acked {
			_ = d.Remove(replicaAck)
		}
		p, ok := listArchivePart(root, m.Room, m.Scope, id)
		if !ok {
			return errors.New("incomplete source archive")
		}
		index := replicaIndex{Manifest: m, Completed: marker.ModTime().UTC()}
		for _, file := range p.Files {
			f, info := regularFile(d, file.Name)
			if f == nil {
				return os.ErrInvalid
			}
			h := sha256.New()
			_, err = io.CopyN(h, contextReader{ctx, f}, info.Size())
			f.Close()
			if err != nil {
				return err
			}
			index.Files = append(index.Files, replicaFile{file.Name, info.Size(), hex.EncodeToString(h.Sum(nil))})
		}
		if !index.valid(id, time.Now()) {
			return errors.New("invalid source archive or file count")
		}
		data, err := json.Marshal(index)
		if err != nil || len(data) > maxReplicaIndex {
			return os.ErrInvalid
		}
		prev.Digest = replicaDigest(data)
		if status == http.StatusNotFound {
			pr, pw := io.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				pw.CloseWithError(writeReplica(pw, d, index, data))
			}()
			status, digest, err = n.replicaRequest(ctx, http.MethodPut, id, pr)
			_ = pr.Close()
			<-done
			if err != nil {
				return err
			}
			if status != http.StatusCreated && status != http.StatusOK {
				return fmt.Errorf("archive peer rejected transfer (%d)", status)
			}
		}
	}
	if digest != prev.Digest {
		return errors.New("archive peer checksum conflict")
	}
	receipt, _ := json.Marshal(replicaReceipt{n.replica.remote, digest, time.Now().UTC()})
	return storeMetadata(filepath.Join(n.recorder.dir, id), replicaAck, receipt)
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func (n *Node) replicaRequest(ctx context.Context, method, id string, body io.Reader) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, n.replica.url+replicaPrefix+id, body)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Set(siteHeader, n.replica.local)
	req.Header.Set(targetHeader, n.replica.remote)
	req.Header.Set("X-Tayga-Archive-Retention", n.recorder.retention.String())
	resp, err := n.http.Do(req)
	if err != nil {
		return 0, "", errPeerOffline
	}
	defer resp.Body.Close()
	if resp.Header.Get(siteHeader) != n.replica.remote {
		return 0, "", errPeerOffline
	}
	return resp.StatusCode, resp.Header.Get(digestHeader), nil
}

// A bounded length-prefixed JSON index followed by exactly the listed
// payloads. At most one media file is open per sender, even for 500 mics.
func writeReplica(w io.Writer, d *os.Root, index replicaIndex, data []byte) error {
	if err := binary.Write(w, binary.BigEndian, uint32(len(data))); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	for _, entry := range index.Files {
		f, info := regularFile(d, entry.Name)
		if f == nil {
			return os.ErrInvalid
		}
		if info.Size() != entry.Size {
			f.Close()
			return os.ErrInvalid
		}
		_, err := io.CopyN(w, f, entry.Size)
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// The regular SFU authentication check has already succeeded. Replication
// is opt-in on both nodes, with explicit reciprocal site IDs and HTTPS.
func (n *Node) serveReplica(w http.ResponseWriter, r *http.Request, id string) {
	peer := n.replica
	if peer == nil || r.TLS == nil || !validID(id) || r.URL.EscapedPath() != r.URL.Path ||
		r.Header.Get(siteHeader) != peer.remote || r.Header.Get(targetHeader) != peer.local {
		http.NotFound(w, r)
		return
	}
	w.Header().Set(siteHeader, peer.local)
	if r.Header.Get("X-Tayga-Archive-Retention") != n.recorder.retention.String() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if r.Method != http.MethodHead && r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	root, err := os.OpenRoot(n.recorder.dir)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer root.Close()
	if _, err = root.Lstat(id); !os.IsNotExist(err) {
		if d := archiveFolder(root, id); d != nil {
			defer d.Close()
			if receipt, ok := readReceipt(d, replicaMarker, peer.remote); ok && string(readMetadata(d, completeMarker, 36)) == id &&
				checkedReplica(d, id, receipt, n.recorder.retention) != nil {
				w.Header().Set(digestHeader, receipt.Digest)
				w.WriteHeader(http.StatusOK)
				return
			}
		}
		// An existing original, pending capture or conflicting copy is immutable.
		w.WriteHeader(http.StatusConflict)
		return
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	select {
	case peer.receiving <- struct{}{}:
		defer func() { <-peer.receiving }()
	default:
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(4 * time.Hour))
	digest, err := n.receivePart(r.Context(), http.MaxBytesReader(w, r.Body, maxReplicaSize+maxReplicaIndex+4), id)
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set(digestHeader, digest)
	w.WriteHeader(http.StatusCreated)
}

// A repeat probe checks the committed index and file lengths without
// rereading hundreds of gigabytes of already verified media every hour.
func checkedReplica(d *os.Root, id string, receipt replicaReceipt, retention time.Duration) map[string]int64 {
	data := readMetadata(d, ".tayga-index.json", maxReplicaIndex)
	var index replicaIndex
	if replicaDigest(data) != receipt.Digest || json.Unmarshal(data, &index) != nil || !index.valid(id, time.Now()) {
		return nil
	}
	if retention > 0 && time.Since(index.Completed) >= retention {
		return nil
	}
	manifest, _ := json.Marshal(index.Manifest)
	if string(readMetadata(d, "manifest.json", 4096)) != string(manifest) {
		return nil
	}
	files := make(map[string]int64, len(index.Files))
	for _, f := range index.Files {
		files[f.Name] = f.Size
		info, err := d.Lstat(f.Name)
		if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size || info.ModTime().After(receipt.Checked) {
			return nil
		}
	}
	return files
}

func (n *Node) receivePart(ctx context.Context, r io.Reader, id string) (string, error) {
	var size uint32
	if err := binary.Read(r, binary.BigEndian, &size); err != nil || size == 0 || size > maxReplicaIndex {
		return "", os.ErrInvalid
	}
	data := make([]byte, size)
	var index replicaIndex
	if _, err := io.ReadFull(r, data); err != nil || json.Unmarshal(data, &index) != nil || !index.valid(id, time.Now()) {
		return "", os.ErrInvalid
	}
	if ttl := n.recorder.retention; ttl > 0 && time.Since(index.Completed) >= ttl {
		return "", os.ErrInvalid
	}
	dir, err := os.MkdirTemp(n.recorder.dir, ".replica-incoming-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err = storeMetadata(dir, ".staging", []byte(filepath.Base(dir))); err != nil {
		return "", err
	}
	for _, entry := range index.Files {
		if err = receiveReplicaFile(ctx, dir, r, entry); err != nil {
			return "", err
		}
	}
	if _, err = io.ReadFull(r, make([]byte, 1)); err != io.EOF {
		return "", os.ErrInvalid
	}
	digest := replicaDigest(data)
	receipt, _ := json.Marshal(replicaReceipt{n.replica.remote, digest, time.Now().UTC()})
	manifest, err := json.Marshal(index.Manifest)
	if err != nil || len(manifest) > 4096 {
		return "", os.ErrInvalid
	}
	for name, contents := range map[string][]byte{
		"manifest.json": manifest, ".tayga-index.json": data, replicaMarker: receipt, completeMarker: []byte(id),
	} {
		if err = storeMetadata(dir, name, contents); err != nil {
			return "", err
		}
	}
	// Preserve the original retention clock. Copying must not prolong it.
	if err = os.Chtimes(filepath.Join(dir, completeMarker), index.Completed, index.Completed); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = n.ctx.Err(); err != nil {
		return "", err
	}
	if ttl := n.recorder.retention; ttl > 0 && time.Since(index.Completed) >= ttl {
		return "", os.ErrInvalid
	}
	if err = os.Remove(filepath.Join(dir, ".staging")); err != nil {
		return "", err
	}
	if err = syncDirectory(dir); err != nil {
		return "", err
	}
	dest := filepath.Join(n.recorder.dir, id)
	if _, err = os.Lstat(dest); !os.IsNotExist(err) {
		return "", os.ErrExist
	}
	if err = os.Rename(dir, dest); err != nil {
		return "", err
	}
	if err = syncDirectory(n.recorder.dir); err != nil {
		return "", err
	}
	n.wakeLive()
	return digest, nil
}

func syncDirectory(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func receiveReplicaFile(ctx context.Context, dir string, r io.Reader, e replicaFile) error {
	f, err := os.OpenFile(filepath.Join(dir, e.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err = io.CopyN(io.MultiWriter(f, h), contextReader{ctx, r}, e.Size); err == nil {
		if hex.EncodeToString(h.Sum(nil)) != e.SHA256 {
			err = os.ErrInvalid
		} else {
			err = f.Sync()
		}
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
