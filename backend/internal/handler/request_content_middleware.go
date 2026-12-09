package handler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/requestlog"
	"github.com/gin-gonic/gin"
)

const requestContentPlatformKey = "request_content_platform"

// ModelRequestPath keeps management/authentication payloads out of the archive.
// Gateway paths do not select a provider: every dispatched platform is covered.
func ModelRequestPath(path string) bool {
	for _, prefix := range []string{"/v1/", "/v1beta/", "/backend-api/codex/", "/antigravity/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	for _, prefix := range []string{"/responses", "/chat/completions", "/messages", "/images/", "/videos", "/live", "/realtime", "/tts", "/stt", "/custom-voices", "/web_search", "/x_search", "/models", "/embeddings"} {
		base := strings.TrimSuffix(prefix, "/")
		if path == base || strings.HasPrefix(path, base+"/") {
			return true
		}
	}
	return false
}

func RequestContentMiddleware(recorder *requestlog.Recorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		if recorder == nil || !ModelRequestPath(c.Request.URL.Path) || requestlog.FromContext(c.Request.Context()) != nil {
			c.Next()
			return
		}
		record := requestlog.Record{Method: c.Request.Method, Path: c.Request.URL.Path, Protocol: "http",
			Input: requestlog.BodyInfo{ContentType: c.GetHeader("Content-Type"), ContentEncoding: c.GetHeader("Content-Encoding")}}
		capture := recorder.Begin(record)
		if capture == nil {
			c.Next()
			return
		}
		capture.SetRefresh(func(record requestlog.Record) requestlog.Record { return requestContentIdentity(c, record) })
		c.Header("X-Sub2API-Request-Content-ID", capture.ID())
		c.Request = c.Request.WithContext(requestlog.WithCapture(c.Request.Context(), capture))
		body := &recordingRequestBody{capture: capture, expectedBytes: c.Request.ContentLength}
		if c.Request.Body != nil {
			body.ReadCloser = c.Request.Body
			c.Request.Body = body
		} else {
			body.complete.Store(true)
		}
		writer := &recordingResponseWriter{ResponseWriter: c.Writer, capture: capture}
		c.Writer = writer
		defer func() {
			record.Input.Complete = body.complete.Load() || body.expectedBytes == 0 ||
				(body.expectedBytes > 0 && body.readBytes.Load() == body.expectedBytes)
			record.Output = requestlog.BodyInfo{ContentType: writer.Header().Get("Content-Type"), ContentEncoding: writer.Header().Get("Content-Encoding"), Complete: !writer.failed.Load()}
			record.StatusCode = writer.Status()
			record.Outcome = "success"
			if record.StatusCode >= 400 {
				record.Outcome = "failed"
			}
			if strings.Contains(record.Output.ContentType, "event-stream") {
				record.Protocol = "sse"
				record.Output.Complete = false
				record.Outcome = "incomplete"
			}
			if writer.failed.Load() || c.Request.Context().Err() != nil {
				record.Outcome = "canceled"
				record.Output.Complete = false
			}
			if record.StatusCode == http.StatusSwitchingProtocols {
				record.Protocol = "websocket"
				record.Input.Complete = true
				record.Output.Complete = true
				record.Outcome = "closed"
			}
			record.FinishedAt = time.Now()
			capture.Finish(record)
		}()
		c.Next()
	}
}

func requestContentIdentity(c *gin.Context, record requestlog.Record) requestlog.Record {
	// The correlation header is fixed before the WebSocket upgrade. Do not
	// read c.Request here: per-turn routing may replace it on another goroutine.
	if id := c.Writer.Header().Get("X-Client-Request-ID"); id != "" {
		record.RequestID = "client:" + id
	}
	if key := getOpsAPIKey(c); key != nil {
		record.APIKeyID, record.UserID = key.ID, key.UserID
		if key.GroupID != nil {
			record.GroupID = *key.GroupID
		}
		if key.Group != nil {
			record.Platform = key.Group.Platform
		}
	}
	record.AccountID = c.GetInt64(opsAccountIDKey)
	if platform := c.GetString(requestContentPlatformKey); platform != "" {
		record.Platform = platform
	}
	if record.Model == "" {
		record.Model = c.GetString(opsModelKey)
	}
	return record
}

type recordingRequestBody struct {
	io.ReadCloser
	capture       *requestlog.Capture
	complete      atomic.Bool
	readBytes     atomic.Int64
	expectedBytes int64
}

func (r *recordingRequestBody) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		r.readBytes.Add(int64(n))
		r.capture.Input(p[:n])
	}
	if err == io.EOF {
		r.complete.Store(true)
	}
	return n, err
}

type recordingResponseWriter struct {
	gin.ResponseWriter
	capture *requestlog.Capture
	failed  atomic.Bool
}

func (w *recordingResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 {
		w.capture.Output(p[:n])
	}
	if err != nil {
		w.failed.Store(true)
	}
	return n, err
}
func (w *recordingResponseWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func (w *recordingResponseWriter) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{w}, r)
}

// Preserve the recorder when usage work is detached from the client lifetime.
func requestContentUsageContext(parent, base context.Context) context.Context {
	if capture := requestlog.FromContext(parent); capture != nil {
		return requestlog.WithCapture(base, capture.BillingCapture())
	}
	return base
}
