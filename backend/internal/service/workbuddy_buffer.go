package service

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
)

// WorkBuddy always streams upstream. Preserve the caller's non-streaming
// Chat Completions contract rather than labelling raw SSE as JSON.
func bufferWorkBuddyChatCompletion(source io.Reader, model string) ([]byte, error) {
	reader := bufio.NewReader(source)
	result := map[string]any{"object": "chat.completion", "model": model}
	choices := map[int]map[string]any{}
	tools := map[int]map[int]map[string]any{}
	seen, finished := false, false
	for {
		line, err := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				finished = true
				break
			}
			var chunk map[string]any
			if json.Unmarshal([]byte(data), &chunk) != nil {
				return nil, errors.New("WorkBuddy返回了无效的聊天数据")
			}
			if chunk["error"] != nil {
				return nil, errors.New("WorkBuddy返回了聊天错误")
			}
			seen = true
			for _, key := range []string{"id", "created", "model", "usage", "system_fingerprint", "service_tier"} {
				if value, ok := chunk[key]; ok && value != nil {
					result[key] = value
				}
			}
			items, _ := chunk["choices"].([]any)
			for _, item := range items {
				incoming, _ := item.(map[string]any)
				if incoming == nil {
					continue
				}
				index := workBuddyChunkIndex(incoming["index"])
				choice := choices[index]
				if choice == nil {
					choice = map[string]any{"index": index, "message": map[string]any{"role": "assistant", "content": ""}, "finish_reason": nil}
					choices[index] = choice
				}
				if reason, ok := incoming["finish_reason"]; ok && reason != nil {
					choice["finish_reason"] = reason
					finished = true
				}
				if logprobs, ok := incoming["logprobs"]; ok {
					choice["logprobs"] = logprobs
				}
				delta, _ := incoming["delta"].(map[string]any)
				if message, ok := incoming["message"].(map[string]any); ok {
					delta = message
				}
				message := choice["message"].(map[string]any)
				for key, value := range delta {
					if key == "tool_calls" {
						continue
					}
					if key == "content" || key == "reasoning_content" || key == "refusal" {
						if text, ok := value.(string); ok {
							previous, _ := message[key].(string)
							message[key] = previous + text
						}
					} else if value != nil {
						message[key] = value
					}
				}
				calls, _ := delta["tool_calls"].([]any)
				for _, item := range calls {
					call, _ := item.(map[string]any)
					if call == nil {
						continue
					}
					callIndex := workBuddyChunkIndex(call["index"])
					if tools[index] == nil {
						tools[index] = map[int]map[string]any{}
					}
					saved := tools[index][callIndex]
					if saved == nil {
						saved = map[string]any{"type": "function", "function": map[string]any{"name": "", "arguments": ""}}
						tools[index][callIndex] = saved
					}
					for _, key := range []string{"id", "type"} {
						if value, ok := call[key]; ok {
							saved[key] = value
						}
					}
					fn, _ := call["function"].(map[string]any)
					merged := saved["function"].(map[string]any)
					for _, key := range []string{"name", "arguments"} {
						if text, ok := fn[key].(string); ok {
							previous, _ := merged[key].(string)
							merged[key] = previous + text
						}
					}
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				return nil, err
			}
			if !finished {
				return nil, errors.New("WorkBuddy聊天流在完成前中断")
			}
			break
		}
	}
	if !seen || len(choices) == 0 {
		return nil, errors.New("WorkBuddy未返回聊天数据")
	}
	indices := make([]int, 0, len(choices))
	for index := range choices {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	out := make([]any, 0, len(indices))
	for _, index := range indices {
		choice := choices[index]
		if calls := tools[index]; len(calls) > 0 {
			ordered := make([]int, 0, len(calls))
			for i := range calls {
				ordered = append(ordered, i)
			}
			sort.Ints(ordered)
			list := make([]any, 0, len(ordered))
			for _, i := range ordered {
				list = append(list, calls[i])
			}
			choice["message"].(map[string]any)["tool_calls"] = list
		}
		out = append(out, choice)
	}
	result["choices"] = out
	if _, ok := result["id"]; !ok {
		result["id"] = "chatcmpl-" + randomWorkBuddyID()
	}
	return json.Marshal(result)
}

func workBuddyChunkIndex(value any) int {
	if number, ok := value.(float64); ok && number >= 0 {
		return int(number)
	}
	return 0
}
