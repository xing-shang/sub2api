package requestlog

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

const chunkBytes = 64 << 10
const maxCipherChunk = 2 << 20

// A chunk authenticates its location as well as its contents. Independent
// gzip members keep memory bounded and allow long bodies to be read as a stream.
type sealedChunk struct {
	ID        string `json:"id"`
	Direction string `json:"direction"`
	Seq       int    `json:"seq"`
	Data      string `json:"data"`
}

type spoolWriter struct {
	mu      sync.Mutex
	file    *os.File
	crypt   Encryptor
	id, dir string
	seq     int
	buf     []byte
	size    int64
	kept    int64
	limit   int64
	closed  bool
	err     error
}

func newSpoolWriter(path, id, direction string, crypt Encryptor, limit int64) (*spoolWriter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &spoolWriter{file: f, id: id, dir: direction, crypt: crypt, limit: limit, buf: make([]byte, 0, chunkBytes)}, nil
}

func (w *spoolWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	original := len(p)
	w.size += int64(original)
	if w.closed {
		return 0, errors.New("recording spool is closed")
	}
	if w.err != nil {
		return 0, w.err
	}
	if w.limit > 0 && w.kept+int64(len(w.buf))+int64(len(p)) > w.limit {
		left := max(int64(0), w.limit-w.kept-int64(len(w.buf)))
		p = p[:left]
	}
	for len(p) > 0 {
		n := min(len(p), chunkBytes-len(w.buf))
		w.buf = append(w.buf, p[:n]...)
		p = p[n:]
		if len(w.buf) == chunkBytes {
			if err := w.flush(); err != nil {
				w.err = err
				return 0, err
			}
		}
	}
	return original, nil
}

func (w *spoolWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	var compressed bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if _, err := gz.Write(w.buf); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	payload, err := json.Marshal(sealedChunk{ID: w.id, Direction: w.dir, Seq: w.seq, Data: base64.StdEncoding.EncodeToString(compressed.Bytes())})
	if err != nil {
		return err
	}
	encrypted, err := w.crypt.Encrypt(string(payload))
	if err != nil {
		return err
	}
	if len(encrypted) > maxCipherChunk {
		return errors.New("recording chunk is too large")
	}
	if err := binary.Write(w.file, binary.BigEndian, uint32(len(encrypted))); err != nil {
		return err
	}
	if _, err := io.WriteString(w.file, encrypted); err != nil {
		return err
	}
	w.kept += int64(len(w.buf))
	w.buf = w.buf[:0]
	w.seq++
	return nil
}

func (w *spoolWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return w.err
	}
	w.closed = true
	if w.err == nil {
		w.err = w.flush()
	}
	if err := w.file.Sync(); w.err == nil {
		w.err = err
	}
	if err := w.file.Close(); w.err == nil {
		w.err = err
	}
	return w.err
}

func (w *spoolWriter) info() (int64, int64, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.size, w.kept, w.kept < w.size, w.err
}

func walkSpool(path, direction string, emit func(Chunk) error, allowIncompleteTail ...bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for seq := 0; ; seq++ {
		var n uint32
		if err := binary.Read(f, binary.BigEndian, &n); err != nil {
			if err == io.EOF {
				return nil
			}
			if len(allowIncompleteTail) > 0 && allowIncompleteTail[0] && err == io.ErrUnexpectedEOF {
				return nil
			}
			return err
		}
		if n == 0 || n > maxCipherChunk {
			return errors.New("invalid recording chunk")
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(f, p); err != nil {
			if len(allowIncompleteTail) > 0 && allowIncompleteTail[0] && (err == io.EOF || err == io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		if err := emit(Chunk{Direction: direction, Seq: seq, Data: string(p)}); err != nil {
			return err
		}
	}
}

func decodeChunk(crypt Encryptor, id string, chunk Chunk) ([]byte, error) {
	plain, err := crypt.Decrypt(chunk.Data)
	if err != nil {
		return nil, errors.New("recording decryption failed")
	}
	var envelope sealedChunk
	if err := json.Unmarshal([]byte(plain), &envelope); err != nil || envelope.ID != id || envelope.Direction != chunk.Direction || envelope.Seq != chunk.Seq {
		return nil, errors.New("recording chunk identity differs")
	}
	compressed, err := base64.StdEncoding.DecodeString(envelope.Data)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	p, err := io.ReadAll(io.LimitReader(gz, chunkBytes+1))
	if err != nil || len(p) > chunkBytes {
		return nil, fmt.Errorf("invalid recording compression")
	}
	return p, nil
}

func openSpoolReader(path, id, direction string, crypt Encryptor, allowIncompleteTail ...bool) bodyReader {
	r, w := io.Pipe()
	go func() {
		err := walkSpool(path, direction, func(chunk Chunk) error {
			p, err := decodeChunk(crypt, id, chunk)
			if err != nil {
				return err
			}
			_, err = w.Write(p)
			return err
		}, allowIncompleteTail...)
		_ = w.CloseWithError(err)
	}()
	return r
}
