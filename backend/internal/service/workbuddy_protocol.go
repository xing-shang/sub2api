package service

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var unsafeWorkBuddyToolName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func prepareWorkBuddyChatRequest(body []byte) ([]byte, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil || request == nil {
		return nil, fmt.Errorf("聊天请求必须是JSON对象: %w", err)
	}
	request["stream"] = true
	delete(request, "stream_options")
	if maximum, ok := request["max_completion_tokens"]; ok {
		request["max_tokens"] = maximum
		delete(request, "max_completion_tokens")
	}
	if messages, ok := request["messages"].([]any); ok {
		for _, item := range messages {
			message, ok := item.(map[string]any)
			if ok && message["role"] == "developer" {
				message["role"] = "system"
			}
		}
	}
	if tools, ok := request["tools"].([]any); ok {
		for _, item := range tools {
			tool, ok := item.(map[string]any)
			if !ok {
				continue
			}
			function, ok := tool["function"].(map[string]any)
			if !ok {
				continue
			}
			name, _ := function["name"].(string)
			function["name"] = safeWorkBuddyToolName(name)
		}
	}
	if choice, ok := request["tool_choice"].(map[string]any); ok {
		if function, ok := choice["function"].(map[string]any); ok {
			name, _ := function["name"].(string)
			request["tool_choice"] = safeWorkBuddyToolName(name)
		}
	}
	if choice, _ := request["tool_choice"].(string); choice == "required" || choice == "auto" {
		request["tool_choice"] = choice
	}
	return json.Marshal(request)
}

func safeWorkBuddyToolName(name string) string {
	name = unsafeWorkBuddyToolName.ReplaceAllString(strings.TrimSpace(name), "_")
	if name == "" {
		return "tool"
	}
	return name
}

func workBuddyErrorMessage(body []byte) string {
	var envelope struct {
		Message string `json:"message"`
		Msg     string `json:"msg"`
		Error   any    `json:"error"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		if envelope.Message != "" {
			return envelope.Message
		}
		if envelope.Msg != "" {
			return envelope.Msg
		}
		if text, ok := envelope.Error.(string); ok && text != "" {
			return text
		}
	}
	return strings.TrimSpace(string(body))
}
