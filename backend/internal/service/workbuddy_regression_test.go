package service

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkBuddyGatewayCredentialsUseOwnProvider(t *testing.T) {
	gateway := &OpenAIGatewayService{openAITokenProvider: &OpenAITokenProvider{}}
	for _, typ := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		t.Run(typ, func(t *testing.T) {
			account := &Account{Platform: PlatformWorkBuddy, Type: typ, Credentials: map[string]any{"access_token": "wb-access", "api_key": "ck-review"}}
			want := "wb-access"
			if typ == AccountTypeAPIKey {
				want = "ck-review"
			}
			token, _, err := gateway.GetAccessToken(context.Background(), account)
			if err != nil || token != want {
				t.Fatalf("WorkBuddy token should not go through OpenAI: token=%q err=%v", token, err)
			}
		})
	}
}

type workBuddyCopyRepo struct {
	AccountRepository
	mu      sync.Mutex
	account *Account
}

func copyWorkBuddyAccount(a *Account) *Account {
	if a == nil {
		return nil
	}
	out := *a
	out.Credentials = make(map[string]any, len(a.Credentials))
	for k, v := range a.Credentials {
		out.Credentials[k] = v
	}
	return &out
}
func (r *workBuddyCopyRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account == nil || r.account.ID != id {
		return nil, nil
	}
	return copyWorkBuddyAccount(r.account), nil
}
func (r *workBuddyCopyRepo) Update(_ context.Context, a *Account) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.account = copyWorkBuddyAccount(a)
	return nil
}

