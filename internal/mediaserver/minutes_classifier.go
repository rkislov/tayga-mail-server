// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"time"
)

// Run one local process after the recognizer finishes. Only the text and
// positional labels cross this boundary, never the room, identities or audio.
func classifyArchive(ctx context.Context, tool string, rows []minuteRow) map[int]minuteChoice {
	if len(rows) == 0 || ctx.Err() != nil {
		return nil
	}
	const maxRows = 1024
	size := min(maxRows, len(rows))
	indexes := make([]int, size)
	text := make([]string, size)
	for i := range size {
		// Keep late decisions even on unusually large transcripts. All rows
		// still go through the full evidence and assignment checks.
		idx := i * (len(rows) - 1) / max(1, size-1)
		indexes[i] = idx
		text[i] = rows[idx].text
	}
	input, err := json.Marshal(text)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool)
	cmd.Env = []string{"LANG=C", "PATH=/usr/bin:/bin", "OPENBLAS_NUM_THREADS=1", "OMP_NUM_THREADS=1", "MKL_NUM_THREADS=1", "OMP_WAIT_POLICY=PASSIVE"}
	cmd.WaitDelay = time.Second
	out := new(speechOutput)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), out, io.Discard
	if cmd.Run() != nil {
		return nil
	}
	var labels []string
	if json.Unmarshal(out.buf.Bytes(), &labels) != nil || len(labels) != size {
		return nil
	}
	choices := make(map[int]minuteChoice)
	for i, label := range labels {
		switch label {
		case "decision", "task":
			choices[indexes[i]] = minuteChoice{Kind: label}
		case "other":
		default:
			return nil
		}
	}
	return choices
}
