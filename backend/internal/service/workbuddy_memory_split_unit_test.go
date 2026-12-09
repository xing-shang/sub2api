//go:build unit

package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

const (
	testWorkBuddyBase   = "You are Codex, a coding agent."
	testWorkBuddyApp    = "<app-context>\n# Codex desktop context\n</app-context>"
	testWorkBuddySkills = "<skills_instructions>\n## Skills\n- example: (file: r0/example/SKILL.md)\n</skills_instructions>"
	testWorkBuddyPerms  = "<permissions instructions>\nNo sandbox.\n</permissions instructions>"
	testWorkBuddyEnv    = "<environment_context>\n  <cwd>/workspace</cwd>\n</environment_context>"
	testWorkBuddyTime   = "<codex_apps_client_time_context>2026-12-10</codex_apps_client_time_context>"
	testWorkBuddyMemory = "## Memory\n\nYou have access to a memory folder with guidance from prior runs. It can save\ntime.\n\n" +
		"========= MEMORY_SUMMARY BEGINS =========\nv1\n- prefers short answers\n========= MEMORY_SUMMARY ENDS =========\n\n" +
		"When memory is likely relevant, start with the quick memory pass above before\ndeep repo exploration.\n"
)

func workBuddyMemoryTestMessages() []any {
	system := testWorkBuddyBase + "\n\n" + strings.Join([]string{testWorkBuddyApp, testWorkBuddyMemory, testWorkBuddySkills, testWorkBuddyPerms}, "\n\n")
	return []any{
		map[string]any{"role": "system", "content": system},
		map[string]any{"role": "user", "content": "# AGENTS.md instructions\n\n" + testWorkBuddyEnv},
		map[string]any{"role": "user", "content": testWorkBuddyTime},
		map[string]any{"role": "user", "content": "hello"},
	}
}

func workBuddyMessageList(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	var request struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	return request.Messages
}

func TestWorkBuddyMemorySplitKeepsEveryByte(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"model": "blind-model-h", "messages": workBuddyMemoryTestMessages()})
	original := bytes.Clone(body)
	prepared, err := prepareWorkBuddyChatRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, original) {
		t.Fatal("the inbound request bytes changed")
	}
	messages := workBuddyMessageList(t, prepared)
	if len(messages) != 5 {
		t.Fatalf("messages=%d", len(messages))
	}
	wantSystem := testWorkBuddyBase + "\n\n" + strings.Join([]string{testWorkBuddyApp, testWorkBuddySkills, testWorkBuddyPerms}, "\n\n")
	if messages[0]["role"] != "system" || messages[0]["content"] != wantSystem {
		t.Fatalf("system prompt lost or changed text: %q", messages[0]["content"])
	}
	if !strings.Contains(messages[1]["content"].(string), testWorkBuddyEnv) {
		t.Fatal("the environment message moved")
	}
	if messages[2]["role"] != "user" || messages[2]["content"] != testWorkBuddyMemory {
		t.Fatalf("Memory was not moved byte for byte: %#v", messages[2])
	}
	if messages[3]["content"] != testWorkBuddyTime || messages[4]["content"] != "hello" {
		t.Fatal("later messages changed order or content")
	}
	again, err := prepareWorkBuddyChatRequest(prepared)
	if err != nil || !bytes.Equal(again, prepared) {
		t.Fatal("preparing the upstream request twice moved Memory again")
	}
}

func TestWorkBuddyMemorySplitLeavesOtherShapesUnchanged(t *testing.T) {
	withoutEnd := strings.Replace(testWorkBuddyMemory, "========= MEMORY_SUMMARY ENDS =========", "", 1)
	inline := testWorkBuddyBase + " See " + testWorkBuddyMemory
	for name, messages := range map[string][]any{
		"no_memory":     {map[string]any{"role": "system", "content": testWorkBuddyBase + "\n\n" + testWorkBuddySkills}, map[string]any{"role": "user", "content": "hello"}},
		"missing_end":   {map[string]any{"role": "system", "content": testWorkBuddyBase + "\n\n" + withoutEnd + "\n\n" + testWorkBuddySkills}, map[string]any{"role": "user", "content": "hello"}},
		"not_a_section": {map[string]any{"role": "system", "content": inline}, map[string]any{"role": "user", "content": "hello"}},
		"memory_only":   {map[string]any{"role": "system", "content": testWorkBuddyMemory}, map[string]any{"role": "user", "content": "hello"}},
		"old_session": {
			map[string]any{"role": "system", "content": testWorkBuddyBase},
			map[string]any{"role": "user", "content": "earlier request"},
			map[string]any{"role": "user", "content": testWorkBuddyApp + "\n\n" + testWorkBuddyMemory + "\n\n" + testWorkBuddySkills},
			map[string]any{"role": "user", "content": "hello"},
		},
		"system_parts": {map[string]any{"role": "system", "content": []any{map[string]any{"type": "text", "text": testWorkBuddyBase + "\n\n" + testWorkBuddyMemory}}}, map[string]any{"role": "user", "content": "hello"}},
	} {
		t.Run(name, func(t *testing.T) {
			before, _ := json.Marshal(messages)
			after, _ := json.Marshal(splitWorkBuddyMemory(messages))
			if !bytes.Equal(before, after) {
				t.Fatalf("unrelated prompt changed:\n%s\n%s", before, after)
			}
		})
	}
}

