// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

func TestAudioCPUSplit(t *testing.T) {
	var allowed unix.CPUSet
	for _, id := range []int{1, 3, 7, 10, 19, 21, 32, 55, 66, 100} {
		allowed.Set(id)
	}
	a, v := mediaCPUs(allowed)
	if a.Count() != 3 || v.Count() != 7 {
		t.Fatal("wrong CPU partition")
	}
	for i := range 110 {
		if a.IsSet(i) && v.IsSet(i) || (a.IsSet(i) || v.IsSet(i)) != allowed.IsSet(i) {
			t.Fatal("incorrect CPU mask", i)
		}
	}
	allowed.Zero()
	allowed.Set(4)
	a, v = mediaCPUs(allowed)
	if a != allowed || v != allowed {
		t.Fatal("lost the last available CPU")
	}
}

func TestAudioCPUIsolation(t *testing.T) {
	var allowed unix.CPUSet
	if unix.SchedGetaffinity(0, &allowed) != nil || allowed.Count() < 2 {
		t.Skip("requires a multicore Linux host")
	}
	ctx, cancel := context.WithCancel(t.Context())
	m := &meeting{server: new(Server)}
	m.server.dsp.start(ctx)
	defer func() { cancel(); m.server.dsp.wg.Wait() }()
	var actual, video, after unix.CPUSet
	var err error
	m.codec(func() { err = unix.SchedGetaffinity(0, &actual) })()
	check(t, err)
	a, v := mediaCPUs(allowed)
	cmd := exec.CommandContext(ctx, "/bin/cat")
	in, e := cmd.StdinPipe()
	check(t, e)
	defer in.Close()
	check(t, startMediaProcess(cmd, false))
	check(t, unix.SchedGetaffinity(cmd.Process.Pid, &video))
	in.Close()
	check(t, cmd.Wait())
	check(t, unix.SchedGetaffinity(0, &after))
	if actual != a || video != v || after != allowed {
		t.Fatal("process masks leaked or mismatched")
	}
	t.Logf("CPU masks verified, audio=%d video=%d parent=%d", actual.Count(), video.Count(), after.Count())
}
