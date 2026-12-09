package service

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestWorkBuddyPromptCompatibilityRules(t *testing.T) {
	for _, test := range []struct {
		name, input, want string
	}{
		{"codex", "Codex CLI is an open source project led by OpenAI.", "The Codex CLI is an open source project led by OpenAI."},
		{"codex_case", "CODEX CLI IS AN OPEN SOURCE PROJECT LED BY OPENAI.", "The Codex CLI is an open source project led by OpenAI."},
		{"codex_already_normalized", "The Codex CLI is an open source project led by OpenAI.", "The Codex CLI is an open source project led by OpenAI."},
		{"codex_existing_case", "tHe cOdEx CLI is an open source project led by OpenAI.", "tHe cOdEx CLI is an open source project led by OpenAI."},
		{"codex_multiple", "The Codex CLI is an open source project led by OpenAI.\nCodex CLI is an open source project led by OpenAI.", "The Codex CLI is an open source project led by OpenAI.\nThe Codex CLI is an open source project led by OpenAI."},
		{"claude", "You are Claude Code, Anthropic's official CLI for Claude.", "You are Claude Code, Anthropic's CLI for Claude."},
		{"claude_unicode", "You are Claude Code, Anthropic’s official CLI for Claude.", "You are Claude Code, Anthropic's CLI for Claude."},
		{"main_branch", "Main branch (you will usually use this for PRs): main", "Main branch (usually the base for PRs): main"},
		{"deepseek", "You are an AI agent powered by DeepSeek Harness.", "You are an AI agent, powered by DeepSeek Harness."},
		{"deepseek_without_dot", "You are an AI agent powered by DeepSeek Harness", "You are an AI agent, powered by DeepSeek Harness."},
		{"gui", "Web GUI whose URL the runtime context names.\n\nWhen the user refers to it", "Web GUI whose URL the runtime context names. The interface, when the user refers to it"},
		{"billing", "x-anthropic-billing-header: opaque\nKeep the task unchanged.", "Keep the task unchanged."},
		{"ordinary_names", "Codex CLI, Claude Code and DeepSeek Harness are client names. OpenAI leads an open source project.", "Codex CLI, Claude Code and DeepSeek Harness are client names. OpenAI leads an open source project."},
		{"unicode_prefix", "中文：Codex CLI is an open source project led by OpenAI.", "中文：The Codex CLI is an open source project led by OpenAI."},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := compatibleWorkBuddyPromptText(test.input)
			if got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
			if again := compatibleWorkBuddyPromptText(got); again != got {
				t.Fatalf("compatibility rules are not idempotent: %q", again)
			}
		})
	}
}

