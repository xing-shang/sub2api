package service

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWorkBuddyCredentialsPersist(t *testing.T) {
	account := &Account{ID: 42, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "old", "refresh_token": "old", "site": "cn"}}
	repo := newWorkBuddyAccountRepoStub(account)
	gateway := &OpenAIGatewayService{accountRepo: repo}
	err := gateway.PersistWorkBuddyCredentials(context.Background(), 42, []byte(`{"access_token":"new","refresh_token":"new-refresh","expires_at":1234567890000}`))
	if err != nil {
		t.Fatal(err)
	}
	if account.GetCredential("access_token") != "new" || account.GetCredential("refresh_token") != "new-refresh" {
		t.Fatalf("credentials = %#v", account.Credentials)
	}
	if account.GetCredential("site") != "cn" {
		t.Fatal("unrelated credentials were removed")
	}
}

func TestWorkBuddyProtocolAndModels(t *testing.T) {
	account := &Account{Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"base_url": "https://copilot.tencent.com"}}
	if got := resolveUpstreamProtocol(account, APIProtocolResponses, "gpt-test", nil); got != APIProtocolChatCompletions {
		t.Fatalf("protocol = %s", got)
	}
	gateway := &OpenAIGatewayService{}
	target, err := gateway.rawChatCompletionsURL(account)
	if err != nil || target != "https://copilot.tencent.com/v2/chat/completions" {
		t.Fatalf("target=%s err=%v", target, err)
	}
	models, err := parseWorkBuddyModelIDs([]byte(`{"code":0,"data":{"agents":[{"models":[{"id":"glm-test","name":"GLM Test","maxInputTokens":128000}]}]}}`))
	if err != nil || len(models) != 1 || models[0] != "glm-test" {
		t.Fatalf("models=%v err=%v", models, err)
	}
}

func TestWorkBuddyAuthStartAndComplete(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/plugin/auth/state":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"state": "state-1", "authUrl": "https://login.example/authorize"}})
		case "/v2/plugin/auth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"accessToken": "access", "refreshToken": "refresh", "expiresAt": time.Now().Add(time.Hour).UnixMilli(), "domain": "example.test"}})
		case "/v2/plugin/login/account":
			if r.Header.Get("Authorization") != "Bearer access" {
				t.Error("missing account access token")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"uid": "uid-1", "nickname": "Test User"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	site := workBuddyAuthSites[WorkBuddySiteCN]
	site.Endpoint = server.URL
	workBuddyAuthSites["test"] = site
	defer delete(workBuddyAuthSites, "test")
	address := server.Listener.Addr().(*net.TCPAddr)
	accounts := &workBuddyAdminServiceMock{proxy: &Proxy{ID: 9, Protocol: "http", Host: "127.0.0.1", Port: address.Port, Status: StatusActive}}
	auth := NewWorkBuddyAuthService(accounts)
	notes := "primary group"
	session, err := auth.Start(context.Background(), "test", &CreateAccountInput{
		Name: "user supplied name", Notes: &notes, Platform: PlatformWorkBuddy,
		ProxyID:  func() *int64 { value := int64(9); return &value }(),
		GroupIDs: []int64{12, 18}, Concurrency: 4, Priority: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(session.AuthURL, "https://login.example/authorize") {
		t.Fatalf("auth url = %s", session.AuthURL)
	}
	result, err := auth.Status(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "complete" || result.AccountID != 7 {
		t.Fatalf("result=%#v", result)
	}
	if accounts.input == nil || accounts.input.Platform != PlatformWorkBuddy || accounts.input.Credentials["access_token"] != "access" {
		t.Fatalf("input=%#v", accounts.input)
	}
	if accounts.input.Name != "user supplied name" || accounts.input.Notes == nil || *accounts.input.Notes != notes || accounts.input.Concurrency != 4 || accounts.input.Priority != 3 {
		t.Fatalf("account form was not retained: %#v", accounts.input)
	}
	if len(accounts.input.GroupIDs) != 2 || accounts.input.GroupIDs[1] != 18 || accounts.input.ProxyID == nil || *accounts.input.ProxyID != 9 {
		t.Fatalf("group or proxy was not retained: %#v", accounts.input)
	}
	repeated, err := auth.Status(context.Background(), session.ID)
	if err != nil || repeated.Status != "complete" || repeated.AccountID != 7 || accounts.calls != 1 {
		t.Fatalf("repeated poll created another account: result=%#v calls=%d err=%v", repeated, accounts.calls, err)
	}
	if _, err := auth.Start(context.Background(), "test", &CreateAccountInput{Platform: "openai"}); err == nil {
		t.Fatal("non-WorkBuddy account platform was accepted")
	}
}

type workBuddyAdminServiceMock struct {
	AdminService
	input *CreateAccountInput
	calls int
	proxy *Proxy
}

func (s *workBuddyAdminServiceMock) GetProxy(_ context.Context, _ int64) (*Proxy, error) {
	return s.proxy, nil
}

func (s *workBuddyAdminServiceMock) CreateAccount(_ context.Context, input *CreateAccountInput) (*Account, error) {
	s.calls++
	s.input = input
	return &Account{ID: 7, Platform: input.Platform, Type: input.Type}, nil
}

type workBuddyAccountRepoStub struct {
	pluginDirRepoStub
	account *Account
}

func TestWorkBuddyBuiltInTransport(t *testing.T) {
	var received http.Header
	var payload map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		if r.URL.Path != "/v2/chat/completions" {
			t.Fatalf("path=%s", r.URL.Path)
		}
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		defer gz.Close()
		body, err := io.ReadAll(gz)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	account := &Account{ID: 51, Platform: PlatformWorkBuddy, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "ck_local_12345678", "site": "cn", "base_url": upstream.URL}}
	gateway := &OpenAIGatewayService{accountRepo: newWorkBuddyAccountRepoStub(account)}
	req := httptest.NewRequest(http.MethodPost, upstream.URL+"/v2/chat/completions", strings.NewReader(`{"model":"glm-test","messages":[{"role":"user","content":"hello"}]}`))
	response, err := gateway.doWorkBuddyUpstream(req, "", account)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || !strings.Contains(string(body), "OK") {
		t.Fatalf("body=%s err=%v", body, err)
	}
	if received.Get("Authorization") != "Bearer ck_local_12345678" || received.Get("X-API-Key") != "ck_local_12345678" {
		t.Fatalf("unexpected auth headers: %#v", received)
	}
	if payload["stream"] != true || payload["model"] != "glm-test" {
		t.Fatalf("payload=%#v", payload)
	}
}

func newWorkBuddyAccountRepoStub(account *Account) *workBuddyAccountRepoStub {
	return &workBuddyAccountRepoStub{pluginDirRepoStub: pluginDirRepoStub{byPlatform: map[string][]Account{PlatformWorkBuddy: {*account}}}, account: account}
}

func (r *workBuddyAccountRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	if r.account == nil || r.account.ID != id {
		return nil, nil
	}
	return r.account, nil
}
func (r *workBuddyAccountRepoStub) Update(_ context.Context, account *Account) error {
	r.account = account
	r.byPlatform[PlatformWorkBuddy] = []Account{*account}
	return nil
}