func TestWorkBuddyRefreshUsesPersistedNewToken(t *testing.T) {
	var auth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			if r.Header.Get("X-Refresh-Token") != "wb-refresh" {
				t.Error("refresh token missing")
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"code":0,"data":{"accessToken":"wb-new","refreshToken":"wb-new-refresh","expiresIn":3600}}`)
			return
		}
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token": "wb-old", "refresh_token": "wb-refresh", "expires_at": time.Now().Add(-time.Minute).UnixMilli(), "base_url": upstream.URL, "site": "cn",
	}}
	repo := &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}
	gateway := &OpenAIGatewayService{accountRepo: repo}
	request := httptest.NewRequest(http.MethodPost, upstream.URL+"/v2/chat/completions", strings.NewReader(`{"model":"glm-review","messages":[{"role":"user","content":"hello"}],"stream":true}`))
	response, err := gateway.doWorkBuddyUpstream(request, "", account)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if auth != "Bearer wb-new" {
		t.Fatalf("request used stale access token after persisted refresh: %q", auth)
	}
	stored, _ := repo.GetByID(context.Background(), 91)
	if stored.GetCredential("refresh_token") != "wb-new-refresh" {
		t.Fatal("rotated refresh token not stored")
	}
}

func TestWorkBuddyAuthWaitingForAccountSelection(t *testing.T) {
	accounts := &workBuddyAdminServiceMock{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/plugin/auth/state":
			io.WriteString(w, `{"code":0,"data":{"state":"review","authUrl":"https://login.example/authorize"}}`)
		case "/v2/plugin/auth/token":
			io.WriteString(w, `{"code":0,"data":{"accessToken":"wb-access","refreshToken":"wb-refresh"}}`)
		case "/v2/plugin/login/account":
			io.WriteString(w, `{"code":12151,"msg":"choose an account","data":null}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	site := workBuddyAuthSites[WorkBuddySiteCN]
	site.Endpoint = upstream.URL
	workBuddyAuthSites["review"] = site
	defer delete(workBuddyAuthSites, "review")
	auth := NewWorkBuddyAuthService(accounts)
	session, err := auth.Start(context.Background(), "review", nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := auth.Status(context.Background(), session.ID)
	if err != nil || result.Status != "pending" || accounts.calls != 0 {
		t.Fatalf("created an account before selection: result=%#v calls=%d err=%v", result, accounts.calls, err)
	}
}

func TestWorkBuddyAuthKeepsNameAndEnterprise(t *testing.T) {
	accounts := &workBuddyAdminServiceMock{}
	var hasNoAuth bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/plugin/auth/state":
			io.WriteString(w, `{"code":0,"data":{"state":"review","authUrl":"https://login.example/authorize"}}`)
		case "/v2/plugin/auth/token":
			io.WriteString(w, `{"code":0,"data":{"accessToken":"wb-access","refreshToken":"wb-refresh","expiresIn":3600}}`)
		case "/v2/plugin/login/account":
			hasNoAuth = r.Header.Get("X-No-Authorization") == "true"
			io.WriteString(w, `{"code":0,"data":{"uid":"uid-review","nickname":"WorkBuddy User","enterpriseId":"enterprise-review","enterpriseName":"Test Team"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	site := workBuddyAuthSites[WorkBuddySiteCN]
	site.Endpoint = upstream.URL
	workBuddyAuthSites["review"] = site
	defer delete(workBuddyAuthSites, "review")
	auth := NewWorkBuddyAuthService(accounts)
	session, err := auth.Start(context.Background(), "review", &CreateAccountInput{Name: "My Team Login", Platform: PlatformWorkBuddy})
	if err != nil {
		t.Fatal(err)
	}
	result, err := auth.Status(context.Background(), session.ID)
	if err != nil || result.Status != "complete" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
	if hasNoAuth {
		t.Error("authenticated account lookup must not set X-No-Authorization")
	}
	if accounts.input.Name != "My Team Login" {
		t.Errorf("custom account name overwritten: %q", accounts.input.Name)
	}
	if accounts.input.Credentials["enterprise_id"] != "enterprise-review" {
		t.Errorf("selected enterprise was lost: %v", accounts.input.Credentials["enterprise_id"])
	}
	if workBuddyInt64(accounts.input.Credentials["expires_at"]) == 0 {
		t.Error("relative token expiry was not saved")
	}
}

func TestWorkBuddyModelCatalogUsesCLIAgent(t *testing.T) {
	models, err := parseWorkBuddyModelIDs([]byte(`{"code":0,"data":{"agents":[{"name":"cli","models":["glm-review"]},{"name":"images","models":["image-review"]}],"models":[{"id":"glm-review","name":"GLM"},{"id":"image-review","name":"Image"},{"id":"local-review","name":"Local"},{"id":"custom:team|team","name":"Team"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(models, []string{"custom:team|team", "glm-review"}) {
		t.Fatalf("unsupported models leaked from non-cli agents: %v", models)
	}
}

func TestWorkBuddyRawChatURLDefaultsToSelectedSite(t *testing.T) {
	gateway := &OpenAIGatewayService{}
	account := &Account{Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"site": "ai"}}
	got, err := gateway.rawChatCompletionsURL(account)
	if err != nil || got != "https://www.workbuddy.ai/v2/chat/completions" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestWorkBuddyToolHistoryMatchesRenamedDefinitions(t *testing.T) {
	body, err := prepareWorkBuddyChatRequest([]byte(`{"model":"glm-review","tools":[{"type":"function","function":{"name":"mcp.tool"}}],"messages":[{"role":"assistant","tool_calls":[{"id":"call1","type":"function","function":{"name":"mcp.tool","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call1","name":"mcp.tool","content":"ok"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	json.Unmarshal(body, &value)
	name := value["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["name"]
	history := value["messages"].([]any)[0].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["name"]
	if name != history {
		t.Fatalf("tool definitions and history no longer match: %v != %v", name, history)
	}
}

func TestWorkBuddyToolChoiceNoneRemovesTools(t *testing.T) {
	body, err := prepareWorkBuddyChatRequest([]byte(`{"tools":[{"type":"function","function":{"name":"tool"}}],"tool_choice":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	json.Unmarshal(body, &value)
	if value["tools"] != nil || value["tool_choice"] != nil {
		t.Fatalf("WorkBuddy none contract not honored: %s", body)
	}
}

func TestWorkBuddyRefresh401Once(t *testing.T) {
	var refreshes int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			refreshes++
			io.WriteString(w, `{"code":0,"data":{"accessToken":"wb-new","expiresIn":3600}}`)
			return
		}
		body, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		io.Copy(io.Discard, body)
		body.Close()
		if r.Header.Get("Authorization") == "Bearer wb-old" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"code":10013}`)
			return
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "wb-old", "refresh_token": "wb-refresh", "base_url": upstream.URL}}
	gateway := &OpenAIGatewayService{accountRepo: &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}}
	req := httptest.NewRequest(http.MethodPost, upstream.URL+"/v2/chat/completions", strings.NewReader(`{"model":"glm-review","messages":[{"role":"user","content":"hello"}],"stream":true}`))
	res, err := gateway.doWorkBuddyUpstream(req, "", account)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || refreshes != 1 {
		t.Fatalf("expired access was not renewed once: HTTP%d, refreshes=%d", res.StatusCode, refreshes)
	}
}

func TestWorkBuddyRefreshIsSharedAcrossRequests(t *testing.T) {
	var refreshes atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			refreshes.Add(1)
			time.Sleep(15 * time.Millisecond)
			io.WriteString(w, `{"code":0,"data":{"accessToken":"wb-new","refreshToken":"wb-rotated","expiresIn":3600}}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer wb-new" {
			t.Error("stale token sent by a concurrent request")
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "wb-old", "refresh_token": "wb-refresh", "expires_at": time.Now().Add(-time.Minute).UnixMilli(), "base_url": upstream.URL}}
	gateway := &OpenAIGatewayService{accountRepo: &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			request := httptest.NewRequest(http.MethodGet, upstream.URL+"/v3/config", nil)
			response, err := gateway.doWorkBuddyUpstream(request, "", copyWorkBuddyAccount(account))
			if err != nil {
				t.Error(err)
				return
			}
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}()
	}
	wg.Wait()
	if refreshes.Load() != 1 {
		t.Fatalf("same refresh token was spent %d times", refreshes.Load())
	}
}

func TestWorkBuddyToolNamesRemainDistinctAndReturnToClient(t *testing.T) {
	var received map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reader, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		defer reader.Close()
		if err := json.NewDecoder(reader).Decode(&received); err != nil {
			t.Error(err)
			return
		}
		fn := received["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
		name, _ := fn["name"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"name\":\""+name+"\"}}]}}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "ck-review", "base_url": upstream.URL}}
	gateway := &OpenAIGatewayService{accountRepo: &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}}
	request := httptest.NewRequest(http.MethodPost, upstream.URL+"/v2/chat/completions", strings.NewReader(`{"tools":[{"type":"function","function":{"name":"mcp.tool"}},{"type":"function","function":{"name":"mcp_tool"}}],"messages":[{"role":"user","content":"hi"}]}`))
	response, err := gateway.doWorkBuddyUpstream(request, "", account)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"name":"mcp.tool"`) {
		t.Fatalf("tool name did not return to the client: %s", body)
	}
	first := received["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["name"]
	second := received["tools"].([]any)[1].(map[string]any)["function"].(map[string]any)["name"]
	if first == second {
		t.Fatalf("distinct client tools collided: %v", first)
	}
}

func TestWorkBuddyManualAccountTestUsesBuiltInTransport(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/chat/completions" {
			t.Errorf("wrong WorkBuddy endpoint %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer wb-access" {
			t.Error("manual test missing WorkBuddy token")
		}
		if r.Header.Get("Content-Encoding") != "gzip" {
			t.Error("manual test is not using built-in transport")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "wb-access", "base_url": upstream.URL}}
	repo := &workBuddyCopyRepo{account: copyWorkBuddyAccount(account)}
	testService := &AccountTestService{accountRepo: repo, openaiGatewayService: &OpenAIGatewayService{accountRepo: repo}}
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/accounts/91/test", nil)
	if err := testService.TestAccountConnection(c, 91, "glm-review", "hello", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(writer.Body.String(), `"type":"test_complete"`) || !strings.Contains(writer.Body.String(), `"success":true`) {
		t.Fatalf("manual test was not successful: %s", writer.Body.String())
	}
}

func TestWorkBuddyOnlyAdvertisesImplementedCapabilities(t *testing.T) {
	account := &Account{Platform: PlatformWorkBuddy, Type: AccountTypeAPIKey}
	if account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityAlphaSearch) || account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityEmbeddings) {
		t.Fatal("unimplemented endpoint was advertised")
	}
	if !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions) || !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses) {
		t.Fatal("supported text protocol was disabled")
	}
}

func TestWorkBuddyCloudHostedEndpointIsConstrained(t *testing.T) {
	tests := []struct {
		domain, want string
		typ          string
	}{
		{"team.sso.copilot.tencent.com", "https://team.sso.copilot.tencent.com", AccountTypeOAuth},
		{"team.copilot.qq.com", "https://team.copilot.qq.com", AccountTypeOAuth},
		{"team.sso.codebuddy.cn", "https://team.sso.codebuddy.cn", AccountTypeOAuth},
		{"tencent.sso.copilot.tencent.com", "https://copilot.tencent.com", AccountTypeOAuth},
		{"evil.example", "https://copilot.tencent.com", AccountTypeOAuth},
		{"team.sso.copilot.tencent.com.evil.example", "https://copilot.tencent.com", AccountTypeOAuth},
		{"team.sso.copilot.tencent.com", "https://copilot.tencent.com", AccountTypeAPIKey},
	}
	for _, test := range tests {
		account := &Account{Platform: PlatformWorkBuddy, Type: test.typ, Credentials: map[string]any{"domain": test.domain, "base_url": "https://copilot.tencent.com"}}
		if got := workBuddyBaseURL(account); got != test.want {
			t.Errorf("domain=%q type=%s got=%q", test.domain, test.typ, got)
		}
	}
}

func TestWorkBuddyNonStreamingChatBecomesJSON(t *testing.T) {
	body, err := bufferWorkBuddyChatCompletion(strings.NewReader("data: {\"id\":\"review-chat\",\"model\":\"glm-review\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hel\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"), "glm-review")
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if json.Unmarshal(body, &response) != nil {
		t.Fatalf("not JSON: %s", body)
	}
	if response["object"] != "chat.completion" {
		t.Fatalf("wrong JSON contract: %s", body)
	}
	content := response["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]
	if content != "hello" {
		t.Fatalf("content=%v", content)
	}
	if response["usage"].(map[string]any)["completion_tokens"] != float64(2) {
		t.Fatal("upstream usage was lost")
	}
}

func TestWorkBuddyNonStreamingTruncationIsNotSuccess(t *testing.T) {
	_, err := bufferWorkBuddyChatCompletion(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"), "glm-review")
	if err == nil {
		t.Fatal("truncated stream was accepted as a complete response")
	}
}

func (r *workBuddyCopyRepo) UpdateExtra(_ context.Context, id int64, patch map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account == nil || r.account.ID != id {
		return fmt.Errorf("account not found")
	}
	extra := make(map[string]any, len(r.account.Extra)+len(patch))
	for key, value := range r.account.Extra {
		extra[key] = value
	}
	for key, value := range patch {
		extra[key] = value
	}
	r.account.Extra = extra
	return nil
}
