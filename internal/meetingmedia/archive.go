// SPDX-License-Identifier: Apache-2.0
package meetingmedia

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

// An archive is bound to the tenant and the authenticated meeting owner,
// independently of the ephemeral WebRTC session and of coordinator changes.
// ArchiveRecoveryHeader distinguishes a salvaged prefix from a complete part.
const ArchiveRecoveryHeader = "X-Tayga-Salvaged"

type RestoreCapture struct {
	Scope   string `json:"scope"`
	GroupID string `json:"group_id"`
	Part    int    `json:"part"`
}

const ArchiveDigestHeader = "X-Tayga-Archive-Digest"
const ArchiveScopeHeader = "X-Tayga-Archive-Scope"
const MaxArchiveParts = 1024
const MaxArchiveFiles = 505

func ArchiveScope(tenant, owner, room string) string {
	data, _ := json.Marshal([3]string{tenant, owner, room})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ValidArchiveScope(scope string) bool {
	if len(scope) != 64 {
		return false
	}
	_, err := hex.DecodeString(scope)
	return err == nil && scope == strings.ToLower(scope)
}

func ArchiveID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u != uuid.Nil && id == u.String()
}

func ArchiveFileName(name string) bool {
	switch name {
	case "conference.mp4", "screen.mp4", "mix.wav", "mix.m4a", "transcript.txt", "minutes.txt":
		return true
	}
	return len(name) == 44 && strings.HasPrefix(name, "mic-") && (name[40:] == ".wav" || name[40:] == ".m4a") && ArchiveID(name[4:40])
}

func ArchiveContentType(name string) string {
	switch {
	case name == "transcript.txt" || name == "minutes.txt":
		return "text/plain; charset=utf-8"
	case strings.HasSuffix(name, ".m4a"):
		return "audio/mp4"
	case strings.HasSuffix(name, ".wav"):
		return "audio/wav"
	case strings.HasSuffix(name, ".mp4"):
		return "video/mp4"
	default:
		return "application/octet-stream"
	}
}

type ArchiveFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}
type ArchivePart struct {
	Salvaged   bool          `json:"salvaged,omitempty"`
	Replica    string        `json:"replica,omitempty"`
	Recovered  bool          `json:"recovered,omitempty"`
	ID         string        `json:"id"`
	GroupID    string        `json:"group_id"`
	Part       int           `json:"part"`
	Automatic  bool          `json:"automatic,omitempty"`
	Started    time.Time     `json:"started"`
	DurationMS int64         `json:"duration_ms"`
	Files      []ArchiveFile `json:"files"`
}
type ArchiveList struct {
	Recordings []ArchivePart `json:"recordings"`
	Partial    bool          `json:"partial"`
}

func (p ArchivePart) Valid() bool {
	if p.Replica != "" && p.Replica != "pending" && p.Replica != "verified" {
		return false
	}
	if !ArchiveID(p.ID) || !ArchiveID(p.GroupID) || p.Part < 1 || p.Part > MaxArchiveParts || (p.Part == 1) != (p.ID == p.GroupID) || p.Started.IsZero() || p.DurationMS < 1 || len(p.Files) == 0 || len(p.Files) > MaxArchiveFiles {
		return false
	}
	seen := map[string]bool{}
	for _, f := range p.Files {
		if !ArchiveFileName(f.Name) || seen[f.Name] || f.Size <= 0 {
			return false
		}
		seen[f.Name] = true
	}
	return seen["conference.mp4"]
}
