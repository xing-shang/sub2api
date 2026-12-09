package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var unsafeWorkBuddyToolName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func prepareWorkBuddyChatRequest(body []byte) ([]byte, error) {
	out, _, err := prepareWorkBuddyChatRequestWithNames(body)
	return out, err
}

func prepareWorkBuddyChatRequestWithNames(body []byte) ([]byte, map[string]string, error) {
	var request map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&request); err != nil || request == nil {
		return nil, nil, fmt.Errorf("聊天请求必须是JSON对象")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, nil, fmt.Errorf("聊天请求必须是单个JSON对象")
	}
	request["stream"] = true
	delete(request, "stream_options")
	if maximum, ok := request["max_completion_tokens"]; ok {
		request["max_tokens"] = maximum
		delete(request, "max_completion_tokens")
	}
	names := map[string]string{}
	aliases := map[string]string{}
	taken := map[string]bool{}
	tools, _ := request["tools"].([]any)
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		fn, _ := tool["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if name != "" && safeWorkBuddyToolName(name) == name {
			taken[name] = true
		}
	}
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		fn, _ := tool["function"].(map[string]any)
		if fn == nil {
			continue
		}
		original, _ := fn["name"].(string)
		safe := safeWorkBuddyToolName(original)
		if safe != original {
			if previous, ok := aliases[original]; ok {
				safe = previous
			} else {
				base := safe
				for index := 2; taken[safe]; index++ {
					suffix := "_" + strconv.Itoa(index)
					stem := base
					if len(stem) > 64-len(suffix) {
						stem = stem[:64-len(suffix)]
					}
					safe = stem + suffix
				}
				aliases[original] = safe
				names[safe] = original
				taken[safe] = true
			}
			fn["name"] = safe
		}
	}
	if messages, ok := request["messages"].([]any); ok {
		messages = compatibleWorkBuddyChatMessages(messages)
		request["messages"] = messages
		for _, item := range messages {
			message, _ := item.(map[string]any)
			if message == nil {
				continue
			}
			calls, _ := message["tool_calls"].([]any)
			for _, item := range calls {
				call, _ := item.(map[string]any)
				fn, _ := call["function"].(map[string]any)
				rewriteWorkBuddyToolName(fn, aliases)
			}
			if message["role"] == "tool" {
				rewriteWorkBuddyToolName(message, aliases)
			}
		}
	}
	if choice, ok := request["tool_choice"].(map[string]any); ok {
		switch choice["type"] {
		case "none":
			request["tool_choice"] = "none"
		case "auto", "required":
			request["tool_choice"] = choice["type"]
		case "function":
			fn, _ := choice["function"].(map[string]any)
			rewriteWorkBuddyToolName(fn, aliases)
			name, _ := fn["name"].(string)
			if strings.TrimSpace(name) == "" {
				name = "auto"
			}
			request["tool_choice"] = name
		default:
			delete(request, "tool_choice")
		}
	}
	if choice, _ := request["tool_choice"].(string); strings.EqualFold(strings.TrimSpace(choice), "none") {
		delete(request, "tool_choice")
		delete(request, "tools")
		delete(request, "functions")
	}
	out, err := json.Marshal(request)
	return out, names, err
}

func rewriteWorkBuddyToolName(fn map[string]any, names map[string]string) {
	if fn == nil {
		return
	}
	original, _ := fn["name"].(string)
	if safe, ok := names[original]; ok {
		fn["name"] = safe
	}
}

func safeWorkBuddyToolName(name string) string {
	name = unsafeWorkBuddyToolName.ReplaceAllString(strings.TrimSpace(name), "_")
	if name == "" {
		name = "tool"
	}
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}
