// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tayga/tms/internal/gatewayctl"
)

type GKConfig struct {
	Binary    string   `json:"binary"`
	Bind      string   `json:"bind"`
	Signal    string   `json:"signal"`
	Terminals []string `json:"terminals"`
}

// Direct signaling retains the terminal's source address for the H.225
// allowlist. GnuGk handles RAS registration, admission and neighbor LRQs.
func (g GKConfig) render(p gatewayctl.Policy) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Gatekeeper::Main]\nName=%s\nHome=%s\nTimeToLive=300\nStatusPort=0\nUseBroadcastListener=0\nUseMulticastListener=0\nUnicastRasPort=1719\n", p.ID, g.Bind)
	b.WriteString("[RoutedMode]\nGKRouted=0\n[GkStatus::Auth]\nrule=deny\n[Gatekeeper::Auth]\nFileIPAuth=required;GRQ,RRQ,ARQ,LRQ,Setup\n[FileIPAuth]\n")
	for _, host := range g.Terminals {
		fmt.Fprintf(&b, "%s=allow\n", host)
	}
	for _, n := range p.Neighbors {
		fmt.Fprintf(&b, "%s=allow\n", n.Host)
	}
	var numbers []string
	for _, r := range p.Routes {
		if r.Enabled {
			numbers = append(numbers, r.Number)
		}
	}
	if len(numbers) > 0 {
		fmt.Fprintf(&b, "[RasSrv::PermanentEndpoints]\n%s:1720=%s\n", g.Signal, strings.Join(numbers, ","))
	}
	b.WriteString("[RasSrv::Neighbors]\n")
	for _, n := range p.Neighbors {
		fmt.Fprintf(&b, "%s=Generic\n", n.ID)
	}
	for _, n := range p.Neighbors {
		fmt.Fprintf(&b, "[Neighbor::%s]\nGatekeeperIdentifier=%s\nHost=%s:1719\nDynamic=0\nSendPrefixes=%s\nAcceptPrefixes=%s\nForwardLRQ=never\n", n.ID, n.ID, n.Host, n.Send, n.Accept)
	}
	return b.String()
}

type gatekeeper struct {
	dir, config string
	stop        context.CancelFunc
	done        chan struct{}
}

func (g *gatekeeper) close() {
	if g.stop == nil {
		return
	}
	g.stop()
	<-g.done
	_ = os.RemoveAll(g.dir)
	*g = gatekeeper{}
}
func (g *gatekeeper) ensure(ctx context.Context, local *GKConfig, p gatewayctl.Policy) bool {
	cfg := local.render(p)
	if g.config == cfg && g.stop != nil {
		select {
		case <-g.done:
		default:
			return true
		}
	}
	g.close()
	dir, err := os.MkdirTemp("", "tayga-ras-")
	if err != nil {
		return false
	}
	path := filepath.Join(dir, "gatekeeper.ini")
	if os.WriteFile(path, []byte(cfg), 0600) != nil {
		_ = os.RemoveAll(dir)
		return false
	}
	// Never pass gateway tokens, credentials or a shell to the gatekeeper.
	child, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(child, local.Binary, "-S", "-c", path, "--pid", filepath.Join(dir, "pid"))
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir}
	if cmd.Start() != nil {
		cancel()
		_ = os.RemoveAll(dir)
		return false
	}
	done := make(chan struct{})
	*g = gatekeeper{dir, cfg, cancel, done}
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
		g.close()
		return false
	case <-time.After(300 * time.Millisecond):
		return true
	}
}