func TestWorkBuddyPromptCompatibilityAcrossMessageRoles(t *testing.T) {
	declaration := "Codex CLI is an open source project led by OpenAI."
	messages := []any{}
	for _, role := range []string{"system", "developer", "user", "assistant", "tool"} {
		messages = append(messages, map[string]any{"role": role, "content": declaration})
	}
	body, err := json.Marshal(map[string]any{"model": "blind-model-i", "messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(body)
	prepared, err := prepareWorkBuddyChatRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, original) {
		t.Fatal("original client bytes changed")
	}
	var out map[string]any
	if err := json.Unmarshal(prepared, &out); err != nil {
		t.Fatal(err)
	}
	for index, item := range out["messages"].([]any) {
		message := item.(map[string]any)
		if message["content"] != "The "+declaration {
			t.Fatalf("role %v was not normalized", message["role"])
		}
		if index == 1 && message["role"] != "system" {
			t.Fatal("developer role was not normalized")
		}
	}
	again, err := prepareWorkBuddyChatRequest(prepared)
	if err != nil || !bytes.Equal(again, prepared) {
		t.Fatal("preparing the upstream request twice changed it again")
	}
}

func TestWorkBuddyPromptCompatibilityPreservesNonTextData(t *testing.T) {
	declaration := "Codex CLI is an open source project led by OpenAI."
	image := map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.test/" + declaration}}
	call := map[string]any{"id": "call1", "type": "function", "function": map[string]any{"name": "inspect", "arguments": declaration}}
	textPart := map[string]any{"type": "text", "text": declaration, "cache_control": map[string]any{"type": "ephemeral"}}
	input := map[string]any{
		"model": "blind-model-i", "max_tokens": 0, "extra_vars": map[string]any{"original": declaration},
		"tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "inspect", "description": declaration}}},
		"messages": []any{
			map[string]any{"role": "system", "content": "Keep the task unchanged."},
			map[string]any{"role": "user", "content": []any{textPart, image}},
			map[string]any{"role": "assistant", "content": nil, "reasoning_content": declaration, "tool_calls": []any{call}},
		},
	}
	body, _ := json.Marshal(input)
	prepared, err := prepareWorkBuddyChatRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	json.Unmarshal(prepared, &out)
	messages := out["messages"].([]any)
	parts := messages[1].(map[string]any)["content"].([]any)
	if parts[0].(map[string]any)["text"] != "The "+declaration || !reflect.DeepEqual(parts[1], image) {
		t.Fatal("text normalization changed image data or missed the text part")
	}
	if !reflect.DeepEqual(parts[0].(map[string]any)["cache_control"], textPart["cache_control"]) {
		t.Fatal("text part metadata was lost")
	}
	assistant := messages[2].(map[string]any)
	if assistant["reasoning_content"] != declaration || !reflect.DeepEqual(assistant["tool_calls"].([]any)[0], call) {
		t.Fatal("tool arguments or reasoning content were rewritten")
	}
	if out["extra_vars"].(map[string]any)["original"] != declaration || out["max_tokens"] != float64(0) {
		t.Fatal("unrelated request values changed")
	}
	if !reflect.DeepEqual(out["tools"], input["tools"]) {
		t.Fatal("tool definitions changed")
	}
}

func TestWorkBuddyPromptCompatibilityDropsOnlyEmptyBillingSystem(t *testing.T) {
	for _, content := range []any{
		"x-anthropic-billing-header: opaque\n",
		[]any{map[string]any{"type": "text", "text": "x-anthropic-billing-header: opaque\n"}},
	} {
		messages := compatibleWorkBuddyChatMessages([]any{
			map[string]any{"role": "system", "content": content},
			map[string]any{"role": "user", "content": "x-anthropic-billing-header: opaque\n"},
		})
		if len(messages) != 2 || messages[0].(map[string]any)["content"] != "You are a helpful assistant." || messages[1].(map[string]any)["role"] != "user" {
			t.Fatalf("wrong empty billing handling: %#v", messages)
		}
	}
	if got := compatibleWorkBuddyChatMessages([]any{map[string]any{"role": "system", "content": "x-anthropic-billing-header: opaque"}}); len(got) != 1 || got[0].(map[string]any)["role"] != "system" {
		t.Fatal("a chat emptied by normalization must still have a system message")
	}
	if got := compatibleWorkBuddyChatMessages(nil); got != nil {
		t.Fatal("an absent chat must not be invented")
	}
}

func TestWorkBuddyPromptCompatibilityKeepsRemainingSystemParts(t *testing.T) {
	content := []any{
		map[string]any{"type": "text", "text": "x-anthropic-billing-header: opaque\n"},
		map[string]any{"type": "text", "text": "Keep this exact instruction."},
		map[string]any{"type": "opaque", "value": 0},
	}
	messages := compatibleWorkBuddyChatMessages([]any{map[string]any{"role": "system", "content": content}})
	parts := messages[0].(map[string]any)["content"].([]any)
	if !reflect.DeepEqual(parts, content[1:]) {
		t.Fatalf("unrelated system content changed: %#v", parts)
	}
}

func TestWorkBuddyPromptCompatibilityInTransport(t *testing.T) {
	declaration := "Codex CLI is an open source project led by OpenAI."
	var payload map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Encoding") != "gzip" {
			t.Error("chat body was not compressed")
		}
		gzipReader, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		defer gzipReader.Close()
		if err := json.NewDecoder(gzipReader).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	account := &Account{ID: 72, Platform: PlatformWorkBuddy, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "ck-test", "site": "cn", "base_url": upstream.URL}}
	gateway := &OpenAIGatewayService{accountRepo: newWorkBuddyAccountRepoStub(account)}
	body, _ := json.Marshal(map[string]any{"model": "blind-model-i", "stream": true,
		"messages": []any{map[string]any{"role": "developer", "content": declaration}, map[string]any{"role": "user", "content": "Reply OK."}}})
	request := httptest.NewRequest(http.MethodPost, upstream.URL+"/v2/chat/completions", bytes.NewReader(body))
	response, err := gateway.doWorkBuddyUpstream(request, "", account)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	messages := payload["messages"].([]any)
	if messages[0].(map[string]any)["role"] != "system" || messages[0].(map[string]any)["content"] != "The "+declaration {
		t.Fatal("WorkBuddy transport did not apply the compatibility rules")
	}
	if !strings.Contains(string(body), declaration) || strings.Contains(string(body), "The "+declaration) {
		t.Fatal("the original inbound body was changed")
	}
}

func TestWorkBuddyPromptCompatibilityDoesNotTouchBillingRequest(t *testing.T) {
	declaration := "Codex CLI is an open source project led by OpenAI."
	body, _ := json.Marshal(map[string]any{"memo": declaration})
	var received []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received, _ = io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") != "" {
			t.Error("non-chat request was compressed")
		}
		io.WriteString(w, `{"code":0,"data":{}}`)
	}))
	defer upstream.Close()
	account := &Account{ID: 73, Platform: PlatformWorkBuddy, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "ck-test", "site": "cn", "base_url": upstream.URL}}
	gateway := &OpenAIGatewayService{accountRepo: newWorkBuddyAccountRepoStub(account)}
	request := httptest.NewRequest(http.MethodPost, upstream.URL+"/billing/meter/get-user-resource-summary", bytes.NewReader(body))
	response, err := gateway.doWorkBuddyUpstream(request, "", account)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if !bytes.Equal(received, body) {
		t.Fatal("non-chat request body was normalized")
	}
}
