package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// FenceRequest binds an infrastructure operation to the exact process and to a
// fresh attempt. A helper must verify the VM identity against its inventory.
type FenceRequest struct {
	Attempt string `json:"attempt"`
	Node    Node   `json:"node"`
}

type FenceProof struct {
	Attempt     string `json:"attempt"`
	NodeID      string `json:"node_id"`
	Incarnation string `json:"incarnation"`
	PoweredOff  bool   `json:"powered_off"`
	Evidence    string `json:"evidence"`
}

// Fencer must positively confirm power isolation of the complete backend VM,
// not just stop a listener, lose ping, or expire an application lease.
type Fencer interface {
	Fence(context.Context, FenceRequest) (FenceProof, error)
}

// CommandFencer is an infrastructure-neutral adapter. The absolute executable
// receives JSON on stdin and returns JSON on stdout. No shell is involved and
// node identifiers are never interpolated into command arguments.
type CommandFencer struct {
	Path    string
	Args    []string
	Timeout time.Duration
}

func (f CommandFencer) Fence(ctx context.Context, request FenceRequest) (FenceProof, error) {
	if !filepath.IsAbs(f.Path) {
		return FenceProof{}, errors.New("cluster: fence helper must have an absolute executable path")
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := json.Marshal(request)
	if err != nil {
		return FenceProof{}, err
	}
	cmd := exec.CommandContext(ctx, f.Path, f.Args...)
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(data)
	output := &boundedOutput{remaining: 8192}
	cmd.Stdout = output
	// Deliberately do not include helper output in errors: platform tools may
	// print access tokens or other infrastructure credentials to stderr.
	cmd.Stderr = io.Discard
	if err = cmd.Run(); err != nil {
		return FenceProof{}, fmt.Errorf("cluster: fencing helper failed: %w", err)
	}
	var proof FenceProof
	decoder := json.NewDecoder(bytes.NewReader(output.Bytes()))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&proof); err != nil {
		return FenceProof{}, errors.New("cluster: fencing helper returned invalid proof")
	}
	var extra any
	if err = decoder.Decode(&extra); err != io.EOF {
		return FenceProof{}, errors.New("cluster: fencing helper returned trailing output")
	}
	if err = verifyProof(request, proof); err != nil {
		return FenceProof{}, err
	}
	return proof, nil
}

type boundedOutput struct {
	bytes.Buffer
	remaining int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.remaining {
		return 0, errors.New("cluster: fence proof exceeds output limit")
	}
	b.remaining -= len(p)
	return b.Buffer.Write(p)
}

func verifyProof(request FenceRequest, proof FenceProof) error {
	if proof.Attempt != request.Attempt || proof.NodeID != request.Node.ID || proof.Incarnation != request.Node.Incarnation || !proof.PoweredOff || strings.TrimSpace(proof.Evidence) == "" || len(proof.Evidence) > 4096 {
		return errors.New("cluster: fencing proof does not confirm the requested backend incarnation is powered off")
	}
	return nil
}

// Recover fences an unavailable backend and only then permits reassignment.
// The metadata lock prevents node reincarnation while an infrastructure fence
// is in progress. A failed proof or failed transaction leaves ownership pinned.
func (d *Directory) Recover(ctx context.Context, id, incarnation string, fencer Fencer) error {
	if fencer == nil {
		return errors.New("cluster: infrastructure fencer required")
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n Node
	var live bool
	err = tx.QueryRowContext(ctx, `SELECT node_id,incarnation,endpoint,capacity,state,heartbeat,heartbeat>clock_timestamp()-$2::interval FROM dynamic_cluster_nodes WHERE node_id=$1 FOR UPDATE`, id, d.timeout().String()).Scan(&n.ID, &n.Incarnation, &n.URL, &n.Capacity, &n.State, &n.Heartbeat, &live)
	if err != nil {
		return err
	}
	if n.Incarnation != incarnation {
		return ErrStale
	}
	if n.State == "fenced" {
		return tx.Commit()
	}
	if live {
		return ErrConflict
	}
	request := FenceRequest{Attempt: uuid.NewString(), Node: n}
	proof, err := fencer.Fence(ctx, request)
	if err != nil {
		return err
	}
	if err = verifyProof(request, proof); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET state='fenced' WHERE node_id=$1 AND incarnation=$2`, id, incarnation); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_fences(fence_id,node_id,incarnation,evidence) VALUES($1,$2,$3,$4)`, request.Attempt, id, incarnation, proof.Evidence); err != nil {
		return err
	}
	return tx.Commit()
}
