package requestlog

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

var errUnsafeBody = errors.New("recording body could not be safely decoded")

var secretText = regexp.MustCompile(`(?i)(?:sk-[a-z0-9_-]{12,}|AIza[a-z0-9_-]{30,}|GOCSPX-[a-z0-9_-]{12,}|Bearer\s+[^\s"'<>]+|-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----[\s\S]*?-----END (?:RSA |EC |OPENSSH )?PRIVATE KEY-----)`)
var secretAssignment = regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|client[_-]?secret|password|passwd|session[_-]?key|aws[_-]?secret[_-]?access[_-]?key|authorization|cookie)\s*["']?\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'[^']*'|[^\s,;}&]+)`)

func secretKey(key string) bool {
	normal := strings.ToLower(strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(key))
	switch normal {
	case "authorization", "apikey", "accesstoken", "refreshtoken", "idtoken", "clientsecret", "password", "passwd", "privatekey", "sessionkey", "sessiontoken", "cookie", "awssecretaccesskey", "awssessiontoken", "codeverifier", "authorizationcode":
		return true
	}
	return false
}

func scrubString(value string) string {
	value = secretText.ReplaceAllString(value, "[REDACTED]")
	return secretAssignment.ReplaceAllString(value, `${1}[REDACTED]`)
}

func sanitizeBody(in io.Reader, out io.Writer, info BodyInfo) (string, error) {
	var closeDecoder func()
	switch strings.ToLower(strings.TrimSpace(info.ContentEncoding)) {
	case "", "identity":
	case "gzip":
		reader, err := gzip.NewReader(in)
		if err != nil {
			return "", errUnsafeBody
		}
		in = reader
		closeDecoder = func() { reader.Close() }
	case "zstd":
		reader, err := zstd.NewReader(in)
		if err != nil {
			return "", errUnsafeBody
		}
		in = reader
		closeDecoder = reader.Close
	default:
		return "", errUnsafeBody
	}
	if closeDecoder != nil {
		defer closeDecoder()
	}
	mediaType, params, _ := mime.ParseMediaType(info.ContentType)
	if mediaType == "" {
		reader := bufio.NewReader(in)
		in = reader
		if leading, _ := reader.Peek(1); len(leading) > 0 && (leading[0] == '{' || leading[0] == '[') {
			mediaType = "application/json"
		}
	}
	switch {
	case mediaType == "text/event-stream":
		return sanitizeLines(in, out, true)
	case mediaType == "application/x-ndjson" || info.Format == "websocket-jsonl":
		return sanitizeLines(in, out, false)
	case mediaType == "multipart/form-data":
		return "", sanitizeMultipart(in, out, params["boundary"])
	case strings.Contains(mediaType, "json"):
		return "", sanitizeJSON(in, out)
	case strings.HasPrefix(mediaType, "text/") || mediaType == "application/x-www-form-urlencoded":
		return sanitizeLines(in, out, false)
	default:
		_, err := io.Copy(out, in)
		return "", err
	}
}

// JSON is streamed token by token: a long conversation never needs a second
// full map/tree in memory. Numeric literals are not converted to float64.
func sanitizeJSON(in io.Reader, out io.Writer) error {
	decoder := json.NewDecoder(in)
	decoder.UseNumber()
	token, err := decoder.Token()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return errUnsafeBody
	}
	if err = writeJSONValue(decoder, out, token, 0); err != nil {
		return err
	}
	if _, err = decoder.Token(); err != io.EOF {
		return errUnsafeBody
	}
	return nil
}

func writeJSONValue(decoder *json.Decoder, out io.Writer, token json.Token, depth int) error {
	if depth > 128 {
		return errUnsafeBody
	}
	if delim, ok := token.(json.Delim); ok {
		switch delim {
		case '{':
			if _, err := io.WriteString(out, "{"); err != nil {
				return err
			}
			first := true
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return errUnsafeBody
				}
				key, ok := keyToken.(string)
				if !ok {
					return errUnsafeBody
				}
				if !first {
					if _, err := io.WriteString(out, ","); err != nil {
						return err
					}
				}
				first = false
				keyJSON, _ := json.Marshal(key)
				if _, err := out.Write(keyJSON); err != nil {
					return err
				}
				if _, err := io.WriteString(out, ":"); err != nil {
					return err
				}
				value, err := decoder.Token()
				if err != nil {
					return errUnsafeBody
				}
				if secretKey(key) {
					if err := skipJSONValue(decoder, value); err != nil {
						return errUnsafeBody
					}
					if _, err := io.WriteString(out, `"[REDACTED]"`); err != nil {
						return err
					}
				} else if err := writeJSONValue(decoder, out, value, depth+1); err != nil {
					return err
				}
			}
			closeToken, err := decoder.Token()
			if err != nil || closeToken != json.Delim('}') {
				return errUnsafeBody
			}
			_, err = io.WriteString(out, "}")
			return err
		case '[':
			if _, err := io.WriteString(out, "["); err != nil {
				return err
			}
			first := true
			for decoder.More() {
				if !first {
					if _, err := io.WriteString(out, ","); err != nil {
						return err
					}
				}
				first = false
				value, err := decoder.Token()
				if err != nil {
					return errUnsafeBody
				}
				if err := writeJSONValue(decoder, out, value, depth+1); err != nil {
					return err
				}
			}
			closeToken, err := decoder.Token()
			if err != nil || closeToken != json.Delim(']') {
				return errUnsafeBody
			}
			_, err = io.WriteString(out, "]")
			return err
		default:
			return errUnsafeBody
		}
	}
	if value, ok := token.(string); ok {
		token = scrubString(value)
	}
	p, err := json.Marshal(token)
	if err != nil {
		return errUnsafeBody
	}
	_, err = out.Write(p)
	return err
}

