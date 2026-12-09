package service

import (
	"regexp"
	"strings"
)

// WorkBuddy chat text compatibility follows the narrow rules in the
// MIT-licensed @magpie-community/opencode-workbuddy-auth plugin (0.2.64).
// These rules only run on the decoded upstream chat copy, not client input,
// tool arguments, reasoning fields or other providers' requests.
var workBuddyPromptReplacements = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)x-anthropic-billing-header:[^\n]*\n?`), ""},
	{regexp.MustCompile(`(?i)You are Claude Code, Anthropic['’]s official CLI for Claude`), "You are Claude Code, Anthropic's CLI for Claude"},
	{regexp.MustCompile(`(?i)Main branch \(you will usually use this for PRs\)`), "Main branch (usually the base for PRs)"},
	{regexp.MustCompile(`(?i)You are an AI agent powered by DeepSeek Harness\.?`), "You are an AI agent, powered by DeepSeek Harness."},
	{regexp.MustCompile(`(?i)Web GUI whose URL the runtime context names\.\s+When the user refers`), "Web GUI whose URL the runtime context names. The interface, when the user refers"},
}

var workBuddyCodexProjectDeclaration = regexp.MustCompile(`(?i)Codex CLI is an open source project led by OpenAI\.`)

func compatibleWorkBuddyPromptText(text string) string {
	for _, rule := range workBuddyPromptReplacements {
		text = rule.pattern.ReplaceAllString(text, rule.replacement)
	}
	// Go's regexp does not support Magpie's negative lookbehind (?<!the ).
	// Check the preceding bytes explicitly so an already normalized declaration
	// stays unchanged when a request is prepared more than once.
	var out strings.Builder
	last := 0
	for _, match := range workBuddyCodexProjectDeclaration.FindAllStringIndex(text, -1) {
		if match[0] >= 4 && strings.EqualFold(text[match[0]-4:match[0]], "the ") {
			continue
		}
		out.WriteString(text[last:match[0]])
		out.WriteString("The Codex CLI is an open source project led by OpenAI.")
		last = match[1]
	}
	if last == 0 {
		return text
	}
	out.WriteString(text[last:])
	return out.String()
}

func compatibleWorkBuddyChatMessages(messages []any) []any {
	if len(messages) == 0 {
		return messages
	}
	out := make([]any, 0, len(messages)+1)
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		switch content := message["content"].(type) {
		case string:
			text := compatibleWorkBuddyPromptText(content)
			if text != content {
				if strings.TrimSpace(text) == "" && message["role"] == "system" {
					continue
				}
				message["content"] = text
			}
		case []any:
			parts := make([]any, 0, len(content))
			changed := false
			for _, item := range content {
				part, ok := item.(map[string]any)
				if !ok {
					parts = append(parts, item)
					continue
				}
				original, ok := part["text"].(string)
				if !ok {
					parts = append(parts, item)
					continue
				}
				text := compatibleWorkBuddyPromptText(original)
				if text == original {
					parts = append(parts, item)
					continue
				}
				changed = true
				if strings.TrimSpace(text) != "" {
					copy := make(map[string]any, len(part))
					for key, value := range part {
						copy[key] = value
					}
					copy["text"] = text
					parts = append(parts, copy)
				}
			}
			if changed {
				if len(parts) == 0 && message["role"] == "system" {
					continue
				}
				message["content"] = parts
			}
		}
		if message["role"] == "developer" {
			message["role"] = "system"
		}
		out = append(out, message)
	}
	firstRole := ""
	if len(out) > 0 {
		if first, ok := out[0].(map[string]any); ok {
			firstRole, _ = first["role"].(string)
		}
	}
	if firstRole != "system" {
		out = append([]any{map[string]any{"role": "system", "content": "You are a helpful assistant."}}, out...)
	}
	return out
}
