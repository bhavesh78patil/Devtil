// Package vault encrypts the credentials Devtil saves, with a key that the
// operating system keeps: the login keychain on macOS, data protection on
// Windows, the secret service on Linux.
//
// This guards the files: a backup, a synced folder, a copy that ends up
// somewhere, a tool that reads them. It does not guard against a program that
// runs as the same user, which can ask the system for the key as Devtil does.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
)

// keeper is where the system keeps a key. wrapped is for a system that hands
// back an encrypted key to store rather than storing it.
type keeper interface {
	name() string
	available() error
	put(id string, key []byte) (wrapped []byte, err error)
	get(id string, wrapped []byte) ([]byte, error)
	del(id string) error
}

type file struct {
	On      bool   `json:"on"`
	ID      string `json:"id,omitempty"`
	Wrapped []byte `json:"wrapped,omitempty"`
}

// Vault is the encryption of one data directory.
type Vault struct {
	path string
	keep keeper

	mu    sync.Mutex
	set   file
	known bool // the developer or Devtil has decided before
	key   []byte
	tried time.Time // of the last failure, not to ask over and over
	err   error
}

var (
	allMu sync.Mutex
	all   = map[string]*Vault{}
)

// For returns the vault of a data directory.
func For(dir string) *Vault {
	if a, err := filepath.Abs(dir); err == nil {
		dir = a
	}
	allMu.Lock()
	defer allMu.Unlock()
	v := all[dir]
	if v == nil {
		v = &Vault{path: filepath.Join(dir, "vault.json"), keep: system}
		all[dir] = v
	}
	v.mu.Lock()
	v.load()
	v.mu.Unlock()
	return v
}

// load reads the settings: another Devtil process may have changed them.
func (v *Vault) load() {
	raw, err := os.ReadFile(v.path)
	var f file
	if err != nil || json.Unmarshal(raw, &f) != nil {
		v.known = v.known && !errors.Is(err, os.ErrNotExist)
		if !v.known {
			v.set, v.key = file{}, nil
		}
		return
	}
	if f.ID != v.set.ID {
		v.key, v.err, v.tried = nil, nil, time.Time{}
	}
	v.set, v.known = f, true
}

func (v *Vault) save(f file) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := WriteFile(v.path, raw); err != nil {
		return err
	}
	v.set, v.known = f, true
	return nil
}

// WriteFile replaces a private file, so that there is always a whole one.
func WriteFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func (v *Vault) On() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.set.On
}

// Status is what the UI shows.
type Status struct {
	On        bool   `json:"on"`
	Available bool   `json:"available"`
	Where     string `json:"where"`
	Error     string `json:"error,omitempty"`
}

func (v *Vault) Status() Status {
	v.mu.Lock()
	defer v.mu.Unlock()
	s := Status{On: v.set.On, Where: v.keep.name()}
	if err := v.keep.available(); err != nil {
		s.Error = err.Error()
	} else {
		s.Available = true
	}
	if v.set.On {
		if _, err := v.secret(v.set.ID); err != nil {
			s.Error = err.Error()
		}
	} else if v.err != nil && s.Error == "" {
		s.Error = v.err.Error()
	}
	return s
}

