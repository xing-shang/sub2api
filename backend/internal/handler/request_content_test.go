package handler

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/requestlog"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestContentKnownLengthWithoutExtraEOFRead(t *testing.T) {
	r, _ := contentRecorder(t)
	engine := gin.New()
	engine.Use(RequestContentMiddleware(r))
	engine.POST("/v1/responses", func(c *gin.Context) {
		body := make([]byte, len(`{"input":"unchanged"}`))
		n, err := c.Request.Body.Read(body)
		require.NoError(t, err)
		require.Equal(t, len(body), n)
		// Decompression and protocol adapters can replace this length later.
		c.Request.ContentLength = -1
		c.JSON(200, gin.H{"output": "unchanged"})
	})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"input":"unchanged"}`)))
	r.RunOnce(context.Background())
	record, err := r.Get(context.Background(), w.Header().Get("X-Sub2API-Request-Content-ID"))
	require.NoError(t, err)
	require.True(t, record.Input.Complete)
	require.Equal(t, "saved", record.CaptureState)
}

func TestRequestContentTerminalSSEBeforeClientClosure(t *testing.T) {
	for _, completed := range []bool{false, true} {
		t.Run(map[bool]string{false: "early_cancel", true: "completed_then_closed"}[completed], func(t *testing.T) {
			r, _ := contentRecorder(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			engine := gin.New()
			engine.Use(RequestContentMiddleware(r))
			engine.POST("/v1/responses", func(c *gin.Context) {
				_, err := io.ReadAll(c.Request.Body)
				require.NoError(t, err)
				c.Header("Content-Type", "text/event-stream")
				c.Writer.WriteString("data: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\n")
				if completed {
					c.Writer.WriteString("data: {\"type\":\"response.completed\"}\n\n")
				}
				c.Writer.Flush()
				cancel()
			})
			w := httptest.NewRecorder()
			request := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{}`)).WithContext(ctx)
			engine.ServeHTTP(w, request)
			r.RunOnce(context.Background())
			record, err := r.Get(context.Background(), w.Header().Get("X-Sub2API-Request-Content-ID"))
			require.NoError(t, err)
			if completed {
				require.True(t, record.Output.Complete)
				require.Equal(t, "success", record.Outcome)
				require.Equal(t, "saved", record.CaptureState)
			} else {
				require.False(t, record.Output.Complete)
				require.Equal(t, "canceled", record.Outcome)
				require.Equal(t, "partial", record.CaptureState)
			}
		})
	}
}

type contentTestCrypt struct{ cipher.AEAD }

