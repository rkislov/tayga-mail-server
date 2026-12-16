package reliability

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/tayga/tms/internal/config"
)

type Disk struct {
	Role      string `json:"role"`
	State     string `json:"state"`
	Available uint64 `json:"available_bytes"`
	Total     uint64 `json:"total_bytes"`
}

type volume struct{ role, path string }

func volumes(cfg *config.Config) []volume {
	v := []volume{{"mail", cfg.Mailstore.Root}, {"logs", filepath.Dir(cfg.Log.File)}}
	if cfg.Storage.Driver == "sqlite" {
		v = append(v, volume{"database", filepath.Dir(cfg.Storage.SQLite.Path)})
	} else if dir := cfg.Reliability.DatabaseDir; dir != "" {
		v = append(v, volume{"database", dir})
	}
	if dir := cfg.Reliability.BackupDir; dir != "" {
		v = append(v, volume{"backups", dir})
	}
	return v
}

// Use integer arithmetic even for volumes near the uint64 limit.
func required(total uint64, cfg config.ReliabilityConfig) uint64 {
	p := uint64(cfg.MinFreePercent)
	return max(cfg.MinFreeBytes, (total/100)*p+(total%100*p+99)/100)
}

func inspectVolume(v volume, cfg config.ReliabilityConfig, low bool) Disk {
	d := Disk{Role: v.role, State: "unavailable"}
	if info, err := os.Stat(v.path); err != nil || !info.IsDir() {
		return d
	}
	free, total, err := diskSpace(v.path)
	if err != nil || total == 0 || free > total {
		return d
	}
	d.Total, d.Available, d.State = total, free, "ok"
	limit := required(total, cfg)
	// Clear a warning only after recovering a margin (5% of the threshold,
	// capped at 256 MiB). This avoids repeated notifications near the limit.
	if low && limit < total {
		limit += min(limit/20, 256<<20, total-limit)
	}
	if free < limit {
		d.State = "low"
	}
	return d
}

func diskProblems(disks []Disk) (string, string) {
	var key, body []string
	for _, disk := range disks {
		if disk.State == "ok" {
			continue
		}
		key = append(key, disk.Role+"="+disk.State)
		role := map[string]string{"mail": "Почта", "database": "База данных", "logs": "Журналы", "backups": "Резервные копии"}[disk.Role]
		state := "мало свободного места"
		if disk.State == "unavailable" {
			state = "каталог недоступен"
		}
		body = append(body, role+" — "+state)
	}
	return strings.Join(key, ","), strings.Join(body, ". ")
}

// BackupSpaceOK uses the same reserve as the disk monitor. An inaccessible
// filesystem cannot be considered a safe place to start a backup.
func BackupSpaceOK(path string, cfg config.ReliabilityConfig) bool {
	return inspectVolume(volume{"backups", path}, cfg, false).State == "ok"
}
