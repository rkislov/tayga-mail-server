package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testVault(t *testing.T) *vault {
	t.Helper()
	v, err := openVault(filepath.Join(t.TempDir(), "local"), "тестовое хранилище", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.lock)
	return v
}

func TestVaultLockAndReopen(t *testing.T) {
	v := testVault(t)
	key := v.key
	const id = "person@example.test/draft"
	data := []byte("Содержимое черновика")
	if err := v.put(id, data); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(v.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != "vault.v1" {
			digest, err := hex.DecodeString(strings.TrimSuffix(name, ".gcm"))
			if err != nil || len(digest) != 32 || !strings.HasSuffix(name, ".gcm") {
				t.Errorf("unexpected filename %q", name)
			}
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
			t.Errorf("permissions on %s: %v", name, info.Mode())
		}
		b, err := os.ReadFile(filepath.Join(v.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, data) || bytes.Contains(b, []byte(id)) || bytes.Contains(b, key) {
			t.Fatalf("plaintext found in %s", name)
		}
	}
	v.lock()
	if !bytes.Equal(key, make([]byte, len(key))) {
		t.Fatal("master key was not cleared")
	}
	if _, err := v.get(id); !errors.Is(err, errLocked) {
		t.Errorf("read while locked: %v", err)
	}
	if err := v.put(id, nil); !errors.Is(err, errLocked) {
		t.Errorf("write while locked: %v", err)
	}
	if err := v.forget(id); !errors.Is(err, errLocked) {
		t.Errorf("delete while locked: %v", err)
	}

	if _, err := openVault(v.dir, "другой пароль", false); !errors.Is(err, errCorrupt) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := openVault(v.dir, "другой пароль", true); err == nil {
		t.Fatal("overwrote an existing vault")
	}
	reopened, err := openVault(v.dir, "тестовое хранилище", false)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.lock()
	if b, err := reopened.get(id); err != nil || !bytes.Equal(b, data) {
		t.Fatalf("reopened record: %q, %v", b, err)
	}
	if err := reopened.forget(id); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.get(id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted record: %v", err)
	}
}

func TestVaultAuthenticatesEachRecord(t *testing.T) {
	v := testVault(t)
	write := func(id string) []byte {
		t.Helper()
		if err := v.put(id, []byte("private")); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(v.path(id))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	first, second := write("a"), write("a")
	if bytes.Equal(first, second) {
		t.Fatal("identical ciphertext after rewrite")
	}
	second[len(second)-1] ^= 1
	for name, raw := range map[string][]byte{"tampered": second, "short": first[:4], "swapped": write("b")} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(v.path("a"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := v.get("a"); !errors.Is(err, errCorrupt) {
				t.Fatalf("corrupted record: %v", err)
			}
		})
	}
}

func TestVaultRequiresTenCharacters(t *testing.T) {
	if _, err := openVault(t.TempDir(), "девятьбук", true); err == nil {
		t.Fatal("accepted a nine-character password")
	}
}
