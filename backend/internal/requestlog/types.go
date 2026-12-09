package requestlog

import (
	"context"
	"errors"
	"io"
	"time"
)

const SettingsKey = "request_content_recording"
const PreviewBytes = 256 << 10

var ErrNotFound = errors.New("request content not found")

type Settings struct {
	Enabled       bool  `json:"enabled"`
	RetentionDays int   `json:"retention_days"`
	MaxBodyBytes  int64 `json:"max_body_bytes"`
}

func (s Settings) Validate() error {
	if s.RetentionDays < 0 || s.RetentionDays > 36500 || s.MaxBodyBytes < 0 {
		return errors.New("invalid request recording settings")
	}
	return nil
}

type SettingsStore interface {
	GetValue(context.Context, string) (string, error)
	Set(context.Context, string, string) error
}

type Encryptor interface {
	Encrypt(string) (string, error)
	Decrypt(string) (string, error)
}

type BodyInfo struct {
	ContentType     string `json:"content_type,omitempty"`
	ContentEncoding string `json:"content_encoding,omitempty"`
	Bytes           int64  `json:"bytes"`
	StoredBytes     int64  `json:"stored_bytes"`
	Truncated       bool   `json:"truncated"`
	Complete        bool   `json:"complete"`
	Format          string `json:"format,omitempty"`
}

type Record struct {
	ID                string    `json:"id"`
	ParentID          string    `json:"parent_id,omitempty"`
	RequestID         string    `json:"request_id"`
	BillingRequestIDs []string  `json:"billing_request_ids,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	FinishedAt        time.Time `json:"finished_at,omitempty"`
	Method            string    `json:"method"`
	Path              string    `json:"path"`
	Protocol          string    `json:"protocol"`
	UserID            int64     `json:"user_id,omitempty"`
	APIKeyID          int64     `json:"api_key_id,omitempty"`
	AccountID         int64     `json:"account_id,omitempty"`
	GroupID           int64     `json:"group_id,omitempty"`
	Platform          string    `json:"platform,omitempty"`
	Model             string    `json:"model,omitempty"`
	StatusCode        int       `json:"status_code"`
	Outcome           string    `json:"outcome"`
	CaptureState      string    `json:"capture_state"`
	CaptureError      string    `json:"capture_error,omitempty"`
	Input             BodyInfo  `json:"input"`
	Output            BodyInfo  `json:"output"`
	MaxBodyBytes      int64     `json:"-"`
}

type Filter struct {
	Page      int
	PageSize  int
	RequestID string
	Platform  string
	Model     string
	Outcome   string
	APIKeyID  int64
	AccountID int64
	Start     *time.Time
	End       *time.Time
}

type List struct {
	Items    []Record `json:"items"`
	Total    int64    `json:"total"`
	Page     int      `json:"page"`
	PageSize int      `json:"page_size"`
}

type Chunk struct {
	Direction string
	Seq       int
	Data      string
}

type ChunkSource func(func(Chunk) error) error

type Store interface {
	Save(context.Context, Record, ChunkSource) error
	List(context.Context, Filter) (*List, error)
	Get(context.Context, string) (*Record, error)
	ReadChunks(context.Context, string, string, func(Chunk) error) error
	DeleteBefore(context.Context, time.Time) (int64, error)
	Link(context.Context, string, string) error
}

type Preview struct {
	Record     Record `json:"record"`
	Input      string `json:"input"`
	Output     string `json:"output"`
	InputCut   bool   `json:"input_preview_truncated"`
	OutputCut  bool   `json:"output_preview_truncated"`
	OutputText string `json:"output_text,omitempty"`
}

type Health struct {
	Settings       Settings  `json:"settings"`
	Active         int64     `json:"active"`
	Pending        int64     `json:"pending"`
	Saved          int64     `json:"saved_since_start"`
	Failed         int64     `json:"capture_failures_since_start"`
	LastError      string    `json:"last_error,omitempty"`
	LastErrorAt    time.Time `json:"last_error_at,omitempty"`
	PendingRecords []Record  `json:"pending_records,omitempty"`
}

type bodyReader interface {
	io.Reader
	io.Closer
}
