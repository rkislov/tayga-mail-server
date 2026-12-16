package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/scrypt"
)

// The directory contains a random salt and authenticated records only. File
// names, associated data and encryption keys are bound to each logical record.
type vault struct {
	mu  sync.Mutex
	dir string
	key []byte
}

var errLocked = errors.New("Хранилище закрыто")
var errCorrupt = errors.New("Неверный пароль хранилища или повреждённые данные")

const maxRecord = 32 << 20

func openVault(dir, password string, create bool) (*vault, error) {
	if len([]rune(password)) < 10 || len(password) > 1024 {
		return nil, errors.New("Пароль хранилища должен содержать не менее 10 символов")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, "vault.v1")
	salt, err := os.ReadFile(name)
	if create {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("Хранилище уже существует или недоступно")
		}
		salt = make([]byte, 16)
		if _, err = rand.Read(salt); err != nil {
			return nil, err
		}
	} else if err != nil || len(salt) != 16 {
		return nil, errCorrupt
	}
	key, err := scrypt.Key([]byte(password), salt, 1<<16, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	v := &vault{dir: dir, key: key}
	if create {
		if err = v.put("check", []byte("Tayga Desktop / 1")); err == nil {
			var f *os.File
			f, err = os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err == nil {
				_, err = f.Write(salt)
				if err == nil {
					err = f.Sync()
				}
				f.Close()
			}
		}
	} else {
		b, e := v.get("check")
		if e != nil || string(b) != "Tayga Desktop / 1" {
			err = errCorrupt
		}
	}
	if err != nil {
		v.lock()
		return nil, err
	}
	return v, nil
}
func (v *vault) lock() { v.mu.Lock(); defer v.mu.Unlock(); clear(v.key); v.key = nil }
func (v *vault) sum(s string) []byte {
	h := hmac.New(sha256.New, v.key)
	io.WriteString(h, s)
	return h.Sum(nil)
}
func (v *vault) path(id string) string {
	return filepath.Join(v.dir, hex.EncodeToString(v.sum("path/"+id))+".gcm")
}
func (v *vault) aead(id string) cipher.AEAD {
	key := v.sum("data/" + id)
	defer clear(key)
	c, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCMWithRandomNonce(c)
	return g
}
func (v *vault) put(id string, data []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return errLocked
	}
	if len(data) > maxRecord {
		return errors.New("Запись превышает лимит хранилища 32 МиБ")
	}
	buf := v.aead(id).Seal(nil, nil, data, []byte("Tayga v1/"+id))
	f, e := os.CreateTemp(v.dir, ".writing-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(buf); e == nil {
		e = f.Sync()
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), v.path(id))
}
func (v *vault) get(id string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return nil, errLocked
	}
	f, err := os.Open(v.path(id))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRecord+29))
	if err != nil {
		return nil, err
	}
	if len(b) > maxRecord+28 {
		return nil, errCorrupt
	}
	data, err := v.aead(id).Open(nil, nil, b, []byte("Tayga v1/"+id))
	if err != nil {
		return nil, errCorrupt
	}
	return data, nil
}
func (v *vault) forget(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return errLocked
	}
	err := os.Remove(v.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
func (v *vault) save(id string, x any) error {
	b, e := json.Marshal(x)
	if e != nil {
		return e
	}
	return v.put(id, b)
}
func (v *vault) load(id string, x any) error {
	b, e := v.get(id)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, x)
}