func skipJSONValue(decoder *json.Decoder, token json.Token) error {
	delim, ok := token.(json.Delim)
	if !ok || (delim != '{' && delim != '[') {
		return nil
	}
	depth := 1
	for depth > 0 {
		value, err := decoder.Token()
		if err != nil {
			return err
		}
		if delimiter, ok := value.(json.Delim); ok {
			switch delimiter {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

func sanitizeLines(in io.Reader, out io.Writer, sse bool) (string, error) {
	reader := bufio.NewReader(in)
	outcome := ""
	for {
		line, readErr := reader.ReadString('\n')
		if line != "" {
			trimmed := strings.TrimSpace(line)
			prefix := ""
			payload := trimmed
			if sse && strings.HasPrefix(trimmed, "data:") {
				prefix = "data: "
				payload = strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			}
			if prefix != "" || !sse {
				if payload == "[DONE]" {
					outcome = "success"
				}
				if gjson.Valid(payload) {
					if terminal := eventOutcome(payload); terminal != "" {
						outcome = terminal
					}
					var safe bytes.Buffer
					if err := sanitizeJSON(strings.NewReader(payload), &safe); err != nil {
						return outcome, err
					}
					line = prefix + safe.String()
					if readErr == nil {
						line += "\n"
					}
				} else {
					line = scrubString(line)
				}
			} else {
				line = scrubString(line)
			}
			if _, err := io.WriteString(out, line); err != nil {
				return outcome, err
			}
		}
		if readErr == io.EOF {
			return outcome, nil
		}
		if readErr != nil {
			return outcome, readErr
		}
	}
}

func eventOutcome(payload string) string {
	value := gjson.Parse(payload)
	if value.Get("body").Exists() {
		value = value.Get("body")
	}
	switch value.Get("type").String() {
	case "response.completed", "message_stop":
		return "success"
	case "response.failed", "error":
		return "failed"
	case "response.incomplete":
		return "incomplete"
	}
	for _, candidate := range value.Get("candidates").Array() {
		if reason := candidate.Get("finishReason").String(); reason != "" {
			return "success"
		}
	}
	for _, choice := range value.Get("choices").Array() {
		if finish := choice.Get("finish_reason"); finish.Exists() && finish.Type != gjson.Null {
			return "success"
		}
	}
	return ""
}

func sanitizeMultipart(in io.Reader, out io.Writer, boundary string) error {
	if boundary == "" {
		return errUnsafeBody
	}
	reader := multipart.NewReader(in, boundary)
	writer := multipart.NewWriter(out)
	if err := writer.SetBoundary(boundary); err != nil {
		return errUnsafeBody
	}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return writer.Close()
		}
		if err != nil {
			return errUnsafeBody
		}
		// Only content-description headers belong to a recorded form part.
		for key := range part.Header {
			if key != "Content-Disposition" && key != "Content-Type" {
				part.Header.Del(key)
			}
		}
		destination, err := writer.CreatePart(part.Header)
		if err != nil {
			part.Close()
			return err
		}
		if secretKey(part.FormName()) {
			_, err = io.Copy(io.Discard, part)
			if err == nil {
				_, err = io.WriteString(destination, "[REDACTED]")
			}
		} else if part.FileName() == "" || strings.HasPrefix(part.Header.Get("Content-Type"), "text/") {
			_, err = sanitizeLines(part, destination, false)
		} else {
			_, err = io.Copy(destination, part)
		}
		part.Close()
		if err != nil {
			return err
		}
	}
}

func previewText(p []byte, record Record, direction string) string {
	info := record.Input
	if direction == "output" {
		info = record.Output
	}
	if strings.Contains(info.ContentType, "json") || strings.HasPrefix(info.ContentType, "text/") || strings.HasPrefix(info.ContentType, "multipart/") || info.Format == "websocket-jsonl" {
		if !utf8.Valid(p) {
			return strings.ToValidUTF8(string(p), "\uFFFD")
		}
		return string(p)
	}
	if len(p) == 0 {
		return ""
	}
	return fmt.Sprintf("[binary preview; base64]\n%s", base64.StdEncoding.EncodeToString(p))
}

func outputText(raw string, info BodyInfo) string {
	var text strings.Builder
	appendEvent := func(value gjson.Result) {
		if value.Get("body").Exists() {
			value = value.Get("body")
		}
		if delta := value.Get("delta"); delta.Type == gjson.String {
			text.WriteString(delta.String())
		} else if delta.Get("text").Exists() {
			text.WriteString(delta.Get("text").String())
		}
		for _, choice := range value.Get("choices").Array() {
			text.WriteString(choice.Get("delta.content").String())
		}
	}
	if strings.Contains(info.ContentType, "event-stream") || info.Format == "websocket-jsonl" {
		for _, line := range strings.Split(raw, "\n") {
			payload := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "data:"))
			if gjson.Valid(payload) {
				appendEvent(gjson.Parse(payload))
			}
		}
		return text.String()
	}
	if !gjson.Valid(raw) {
		return ""
	}
	value := gjson.Parse(raw)
	for _, choice := range value.Get("choices").Array() {
		text.WriteString(choice.Get("message.content").String())
		text.WriteString(choice.Get("text").String())
	}
	for _, content := range value.Get("content").Array() {
		text.WriteString(content.Get("text").String())
	}
	for _, item := range value.Get("output").Array() {
		for _, content := range item.Get("content").Array() {
			text.WriteString(content.Get("text").String())
		}
	}
	for _, candidate := range value.Get("candidates").Array() {
		for _, part := range candidate.Get("content.parts").Array() {
			text.WriteString(part.Get("text").String())
		}
	}
	return text.String()
}
