package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/requestlog"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func ProvideRequestRecorder(db *sql.DB, settings service.SettingRepository) *requestlog.Recorder {
	base := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if base == "" {
		base = "./data"
	}
	crypt := requestlog.NewPersistentEncryptor(filepath.Join(base, "request-content-keys"))
	r := requestlog.NewRecorder(requestlog.NewSQLStore(db), settings, crypt, filepath.Join(base, "request-content-pending"))
	r.Start()
	return r
}

type RequestContentHandler struct{ recorder *requestlog.Recorder }

func NewRequestContentHandler(recorder *requestlog.Recorder) *RequestContentHandler {
	return &RequestContentHandler{recorder: recorder}
}

func fullContentAdmin(c *gin.Context) bool {
	if c.GetString(string(middleware.ContextKeyUserRole)) != service.RoleAdmin || adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
		response.Forbidden(c, "Request content requires full administrator access")
		return false
	}
	c.Header("Cache-Control", "no-store")
	return true
}

func (h *RequestContentHandler) Health(c *gin.Context) {
	if fullContentAdmin(c) {
		response.Success(c, h.recorder.Health())
	}
}

func (h *RequestContentHandler) Update(c *gin.Context) {
	if !fullContentAdmin(c) {
		return
	}
	var input struct {
		requestlog.Settings
		Confirm bool `json:"confirm_recording"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		response.BadRequest(c, "Invalid request recording settings")
		return
	}
	if decoder.Decode(new(any)) != io.EOF {
		response.BadRequest(c, "Invalid request recording settings")
		return
	}
	previous := h.recorder.Settings()
	needsConfirm := input.Enabled && !previous.Enabled || input.RetentionDays > 0 && (previous.RetentionDays == 0 || input.RetentionDays < previous.RetentionDays)
	if needsConfirm && !input.Confirm {
		response.BadRequest(c, "Confirm global content recording and retention before saving")
		return
	}
	if err := h.recorder.UpdateSettings(c.Request.Context(), input.Settings); err != nil {
		response.BadRequest(c, "Unable to save request recording settings")
		return
	}
	response.Success(c, h.recorder.Health())
}

func (h *RequestContentHandler) List(c *gin.Context) {
	if !fullContentAdmin(c) {
		return
	}
	page, size := response.ParsePagination(c)
	filter := requestlog.Filter{Page: page, PageSize: size, RequestID: c.Query("request_id"), Platform: c.Query("platform"), Model: c.Query("model"), Outcome: c.Query("outcome")}
	for key, target := range map[string]*int64{"api_key_id": &filter.APIKeyID, "account_id": &filter.AccountID} {
		if raw := c.Query(key); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value < 1 {
				response.BadRequest(c, "Invalid "+key)
				return
			}
			*target = value
		}
	}
	for key, target := range map[string]**time.Time{"start_time": &filter.Start, "end_time": &filter.End} {
		if raw := c.Query(key); raw != "" {
			value, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				response.BadRequest(c, "Invalid "+key)
				return
			}
			*target = &value
		}
	}
	if len(filter.Model) > 256 || len(filter.RequestID) > 512 || len(filter.Platform) > 64 {
		response.BadRequest(c, "Invalid recording filter")
		return
	}
	result, err := h.recorder.List(c.Request.Context(), filter)
	if err != nil {
		response.InternalError(c, "Unable to read request content records")
		return
	}
	response.Success(c, result)
}

func validContentID(c *gin.Context) bool {
	if _, err := uuid.Parse(c.Param("id")); err != nil {
		response.BadRequest(c, "Invalid request content id")
		return false
	}
	return true
}

func (h *RequestContentHandler) Detail(c *gin.Context) {
	if !fullContentAdmin(c) || !validContentID(c) {
		return
	}
	result, err := h.recorder.Preview(c.Request.Context(), c.Param("id"))
	if errors.Is(err, requestlog.ErrNotFound) {
		response.NotFound(c, "Request content not found")
		return
	}
	if err != nil {
		response.InternalError(c, "Unable to decrypt request content")
		return
	}
	response.Success(c, result)
}

func (h *RequestContentHandler) Body(c *gin.Context) {
	if !fullContentAdmin(c) || !validContentID(c) {
		return
	}
	direction := c.Param("direction")
	if direction != "input" && direction != "output" {
		response.BadRequest(c, "Invalid body direction")
		return
	}
	record, err := h.recorder.Get(c.Request.Context(), c.Param("id"))
	if errors.Is(err, requestlog.ErrNotFound) {
		response.NotFound(c, "Request content not found")
		return
	}
	if err != nil {
		response.InternalError(c, "Unable to read request content")
		return
	}
	info := record.Input
	if direction == "output" {
		info = record.Output
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", `attachment; filename="request-`+record.ID+`-`+direction+`.txt"`)
	c.Header("X-Sub2API-Content-Complete", strconv.FormatBool(info.Complete && !info.Truncated))
	if err := h.recorder.ReadBody(c.Request.Context(), record.ID, direction, c.Writer); err != nil {
		// Do not append an application error to an already-started body download.
		if !c.Writer.Written() {
			response.InternalError(c, "Unable to decrypt request content")
		}
	}
}
