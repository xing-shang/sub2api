package service

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
)

type workBuddyToolResponseBody struct {
	source  io.ReadCloser
	reader  *bufio.Reader
	names   map[string]string
	pending []byte
	err     error
}

func newWorkBuddyToolResponseBody(source io.ReadCloser, names map[string]string) io.ReadCloser {
	return &workBuddyToolResponseBody{source: source, reader: bufio.NewReader(source), names: names}
}
func (r *workBuddyToolResponseBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.pending) == 0 && r.err == nil {
		line, err := r.reader.ReadBytes('\n')
		r.err = err
		r.pending = line
		if bytes.HasPrefix(line, []byte("data:")) {
			data := bytes.TrimSpace(line[5:])
			var chunk map[string]any
			if len(data) > 0 && json.Unmarshal(data, &chunk) == nil {
				choices, _ := chunk["choices"].([]any)
				changed := false
				for _, item := range choices {
					choice, _ := item.(map[string]any)
					for _, key := range []string{"delta", "message"} {
						content, _ := choice[key].(map[string]any)
						calls, _ := content["tool_calls"].([]any)
						for _, item := range calls {
							call, _ := item.(map[string]any)
							fn, _ := call["function"].(map[string]any)
							name, _ := fn["name"].(string)
							if original, ok := r.names[name]; ok {
								fn["name"] = original
								changed = true
							}
						}
					}
				}
				if changed {
					if out, err := json.Marshal(chunk); err == nil {
						suffix := ""
						if bytes.HasSuffix(line, []byte("\r\n")) {
							suffix = "\r\n"
						} else if bytes.HasSuffix(line, []byte("\n")) {
							suffix = "\n"
						}
						r.pending = []byte("data: " + string(out) + suffix)
					}
				}
			}
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if n > 0 {
		return n, nil
	}
	return 0, r.err
}
func (r *workBuddyToolResponseBody) Close() error { return r.source.Close() }

var _ io.ReadCloser = (*workBuddyToolResponseBody)(nil)
