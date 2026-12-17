// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// Split only the CPUs already granted to this process (including a
// container or service cpuset). Never assume CPU IDs are consecutive.
func mediaCPUs(allowed unix.CPUSet) (audio, video unix.CPUSet) {
	count := allowed.Count()
	if count < 2 {
		return allowed, allowed
	}
	reserve := min(4, (count+3)/4)
	for cpu, left := 0, count; left > 0; cpu++ {
		if !allowed.IsSet(cpu) {
			continue
		}
		left--
		if audio.Count() < reserve {
			audio.Set(cpu)
		} else {
			video.Set(cpu)
		}
	}
	return
}

func assignedCPUs(audio bool) (unix.CPUSet, bool) {
	var allowed unix.CPUSet
	if unix.SchedGetaffinity(0, &allowed) != nil || allowed.Count() < 2 {
		return allowed, false
	}
	a, v := mediaCPUs(allowed)
	if audio {
		return a, true
	}
	return v, true
}

func audioThreads() int {
	if a, ok := assignedCPUs(true); ok {
		return a.Count()
	}
	return min(4, runtime.GOMAXPROCS(0))
}

func bindAudioThread() bool {
	a, ok := assignedCPUs(true)
	return ok && unix.SchedSetaffinity(0, &a) == nil
}

// The child inherits the spawning thread's affinity across exec. Never
// change the mask of the main process or leave a restricted runtime thread
// in the scheduler. Restricted containers may deny affinity changes.
func startMediaProcess(cmd *exec.Cmd, audio bool) error {
	result := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		var original unix.CPUSet
		if set, ok := assignedCPUs(audio); ok && unix.SchedGetaffinity(0, &original) == nil && unix.SchedSetaffinity(0, &set) == nil {
			err := cmd.Start()
			if unix.SchedSetaffinity(0, &original) == nil {
				runtime.UnlockOSThread()
			}
			result <- err
			return
		}
		runtime.UnlockOSThread()
		result <- cmd.Start()
	}()
	return <-result
}
