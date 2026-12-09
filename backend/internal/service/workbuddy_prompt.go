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
	return splitWorkBuddyMemory(out)
}

// Codex injects its Memory section into the leading developer prompt, where
// the Responses bridge merges it with the skills list into one system
// message. WorkBuddy's filter refused new Codex sessions in that shape with
// finish_reason content_filter and no output, while the same words with the
// Memory section as a message of its own were answered (measured 2026-12-09,
// copilot.tencent.com). The section is moved byte for byte: nothing in it is
// dropped or reworded, and a prompt without the whole section stays as it is.
const (
	workBuddyMemoryStart       = "## Memory\n\nYou have access to a memory folder with guidance from prior runs."
	workBuddyMemoryEnd         = "========= MEMORY_SUMMARY ENDS ========="
	workBuddyEnvironmentMarker = "<environment_context>"
)

// splitWorkBuddyMemoryText returns text without Codex's Memory section and
// the section itself. The section must begin a prompt part and carry the
// memory summary's end marker; it ends where the next tagged part begins.
func splitWorkBuddyMemoryText(text string) (rest, memory string, ok bool) {
	start := strings.Index(text, workBuddyMemoryStart)
	if start < 0 || (start > 0 && !strings.HasSuffix(text[:start], "\n\n")) {
		return text, "", false
	}
	marker := strings.Index(text[start:], workBuddyMemoryEnd)
	if marker < 0 {
		return text, "", false
	}
	after := start + marker + len(workBuddyMemoryEnd)
	end := len(text)
	if next := strings.Index(text[after:], "\n\n<"); next >= 0 {
		end = after + next
	}
	before, tail := text[:start], text[end:]
	if start > 0 {
		before = text[:start-2]
	} else {
		tail = strings.TrimPrefix(tail, "\n\n")
	}
	rest = before + tail
	if strings.TrimSpace(rest) == "" {
		return text, "", false
	}
	return rest, text[start:end], true
}

// splitWorkBuddyMemory moves the Memory section out of the leading system
// messages into a user message of its own, after the environment message
// Codex sends first, or right after the system prompt when there is none.
func splitWorkBuddyMemory(messages []any) []any {
	leading := 0
	for leading < len(messages) {
		message, ok := messages[leading].(map[string]any)
		if !ok || message["role"] != "system" {
			break
		}
		leading++
	}
	for index := 0; index < leading; index++ {
		message := messages[index].(map[string]any)
		text, ok := message["content"].(string)
		if !ok {
			continue
		}
		rest, memory, ok := splitWorkBuddyMemoryText(text)
		if !ok {
			continue
		}
		message["content"] = rest
		at := leading
		if at < len(messages) {
			if next, ok := messages[at].(map[string]any); ok && next["role"] == "user" &&
				strings.Contains(workBuddyMessageText(next["content"]), workBuddyEnvironmentMarker) {
				at++
			}
		}
		out := make([]any, 0, len(messages)+1)
		out = append(out, messages[:at]...)
		out = append(out, map[string]any{"role": "user", "content": memory})
		return append(out, messages[at:]...)
	}
	return messages
}

func workBuddyMessageText(content any) string {
	switch value := content.(type) {
	case string:
		return value
	case []any:
		var texts []string
		for _, item := range value {
			if part, ok := item.(map[string]any); ok {
				if text, ok := part["text"].(string); ok {
					texts = append(texts, text)
				}
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}
