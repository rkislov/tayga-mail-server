// SPDX-License-Identifier: Apache-2.0
//go:build !linux

package meetinggateway

import (
	"os/exec"
	"runtime"
)

func audioThreads() int                             { return min(4, max(1, (runtime.GOMAXPROCS(0)+3)/4)) }
func startMediaProcess(cmd *exec.Cmd, _ bool) error { return cmd.Start() }
