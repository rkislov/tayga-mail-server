// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"errors"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

func TestVideoKeepsMutedCallAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src, dst := net.Pipe()
		defer src.Close()
		defer dst.Close()
		m := &meeting{trunk: &trunkMedia{audio: &rtpStream{conn: dst}}}
		m.active.Store(true)
		const idle = 90 * time.Second
		go func() {
			for range 4 {
				time.Sleep(60 * time.Second)
				m.lastVideo.Store(time.Now().UnixNano())
			}
			_, _ = src.Write([]byte{9})
		}()
		var b [1]byte
		n, err := m.readTrunkAudio(t.Context(), b[:], idle)
		if err != nil || n != 1 || b[0] != 9 {
			t.Fatal("video-only period terminated the call", err)
		}
		start := time.Now()
		_, err = m.readTrunkAudio(t.Context(), b[:], idle)
		if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != idle {
			t.Fatal("fully idle call outlived its deadline", err)
		}
	})
}
