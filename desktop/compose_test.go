package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Reuse the test executable as a local adapter on all desktop platforms.
// Nothing is written to disk by the adapter or passed as a command argument.
func TestMain(m *testing.M) {
	if os.Getenv("TAYGA_DESKTOP_TEST_SCANNER") == "1" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil || len(os.Args) != 1 || os.Getenv("TAYGA_FILENAME") != "файл.bin" || string(data) != "sample\x00\xff" {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestScanAttachment(t *testing.T) {
	file := fileData{Name: filepath.Join("folder", "файл.bin"), Data: []byte("sample\x00\xff")}
	t.Setenv("TAYGA_KES_ADAPTER", "")
	if err := scan(t.Context(), file); err != nil {
		t.Fatalf("unconfigured scanner: %v", err)
	}
	for _, adapter := range []string{"relative", filepath.Join(t.TempDir(), "missing")} {
		t.Setenv("TAYGA_KES_ADAPTER", adapter)
		if err := scan(t.Context(), file); err == nil {
			t.Errorf("accepted unavailable adapter %q", adapter)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAYGA_DESKTOP_TEST_SCANNER", "1")
	t.Setenv("TAYGA_KES_ADAPTER", exe)
	if err := scan(t.Context(), file); err != nil {
		t.Fatalf("adapter rejected clean data: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := scan(ctx, file); err == nil {
		t.Fatal("cancelled scan authorized the attachment")
	}
	file.Data = []byte("blocked")
	if err := scan(t.Context(), file); err == nil {
		t.Fatal("ignored nonzero scanner exit")
	}
}
