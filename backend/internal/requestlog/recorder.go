package requestlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

type Recorder struct {
	store               Store
	settingsStore       SettingsStore
	crypt               Encryptor
	dir                 string
	settings            atomic.Pointer[Settings]
	active              sync.Map
	processMu           sync.Mutex
	wake                chan struct{}
	stop                chan struct{}
	done                chan struct{}
	startOnce, stopOnce sync.Once
	mu                  sync.Mutex
	nextRetry           map[string]time.Time
	lastError           string
	lastErrorAt         time.Time
	pending             atomic.Int64
	saved               atomic.Int64
	failed              atomic.Int64
}

func NewRecorder(store Store, settings SettingsStore, crypt Encryptor, dir string) *Recorder {
	r := &Recorder{store: store, settingsStore: settings, crypt: crypt, dir: dir, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}), nextRetry: map[string]time.Time{}}
	r.settings.Store(&Settings{})
	return r
}

func (r *Recorder) Start() {
	if r == nil {
		return
	}
	r.startOnce.Do(func() {
		r.loadSettings()
		go func() {
			defer close(r.done)
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			settingsAt, cleanupAt := time.Now(), time.Now()
			r.RunOnce(context.Background())
			for {
				select {
				case <-r.stop:
					return
				case <-r.wake:
				case <-ticker.C:
				}
				if time.Since(settingsAt) > 30*time.Second {
					r.loadSettings()
					settingsAt = time.Now()
				}
				r.RunOnce(context.Background())
				if time.Since(cleanupAt) > time.Hour {
					settings := r.Settings()
					if settings.RetentionDays > 0 {
						ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
						if _, err := r.store.DeleteBefore(ctx, time.Now().AddDate(0, 0, -settings.RetentionDays)); err != nil {
							r.report("retention_failed")
						}
						cancel()
					}
					cleanupAt = time.Now()
				}
			}
		}()
	})
}

func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.stopOnce.Do(func() { close(r.stop) })
	// In-flight encrypted journals are intentionally left for the next start.
}

func (r *Recorder) Shutdown(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.Close()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Recorder) Settings() Settings {
	if r == nil {
		return Settings{}
	}
	return *r.settings.Load()
}

func (r *Recorder) loadSettings() {
	if r.settingsStore == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := r.settingsStore.GetValue(ctx, SettingsKey)
	if err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "not found") {
			r.report("settings_read_failed")
		}
		return
	}
	settings := Settings{}
	if raw != "" {
		if json.Unmarshal([]byte(raw), &settings) != nil || settings.Validate() != nil {
			r.report("settings_invalid")
			return
		}
	}
	r.settings.Store(&settings)
}

func (r *Recorder) UpdateSettings(ctx context.Context, settings Settings) error {
	if err := settings.Validate(); err != nil {
		return err
	}
	if settings.Enabled {
		if crypt, ok := r.crypt.(interface{ Prepare(bool) error }); ok {
			if r.store == nil {
				return errors.New("request content storage is unavailable")
			}
			records, err := r.store.List(ctx, Filter{Page: 1, PageSize: 1})
			if err != nil {
				return errors.New("unable to check existing request content")
			}
			// A missing key must not be silently regenerated over an archive.
			if err := crypt.Prepare(records.Total == 0); err != nil {
				r.report("encryption_key_unavailable")
				return err
			}
		}
	}
	raw, _ := json.Marshal(settings)
	if r.settingsStore != nil {
		if err := r.settingsStore.Set(ctx, SettingsKey, string(raw)); err != nil {
			return err
		}
	}
	r.settings.Store(&settings)
	return nil
}

func (r *Recorder) report(code string) {
	r.mu.Lock()
	r.lastError, r.lastErrorAt = code, time.Now()
	r.mu.Unlock()
	slog.Warn("request content recording", "error_code", code)
}

func (r *Recorder) Health() Health {
	if r == nil {
		return Health{}
	}
	h := Health{Settings: r.Settings(), Pending: r.pending.Load(), Saved: r.saved.Load(), Failed: r.failed.Load()}
	r.active.Range(func(_, _ any) bool { h.Active++; return true })
	r.mu.Lock()
	h.LastError, h.LastErrorAt = r.lastError, r.lastErrorAt
	r.mu.Unlock()
	entries, _ := os.ReadDir(r.dir)
	for _, entry := range entries {
		if !entry.IsDir() || len(h.PendingRecords) >= 20 {
			continue
		}
		if _, active := r.active.Load(entry.Name()); active {
			continue
		}
		if record, err := r.readMeta(filepath.Join(r.dir, entry.Name())); err == nil {
			record.CaptureState = "pending"
			h.PendingRecords = append(h.PendingRecords, record)
		}
	}
	return h
}

