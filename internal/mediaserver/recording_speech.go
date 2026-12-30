// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	speechRate           int64 = 48000
	speechWindow               = 30 * speechRate
	speechOverlap              = speechRate
	speechAttempt              = time.Minute
	maxSpeechDecode            = 22 * time.Minute
	speechDocumentsLimit       = 3 * time.Minute
	maxSpeechBytes             = 4 << 20
	maxSpeechLines             = 30000
)

var errSpeechEngine = errors.New("local speech engine failed")

func retryableSpeech(err error) bool {
	return errors.Is(err, errSpeechEngine) || errors.Is(err, context.DeadlineExceeded)
}

func validateSpeech(tool, model string) error {
	if tool == "" && model == "" {
		return nil
	}
	if !filepath.IsAbs(tool) || !filepath.IsAbs(model) {
		return errors.New("speech requires an absolute executable and model directory")
	}
	bin, err := os.Stat(tool)
	if err != nil || !bin.Mode().IsRegular() || bin.Mode().Perm()&0111 == 0 {
		return errors.New("speech executable unavailable")
	}
	dir, err := os.Stat(model)
	if err != nil || !dir.IsDir() {
		return errors.New("speech model directory unavailable")
	}
	return nil
}

func validateGigaAM(tool, model string) error {
	if err := validateSpeech(tool, model); err != nil || tool == "" {
		return err
	}
	for _, name := range []string{"streaming.json", "live_worker.py", "silero_vad.onnx", "v4_rnnt_dynamic_stream_step.onnx"} {
		info, err := os.Stat(filepath.Join(model, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return errors.New("incomplete GigaAM-v4 model: " + name)
		}
	}
	return nil
}

// Snapshot only committed sample counts. The worker reads completed PCM ranges
// via its own descriptors and never touches the recorder's mutable stream map.
type speechProgress struct {
	voices           microphoneVoices
	dir, tool, model string
	offsets          map[string]int64
	lines            []speechLine
	bytes            int
	done             chan struct{}
	cancel           context.CancelFunc
	err              error
}

type speechLine struct {
	start, end    int64 // ms relative to this part
	speaker, text string
}

func (w *archiveWriter) speechState() *speechProgress {
	if w.speechProgress == nil {
		w.speechProgress = &speechProgress{dir: w.job.path, tool: w.job.store.speech, model: w.job.store.speechModel, offsets: make(map[string]int64)}
	}
	return w.speechProgress
}

func (w *archiveWriter) speechSnapshot() map[string]int64 {
	tracks := make(map[string]int64, len(w.microphones))
	for id, a := range w.microphones {
		if a.samples > 0 {
			tracks[id] = a.samples
		}
	}
	return tracks
}

func (w *archiveWriter) checkpointSpeech() {
	if w.job.store.speech == "" || w.duration < time.Duration((speechWindow+speechOverlap)/speechRate)*time.Second {
		return
	}
	p := w.speechState()
	if p.done != nil {
		select {
		case <-p.done:
			p.done = nil
		default:
			return
		}
	}
	if p.err != nil {
		return
	}
	for id, a := range w.microphones {
		if a.samples-p.offsets[id] < speechWindow+speechOverlap {
			continue
		}
		snapshot := w.speechSnapshot()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		done := make(chan struct{})
		p.done, p.cancel = done, cancel
		go func() {
			defer close(done)
			defer cancel()
			p.err = p.consume(ctx, snapshot, false)
		}()
		return
	}
}

func (w *archiveWriter) stopSpeech() {
	if p := w.speechProgress; p != nil && p.done != nil {
		p.cancel()
		<-p.done
		p.done = nil
	}
}

// Decoders run serially across microphones. Charge each unfinished nominal
// window separately, including short tails, using a real-time allowance.
// Bound the whole pass even for a recovered archive with many tracks. The
// floor lets one failed decoder use its retry, backoff and process cleanup.
func (p *speechProgress) decodeBudget(tracks map[string]int64) time.Duration {
	const perWindow = time.Duration(speechWindow/speechRate) * time.Second
	const minimum = 2*speechAttempt + 5*time.Second
	var budget time.Duration
	for id, samples := range tracks {
		left := samples - p.offsets[id]
		if left <= 0 {
			continue
		}
		windows := 1 + (left-1)/speechWindow
		if windows >= int64((maxSpeechDecode-budget)/perWindow) {
			return maxSpeechDecode
		}
		budget += time.Duration(windows) * perWindow
	}
	return max(minimum, budget)
}

func (w *archiveWriter) transcribe() error {
	p := w.speechState()
	if p.done != nil {
		<-p.done
		p.done = nil
	}
	// A checkpoint has its own budget. Continue from each microphone's last
	// committed boundary, never replay a malformed or partially parsed result.
	if p.err != nil {
		if !retryableSpeech(p.err) {
			return p.err
		}
		log.Printf("recording speech resuming after checkpoint: %v", p.err)
		p.err = nil
	}
	tracks := w.speechSnapshot()
	budget := p.decodeBudget(tracks)
	if budget > 10*time.Minute {
		log.Printf("recording speech decode budget: %d seconds for %d tracks", int(budget.Seconds()), len(tracks))
	}
	decodeCtx, stopDecode := context.WithTimeout(context.Background(), budget)
	err := p.consume(decodeCtx, tracks, true)
	stopDecode()
	if err != nil {
		return err
	}
	slices.SortStableFunc(p.lines, func(x, y speechLine) int {
		if c := cmp.Compare(x.start, y.start); c != 0 {
			return c
		}
		return cmp.Compare(x.speaker, y.speaker)
	})
	names := make(map[string]string)
	for id, mic := range w.microphones {
		names[id] = mic.name
	}
	// A slow decode must not consume the classifier's time. The alternate
	// model path can use two minutes for selection and 45 s for a summary.
	ctx, cancel := context.WithTimeout(context.Background(), speechDocumentsLimit)
	defer cancel()
	transcript, minutes := namedDocuments(ctx, w.job, p.lines, names, w.job.store.summaryModel)
	if err := storeMetadata(p.dir, "transcript.txt", []byte(transcript)); err != nil {
		return errors.New("cannot save transcript")
	}
	if err := storeMetadata(p.dir, "minutes.txt", []byte(minutes)); err != nil {
		_ = os.Remove(filepath.Join(p.dir, "transcript.txt"))
		return errors.New("cannot save minutes")
	}
	return nil
}

func (p *speechProgress) consume(ctx context.Context, tracks map[string]int64, final bool) error {
	root, err := os.OpenRoot(p.dir)
	if err != nil {
		return errors.New("cannot open recording folder")
	}
	defer root.Close()
	for id, n := range tracks {
		if !validID(id) || n < 0 || n > speechRate*(7200+3) {
			return errors.New("invalid microphone track")
		}
		from := p.offsets[id]
		if n < from {
			return errors.New("microphone track length regressed")
		}
		if n == from || !final && n-from < speechWindow+speechOverlap {
			continue
		}
		f, info := regularFile(root, "mic-"+id+".wav")
		if f == nil {
			return errors.New("microphone unavailable")
		}
		if info.Size() < 44+2*n {
			f.Close()
			return errors.New("short microphone input")
		}
		for from < n && (final || n-from >= speechWindow+speechOverlap) {
			if err = ctx.Err(); err != nil {
				break
			}
			// Don't let the shared checkpoint deadline kill the next decoder.
			// Remaining tracks will be picked up by the next snapshot.
			if deadline, ok := ctx.Deadline(); !final && ok && time.Until(deadline) < speechAttempt {
				f.Close()
				return nil
			}
			to := min(n, from+speechWindow)
			if final && n-to <= speechOverlap {
				// The final second already fits within the decoder's context.
				to = n
			}
			first, last := max(0, from-speechOverlap), min(n, to+speechOverlap)
			pcm := make([]byte, 2*(last-first))
			if _, err = f.ReadAt(pcm, 44+2*first); err != nil {
				err = errors.New("cannot read PCM")
				break
			}
			if to < n {
				to = speechBoundary(pcm, first, last, to)
				last = min(last, to+speechOverlap)
				pcm = pcm[:2*(last-first)]
			}
			if err = p.chunk(ctx, pcm, id, first, last, from, to); err != nil {
				break
			}
			from = to
			p.offsets[id] = from
		}
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// Prefer a quiet cut on this microphone (including both context margins)
// over splitting a sentence at exactly 30 s. Continuous speech still uses
// the original midpoint rule. Always advance by at least 20 s.
func speechBoundary(pcm []byte, first, last, to int64) int64 {
	if last-to < speechOverlap {
		return to
	}
	var quiet int64
	for i := last - 1; i >= max(first, to-10*speechRate-speechOverlap); i-- {
		v := int16(binary.LittleEndian.Uint16(pcm[2*(i-first):]))
		if v < -speechSilencePeak || v > speechSilencePeak {
			quiet = 0
			continue
		}
		quiet++
		if quiet == 2*speechOverlap {
			return i + speechOverlap
		}
	}
	return to
}

type speechWord struct {
	Word  string  `json:"word"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

type speechOutput struct{ buf bytes.Buffer }

func (out *speechOutput) Write(b []byte) (int, error) {
	if out.buf.Len()+len(b) > 256<<10 {
		return 0, errors.New("speech output too large")
	}
	return out.buf.Write(b)
}

// Opus silence can carry a few counts of residual PCM noise. Use the same
// peak limit as speechBoundary and examine both context margins. Preserve
// the complete original input and offsets if even one sample exceeds it.
const speechSilencePeak = 8

func silentSpeechWindow(pcm []byte) bool {
	for len(pcm) >= 2 {
		v := int16(binary.LittleEndian.Uint16(pcm))
		if v < -speechSilencePeak || v > speechSilencePeak {
			return false
		}
		pcm = pcm[2:]
	}
	return len(pcm) == 0
}

func (p *speechProgress) chunk(ctx context.Context, pcm []byte, id string, first, last, from, to int64) error {
	if silentSpeechWindow(pcm) {
		return nil
	}
	// Retry once before parsing: a failed subprocess must not mutate
	// microphone voices, lines or byte counts, even if it wrote some JSON.
	data, err := p.recognize(ctx, pcm)
	if retryableSpeech(err) && ctx.Err() == nil {
		log.Printf("recording speech retrying chunk: %v", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		data, err = p.recognize(ctx, pcm)
	}
	if err != nil {
		return err
	}
	var words []struct {
		speechWord
		Vector   []float32 `json:"vector"`
		Boundary bool      `json:"boundary"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &words) != nil || words == nil || len(words) > 1500 {
		return errors.New("invalid speech response")
	}
	if p.voices == nil {
		p.voices = microphoneVoices{}
	}
	// Silence boundaries come from Gomon VAD. Streaming word alignments
	// can otherwise split a single phrase around a short decoding pause.
	for start := 0; start < len(words); {
		end := start + 1
		for end < len(words) && !words[end].Boundary {
			end++
		}
		phrase := make([]speechWord, end-start)
		for i := range phrase {
			phrase[i] = words[start+i].speechWord
		}
		label := voiceID(id, p.voices.assign(id, words[start].Vector))
		if err := p.appendWords(label, first, last, from, to, phrase); err != nil {
			return err
		}
		start = end
	}
	return nil
}

func (p *speechProgress) recognize(ctx context.Context, pcm []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, speechAttempt)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.tool, p.model)
	out := new(speechOutput)
	cmd.Dir, cmd.Env = p.dir, []string{"LANG=C", "PATH=/usr/bin:/bin", "OPENBLAS_NUM_THREADS=1", "OMP_NUM_THREADS=1"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(pcm), out, io.Discard
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Avoid logging command arguments, paths or model output.
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("%w: %s", errSpeechEngine, exit.ProcessState.String())
		}
		return nil, errors.New("local speech engine unavailable or I/O failed")
	}
	return out.buf.Bytes(), nil
}

