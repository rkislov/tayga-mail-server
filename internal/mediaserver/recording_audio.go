// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

func (w *archiveWriter) audioTracks() []string {
	tracks := make([]string, 1, len(w.microphones)+1)
	tracks[0] = "mix"
	for sid := range w.microphones {
		tracks = append(tracks, "mic-"+sid)
	}
	slices.Sort(tracks[1:])
	return tracks
}

// One encoder per archive at a time, independent of the number of speakers.
// Keep the original WAV set intact until *every* M4A has been decoded and
// the manifest and completion marker have been committed.
func (w *archiveWriter) compressTracks() error {
	dir, err := os.OpenRoot(w.job.path)
	if err != nil {
		return err
	}
	defer dir.Close()
	ctx, cancel := context.WithTimeout(context.Background(), max(2*time.Minute, 2*w.duration))
	defer cancel()
	tracks := w.audioTracks()
	for i, name := range tracks {
		if err = w.compressTrack(ctx, dir, name); err != nil {
			for _, done := range tracks[:i] {
				_ = dir.Remove(done + ".m4a")
			}
			return fmt.Errorf("track %d: %w", i, err)
		}
	}
	return nil
}

func (w *archiveWriter) compressTrack(ctx context.Context, dir *os.Root, name string) error {
	if !meetingmedia.ArchiveFileName(name + ".wav") {
		return os.ErrInvalid
	}
	f, info := regularFile(dir, name+".wav")
	if f == nil {
		return os.ErrInvalid
	}
	defer f.Close()
	if info.Size() < 46 || (info.Size()-44)%2 != 0 {
		return os.ErrInvalid
	}
	return w.encodeAudio(ctx, dir, name, f, (info.Size()-44)/2)
}

// Leave the mixed track at 48 kbps. A full six-seat webinar also has
// six isolated speech tracks. At 48 kbps all seven would exceed the
// remaining space in the measured 1 GB/hour HD profile.
func (w *archiveWriter) audioRate(name string) string {
	if name != "mix" && len(w.microphones) > 4 {
		return "32k"
	}
	return "48k"
}

// A WAV stream on stdin keeps FFmpeg away from untrusted input paths. Only
// internally generated names can be used as output paths.
func (w *archiveWriter) encodeAudio(ctx context.Context, dir *os.Root, name string, source io.Reader, samples int64) error {
	if !meetingmedia.ArchiveFileName(name+".m4a") || samples < 1 {
		return os.ErrInvalid
	}
	tmp, final := name+".partial.m4a", name+".m4a"
	for _, path := range []string{tmp, final} {
		if _, e := dir.Lstat(path); !os.IsNotExist(e) {
			return os.ErrExist
		}
	}
	defer dir.Remove(tmp)
	cmd := exec.CommandContext(ctx, w.job.store.ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-n", "-xerror",
		"-protocol_whitelist", "pipe", "-f", "wav", "-i", "pipe:0", "-map", "0:a:0", "-map_metadata", "-1",
		"-threads", "1", "-ac", "1", "-ar", "48000", "-c:a", "aac", "-b:a", w.audioRate(name), "-movflags", "+faststart", tmp)
	cmd.Dir, cmd.Env, cmd.Stdin = w.job.path, []string{"LANG=C"}, source
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("encode AAC: %w", err)
	}
	if err := w.checkAudio(ctx, dir, tmp, samples); err != nil {
		return err
	}
	return dir.Rename(tmp, final)
}

type pcmCounter int64

func (n *pcmCounter) Write(p []byte) (int, error) {
	*n += pcmCounter(len(p))
	return len(p), nil
}

func (w *archiveWriter) checkAudio(ctx context.Context, dir *os.Root, name string, samples int64) error {
	// Sync requires a writable descriptor on some operating systems.
	file, _ := openRegularFile(dir, name, os.O_RDWR)
	if file == nil {
		return os.ErrInvalid
	}
	defer file.Close()
	if err := file.Chmod(0600); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	var count pcmCounter
	check := exec.CommandContext(ctx, w.job.store.ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-xerror",
		"-threads", "1", "-protocol_whitelist", "file", "-f", "mov", "-i", name, "-map", "0:a:0",
		"-threads", "1", "-ac", "1", "-ar", "48000", "-f", "s16le", "pipe:1")
	check.Dir, check.Env, check.Stdout = w.job.path, []string{"LANG=C"}, &count
	if err := check.Run(); err != nil {
		return fmt.Errorf("decode AAC: %w", err)
	}
	// AAC-LC packs 1024 samples in a frame. Allow one frame of padding
	// and at most one millisecond of MP4 timebase rounding.
	if got := int64(count) / 2; got < samples-48 || got > samples+1024 {
		return errors.New("AAC duration mismatch")
	}
	return nil
}

// Run only after publication. If the process died between the marker and
// the unlink, the checkpoint still exists and startup may repeat this step.
func cleanupAudio(dir *os.Root, tracks []string) {
	for _, name := range tracks {
		if !meetingmedia.ArchiveFileName(name + ".m4a") {
			continue
		}
		m4a, _ := regularFile(dir, name+".m4a")
		if m4a == nil {
			continue
		}
		m4a.Close()
		if info, err := dir.Lstat(name + ".wav"); err == nil && info.Mode().IsRegular() {
			if err = dir.Remove(name + ".wav"); err != nil {
				log.Printf("cannot clean archived WAV: %v", err)
			}
		}
	}
}