type Capture struct {
	mu            sync.Mutex
	recorder      *Recorder
	record        Record
	dir           string
	input, output *spoolWriter
	closed        bool
	websocket     bool
	turn          *Capture
	lastTurn      *Capture
	turnSeq       int
	refresh       func(Record) Record
	unlock        func()
}

type captureContextKey struct{}

func WithCapture(ctx context.Context, capture *Capture) context.Context {
	return context.WithValue(ctx, captureContextKey{}, capture)
}
func FromContext(ctx context.Context) *Capture {
	if ctx == nil {
		return nil
	}
	capture, _ := ctx.Value(captureContextKey{}).(*Capture)
	return capture
}

func (r *Recorder) Begin(record Record) *Capture {
	if r == nil || !r.Settings().Enabled || r.crypt == nil || r.store == nil {
		return nil
	}
	if record.ID == "" {
		record.ID = uuid.NewString()
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now()
	}
	record.CaptureState = "recording"
	record.MaxBodyBytes = r.Settings().MaxBodyBytes
	dir := filepath.Join(r.dir, record.ID)
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		r.failed.Add(1)
		r.report("journal_create_failed")
		return nil
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		r.failed.Add(1)
		r.report("journal_create_failed")
		return nil
	}
	capture := &Capture{recorder: r, record: record, dir: dir}
	unlock, locked, lockErr := lockJournal(dir)
	if lockErr != nil || !locked {
		os.RemoveAll(dir)
		r.failed.Add(1)
		r.report("journal_lock_failed")
		return nil
	}
	capture.unlock = unlock
	r.active.Store(record.ID, capture)
	var err error
	capture.input, err = newSpoolWriter(filepath.Join(dir, "input"), record.ID, "input", r.crypt, record.MaxBodyBytes)
	if err == nil {
		capture.output, err = newSpoolWriter(filepath.Join(dir, "output"), record.ID, "output", r.crypt, record.MaxBodyBytes)
	}
	if err == nil {
		err = r.writeMeta(dir, record)
	}
	if err != nil {
		if capture.input != nil {
			capture.input.Close()
		}
		if capture.output != nil {
			capture.output.Close()
		}
		r.active.Delete(record.ID)
		capture.unlock()
		os.RemoveAll(dir)
		r.failed.Add(1)
		r.report("journal_create_failed")
		return nil
	}
	return capture
}

func (c *Capture) SetRefresh(refresh func(Record) Record) {
	if c != nil {
		c.mu.Lock()
		c.refresh = refresh
		c.mu.Unlock()
	}
}
func (c *Capture) ID() string {
	if c == nil {
		return ""
	}
	return c.record.ID
}

func (c *Capture) BillingCapture() *Capture {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turn != nil {
		return c.turn
	}
	if c.lastTurn != nil {
		return c.lastTurn
	}
	return c
}

func LinkBilling(ctx context.Context, requestID string) {
	c := FromContext(ctx)
	if c == nil || requestID == "" {
		return
	}
	link := struct {
		ID        string `json:"id"`
		RequestID string `json:"request_id"`
	}{c.ID(), requestID}
	p, _ := json.Marshal(link)
	sealed, err := c.recorder.crypt.Encrypt(string(p))
	if err != nil {
		c.recorder.report("link_write_failed")
		return
	}
	name := fmt.Sprintf("%s-%x.link", c.ID(), sha256.Sum256([]byte(requestID)))
	f, err := os.CreateTemp(c.recorder.dir, ".link-*")
	if err != nil {
		c.recorder.report("link_write_failed")
		return
	}
	temp := f.Name()
	defer os.Remove(temp)
	if _, err = io.WriteString(f, sealed); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp, filepath.Join(c.recorder.dir, name))
	}
	if err != nil {
		c.recorder.report("link_write_failed")
		return
	}
	select {
	case c.recorder.wake <- struct{}{}:
	default:
	}
}

func (c *Capture) Input(p []byte) {
	if c != nil {
		_, _ = c.input.Write(p)
	}
}
func (c *Capture) Output(p []byte) {
	if c != nil {
		_, _ = c.output.Write(p)
	}
}

