package requestlog

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

type testCrypt struct{ cipher.AEAD }

func newTestCrypt(t *testing.T) *testCrypt {
	t.Helper()
	block, err := aes.NewCipher(bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	aead, err := cipher.NewGCM(block)
	require.NoError(t, err)
	return &testCrypt{aead}
}
func (c *testCrypt) Encrypt(plain string) (string, error) {
	nonce := make([]byte, c.NonceSize())
	_, err := rand.Read(nonce)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(c.Seal(nonce, nonce, []byte(plain), nil)), nil
}
func (c *testCrypt) Decrypt(value string) (string, error) {
	p, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(p) < c.NonceSize() {
		return "", errors.New("bad cipher")
	}
	plain, err := c.Open(nil, p[:c.NonceSize()], p[c.NonceSize():], nil)
	return string(plain), err
}

type testStore struct {
	mu      sync.Mutex
	records map[string]Record
	chunks  map[string][]Chunk
	fail    bool
	deleted int
}

func newTestStore() *testStore {
	return &testStore{records: map[string]Record{}, chunks: map[string][]Chunk{}}
}
func (s *testStore) Save(_ context.Context, record Record, source ChunkSource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("database unavailable")
	}
	chunks := []Chunk{}
	if err := source(func(chunk Chunk) error { chunks = append(chunks, chunk); return nil }); err != nil {
		return err
	}
	s.records[record.ID] = record
	s.chunks[record.ID] = chunks
	return nil
}
func (s *testStore) List(_ context.Context, _ Filter) (*List, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := &List{Items: []Record{}}
	for _, record := range s.records {
		result.Items = append(result.Items, record)
	}
	result.Total = int64(len(result.Items))
	return result, nil
}
func (s *testStore) Get(_ context.Context, id string) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &record, nil
}
func (s *testStore) ReadChunks(_ context.Context, id, direction string, emit func(Chunk) error) error {
	s.mu.Lock()
	chunks := append([]Chunk(nil), s.chunks[id]...)
	s.mu.Unlock()
	for _, chunk := range chunks {
		if chunk.Direction == direction {
			if err := emit(chunk); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *testStore) DeleteBefore(_ context.Context, _ time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleted++
	return 0, nil
}
func (s *testStore) Link(_ context.Context, id, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return ErrNotFound
	}
	record.BillingRequestIDs = append(record.BillingRequestIDs, requestID)
	s.records[id] = record
	return nil
}

func testRecorder(t *testing.T) (*Recorder, *testStore) {
	t.Helper()
	store := newTestStore()
	r := NewRecorder(store, nil, newTestCrypt(t), filepath.Join(t.TempDir(), "journals"))
	require.NoError(t, r.UpdateSettings(context.Background(), Settings{Enabled: true}))
	return r, store
}
func completeRecord() Record {
	return Record{Method: "POST", Path: "/v1/messages", Protocol: "http", RequestID: "client:test", Input: BodyInfo{ContentType: "application/json", Complete: true}, Output: BodyInfo{ContentType: "application/json", Complete: true}, Outcome: "success", StatusCode: 200}
}

func TestRequestContentDefaultsAndNoAutomaticDeletion(t *testing.T) {
	store := newTestStore()
	dir := filepath.Join(t.TempDir(), "disabled")
	r := NewRecorder(store, nil, newTestCrypt(t), dir)
	require.Nil(t, r.Begin(completeRecord()))
	_, err := os.Stat(dir)
	require.True(t, os.IsNotExist(err))
	require.Zero(t, r.Settings().RetentionDays)
	require.Zero(t, r.Settings().MaxBodyBytes)
	r.RunOnce(context.Background())
	require.Zero(t, store.deleted)
	require.Error(t, r.UpdateSettings(context.Background(), Settings{RetentionDays: -1}))
	require.Error(t, r.UpdateSettings(context.Background(), Settings{MaxBodyBytes: -1}))
}

func TestRequestContentEncryptedFullBodyAndPreview(t *testing.T) {
	r, store := testRecorder(t)
	record := completeRecord()
	capture := r.Begin(record)
	require.NotNil(t, capture)
	secret := "sk-this-is-a-test-secret-0123456789"
	input := `{"model":"claude-test","accessToken":"` + secret + `","messages":[{"role":"user","content":"password=secret-password\n` + strings.Repeat("full prompt ", 40000) + `"}]}`
	capture.Input([]byte(input))
	capture.Output([]byte(`{"content":[{"type":"text","text":"answer"}],"input_tokens":0}`))
	require.NoError(t, capture.input.Close())
	for _, name := range []string{"input", "metadata"} {
		data, err := os.ReadFile(filepath.Join(capture.dir, name))
		require.NoError(t, err)
		require.NotContains(t, string(data), secret)
		require.NotContains(t, string(data), "full prompt")
	}
	capture.Finish(record)
	r.RunOnce(context.Background())
	require.Equal(t, int64(1), r.Health().Saved)
	require.Len(t, store.records, 1)
	preview, err := r.Preview(context.Background(), capture.ID())
	require.NoError(t, err)
	require.True(t, preview.InputCut)
	require.NotContains(t, preview.Input, secret)
	require.NotContains(t, preview.Input, "secret-password")
	require.Equal(t, "answer", preview.OutputText)
	var full bytes.Buffer
	require.NoError(t, r.ReadBody(context.Background(), capture.ID(), "input", &full))
	require.Greater(t, full.Len(), PreviewBytes)
	require.Equal(t, 40000, strings.Count(full.String(), "full prompt "))
	require.True(t, json.Valid(full.Bytes()))
	require.NotContains(t, full.String(), secret)
	stored, err := r.Get(context.Background(), capture.ID())
	require.NoError(t, err)
	require.Equal(t, "saved", stored.CaptureState)
	require.False(t, stored.Input.Truncated)
	require.Equal(t, int64(len(input)), stored.Input.Bytes)
	for _, chunk := range store.chunks[capture.ID()] {
		require.NotContains(t, chunk.Data, secret)
		require.NotContains(t, chunk.Data, "full prompt")
	}
}

func TestRequestContentGzipInputAndFragmentedSSE(t *testing.T) {
	r, _ := testRecorder(t)
	record := completeRecord()
	record.Input.ContentEncoding = "gzip"
	record.Output.ContentType = "text/event-stream"
	record.Output.Complete = false
	record.Outcome = "incomplete"
	capture := r.Begin(record)
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, err := gz.Write([]byte(`{"model":"gpt-test","api_key":"secret","input":"hello"}`))
	require.NoError(t, err)
	require.NoError(t, gz.Close())
	capture.Input(compressed.Bytes())
	sse := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"
	for _, ch := range []byte(sse) {
		capture.Output([]byte{ch})
	}
	capture.Finish(record)
	r.RunOnce(context.Background())
	preview, err := r.Preview(context.Background(), capture.ID())
	require.NoError(t, err)
	require.Equal(t, "success", preview.Record.Outcome)
	require.True(t, preview.Record.Output.Complete)
	require.Equal(t, "hello", preview.OutputText)
	require.Contains(t, preview.Input, "[REDACTED]")
	require.Empty(t, preview.Record.Input.ContentEncoding)
}

func TestRequestContentFailureAndInterruptedStreams(t *testing.T) {
	for _, test := range []struct {
		body     string
		outcome  string
		complete bool
	}{
		{"data: {\"type\":\"error\",\"error\":{\"message\":\"refused\"}}\n\n", "failed", true},
		{"data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n", "incomplete", false},
		{"data: {\"type\":\"response.incomplete\"}\n\n", "incomplete", false},
	} {
		t.Run(test.outcome+test.body, func(t *testing.T) {
			r, _ := testRecorder(t)
			record := completeRecord()
			record.Output.ContentType = "text/event-stream"
			record.Output.Complete = false
			record.Outcome = "incomplete"
			c := r.Begin(record)
			c.Input([]byte(`{}`))
			c.Output([]byte(test.body))
			c.Finish(record)
			r.RunOnce(context.Background())
			got, err := r.Get(context.Background(), c.ID())
			require.NoError(t, err)
			require.Equal(t, test.outcome, got.Outcome)
			require.Equal(t, test.complete, got.Output.Complete)
		})
	}
}

func TestRequestContentDurableRetryBeyondQueueCapacity(t *testing.T) {
	r, store := testRecorder(t)
	store.fail = true
	for i := 0; i < 40; i++ {
		record := completeRecord()
		c := r.Begin(record)
		c.Input([]byte(`{"input":"preserve"}`))
		c.Output([]byte(`{"output":"ok"}`))
		c.Finish(record)
	}
	r.RunOnce(context.Background())
	require.Equal(t, int64(40), r.Health().Pending)
	require.Empty(t, store.records)
	store.fail = false
	recovered := NewRecorder(store, nil, r.crypt, r.dir)
	recovered.RunOnce(context.Background())
	require.Len(t, store.records, 40)
	require.Equal(t, int64(40), recovered.Health().Saved)
	require.Zero(t, recovered.Health().Pending)
}

func TestRequestContentCrashRecoveryIsExplicitlyPartial(t *testing.T) {
	r, store := testRecorder(t)
	record := completeRecord()
	record.Input.ContentType = "text/plain"
	c := r.Begin(record)
	c.Input([]byte(strings.Repeat("retained\n", 10000)))
	require.NoError(t, c.input.Close())
	require.NoError(t, c.output.Close())
	c.unlock()
	r.active.Delete(c.ID())
	f, err := os.OpenFile(filepath.Join(c.dir, "input"), os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.Write([]byte{0, 0})
	require.NoError(t, err)
	require.NoError(t, f.Close())
	recovered := NewRecorder(store, nil, r.crypt, r.dir)
	recovered.RunOnce(context.Background())
	got, err := recovered.Get(context.Background(), c.ID())
	require.NoError(t, err)
	require.Equal(t, "interrupted", got.Outcome)
	require.Equal(t, "partial", got.CaptureState)
	require.Equal(t, "process_interrupted", got.CaptureError)
	require.False(t, got.Input.Complete)
}

func TestRequestContentConfiguredTruncationNeverLooksComplete(t *testing.T) {
	r, _ := testRecorder(t)
	require.NoError(t, r.UpdateSettings(context.Background(), Settings{Enabled: true, MaxBodyBytes: 32}))
	record := completeRecord()
	c := r.Begin(record)
	c.Input([]byte(`{"input":"` + strings.Repeat("x", 200) + `"}`))
	c.Output([]byte(`{"output":"ok"}`))
	c.Finish(record)
	r.RunOnce(context.Background())
	got, err := r.Get(context.Background(), c.ID())
	require.NoError(t, err)
	require.True(t, got.Input.Truncated)
	require.Equal(t, "partial", got.CaptureState)
	require.False(t, got.Input.Complete)
}

func TestRequestContentWebSocketPerTurnAndBillingLinks(t *testing.T) {
	r, store := testRecorder(t)
	record := completeRecord()
	record.Protocol = "websocket"
	c := r.Begin(record)
	ctx := WithCapture(context.Background(), c)
	ObserveWebSocket(ctx, "input", coderws.MessageText, []byte(`{"type":"response.create","model":"first","input":"hello"}`))
	first := c.BillingCapture()
	ObserveWebSocket(ctx, "output", coderws.MessageText, []byte(`{"type":"response.output_text.delta","delta":"hello"}`))
	ObserveWebSocket(ctx, "output", coderws.MessageText, []byte(`{"type":"response.completed"}`))
	LinkBilling(WithCapture(ctx, first), "wsv2:first")
	ObserveWebSocket(ctx, "input", coderws.MessageText, []byte(`{"type":"response.create","model":"second","input":"retry"}`))
	second := c.BillingCapture()
	ObserveWebSocket(ctx, "output", coderws.MessageText, []byte(`{"type":"error","error":{"message":"refused"}}`))
	LinkBilling(WithCapture(ctx, second), "wsv2:second")
	ObserveWebSocket(ctx, "input", coderws.MessageBinary, []byte{0, 1, 2, 3})
	record.StatusCode = 101
	record.Outcome = "closed"
	c.Finish(record)
	r.RunOnce(context.Background())
	r.RunOnce(context.Background())
	require.Len(t, store.records, 3)
	got, err := r.Preview(context.Background(), first.ID())
	require.NoError(t, err)
	require.Equal(t, "first", got.Record.Model)
	require.Equal(t, "hello", got.OutputText)
	require.Equal(t, []string{"wsv2:first"}, got.Record.BillingRequestIDs)
	failed, err := r.Get(context.Background(), second.ID())
	require.NoError(t, err)
	require.Equal(t, "failed", failed.Outcome)
	require.True(t, failed.Output.Complete)
	require.Equal(t, []string{"wsv2:second"}, failed.BillingRequestIDs)
}

func TestRequestContentMultipartAndBinaryPreserved(t *testing.T) {
	r, _ := testRecorder(t)
	record := completeRecord()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("password", "must-not-leak"))
	require.NoError(t, writer.WriteField("prompt", "draw a cat"))
	part, err := writer.CreateFormFile("image", "image.bin")
	require.NoError(t, err)
	binaryBody := []byte{0, 255, 1, 2, 3}
	_, err = part.Write(binaryBody)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	record.Input.ContentType = writer.FormDataContentType()
	record.Output.ContentType = "audio/wav"
	c := r.Begin(record)
	c.Input(body.Bytes())
	c.Output(binaryBody)
	c.Finish(record)
	r.RunOnce(context.Background())
	var full bytes.Buffer
	require.NoError(t, r.ReadBody(context.Background(), c.ID(), "input", &full))
	require.NotContains(t, full.String(), "must-not-leak")
	require.Contains(t, full.String(), "draw a cat")
	require.True(t, bytes.Contains(full.Bytes(), binaryBody))
	var output bytes.Buffer
	require.NoError(t, r.ReadBody(context.Background(), c.ID(), "output", &output))
	require.Equal(t, binaryBody, output.Bytes())
}

func TestRequestContentIntegrityRejectsTamperAndMissingChunks(t *testing.T) {
	r, store := testRecorder(t)
	record := completeRecord()
	c := r.Begin(record)
	c.Input([]byte(`{"input":"` + strings.Repeat("x", chunkBytes*2) + `"}`))
	c.Output([]byte(`{}`))
	c.Finish(record)
	r.RunOnce(context.Background())
	chunks := append([]Chunk(nil), store.chunks[c.ID()]...)
	last := -1
	for index, chunk := range chunks {
		if chunk.Direction == "input" {
			last = index
		}
	}
	store.chunks[c.ID()] = append(chunks[:last], chunks[last+1:]...)
	require.Error(t, r.ReadBody(context.Background(), c.ID(), "input", io.Discard))
	store.chunks[c.ID()] = chunks
	chunks[0].Data = "tampered"
	require.Error(t, r.ReadBody(context.Background(), c.ID(), "input", io.Discard))
}
