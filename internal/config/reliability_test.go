package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReliabilityPolicy(t *testing.T) {
	c := Default()
	r := c.Reliability
	if r.RotateBackups || r.KeepLast != 3 || r.KeepDays != 14 || r.MinFreeBytes != 2<<30 || r.MinFreePercent != 10 {
		t.Fatal(r)
	}
	c.Reliability.RotateBackups = true
	if c.Validate() == nil {
		t.Fatal("missing directory permitted")
	}
	c.Reliability.BackupDir = t.TempDir()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*ReliabilityConfig){
		func(r *ReliabilityConfig) { r.KeepLast = 0 },
		func(r *ReliabilityConfig) { r.KeepDays = -1 },
		func(r *ReliabilityConfig) { r.MinFreePercent = 101 },
		func(r *ReliabilityConfig) { r.MinFreePercent = -1 },
		func(r *ReliabilityConfig) { r.DatabaseDir = "postgres" },
		func(r *ReliabilityConfig) { r.BackupDir = "." },
		func(r *ReliabilityConfig) { r.BackupDir = filepath.VolumeName(r.BackupDir) + string(os.PathSeparator) },
	} {
		copy := *c
		change(&copy.Reliability)
		if copy.Validate() == nil {
			t.Fatalf("bad policy passed validation: %+v", copy.Reliability)
		}
	}
}