func (c *Capture) Finish(record Record) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	turn := c.turn
	c.turn = nil
	if c.refresh != nil {
		record = c.refresh(record)
	}
	record.ID, record.ParentID, record.CreatedAt = c.record.ID, c.record.ParentID, c.record.CreatedAt
	if record.RequestID == "" {
		record.RequestID = c.record.RequestID
	}
	if record.Protocol == "" {
		record.Protocol = c.record.Protocol
	}
	if record.Method == "" {
		record.Method = c.record.Method
	}
	if record.Path == "" {
		record.Path = c.record.Path
	}
	if c.websocket {
		record.Protocol = "websocket"
		record.Input.ContentType, record.Output.ContentType = "application/x-ndjson", "application/x-ndjson"
		record.Input.Format, record.Output.Format = "websocket-jsonl", "websocket-jsonl"
		if record.Outcome == "success" {
			record.Outcome = "closed"
		}
	}
	if record.FinishedAt.IsZero() {
		record.FinishedAt = time.Now()
	}
	if record.Outcome == "" {
		record.Outcome = "interrupted"
	}
	c.mu.Unlock()
	if turn != nil {
		incomplete := turn.snapshot()
		incomplete.Outcome = "interrupted"
		incomplete.Output.Complete = false
		turn.Finish(incomplete)
	}
	inputErr, outputErr := c.input.Close(), c.output.Close()
	record.Input.Bytes, record.Input.StoredBytes, record.Input.Truncated, _ = c.input.info()
	record.Output.Bytes, record.Output.StoredBytes, record.Output.Truncated, _ = c.output.info()
	record.CaptureState = "pending"
	if inputErr != nil || outputErr != nil {
		record.CaptureError = "journal_write_failed"
		record.Input.Complete = false
		record.Output.Complete = false
		c.recorder.failed.Add(1)
		c.recorder.report(record.CaptureError)
	}
	if err := c.recorder.writeMeta(c.dir, record); err != nil {
		c.recorder.report("journal_finalize_failed")
		c.recorder.failed.Add(1)
	}
	c.recorder.active.Delete(record.ID)
	if c.unlock != nil {
		c.unlock()
	}
	select {
	case c.recorder.wake <- struct{}{}:
	default:
	}
}

func (c *Capture) snapshot() Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.record
	if c.refresh != nil {
		r = c.refresh(r)
	}
	return r
}

func (r *Recorder) writeMeta(dir string, record Record) error {
	plain, err := json.Marshal(record)
	if err != nil {
		return err
	}
	encrypted, err := r.crypt.Encrypt(string(plain))
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".metadata-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = io.WriteString(f, encrypted); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, filepath.Join(dir, "metadata")); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err == nil {
		err = d.Sync()
		d.Close()
	}
	return err
}

func (r *Recorder) readMeta(dir string) (Record, error) {
	var record Record
	data, err := os.ReadFile(filepath.Join(dir, "metadata"))
	if err != nil {
		return record, err
	}
	plain, err := r.crypt.Decrypt(string(data))
	if err != nil {
		return record, err
	}
	err = json.Unmarshal([]byte(plain), &record)
	if err == nil && record.ID != filepath.Base(dir) {
		err = errors.New("journal identity differs")
	}
	return record, err
}

// The filesystem is the queue. Wakeups may coalesce, but ready journals are
// never dropped for lack of a channel slot or on database/network failure.
func (r *Recorder) RunOnce(ctx context.Context) {
	if r == nil || r.crypt == nil || r.store == nil {
		return
	}
	r.processMu.Lock()
	defer r.processMu.Unlock()
	entries, err := os.ReadDir(r.dir)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		r.report("journal_list_failed")
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var pending int64
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".link") {
			pending++
			path := filepath.Join(r.dir, entry.Name())
			sealed, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			plain, err := r.crypt.Decrypt(string(sealed))
			if err != nil {
				r.report("link_decrypt_failed")
				continue
			}
			var link struct {
				ID        string `json:"id"`
				RequestID string `json:"request_id"`
			}
			if json.Unmarshal([]byte(plain), &link) != nil {
				r.report("link_decrypt_failed")
				continue
			}
			if err := r.store.Link(ctx, link.ID, link.RequestID); err == nil {
				os.Remove(path)
				pending--
			}
			continue
		}
		if !entry.IsDir() {
			continue
		}
		if _, err := uuid.Parse(entry.Name()); err != nil {
			continue
		}
		if _, active := r.active.Load(entry.Name()); active {
			continue
		}
		pending++
		if time.Now().Before(r.nextRetry[entry.Name()]) {
			continue
		}
		dir := filepath.Join(r.dir, entry.Name())
		unlock, locked, lockErr := lockJournal(dir)
		if lockErr != nil {
			r.report("journal_lock_failed")
			continue
		}
		if !locked {
			pending--
			continue
		}
		processErr := r.process(ctx, dir)
		unlock()
		if processErr == nil {
			processErr = os.RemoveAll(dir)
		}
		if processErr != nil {
			r.report("journal_persist_failed")
			r.nextRetry[entry.Name()] = time.Now().Add(10 * time.Second)
			continue
		}
		delete(r.nextRetry, entry.Name())
		pending--
	}
	r.pending.Store(pending)
}

