// Package secret provides the key SipFleet uses to encrypt passwords it
// saves, such as the SIP password of each phone.
//
// The key comes from SIPFLEET_SECRET_KEY when it is set. Otherwise SipFleet
// keeps a random key in a file in its data directory, creating it on first
// start. Losing that file means saved passwords must be entered again, so
// back it up with the database.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// minLen is the shortest secret key SipFleet accepts from the environment.
const minLen = 16

// Key is 32 bytes of key material, ready for AES-256-GCM.
type Key [32]byte

// Source says where the key came from, for the startup log.
type Source string

const (
	FromEnv       Source = "environment"
	FromFile      Source = "file"
	GeneratedFile Source = "generated"
)

// Load returns the key from envValue when it is not empty; otherwise it
// reads the key file at path, creating the file (and its folder) with a new
// random key if it does not exist yet. The file is written with mode 0600.
func Load(envValue, path string) (Key, Source, error) {
	if envValue != "" {
		if len(envValue) < minLen {
			return Key{}, "", fmt.Errorf("SIPFLEET_SECRET_KEY must be at least %d characters", minLen)
		}
		return derive(envValue), FromEnv, nil
	}

	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		text := strings.TrimSpace(string(raw))
		if len(text) < minLen {
			return Key{}, "", fmt.Errorf("secret key file %s is too short", path)
		}
		return derive(text), FromFile, nil
	case !errors.Is(err, fs.ErrNotExist):
		return Key{}, "", fmt.Errorf("read secret key: %w", err)
	}

	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Key{}, "", fmt.Errorf("generate secret key: %w", err)
	}
	text := hex.EncodeToString(b[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Key{}, "", fmt.Errorf("create data folder: %w", err)
	}
	// O_EXCL: never overwrite a key another process wrote meanwhile.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Key{}, "", fmt.Errorf("write secret key: %w", err)
	}
	if _, err := f.WriteString(text + "\n"); err != nil {
		f.Close()
		return Key{}, "", fmt.Errorf("write secret key: %w", err)
	}
	if err := f.Close(); err != nil {
		return Key{}, "", fmt.Errorf("write secret key: %w", err)
	}
	return derive(text), GeneratedFile, nil
}

// derive turns any text key into 32 bytes of key material.
func derive(text string) Key { return sha256.Sum256([]byte(text)) }

// Seal encrypts text with AES-256-GCM and returns nonce||ciphertext.
func (k Key) Seal(text string) ([]byte, error) {
	gcm, err := k.gcm()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(text), nil), nil
}

// ErrWrongKey means a saved value can't be read with this key, usually
// because the key file was lost or SIPFLEET_SECRET_KEY changed.
var ErrWrongKey = errors.New("saved password can't be decrypted: the secret key changed")

// Open reverses Seal.
func (k Key) Open(b []byte) (string, error) {
	gcm, err := k.gcm()
	if err != nil {
		return "", err
	}
	if len(b) < gcm.NonceSize() {
		return "", ErrWrongKey
	}
	out, err := gcm.Open(nil, b[:gcm.NonceSize()], b[gcm.NonceSize():], nil)
	if err != nil {
		return "", ErrWrongKey
	}
	return string(out), nil
}

func (k Key) gcm() (cipher.AEAD, error) {
	blk, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}
