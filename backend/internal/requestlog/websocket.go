package requestlog

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// ObserveWebSocket receives only decoded application messages, never framing,
// authentication headers, or compressed bytes from an upstream connection.
func ObserveWebSocket(ctx context.Context, direction string, kind coderws.MessageType, payload []byte) {
	if capture := FromContext(ctx); capture != nil {
		capture.observeWebSocket(direction, kind, payload)
	}
}

func WriteWebSocket(ctx context.Context, conn *coderws.Conn, kind coderws.MessageType, payload []byte) error {
	err := conn.Write(ctx, kind, payload)
	if err == nil {
		ObserveWebSocket(ctx, "output", kind, payload)
	}
	return err
}

func (c *Capture) observeWebSocket(direction string, kind coderws.MessageType, payload []byte) {
	if direction != "input" && direction != "output" {
		return
	}
	message := struct {
		Time   time.Time       `json:"time"`
		Type   string          `json:"message_type"`
		Body   json.RawMessage `json:"body,omitempty"`
		Base64 string          `json:"base64,omitempty"`
	}{Time: time.Now(), Type: "text"}
	if json.Valid(payload) {
		message.Body = json.RawMessage(payload)
	} else {
		message.Base64 = base64.StdEncoding.EncodeToString(payload)
	}
	if !json.Valid(payload) && kind == coderws.MessageText {
		message.Body, _ = json.Marshal(string(payload))
		message.Base64 = ""
	}
	if kind == coderws.MessageBinary {
		message.Type = "binary"
	}
	encoded, _ := json.Marshal(message)
	encoded = append(encoded, '\n')
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.websocket = true
	var previous *Capture
	if direction == "input" && gjson.GetBytes(payload, "type").String() == "response.create" {
		previous = c.turn
		c.turnSeq++
		record := c.record
		if c.refresh != nil {
			record = c.refresh(record)
		}
		record.ID = ""
		record.ParentID = c.record.ID
		record.CreatedAt = time.Now()
		record.FinishedAt = time.Time{}
		record.Model = gjson.GetBytes(payload, "model").String()
		record.Protocol = "websocket"
		record.Input = BodyInfo{ContentType: "application/x-ndjson", Format: "websocket-jsonl", Complete: true}
		record.Output = BodyInfo{ContentType: "application/x-ndjson", Format: "websocket-jsonl"}
		c.turn = c.recorder.Begin(record)
		if c.turn != nil {
			c.turn.SetRefresh(c.refresh)
		}
	}
	turn := c.turn
	terminal := ""
	if direction == "output" {
		terminal = eventOutcome(string(payload))
		if terminal != "" {
			c.lastTurn = c.turn
			c.turn = nil
		}
	}
	c.mu.Unlock()
	if previous != nil {
		record := previous.snapshot()
		record.Outcome = "interrupted"
		previous.Finish(record)
	}
	if direction == "input" {
		c.Input(encoded)
		if turn != nil {
			turn.Input(encoded)
		}
	} else {
		c.Output(encoded)
		if turn != nil {
			turn.Output(encoded)
		}
	}
	if terminal != "" && turn != nil {
		record := turn.snapshot()
		record.StatusCode = 200
		record.Outcome = terminal
		record.Output.Complete = terminal != "incomplete"
		turn.Finish(record)
	}
}