func (r *Recorder) process(ctx context.Context, dir string) error {
	record, err := r.readMeta(dir)
	if err != nil {
		return err
	}
	if record.CaptureState == "recording" {
		record.Outcome = "interrupted"
		record.CaptureError = "process_interrupted"
		record.Input.Complete, record.Output.Complete = false, false
		record.FinishedAt = time.Now()
		record.CaptureState = "pending"
		if err := r.writeMeta(dir, record); err != nil {
			return err
		}
	}
	for _, direction := range []string{"input", "output"} {
		safePath := filepath.Join(dir, direction+".safe")
		_ = os.Remove(safePath)
		writer, err := newSpoolWriter(safePath, record.ID, direction, r.crypt, 0)
		if err != nil {
			return err
		}
		reader := openSpoolReader(filepath.Join(dir, direction), record.ID, direction, r.crypt, record.CaptureError == "process_interrupted")
		info := &record.Input
		if direction == "output" {
			info = &record.Output
		}
		outcome, sanitizeErr := sanitizeBody(reader, writer, *info)
		reader.Close()
		if errors.Is(sanitizeErr, errUnsafeBody) {
			_, sanitizeErr = io.WriteString(writer, "\n[recording: body could not be safely decoded]\n")
			record.CaptureError = "body_decode_failed"
			info.Complete = false
		}
		closeErr := writer.Close()
		if sanitizeErr != nil || closeErr != nil {
			return errors.Join(sanitizeErr, closeErr)
		}
		_, info.StoredBytes, _, _ = writer.info()
		if direction == "output" && outcome != "" {
			// SDKs may close the HTTP stream immediately after a complete terminal
			// event. That is not a truncated model response: the captured terminal
			// event is authoritative, while crash recovery and WS connection closure
			// keep their distinct outcomes.
			if record.Outcome != "interrupted" && record.Outcome != "closed" {
				record.Outcome = outcome
			}
			info.Complete = outcome != "incomplete" && record.Outcome != "canceled" && record.Outcome != "interrupted"
		}
		if info.ContentEncoding != "" {
			info.ContentEncoding = ""
		}
	}
	record.CaptureState = "saved"
	if record.Input.Truncated || record.Output.Truncated || !record.Input.Complete || !record.Output.Complete || record.CaptureError != "" {
		record.CaptureState = "partial"
	}
	if err := r.store.Save(ctx, record, func(emit func(Chunk) error) error {
		for _, direction := range []string{"input", "output"} {
			if err := walkSpool(filepath.Join(dir, direction+".safe"), direction, emit); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	r.saved.Add(1)
	return nil
}

func (r *Recorder) List(ctx context.Context, filter Filter) (*List, error) {
	return r.store.List(ctx, filter)
}
func (r *Recorder) Get(ctx context.Context, id string) (*Record, error) { return r.store.Get(ctx, id) }

func (r *Recorder) ReadBody(ctx context.Context, id, direction string, w io.Writer) error {
	if direction != "input" && direction != "output" {
		return errors.New("invalid body direction")
	}
	record, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	expected := record.Input.StoredBytes
	if direction == "output" {
		expected = record.Output.StoredBytes
	}
	var count int64
	seq := 0
	err = r.store.ReadChunks(ctx, id, direction, func(chunk Chunk) error {
		if chunk.Seq != seq {
			return errors.New("recording has a missing chunk")
		}
		seq++
		p, err := decodeChunk(r.crypt, id, chunk)
		if err != nil {
			return err
		}
		count += int64(len(p))
		_, err = w.Write(p)
		return err
	})
	if err == nil && count != expected {
		return errors.New("recording has missing body bytes")
	}
	return err
}

var errPreviewDone = errors.New("preview complete")

type previewWriter struct {
	bytes.Buffer
	cut bool
}

func (w *previewWriter) Write(p []byte) (int, error) {
	n := len(p)
	if w.Len()+n > PreviewBytes {
		p = p[:PreviewBytes-w.Len()]
		w.cut = true
	}
	w.Buffer.Write(p)
	if w.cut {
		return n, errPreviewDone
	}
	return n, nil
}

func (r *Recorder) Preview(ctx context.Context, id string) (*Preview, error) {
	record, err := r.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	result := &Preview{Record: *record}
	for _, direction := range []string{"input", "output"} {
		writer := &previewWriter{}
		if err := r.ReadBody(ctx, id, direction, writer); err != nil && !errors.Is(err, errPreviewDone) {
			return nil, err
		}
		text := previewText(writer.Bytes(), *record, direction)
		if direction == "input" {
			result.Input, result.InputCut = text, writer.cut
		} else {
			result.Output, result.OutputCut = text, writer.cut
			result.OutputText = outputText(text, record.Output)
		}
	}
	return result, nil
}
