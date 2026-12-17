// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
)

// Only synchronous codec work runs here. A stalled video socket or a
// blocking audio transport must never consume a codec worker. Each caller
// owns one reusable job, and keeps ownership of the buffers until completion.
type audioJob struct {
	work func()
	done chan struct{}
}

type audioDSP struct {
	jobs      chan *audioJob
	stop      <-chan struct{}
	wg        sync.WaitGroup
	completed atomic.Uint64
	threads   int
}

func (d *audioDSP) start(ctx context.Context) {
	d.threads = audioThreads()
	d.jobs = make(chan *audioJob)
	d.stop = ctx.Done()
	ready := make(chan bool, d.threads)
	for range d.threads {
		d.wg.Go(func() {
			runtime.LockOSThread()
			// Exit with the OS thread still locked. The runtime retires
			// the thread, so another goroutine cannot inherit its policy.
			ready <- bindAudioThread()
			for {
				select {
				case <-d.stop:
					return
				case job := <-d.jobs:
					job.work()
					d.completed.Add(1)
					job.done <- struct{}{}
				}
			}
		})
	}
	bound := 0
	for range d.threads {
		if <-ready {
			bound++
		}
	}
	log.Printf("audio codec threads=%d with OS policy=%d", d.threads, bound)
}

func (m *meeting) codec(work func()) func() {
	if m.server == nil || m.server.dsp.jobs == nil {
		return work
	}
	d := &m.server.dsp
	job := &audioJob{work: work, done: make(chan struct{}, 1)}
	return func() {
		select {
		case <-d.stop:
			work()
		case d.jobs <- job:
			<-job.done
		}
	}
}
