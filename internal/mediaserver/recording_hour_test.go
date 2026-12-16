// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Opt in with TAYGA_TEST_RECORDING_HOUR=1 TAYGA_TEST_FFMPEG=/path/to/ffmpeg
// go test -timeout 20m -count=1 -v -run '^TestRecordingHourHD$' ./internal/mediaserver
// Requires mkfifo and approximately 1.3 GB of free temporary space. The
// repeating input is VP8; all 54,000 output frames go through the real H.264
// encoder in one continuous run. This is not a loop of an encoded MP4.
func TestRecordingHourHD(t *testing.T) {
	if os.Getenv("TAYGA_TEST_RECORDING_HOUR") != "1" {
		t.Skip("set TAYGA_TEST_RECORDING_HOUR=1 for the one-hour HD recording benchmark")
	}
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if !filepath.IsAbs(ff) {
		t.Fatal("set TAYGA_TEST_FFMPEG to an absolute path")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Minute)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "recording")
	store, err := openRecordStore(Options{RecordDir: dir, RecordFFmpeg: ff})
	must(err)
	defer store.Close()
	if store.width != 1280 || store.height != 720 || store.kbps != 1800 {
		t.Fatalf("unexpected HD defaults: %dx%d, %d kbps", store.width, store.height, store.kbps)
	}
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, ff, append([]string{"-nostdin", "-hide_banner"}, args...)...)
		cmd.Dir = dir
		return cmd
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := command(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("FFmpeg: %v: %s", err, out)
		}
		return string(out)
	}
	size := func(name string) int64 {
		t.Helper()
		info, err := os.Stat(filepath.Join(dir, name))
		must(err)
		return info.Size()
	}
	t.Log(strings.SplitN(run("-version"), "\n", 2)[0])
	// Generate a small moving scene with seeded temporal noise to exercise
	// the VBV limit. Feed the encoder over a FIFO, not a multi-GB IVF file.
	run("-v", "error", "-f", "lavfi", "-i", "testsrc2=s=1280x720:r=15:d=12,noise=alls=6:allf=t+u:all_seed=24",
		"-c:v", "libvpx", "-speed", "8", "-deadline", "realtime", "-g", "60", "-b:v", "5000k",
		"-threads", "2", "-f", "ivf", "source.ivf")
	must(exec.CommandContext(ctx, "mkfifo", filepath.Join(dir, "camera.ivf")).Run())
	// Use a non-silent full-length mono mix with the same header and sample
	// size as each archived microphone. Write the PCM directly to the file.
	wav, err := os.OpenFile(filepath.Join(dir, "mix.wav"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	must(err)
	defer wav.Close()
	must(completeWAV(wav, 48000*3600))
	_, err = wav.Seek(44, 0)
	must(err)
	audio := command("-v", "error", "-f", "lavfi", "-i", "anoisesrc=color=pink:amplitude=0.1:sample_rate=48000:seed=500:d=3600", "-f", "s16le", "-")
	audio.Stdout = wav
	must(audio.Run())
	offset, err := wav.Seek(0, 1)
	must(err)
	if offset != 44+2*48000*3600 || size("mix.wav") != offset {
		t.Fatalf("bad PCM length: %d", offset)
	}
	t.Logf("VP8 source 12s loop: %d bytes; seeded pink noise mono WAV 3600s: %d bytes", size("source.ivf"), offset)
	feed := command("-v", "error", "-y", "-stream_loop", "299", "-i", "source.ivf", "-c:v", "copy", "-t", "3600", "-f", "ivf", "camera.ivf")
	must(feed.Start())
	started := time.Now()
	t.Logf("rendering 3600s at %dx%d/15 fps, H.264 cap %d kbps + AAC 128 kbps", store.width, store.height, store.kbps)
	w := archiveWriter{job: &recordJob{store: store, path: dir}, duration: time.Hour}
	err = w.render("conference", []*recordVideo{{name: "camera.ivf"}})
	if err != nil {
		cancel()
	}
	feedErr := feed.Wait()
	must(err)
	must(feedErr)
	elapsed := time.Since(started)
	bytes := size("conference.mp4")
	t.Logf("encoded in %s, MP4=%d bytes (%.1f kbps incl. container); margin to 1,000,000,000 bytes=%d",
		elapsed.Round(time.Millisecond), bytes, float64(bytes)*8/3600000, 1_000_000_000-bytes)
	t.Logf("archive lower bounds before manifest/marker: MP4 + mix.wav=%d bytes; plus two individual mono WAVs=%d bytes", bytes+offset, bytes+3*offset)
	if bytes > 1_000_000_000 {
		t.Errorf("main MP4 exceeds the decimal 1 GB limit")
	}
	// Decode both streams to EOF and verify the actual input properties.
	out := run("-xerror", "-nostats", "-threads", "2", "-i", "conference.mp4", "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
	input, _, _ := strings.Cut(out, "Stream mapping:")
	t.Log(strings.TrimSpace(input))
	for _, field := range []string{"Duration: 01:00:00.00", "Video: h264", "1280x720", "15 fps", "Audio: aac", "48000 Hz", "mono"} {
		if !strings.Contains(input, field) {
			t.Errorf("missing stream property %q", field)
		}
	}
	frames := regexp.MustCompile("frame=\\s*54000\\s+.*").FindString(out)
	if frames == "" {
		t.Fatalf("expected 54,000 decoded frames: %s", out)
	}
	t.Log(frames)
}
