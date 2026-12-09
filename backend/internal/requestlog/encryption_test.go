package requestlog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRequestContentPersistentEncryptionRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	first := NewPersistentEncryptor(dir)
	require.NoError(t, first.Prepare(true))
	sealed, err := first.Encrypt("retained input and output")
	require.NoError(t, err)
	require.NotContains(t, sealed, "retained input")
	keyBefore, err := os.ReadFile(filepath.Join(dir, "master.key"))
	require.NoError(t, err)
	require.Len(t, keyBefore, 32)
	info, err := os.Stat(filepath.Join(dir, "master.key"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	second := NewPersistentEncryptor(dir)
	plain, err := second.Decrypt(sealed)
	require.NoError(t, err)
	require.Equal(t, "retained input and output", plain)
	keyAfter, err := os.ReadFile(filepath.Join(dir, "master.key"))
	require.NoError(t, err)
	require.Equal(t, keyBefore, keyAfter)
	other := NewPersistentEncryptor(filepath.Join(t.TempDir(), "other"))
	require.NoError(t, other.Prepare(true))
	_, err = other.Decrypt(sealed)
	require.Error(t, err)
	_, err = second.Decrypt(sealed[:len(sealed)-2] + "AA")
	require.Error(t, err)
}

func TestRequestContentPersistentEncryptionConcurrentInitialization(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	const processes = 12
	results := make(chan string, processes)
	errors := make(chan error, processes)
	var group sync.WaitGroup
	for range processes {
		group.Add(1)
		go func() {
			defer group.Done()
			crypt := NewPersistentEncryptor(dir)
			if err := crypt.Prepare(true); err != nil {
				errors <- err
				return
			}
			sealed, err := crypt.Encrypt("same persistent key")
			if err != nil {
				errors <- err
				return
			}
			results <- sealed
		}()
	}
	group.Wait()
	close(results)
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	reader := NewPersistentEncryptor(dir)
	count := 0
	for sealed := range results {
		plain, err := reader.Decrypt(sealed)
		require.NoError(t, err)
		require.Equal(t, "same persistent key", plain)
		count++
	}
	require.Equal(t, processes, count)
}

func TestRequestContentPersistentEncryptionNeverReplacesInvalidKey(t *testing.T) {
	for _, kind := range []string{"short", "public", "symlink", "missing"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "keys")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			path := filepath.Join(dir, "master.key")
			original := bytes.Repeat([]byte{42}, 32)
			switch kind {
			case "short":
				original = []byte("incomplete")
				require.NoError(t, os.WriteFile(path, original, 0o600))
			case "public":
				require.NoError(t, os.WriteFile(path, original, 0o644))
			case "symlink":
				target := filepath.Join(t.TempDir(), "target")
				require.NoError(t, os.WriteFile(target, original, 0o600))
				require.NoError(t, os.Symlink(target, path))
			}
			crypt := NewPersistentEncryptor(dir)
			require.Error(t, crypt.Prepare(kind != "missing"))
			if kind == "missing" {
				_, err := os.Stat(path)
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				actual, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, original, actual)
			}
		})
	}
}

func TestRequestContentPersistentKeyMissingWithArchiveDisallowsEnablement(t *testing.T) {
	dir := t.TempDir()
	store := &testStore{records: map[string]Record{}, chunks: map[string][]Chunk{}}
	crypt := NewPersistentEncryptor(filepath.Join(dir, "keys"))
	first := NewRecorder(store, nil, crypt, filepath.Join(dir, "journal"))
	require.NoError(t, first.UpdateSettings(context.Background(), Settings{Enabled: true}))
	capture := first.Begin(Record{Method: "POST", Path: "/v1/responses", Input: BodyInfo{ContentType: "application/json"}})
	require.NotNil(t, capture)
	capture.Input([]byte(`{"input":"retained"}`))
	capture.Output([]byte(`{"output":"retained"}`))
	capture.Finish(Record{StatusCode: 200, Outcome: "success", FinishedAt: time.Now(), Input: BodyInfo{ContentType: "application/json", Complete: true}, Output: BodyInfo{ContentType: "application/json", Complete: true}})
	first.RunOnce(context.Background())
	require.Len(t, store.records, 1)
	require.NoError(t, os.Remove(filepath.Join(dir, "keys", "master.key")))
	second := NewRecorder(store, nil, NewPersistentEncryptor(filepath.Join(dir, "keys")), filepath.Join(dir, "journal"))
	require.Error(t, second.UpdateSettings(context.Background(), Settings{Enabled: true}))
	require.False(t, second.Settings().Enabled)
	require.Equal(t, "encryption_key_unavailable", second.Health().LastError)
	_, err := os.Stat(filepath.Join(dir, "keys", "master.key"))
	require.ErrorIs(t, err, os.ErrNotExist)
}
