// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"

	"github.com/pion/rtp"
)

// x264/x265 with aud=1 insert an access unit delimiter before every
// picture. Annex B escapes start codes in NAL payloads. Keep the final
// picture until EOF and validate the delimiter even across pipe reads.
func annexPictures(hevc bool) bufio.SplitFunc {
	marker := []byte{0, 0, 1, 9}
	if hevc {
		marker[3] = 35 << 1
	}
	scanned := 0
	return func(data []byte, eof bool) (int, []byte, error) {
		if len(data) == 0 && eof {
			return 0, nil, nil
		}
		if len(data) < 5 && !eof {
			return 0, nil, nil
		}
		start := bytes.Index(data, marker)
		if start < 0 || start > 1 || start == 1 && data[0] != 0 {
			return 0, nil, errWire
		}
		look := max(scanned, start+len(marker))
		if i := bytes.Index(data[look:], marker); i >= 0 {
			end := look + i
			if data[end-1] == 0 {
				end--
			}
			scanned = 0
			return end, data[:end], nil
		}
		if eof {
			return len(data), data, nil
		}
		scanned = len(data) - len(marker) + 1
		return 0, nil, nil
	}
}

// Use a lossless, backpressured local pipe instead of loopback datagrams
// for direct software conversions. The last picture must be consumed
// before handing the next IDR to a new child in the same reservation.
func (v *videoEncoder) softwarePictures(ctx context.Context, cancel context.CancelFunc, cmd *exec.Cmd, first accessUnit, deliver func(*rtp.Packet) error, next chan accessUnit, ssrc uint32) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer out.Close()
	if err = v.startEncoder(cmd); err != nil {
		return err
	}
	timeline := make(chan uint32, 24)
	fed := make(chan struct{})
	go func() { defer close(fed); v.feed(ctx, in, first, timeline, next) }()
	waited := false
	defer func() {
		cancel()
		out.Close()
		if !waited {
			_ = cmd.Wait()
		}
		<-fed
	}()
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 64<<10), maxVideoBytes)
	scan.Split(annexPictures(v.output == hevcCodec))
	var seq uint16
	send := func(p *rtp.Packet) error {
		p.SSRC, p.PayloadType = ssrc, 96
		return deliver(p)
	}
	for scan.Scan() {
		var stamp uint32
		select {
		case stamp = <-timeline:
		default:
			return errors.New("unexpected software picture")
		}
		frame := accessUnit{timestamp: stamp, payload: scan.Bytes()}
		_, frame.payload = nextNAL(frame.payload) // remove AUD
		if len(frame.payload) == 0 {
			return io.ErrUnexpectedEOF
		}
		if err := sendNative(v.output, frame, &seq, send); err != nil {
			return err
		}
		if v.priority != nil {
			v.priority.budget.frames[v.level].Add(1)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := scan.Err(); err != nil {
		return fmt.Errorf("software picture: %w", err)
	}
	if len(next) != 0 && len(timeline) == 1 && v.quality.capable.Load() {
		// A decoder may discard an incomplete final input. Carry on only
		// at the requested IDR after a clean exit. Its original timestamp
		// makes the one missing picture visible to the receiving gateway.
		waited = true
		if err := cmd.Wait(); err != nil {
			return err
		}
		if v.priority != nil {
			v.priority.budget.missingTail.Add(1)
		}
		return nil
	}
	if len(next) == 0 || len(timeline) != 0 {
		return fmt.Errorf("software encoder stopped with %d pending pictures", len(timeline))
	}
	return nil
}

func (v *videoEncoder) startEncoder(cmd *exec.Cmd) error {
	if v.priority != nil || v.sharedHost {
		return startMediaProcess(cmd, false)
	}
	return cmd.Start()
}
