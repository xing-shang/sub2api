package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	WorkBuddySiteCN = "cn"
	WorkBuddySiteAI = "ai"
)

type WorkBuddyAuthSite struct {
	ID       string
	Name     string
	Endpoint string
	Platform string
	App      string
}

var workBuddyAuthSites = map[string]WorkBuddyAuthSite{
	WorkBuddySiteCN: {ID: WorkBuddySiteCN, Name: "WorkBuddy", Endpoint: "https://copilot.tencent.com", Platform: "workbuddy", App: "5.9.3"},
	WorkBuddySiteAI: {ID: WorkBuddySiteAI, Name: "WorkBuddy AI", Endpoint: "https://www.workbuddy.ai", Platform: "workbuddy-ai", App: "5.6.2"},
}

type WorkBuddyAuthService struct {
	accounts AdminService
	client   *http.Client
	now      func() time.Time
	mu       sync.Mutex
	sessions map[string]*workBuddyAuthSession
}

type workBuddyAuthSession struct {
	ID        string
	Site      WorkBuddyAuthSite
	State     string
	AuthURL   string
	CreatedAt time.Time
}

type WorkBuddyAuthSessionView struct {
	ID        string    `json:"id"`
	Site      string    `json:"site"`
	AuthURL   string    `json:"auth_url"`
	Status    string    `json:"status"`
	AccountID int64     `json:"account_id,omitempty"`
	Message   string    `json:"message,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

func NewWorkBuddyAuthService(accounts AdminService) *WorkBuddyAuthService {
	return &WorkBuddyAuthService{accounts: accounts, client: &http.Client{Timeout: 20 * time.Second}, now: time.Now, sessions: make(map[string]*workBuddyAuthSession)}
}

func (s *WorkBuddyAuthService) Start(ctx context.Context, siteID string) (*WorkBuddyAuthSessionView, error) {
	site, ok := workBuddyAuthSites[strings.ToLower(strings.TrimSpace(siteID))]
	if !ok {
		return nil, errors.New("site must be cn or ai")
	}
	var envelope struct {
		Code json.Number `json:"code"`
		Msg  string      `json:"msg"`
		Data struct {
			State   string `json:"state"`
			AuthURL string `json:"authUrl"`
		} `json:"data"`
	}
	if err := s.call(ctx, site, http.MethodPost, "/v2/plugin/auth/state?platform="+url.QueryEscape(site.Platform), nil, nil, &envelope); err != nil {
		return nil, err
	}
	if envelope.Data.State == "" || envelope.Data.AuthURL == "" {
		return nil, errors.New("WorkBuddy returned no browser authorization URL")
	}
	authURL, err := url.Parse(envelope.Data.AuthURL)
	if err != nil || authURL.Scheme != "https" || authURL.Host == "" {
		return nil, errors.New("WorkBuddy returned an unsafe authorization URL")
	}
	query := authURL.Query()
	query.Set("version", site.App)
	query.Set("loginSessionId", randomWorkBuddyID())
	authURL.RawQuery = query.Encode()
	session := &workBuddyAuthSession{ID: randomWorkBuddyID(), Site: site, State: envelope.Data.State, AuthURL: authURL.String(), CreatedAt: s.now()}
	s.mu.Lock()
	for id, existing := range s.sessions {
		if s.now().Sub(existing.CreatedAt) > 10*time.Minute {
			delete(s.sessions, id)
		}
	}
	s.sessions[session.ID] = session
	s.mu.Unlock()
	return &WorkBuddyAuthSessionView{ID: session.ID, Site: site.ID, AuthURL: session.AuthURL, Status: "pending", ExpiresAt: session.CreatedAt.Add(5 * time.Minute)}, nil
}

func (s *WorkBuddyAuthService) Status(ctx context.Context, id string) (*WorkBuddyAuthSessionView, error) {
	s.mu.Lock()
	session := s.sessions[id]
	s.mu.Unlock()
	if session == nil {
		return nil, errors.New("WorkBuddy sign-in session not found")
	}
	view := &WorkBuddyAuthSessionView{ID: session.ID, Site: session.Site.ID, AuthURL: session.AuthURL, Status: "pending", ExpiresAt: session.CreatedAt.Add(5 * time.Minute)}
	if s.now().After(view.ExpiresAt) {
		view.Status = "expired"
		return view, nil
	}
	var token struct {
		Code json.Number    `json:"code"`
		Msg  string         `json:"msg"`
		Data map[string]any `json:"data"`
	}
	if err := s.call(ctx, session.Site, http.MethodGet, "/v2/plugin/auth/token?state="+url.QueryEscape(session.State), nil, nil, &token); err != nil {
		view.Message = err.Error()
		return view, nil
	}
	if len(token.Data) == 0 {
		return view, nil
	}
	access := workBuddyString(token.Data["accessToken"], token.Data["access_token"])
	refresh := workBuddyString(token.Data["refreshToken"], token.Data["refresh_token"])
	if access == "" {
		return nil, errors.New("WorkBuddy returned no access token")
	}
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+access)
	domain := workBuddyString(token.Data["domain"])
	if domain != "" {
		headers.Set("X-Domain", domain)
	}
	headers.Set("X-No-User-Id", "true")
	headers.Set("X-No-Enterprise-Id", "true")
	var who struct {
		Code json.Number    `json:"code"`
		Msg  string         `json:"msg"`
		Data map[string]any `json:"data"`
	}
	if err := s.call(ctx, session.Site, http.MethodGet, "/v2/plugin/login/account?state="+url.QueryEscape(session.State), headers, nil, &who); err != nil {
		return nil, err
	}
	uid := workBuddyString(who.Data["uid"])
	name := workBuddyString(who.Data["name"], who.Data["nickname"], who.Data["email"], who.Data["accountName"])
	if name == "" {
		name = session.Site.Name + " " + uid
	}
	credentials := map[string]any{
		"site": session.Site.ID, "base_url": session.Site.Endpoint,
		"access_token": access, "refresh_token": refresh, "uid": uid, "domain": domain,
		"api_protocol": APIProtocolChatCompletions,
	}
	for _, item := range []struct {
		key    string
		values []string
	}{
		{"expires_at", []string{"expiresAt", "expires_at"}},
		{"refresh_expires_at", []string{"refreshExpiresAt", "refresh_expires_at"}},
		{"enterprise_id", []string{"enterpriseId", "enterprise_id"}},
		{"token_type", []string{"tokenType", "token_type"}},
	} {
		if value := workBuddyFirst(token.Data, item.values...); value != nil {
			credentials[item.key] = value
		}
	}
	account, err := s.accounts.CreateAccount(ctx, &CreateAccountInput{Name: name, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: credentials, Concurrency: 1})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
	view.Status = "complete"
	view.AccountID = account.ID
	view.Message = "WorkBuddy account created"
	return view, nil
}

func (s *WorkBuddyAuthService) call(ctx context.Context, site WorkBuddyAuthSite, method, path string, headers http.Header, body any, target any) error {
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(site.Endpoint, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "WorkBuddy/"+site.App)
	if body == nil {
		req.Header.Set("X-No-Authorization", "true")
	}
	for key, values := range headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("WorkBuddy authorization returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var envelope struct {
		Code json.Number `json:"code"`
		Msg  string      `json:"msg"`
	}
	_ = json.Unmarshal(data, &envelope)
	if code, _ := envelope.Code.Int64(); code != 0 && code != 11217 && code != 12151 {
		return fmt.Errorf("WorkBuddy authorization error %d: %s", code, envelope.Msg)
	}
	if err := json.Unmarshal(data, target); err != nil {
		return err
	}
	return nil
}

func workBuddyString(values ...any) string {
	for _, value := range values {
		switch item := value.(type) {
		case string:
			if strings.TrimSpace(item) != "" {
				return strings.TrimSpace(item)
			}
		case json.Number:
			return item.String()
		case float64:
			return fmt.Sprintf("%.0f", item)
		}
	}
	return ""
}

func workBuddyFirst(data map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, ok := data[key]; ok && value != nil {
			return value
		}
	}
	return nil
}

func randomWorkBuddyID() string {
	data := make([]byte, 16)
	if _, err := rand.Read(data); err != nil {
		panic(err)
	}
	return hex.EncodeToString(data)
}
