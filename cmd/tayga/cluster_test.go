package main

import "testing"

func TestClusterControlValidatesBeforeOpeningConfig(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"unknown"},
		{"resolve"},
		{"drain", "-node", "backend"},
		{"resume", "-node", "backend"},
		{"retire", "-node", "backend", "-incarnation", "boot"},
		{"reassign", "-batch", "0"},
		{"reassign", "-batch", "1001"},
		{"record-fence", "-node", "backend", "-incarnation", "boot"},
		{"record-fence", "-node", "backend", "-incarnation", "boot", "-evidence", "unverified claim"},
		{"recover", "-node", "backend", "-incarnation", "boot"},
		{"status", "unexpected"},
	} {
		if err := runClusterControl(args); err == nil {
			t.Fatalf("invalid arguments accepted: %v", args)
		}
	}
}
