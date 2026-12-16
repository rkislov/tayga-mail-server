package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// BackupMount is an operator-prepared backup location. Browser clients
// can select its ID but cannot supply paths or credentials.
type BackupMount struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
	Dir  string `yaml:"dir"`
}

var mountID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ReliabilityConfig is bootstrap-only. In particular a web settings update
// must never be able to change which files the service is allowed to prune.
type ReliabilityConfig struct {
	BackupMounts   []BackupMount `yaml:"backup_mounts"`
	BackupDir      string        `yaml:"backup_dir"`
	DatabaseDir    string        `yaml:"database_dir"`
	RotateBackups  bool          `yaml:"rotate_backups"`
	KeepLast       int           `yaml:"keep_last"`
	KeepDays       int           `yaml:"keep_days"`
	MinFreeBytes   uint64        `yaml:"min_free_bytes"`
	MinFreePercent int           `yaml:"min_free_percent"`
}

func (r ReliabilityConfig) validate() error {
	if r.MinFreePercent < 0 || r.MinFreePercent > 100 {
		return fmt.Errorf("reliability.min_free_percent must be 0..100")
	}
	if r.KeepDays < 0 || r.KeepDays > 36500 || r.KeepLast < 0 || (r.RotateBackups && r.KeepLast < 1) {
		return fmt.Errorf("reliability requires keep_days in 0..36500 and keep_last >= 1 when rotating")
	}
	if r.RotateBackups && r.BackupDir == "" {
		return fmt.Errorf("reliability.backup_dir required for automatic rotation")
	}
	for key, path := range map[string]string{"backup_dir": r.BackupDir, "database_dir": r.DatabaseDir} {
		if path != "" && (!filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) || (key == "backup_dir" && filepath.Dir(path) == path)) {
			return fmt.Errorf("reliability.%s must be a clean absolute directory path below the filesystem root", key)
		}
	}
	ids, dirs := map[string]bool{"local": true}, map[string]bool{r.BackupDir: true}
	for _, m := range r.BackupMounts {
		if !mountID.MatchString(m.ID) || ids[m.ID] || strings.TrimSpace(m.Name) == "" || len(m.Name) > 128 || strings.ContainsAny(m.Name, "\r\n\x00") {
			return fmt.Errorf("reliability.backup_mounts requires unique lower-case IDs and display names")
		}
		if dirs[m.Dir] || !filepath.IsAbs(m.Dir) || filepath.Clean(m.Dir) != m.Dir || filepath.Dir(m.Dir) == m.Dir || strings.ContainsRune(m.Dir, 0) {
			return fmt.Errorf("reliability.backup_mounts requires distinct clean absolute paths below the filesystem root")
		}
		ids[m.ID], dirs[m.Dir] = true, true
	}
	return nil
}