// secret returns the key; the caller holds mu.
func (v *Vault) secret(id string) ([]byte, error) {
	if id == "" || id != v.set.ID {
		return nil, errors.New("this was encrypted with another key")
	}
	if v.key != nil {
		return v.key, nil
	}
	if v.err != nil && time.Since(v.tried) < 15*time.Second {
		return nil, v.err
	}
	k, err := v.keep.get(id, v.set.Wrapped)
	if err == nil && len(k) != 32 {
		err = errors.New("the key there is not Devtil's")
	}
	if err != nil {
		v.tried, v.err = time.Now(), fmt.Errorf("%s did not give Devtil its key: %w", v.keep.name(), err)
		return nil, v.err
	}
	v.key, v.err = k, nil
	return k, nil
}

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func (v *Vault) seal(s string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := v.secret(v.set.ID)
	if err != nil {
		return "", fmt.Errorf("a password cannot be saved encrypted: %w", err)
	}
	a, err := gcm(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return Prefix + v.set.ID + ":" + base64.StdEncoding.EncodeToString(a.Seal(nonce, nonce, []byte(s), []byte(v.set.ID))), nil
}

func (v *Vault) open(s string) (string, error) {
	id, data, ok := strings.Cut(strings.TrimPrefix(s, Prefix), ":")
	raw, err := base64.StdEncoding.DecodeString(data)
	if !ok || err != nil {
		return "", errors.New("not an encrypted value")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := v.secret(id)
	if err != nil {
		return "", err
	}
	a, err := gcm(key)
	if err != nil {
		return "", err
	}
	if len(raw) < a.NonceSize() {
		return "", errors.New("not an encrypted value")
	}
	out, err := a.Open(nil, raw[:a.NonceSize()], raw[a.NonceSize():], []byte(id))
	return string(out), err
}

// Decided reports whether encryption was switched on or off before.
func (v *Vault) Decided() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.known
}

// Enable makes a key, has the system keep it, and makes sure that it gives it
// back. Files are encrypted by apply, which is also called to undo it all.
func (v *Vault) Enable(apply func() error) error {
	v.mu.Lock()
	if v.set.On {
		v.mu.Unlock()
		return apply()
	}
	err := func() error {
		if err := v.keep.available(); err != nil {
			return err
		}
		id, key := make([]byte, 8), make([]byte, 32)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		if _, err := rand.Read(key); err != nil {
			return err
		}
		f := file{On: true, ID: hex.EncodeToString(id)}
		var err error
		if f.Wrapped, err = v.keep.put(f.ID, key); err != nil {
			return fmt.Errorf("%s did not take the key: %w", v.keep.name(), err)
		}
		back, err := v.keep.get(f.ID, f.Wrapped)
		if err != nil || !bytes.Equal(back, key) {
			v.keep.del(f.ID)
			return fmt.Errorf("%s did not give the key back (%v)", v.keep.name(), err)
		}
		if err := v.save(f); err != nil {
			v.keep.del(f.ID)
			return err
		}
		v.key = key
		return nil
	}()
	v.err = err
	v.mu.Unlock()
	if err != nil {
		return err
	}
	return apply()
}

// Disable has everything decrypted by apply and then forgets the key. If that
// does not work encryption stays on.
func (v *Vault) Disable(apply func() error) error {
	v.mu.Lock()
	was := v.set
	if was.On {
		if _, err := v.secret(was.ID); err != nil {
			v.mu.Unlock()
			return err
		}
	}
	off := was
	off.On = false
	err := v.save(off)
	v.mu.Unlock()
	if err != nil || !was.On {
		return err
	}
	if err := apply(); err != nil {
		v.mu.Lock()
		defer v.mu.Unlock()
		return errors.Join(err, v.save(was))
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.save(file{}); err != nil {
		return err
	}
	v.key = nil
	return v.keep.del(was.ID)
}

// Refile brings a file in line with the setting: encrypted or not. It is
// replaced only by something that reads back the same.
func (v *Vault) Refile(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !json.Valid(raw) {
		return nil // damaged already, and not made worse
	}
	out, err := v.SealJSON(raw)
	if err != nil {
		return err
	}
	if !v.On() && bytes.Contains(out, []byte(`"`+Prefix)) {
		return fmt.Errorf("%s has passwords that cannot be decrypted", filepath.Base(path))
	}
	if bytes.Equal(out, raw) {
		return nil
	}
	var a, b any
	if json.Unmarshal(v.OpenJSON(raw), &a) != nil || json.Unmarshal(v.OpenJSON(out), &b) != nil || !reflect.DeepEqual(a, b) {
		return fmt.Errorf("%s would not read back the same, so it was left alone", filepath.Base(path))
	}
	return WriteFile(path, out)
}
