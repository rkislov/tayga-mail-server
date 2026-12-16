// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Opt in with TAYGA_TEST_RECORDING_AUDIO_HOUR=1 TAYGA_TEST_FFMPEG=/path/to/ffmpeg.
// Feed the production encoder over a pipe. The uncompressed hour-long WAVs
// would otherwise occupy over 1 GB of temporary space on their own.
func TestRecordingAudioHour(t *testing.T) {
	if os.Getenv("TAYGA_TEST_RECORDING_AUDIO_HOUR") != "1" {
		t.Skip("set TAYGA_TEST_RECORDING_AUDIO_HOUR=1 to encode 3 full hours of audio")
	}
	runAudioHour(t, 2)
}

func TestRecordingWebinarAudioHour(t *testing.T) {
	if os.Getenv("TAYGA_TEST_RECORDING_WEBINAR_HOUR") != "1" {
		t.Skip("set TAYGA_TEST_RECORDING_WEBINAR_HOUR=1 to encode a full six-seat stage")
	}
	runAudioHour(t, 6)
}

func runAudioHour(t *testing.T, count int) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	w := &archiveWriter{job: &recordJob{store: &recordStore{ffmpeg: ff}, path: dir}, duration: time.Hour}
	const samples = int64(48000 * 3600)
	w.microphones = make(map[string]*recordAudio, count)
	sources := make([]string, count+1)
	names := []string{"mix"}
	var inputs, channels strings.Builder
	for i := 1; i <= count; i++ {
		id := uuid.NewString()
		w.microphones[id] = &recordAudio{}
		names = append(names, "mic-"+id)
		sources[i] = fmt.Sprintf("anoisesrc=color=pink:amplitude=0.1:sample_rate=48000:seed=%d:d=3600", 499+i)
		fmt.Fprintf(&inputs, "%s[m%d];", sources[i], i)
		fmt.Fprintf(&channels, "[m%d]", i)
	}
	sources[0] = fmt.Sprintf("%s%samix=inputs=%d:normalize=0", inputs.String(), channels.String(), count)
	header := wavHeader(samples)
	total := int64(0)
	for idx, source := range sources {
		name, label := names[idx], "mix"
		if idx > 0 {
			label = "microphone"
		}
		audio := exec.CommandContext(ctx, ff, "-nostdin", "-v", "error", "-f", "lavfi", "-i", source, "-f", "s16le", "pipe:1")
		pcm, e := audio.StdoutPipe()
		if e != nil {
			t.Fatal(e)
		}
		if e = audio.Start(); e != nil {
			t.Fatal(e)
		}
		start := time.Now()
		e = w.encodeAudio(ctx, root, name, io.MultiReader(bytes.NewReader(header[:]), pcm), samples)
		if e != nil {
			cancel()
		}
		genErr := audio.Wait()
		if e != nil || genErr != nil {
			t.Fatalf("encode %v, input generator %v", e, genErr)
		}
		info, e := root.Stat(name + ".m4a")
		if e != nil {
			t.Fatal(e)
		}
		total += info.Size()
		// The decoder has already checked the complete stream. Release each
		// synthetic track before starting the next one on a small test disk.
		if err := root.Remove(name + ".m4a"); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s %d: encoded and decoded 3600s AAC-LC mono 48000 Hz target %s, M4A %d bytes (%.1f kbps incl. container); elapsed %s", label, idx, w.audioRate(name), info.Size(), float64(info.Size())*8/3600000, time.Since(start).Round(time.Millisecond))
	}
	t.Logf("mixed audio + %d microphone tracks: %d bytes in M4A versus %d bytes in PCM WAV", count, total, int64(count+1)*(samples*2+44))
	// The HD test measures video separately. This test reserves a 130 MB
	// sidecar budget for the full stage, excluding separate screen video.
	if count == 2 && total > 100_000_000 || total > 130_000_000 {
		t.Errorf("compressed %d-track audio budget exceeded", count+1)
	}
}