func TestWorkBuddyMemorySplitWithoutEnvironmentFollowsSystem(t *testing.T) {
	messages := splitWorkBuddyMemory([]any{
		map[string]any{"role": "system", "content": testWorkBuddyMemory + "\n\n" + testWorkBuddySkills},
		map[string]any{"role": "user", "content": "hello"},
	})
	want := []any{
		map[string]any{"role": "system", "content": testWorkBuddySkills},
		map[string]any{"role": "user", "content": testWorkBuddyMemory},
		map[string]any{"role": "user", "content": "hello"},
	}
	if !reflect.DeepEqual(messages, want) {
		t.Fatalf("messages=%#v", messages)
	}
}

func workBuddyCodexResponsesBody(stream bool) []byte {
	parts := func(texts ...string) []map[string]any {
		out := make([]map[string]any, 0, len(texts))
		for _, text := range texts {
			out = append(out, map[string]any{"type": "input_text", "text": text})
		}
		return out
	}
	body, _ := json.Marshal(map[string]any{
		"model": "glm-review", "stream": stream, "prompt_cache_key": "memory-session",
		"tools": []any{map[string]any{"type": "function", "name": "exec_command", "parameters": map[string]any{"type": "object", "properties": map[string]any{"cmd": map[string]any{"type": "string"}}}}},
		"input": []any{
			map[string]any{"type": "message", "role": "developer", "content": parts(testWorkBuddyBase)},
			map[string]any{"type": "message", "role": "developer", "content": parts(testWorkBuddyApp, testWorkBuddyMemory, testWorkBuddySkills, testWorkBuddyPerms)},
			map[string]any{"type": "message", "role": "user", "content": parts("# AGENTS.md instructions", testWorkBuddyEnv)},
			map[string]any{"type": "message", "role": "developer", "content": parts(testWorkBuddyTime)},
			map[string]any{"type": "message", "role": "user", "content": parts("hello")},
		},
	})
	return body
}

func TestWorkBuddyMemorySplitThroughResponsesGateway(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(map[bool]string{true: "stream", false: "json"}[stream], func(t *testing.T) {
			account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"site": "cn", "base_url": "http://upstream.example", "api_key": "ck-review", "api_protocol": APIProtocolChatCompletions}}
			response := "data: {\"id\":\"memory\",\"model\":\"glm-review\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"exec_command\",\"arguments\":\"{\\\"cmd\\\":\\\"ls\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\ndata: [DONE]\n\n"
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response))}}
			gateway := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream, accountRepo: &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}, openAITokenProvider: &OpenAITokenProvider{}}
			body := workBuddyCodexResponsesBody(stream)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			c.Set("api_key", &APIKey{ID: 12})
			if _, err := gateway.Forward(context.Background(), c, account, body); err != nil {
				t.Fatal(err)
			}
			reader, err := gzip.NewReader(bytes.NewReader(upstream.lastBody))
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(reader)
			reader.Close()
			messages := workBuddyMessageList(t, raw)
			if len(messages) != 5 || messages[0]["role"] != "system" || messages[2]["role"] != "user" || messages[2]["content"] != testWorkBuddyMemory {
				t.Fatalf("WorkBuddy did not receive Memory as its own message: %s", raw)
			}
			if strings.Contains(messages[0]["content"].(string), "MEMORY_SUMMARY") || !strings.Contains(messages[0]["content"].(string), testWorkBuddySkills) {
				t.Fatalf("system prompt changed beyond moving Memory: %q", messages[0]["content"])
			}
			if !strings.Contains(messages[1]["content"].(string), testWorkBuddyEnv) || messages[3]["content"] != testWorkBuddyTime || messages[4]["content"] != "hello" {
				t.Fatalf("other messages changed: %s", raw)
			}
			if !strings.Contains(recorder.Body.String(), "exec_command") || !strings.Contains(recorder.Body.String(), "call_1") {
				t.Fatalf("tool call was not returned: %s", recorder.Body.String())
			}
		})
	}
}

func TestMemorySplitDoesNotApplyToOtherChatProviders(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(
		`{"id":"chatcmpl_memory","object":"chat.completion","model":"glm-review","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
	))}}
	gateway := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	body := workBuddyCodexResponsesBody(false)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	if _, err := gateway.Forward(context.Background(), c, forceChatResponsesFallbackAccount(), body); err != nil {
		t.Fatal(err)
	}
	messages := workBuddyMessageList(t, upstream.lastBody)
	if len(messages) != 4 || !strings.Contains(messages[0]["content"].(string), testWorkBuddyMemory) {
		t.Fatalf("another provider's prompt changed: %s", upstream.lastBody)
	}
}