func (c *contentTestCrypt) Encrypt(plain string) (string, error) {
	nonce := make([]byte, c.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(c.Seal(nonce, nonce, []byte(plain), nil)), nil
}
func (c *contentTestCrypt) Decrypt(value string) (string, error) {
	p, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(p) < c.NonceSize() {
		return "", errors.New("bad cipher")
	}
	plain, err := c.Open(nil, p[:c.NonceSize()], p[c.NonceSize():], nil)
	return string(plain), err
}

type contentTestStore struct {
	mu      sync.Mutex
	records map[string]requestlog.Record
	chunks  map[string][]requestlog.Chunk
}

func (s *contentTestStore) Save(_ context.Context, record requestlog.Record, source requestlog.ChunkSource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	chunks := []requestlog.Chunk{}
	if err := source(func(c requestlog.Chunk) error { chunks = append(chunks, c); return nil }); err != nil {
		return err
	}
	s.records[record.ID] = record
	s.chunks[record.ID] = chunks
	return nil
}
func (s *contentTestStore) List(_ context.Context, _ requestlog.Filter) (*requestlog.List, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &requestlog.List{Items: []requestlog.Record{}}
	for _, v := range s.records {
		r.Items = append(r.Items, v)
	}
	r.Total = int64(len(r.Items))
	return r, nil
}
func (s *contentTestStore) Get(_ context.Context, id string) (*requestlog.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.records[id]
	if !ok {
		return nil, requestlog.ErrNotFound
	}
	return &v, nil
}
func (s *contentTestStore) ReadChunks(_ context.Context, id, direction string, emit func(requestlog.Chunk) error) error {
	s.mu.Lock()
	all := append([]requestlog.Chunk(nil), s.chunks[id]...)
	s.mu.Unlock()
	for _, chunk := range all {
		if chunk.Direction == direction {
			if err := emit(chunk); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *contentTestStore) DeleteBefore(_ context.Context, _ time.Time) (int64, error) { return 0, nil }
func (s *contentTestStore) Link(_ context.Context, id, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.records[id]
	if !ok {
		return requestlog.ErrNotFound
	}
	v.BillingRequestIDs = append(v.BillingRequestIDs, requestID)
	s.records[id] = v
	return nil
}

func contentRecorder(t *testing.T) (*requestlog.Recorder, *contentTestStore) {
	t.Helper()
	block, err := aes.NewCipher(bytes.Repeat([]byte{8}, 32))
	require.NoError(t, err)
	aead, err := cipher.NewGCM(block)
	require.NoError(t, err)
	store := &contentTestStore{records: map[string]requestlog.Record{}, chunks: map[string][]requestlog.Chunk{}}
	r := requestlog.NewRecorder(store, nil, &contentTestCrypt{aead}, filepath.Join(t.TempDir(), "content"))
	require.NoError(t, r.UpdateSettings(context.Background(), requestlog.Settings{Enabled: true}))
	return r, store
}

func TestRequestContentMiddlewareAllPlatformsAndProtocols(t *testing.T) {
	platforms := []string{"anthropic", "openai", "workbuddy", "gemini", "antigravity", "grok", "kimi", "zhipu", "deepseek", "minimax", "opencode_go", "typesafe", "command_code", "cline", "ollama_cloud"}
	paths := []string{"/v1/messages", "/v1/responses", "/v1/chat/completions", "/v1beta/models/gemini:streamGenerateContent", "/backend-api/codex/responses", "/responses", "/antigravity/v1/messages", "/v1/images/generations", "/v1/tts"}
	for _, platform := range platforms {
		t.Run(platform, func(t *testing.T) {
			r, _ := contentRecorder(t)
			engine := gin.New()
			engine.Use(RequestContentMiddleware(r), middleware.ClientRequestID())
			for _, path := range paths {
				engine.POST(path, func(c *gin.Context) {
					c.Set(requestContentPlatformKey, platform)
					body, err := io.ReadAll(c.Request.Body)
					require.NoError(t, err)
					require.JSONEq(t, `{"input":"unchanged"}`, string(body))
					c.Header("Content-Type", "application/json")
					c.Writer.WriteString(`{"output":"unchanged"}`)
				})
			}
			for _, path := range paths {
				response := httptest.NewRecorder()
				request := httptest.NewRequest("POST", path, strings.NewReader(`{"input":"unchanged"}`))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer secret-header")
				engine.ServeHTTP(response, request)
				require.Equal(t, 200, response.Code)
				require.Equal(t, `{"output":"unchanged"}`, response.Body.String())
				r.RunOnce(context.Background())
				id := response.Header().Get("X-Sub2API-Request-Content-ID")
				record, err := r.Get(context.Background(), id)
				require.NoError(t, err)
				require.Equal(t, platform, record.Platform)
				require.Equal(t, path, record.Path)
				require.Equal(t, "saved", record.CaptureState)
				encoded, err := json.Marshal(record)
				require.NoError(t, err)
				require.NotContains(t, string(encoded), "secret-header")
			}
		})
	}
}

func TestRequestContentMiddlewareSSEFlushAndError(t *testing.T) {
	r, _ := contentRecorder(t)
	engine := gin.New()
	engine.Use(RequestContentMiddleware(r))
	engine.POST("/v1/responses", func(c *gin.Context) {
		_, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		c.Header("Content-Type", "text/event-stream")
		c.Writer.WriteString("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n")
		c.Writer.Flush()
		c.Writer.WriteString("data: {\"type\":\"error\"}\n\n")
	})
	response := httptest.NewRecorder()
	request := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(response, request)
	require.True(t, response.Flushed)
	require.Contains(t, response.Body.String(), "hello")
	r.RunOnce(context.Background())
	preview, err := r.Preview(context.Background(), response.Header().Get("X-Sub2API-Request-Content-ID"))
	require.NoError(t, err)
	require.Equal(t, "failed", preview.Record.Outcome)
	require.True(t, preview.Record.Output.Complete)
}

func TestRequestContentDoesNotRecordManagementOrLogin(t *testing.T) {
	r, store := contentRecorder(t)
	engine := gin.New()
	engine.Use(RequestContentMiddleware(r))
	for _, path := range []string{"/api/v1/auth/login", "/api/v1/admin/accounts", "/api/v1/admin/request-content/settings", "/health"} {
		engine.POST(path, func(c *gin.Context) { c.JSON(200, gin.H{"ok": true}) })
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest("POST", path, strings.NewReader(`{"password":"not archived"}`)))
		require.Empty(t, response.Header().Get("X-Sub2API-Request-Content-ID"))
	}
	r.RunOnce(context.Background())
	require.Empty(t, store.records)
}

func TestRequestContentWebSocketHooksCaptureRealMessages(t *testing.T) {
	r, store := contentRecorder(t)
	engine := gin.New()
	engine.Use(RequestContentMiddleware(r))
	engine.GET("/responses", func(c *gin.Context) {
		conn, err := coderws.Accept(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for i := 0; i < 2; i++ {
			kind, body, err := service.ReadOpenAIWSClientMessage(c.Request.Context(), conn, time.Second, coderws.StatusNormalClosure, "")
			if err != nil {
				return
			}
			require.Equal(t, coderws.MessageText, kind)
			require.Contains(t, string(body), "response.create")
			require.NoError(t, requestlog.WriteWebSocket(c.Request.Context(), conn, coderws.MessageText, []byte(`{"type":"response.completed"}`)))
		}
		conn.Close(coderws.StatusNormalClosure, "")
	})
	server := httptest.NewServer(engine)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/responses", nil)
	require.NoError(t, err)
	defer conn.CloseNow()
	for i := 0; i < 2; i++ {
		require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-test","input":"hello"}`)))
		_, message, err := conn.Read(ctx)
		require.NoError(t, err)
		require.Contains(t, string(message), "response.completed")
	}
	_, _, _ = conn.Read(ctx)
	for i := 0; i < 20; i++ {
		r.RunOnce(context.Background())
		result, _ := store.List(context.Background(), requestlog.Filter{})
		if result.Total == 3 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	result, _ := store.List(context.Background(), requestlog.Filter{})
	require.Equal(t, int64(3), result.Total)
}

func TestRequestContentAdministratorIsolation(t *testing.T) {
	r, _ := contentRecorder(t)
	h := NewRequestContentHandler(r)
	for _, mode := range []string{"user", "restricted", "full"} {
		t.Run(mode, func(t *testing.T) {
			engine := gin.New()
			engine.Use(func(c *gin.Context) {
				role := service.RoleAdmin
				if mode == "user" {
					role = service.RoleUser
				}
				c.Set(string(middleware.ContextKeyUserRole), role)
				if mode == "restricted" {
					c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{Policy: adminaccess.Policy{GlobalPermissions: []string{"usage.read"}}}))
				}
			})
			engine.GET("/health", h.Health)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, httptest.NewRequest("GET", "/health", nil))
			if mode == "full" {
				require.Equal(t, 200, response.Code)
			} else {
				require.Equal(t, 403, response.Code)
				require.NotContains(t, response.Body.String(), "pending_records")
			}
		})
	}
}

func TestRequestContentEnablingNeedsExplicitConfirmation(t *testing.T) {
	r, _ := contentRecorder(t)
	require.NoError(t, r.UpdateSettings(context.Background(), requestlog.Settings{}))
	engine := gin.New()
	engine.Use(func(c *gin.Context) { c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin) })
	engine.PUT("/settings", NewRequestContentHandler(r).Update)
	for _, confirmed := range []bool{false, true} {
		raw := `{"enabled":true,"retention_days":0,"max_body_bytes":0,"confirm_recording":false}`
		if confirmed {
			raw = strings.Replace(raw, "false", "true", 1)
		}
		response := httptest.NewRecorder()
		request := httptest.NewRequest("PUT", "/settings", strings.NewReader(raw))
		request.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(response, request)
		if confirmed {
			require.Equal(t, 200, response.Code)
		} else {
			require.Equal(t, 400, response.Code)
		}
	}
}
