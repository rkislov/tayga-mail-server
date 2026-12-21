// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"time"
)

// A worker is either waiting for its first listener, or bound to exactly
// one room. No recognizer, pending translation or PCM is ever reused.
type captionWorker struct {
	observe func(time.Duration)
	cancel  context.CancelFunc
	stdin   io.WriteCloser
	stdout  *os.File
	scan    *bufio.Scanner
	done    chan struct{}
}

func (w *captionWorker) close() {
	w.cancel()
	_ = w.stdin.Close()
	_ = w.stdout.Close()
	<-w.done
}

func (p *captionPool) launch(parent context.Context) *captionWorker {
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, p.engine, p.model, p.translations, p.source)
	cmd.Dir = p.translations
	cmd.Env = []string{"LANG=C", "PATH=/usr/bin:/bin", "OMP_NUM_THREADS=1", "OPENBLAS_NUM_THREADS=1", "TOKENIZERS_PARALLELISM=false"}
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil
	}
	// Own the read end so that Wait can reap an idle process independently
	// of a room's scanner without racing a call to StdoutPipe.
	out, writer, err := os.Pipe()
	if err != nil {
		cancel()
		_ = in.Close()
		return nil
	}
	cmd.Stdout = writer
	err = cmd.Start()
	_ = writer.Close()
	if err != nil {
		cancel()
		_ = in.Close()
		_ = out.Close()
		return nil
	}
	w := &captionWorker{cancel: cancel, stdin: in, stdout: out, scan: bufio.NewScanner(out), done: make(chan struct{})}
	// Batches can include multiple simultaneous phrases and temporary voice vectors.
	w.scan.Buffer(make([]byte, 4096), 512<<10)
	context.AfterFunc(ctx, func() { _ = out.Close() })
	go func() {
		_ = cmd.Wait()
		close(w.done)
	}()
	deadline := time.AfterFunc(20*time.Second, cancel)
	if !w.scan.Scan() || w.scan.Text() != "ready" || !deadline.Stop() || ctx.Err() != nil {
		deadline.Stop()
		w.close()
		return nil
	}
	return w
}

// Warm workers consume slots from the same budget as on-demand ones.
// Only the language models are loaded here. No microphone is attached.
func (p *captionPool) start(ctx context.Context) {
	for range cap(p.slots) - cap(p.cold) {
		p.preload.Go(func() { p.reserve(ctx) })
	}
}

func (p *captionPool) reserve(ctx context.Context) {
	for ctx.Err() == nil {
		w := p.launch(ctx)
		if w != nil {
			p.idle.Add(1)
			select {
			case p.warm <- w:
				p.idle.Add(-1)
				// The owner will close the worker at the end of the session.
				<-w.done
				continue
			case <-w.done:
			case <-ctx.Done():
			}
			p.idle.Add(-1)
			w.close()
		}
		// An invalid installation must not cause an unlimited restart loop.
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (p *captionPool) acquire(ctx context.Context) (*captionWorker, func()) {
	if p.cluster != nil {
		return p.cluster.acquire(ctx)
	}
	select {
	case w := <-p.warm:
		return w, w.close
	default:
	}
	select {
	case w := <-p.warm:
		return w, w.close
	case p.cold <- struct{}{}:
		w := p.launch(ctx)
		if w == nil {
			<-p.cold
			return nil, nil
		}
		return w, func() { w.close(); <-p.cold }
	case <-ctx.Done():
	case <-time.After(20 * time.Second):
	}
	return nil, nil
}
