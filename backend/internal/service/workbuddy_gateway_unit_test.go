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
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestWorkBuddyFullChatGateway(t *testing.T) {
	for _, typ := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		for _, stream := range []bool{true, false} {
			name := typ + map[bool]string{true: "/stream", false: "/json"}[stream]
			t.Run(name, func(t *testing.T) {
				account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: typ, Concurrency: 1, Credentials: map[string]any{"site": "cn", "base_url": "http://upstream.example", "access_token": "wb-access", "api_key": "ck-review", "api_protocol": APIProtocolChatCompletions}}
				upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"id\":\"review-chat\",\"model\":\"glm-review\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\ndata: [DONE]\n\n"))}}
				gateway := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream, accountRepo: &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}, openAITokenProvider: &OpenAITokenProvider{}}
				body, _ := json.Marshal(map[string]any{"model": "glm-review", "stream": stream, "messages": []map[string]any{{"role": "user", "content": "hello"}}})
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
				result, err := gateway.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
				if err != nil {
					t.Fatal(err)
				}
				if result.Usage.InputTokens != 3 || result.Usage.OutputTokens != 2 {
					t.Fatalf("usage=%#v", result.Usage)
				}
				if upstream.lastReq.URL.Path != "/v2/chat/completions" || upstream.lastReq.Header.Get("Content-Encoding") != "gzip" {
					t.Fatal("gateway bypassed the WorkBuddy transport")
				}
				gz, err := gzip.NewReader(bytes.NewReader(upstream.lastBody))
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := io.ReadAll(gz)
				gz.Close()
				if !strings.Contains(string(raw), `"stream":true`) {
					t.Fatalf("WorkBuddy must stream upstream: %s", raw)
				}
				if !strings.Contains(recorder.Body.String(), "hello") {
					t.Fatalf("response lost text: %s", recorder.Body.String())
				}
				if !stream && !json.Valid(recorder.Body.Bytes()) {
					t.Fatalf("non-streaming client received SSE instead of JSON: %s", recorder.Body.String())
				}
			})
		}
	}
}

func TestWorkBuddySyncCatalogPersistsAccountModelsAndCapabilities(t *testing.T) {
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"site": "cn", "access_token": "wb-access", "base_url": "http://upstream.example"}}
	repo := &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"agents":[{"name":"cli","models":["glm-review"]}],"models":[{"id":"glm-review","name":"GLM","maxInputTokens":128000,"maxOutputTokens":8192,"onlyReasoning":false,"supportsImages":false},{"id":"image-review","name":"Image"}]}}`))}}
	testService := &AccountTestService{accountRepo: repo, httpUpstream: upstream, openaiGatewayService: &OpenAIGatewayService{accountRepo: repo, httpUpstream: upstream}}
	catalog, err := testService.SyncUpstreamModelCatalog(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Models) != 1 || catalog.Models[0] != "glm-review" {
		t.Fatalf("catalog=%#v", catalog)
	}
	saved, _ := repo.GetByID(context.Background(), 91)
	if saved.GetModelMapping()["glm-review"] != "glm-review" {
		t.Fatal("new account's models were not saved")
	}
	if saved.GetCredential("access_token") != "wb-access" {
		t.Fatal("catalog sync removed the credential")
	}
	metadata := saved.GetUpstreamModelMetadataSnapshot()
	if metadata == nil || metadata.Models["glm-review"].ContextWindow != 128000 {
		t.Fatalf("model context metadata was lost: %#v", metadata)
	}
	if upstream.lastReq.URL.Path != "/v3/config" || upstream.lastReq.Header.Get("Authorization") != "Bearer wb-access" {
		t.Fatal("catalog did not use WorkBuddy's own API")
	}
}

func TestWorkBuddyFullResponsesGateway(t *testing.T) {
	for _, typ := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		for _, stream := range []bool{false, true} {
			t.Run(typ+map[bool]string{false: "/json", true: "/stream"}[stream], func(t *testing.T) {
				account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: typ, Concurrency: 1, Credentials: map[string]any{"site": "cn", "base_url": "http://upstream.example", "access_token": "wb-access", "api_key": "ck-review", "api_protocol": APIProtocolChatCompletions}}
				response := "data: {\"id\":\"review-responses\",\"model\":\"glm-review\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5,\"cached_tokens\":2}}\n\ndata: [DONE]\n\n"
				upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response))}}
				gateway := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream, accountRepo: &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}, openAITokenProvider: &OpenAITokenProvider{}}
				body, _ := json.Marshal(map[string]any{"model": "glm-review", "input": "hello", "stream": stream, "prompt_cache_key": "test-conversation"})
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
				c.Set("api_key", &APIKey{ID: 12})
				result, err := gateway.Forward(context.Background(), c, account, body)
				if err != nil {
					t.Fatal(err)
				}
				if result.Usage.InputTokens != 3 || result.Usage.OutputTokens != 2 || result.Usage.CacheReadInputTokens != 2 {
					t.Fatalf("usage=%#v", result.Usage)
				}
				if conversation := upstream.lastReq.Header.Get(codeBuddyConversationHeader); len(conversation) != 32 {
					t.Fatalf("missing WorkBuddy conversation ID: %q", conversation)
				}
				if !strings.Contains(recorder.Body.String(), "\"input_tokens_details\":{\"cached_tokens\":2}") {
					t.Fatalf("Responses output lost WorkBuddy cache usage: %s", recorder.Body.String())
				}
				if upstream.lastReq.URL.Path != "/v2/chat/completions" {
					t.Fatalf("wrong upstream: %s", upstream.lastReq.URL)
				}
				if !strings.Contains(recorder.Body.String(), "hello") {
					t.Fatalf("lost response content: %s", recorder.Body.String())
				}
				if !stream && !json.Valid(recorder.Body.Bytes()) {
					t.Fatalf("non-streaming Responses output is not JSON: %s", recorder.Body.String())
				}
				if stream && !strings.Contains(recorder.Body.String(), "response.completed") {
					t.Fatalf("stream lacks the Responses completion event: %s", recorder.Body.String())
				}
			})
		}
	}
}

func TestWorkBuddyConversationIDIsStableAndIsolated(t *testing.T) {
	conversationID := func(apiKeyID, accountID int64, session, input string) string {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("session_id", session)
		c.Set("api_key", &APIKey{ID: apiKeyID})
		rememberOpenCodeInboundBody(c, []byte(input))
		headers := make(http.Header)
		applyWorkBuddyConversationID(c, &Account{ID: accountID}, headers, nil)
		return headers.Get(codeBuddyConversationHeader)
	}
	first := conversationID(12, 91, "chat", "{\"input\":\"first\"}")
	if len(first) != 32 || first != conversationID(12, 91, "chat", "{\"input\":\"next\"}") {
		t.Fatal("WorkBuddy conversation ID changed across turns")
	}
	if got := conversationID(12, 91, "", "{\"prompt_cache_key\":\"chat\"}"); got != first {
		t.Fatal("WorkBuddy conversation ID did not survive protocol conversion")
	}
	if first == conversationID(13, 91, "chat", "") || first == conversationID(12, 92, "chat", "") || first == conversationID(12, 91, "other-chat", "") {
		t.Fatal("WorkBuddy conversation ID collided across clients, accounts, or conversations")
	}
	if conversationID(12, 91, "", "") != "" || conversationID(0, 91, "chat", "") != "" {
		t.Fatal("WorkBuddy conversation ID requires a client key and stable session")
	}
}
