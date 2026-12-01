package outhook

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// sealer encrypts signing secrets with a key kept in a file beside the state database, not in it:
// a dump, an export or a copy of the database does not give the secrets away. Whoever can read
// can-core's whole volume has both.
type sealer struct {
	path string // "" keeps a key in memory only (tests)

	mu  sync.Mutex
	key []byte
}

var errSealed = errors.New("the signing secret cannot be opened; make a new one")

func (s *sealer) aead() (cipher.AEAD, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key == nil {
		key, err := loadKey(s.path)
		if err != nil {
			return nil, fmt.Errorf("webhook sealing key: %w", err)
		}
		s.key = key
	}
	b, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

// replace puts a new key in the file; everything sealed with the old one can no longer be opened.
// The next use reads the file again, whatever happened here.
func (s *sealer) replace() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key = nil
	if s.path == "" {
		return nil // the next use makes another key
	}
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return err
	}
	if err := writeKey(s.path, fresh); err != nil {
		return fmt.Errorf("webhook sealing key: %w", err)
	}
	return nil
}

// loadKey reads the key file, making it on first use. A file that does not parse is an error and is
// never replaced.
func loadKey(path string) ([]byte, error) {
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, err
	}
	if path == "" {
		return fresh, nil
	}
	b, err := os.ReadFile(path) //nolint:gosec // beside the state database
	if errors.Is(err, fs.ErrNotExist) {
		if err := writeKey(path, fresh); err != nil {
			return nil, err
		}
		return fresh, nil
	}
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != 32 {
		return nil, errors.New("the file does not hold a key")
	}
	return key, nil
}

// writeKey puts the key in place whole and on disk, so that no secret is sealed with a key a crash
// could lose.
func writeKey(path string, key []byte) error {
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // beside the state database
	if err != nil {
		return err
	}
	_, err = f.WriteString(hex.EncodeToString(key) + "\n")
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// seal binds the ciphertext to its subscription, so it cannot be moved to another.
func (s *sealer) seal(secret, id string) (string, error) {
	a, err := s.aead()
	if err != nil {
		return "", err
	}
	return "v1." + base64.RawURLEncoding.EncodeToString(a.Seal(nil, nil, []byte(secret), []byte(id))), nil
}

func (s *sealer) open(sealed, id string) (string, error) {
	enc, ok := strings.CutPrefix(sealed, "v1.")
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if !ok || err != nil {
		return "", errSealed
	}
	a, err := s.aead()
	if err != nil {
		return "", err
	}
	plain, err := a.Open(nil, nil, raw, []byte(id))
	if err != nil {
		return "", errSealed
	}
	return string(plain), nil
}
