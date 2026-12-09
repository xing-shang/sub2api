package requestlog

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const contentCipherPrefix = "request-content:v1:"

// PersistentEncryptor owns a recording-only key in the persistent data directory.
// Login and TOTP key changes must not make archived request bodies unreadable.
type PersistentEncryptor struct {
	mu   sync.Mutex
	dir  string
	aead cipher.AEAD
}

func NewPersistentEncryptor(dir string) *PersistentEncryptor {
	return &PersistentEncryptor{dir: dir}
}

func (e *PersistentEncryptor) Prepare(allowCreate bool) error {
	_, err := e.load(allowCreate)
	return err
}

func (e *PersistentEncryptor) load(allowCreate bool) (cipher.AEAD, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.aead != nil {
		return e.aead, nil
	}
	key, err := e.readKey()
	if errors.Is(err, os.ErrNotExist) && allowCreate {
		key, err = e.createKey()
	}
	if err != nil {
		return nil, errors.New("request content encryption key is unavailable")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("request content encryption key is invalid")
	}
	e.aead, err = cipher.NewGCM(block)
	return e.aead, err
}

func (e *PersistentEncryptor) readKey() ([]byte, error) {
	dir, err := os.Lstat(e.dir)
	if err != nil {
		return nil, err
	}
	if !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("request content key directory is not private")
	}
	path := filepath.Join(e.dir, "master.key")
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() != 32 {
		return nil, errors.New("request content key file is invalid")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	key, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(key) != 32 {
		return nil, errors.New("request content key file is invalid")
	}
	return key, nil
}

func (e *PersistentEncryptor) createKey() ([]byte, error) {
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		unlock, acquired, err := lockJournal(e.dir)
		if err != nil {
			return nil, err
		}
		if acquired {
			defer unlock()
			break
		}
		if time.Now().After(deadline) {
			return nil, errors.New("request content key initialization is busy")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// A concurrent process may have initialized the key while we waited. Never
	// replace an existing key, including an invalid or unreadable one.
	if key, err := e.readKey(); !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(e.dir, ".master-key-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(key); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(f.Name(), filepath.Join(e.dir, "master.key")); err != nil {
		return nil, err
	}
	dir, err := os.Open(e.dir)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return nil, err
	}
	return e.readKey()
}

func (e *PersistentEncryptor) Encrypt(plaintext string) (string, error) {
	aead, err := e.load(false)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), []byte(contentCipherPrefix))
	return contentCipherPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func (e *PersistentEncryptor) Decrypt(ciphertext string) (string, error) {
	if !strings.HasPrefix(ciphertext, contentCipherPrefix) {
		return "", errors.New("invalid request content ciphertext")
	}
	aead, err := e.load(false)
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, contentCipherPrefix))
	if err != nil || len(data) < aead.NonceSize()+aead.Overhead() {
		return "", errors.New("invalid request content ciphertext")
	}
	plain, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], []byte(contentCipherPrefix))
	if err != nil {
		return "", errors.New("request content decryption failed")
	}
	return string(plain), nil
}