func (p *speechProgress) appendWords(id string, first, last, from, to int64, words []speechWord) error {
	var line speechLine
	prev := 0.0
	for _, word := range words {
		if word.Start < prev || word.End <= word.Start || word.End > float64(last-first)/float64(speechRate)+0.25 ||
			len(word.Word) > 512 || strings.TrimSpace(word.Word) == "" ||
			strings.IndexFunc(word.Word, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) }) >= 0 {
			return errors.New("invalid speech word")
		}
		prev = word.Start
		a, b := first+int64(word.Start*float64(speechRate)), min(last, first+int64(word.End*float64(speechRate)))
		// A second of surrounding context prevents most cut words at boundaries.
		// Assign a word to the block containing its midpoint, never both.
		if mid := (a + b) / 2; b <= a || mid < from || mid >= to {
			continue
		}
		start, end := a/48, b/48
		if line.text != "" && (end-line.start > 15000 || len(line.text) > 512) {
			p.lines = append(p.lines, line)
			line = speechLine{}
		}
		if line.text == "" {
			line.start = start
			line.speaker = id
		} else {
			line.text += " "
		}
		line.text += word.Word
		line.end = end
		p.bytes += len(word.Word) + 1
		if p.bytes > maxSpeechBytes || len(p.lines) >= maxSpeechLines {
			return errors.New("speech document limit reached")
		}
	}
	if line.text != "" {
		p.lines = append(p.lines, line)
	}
	return nil
}
