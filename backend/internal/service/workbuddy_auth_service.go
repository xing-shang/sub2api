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

var ErrWorkBuddySignInNotFound = errors.New("WorkBuddy sign-in session not found")

type WorkBuddyAuthSite struct {
	ID, Name, Endpoint, Platform, App string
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
	Account   *CreateAccountInput
	CreatedAt time.Time
	client    *http.Client
	mu        sync.Mutex
	polling   bool
	token     map[string]any
	completed *WorkBuddyAuthSessionView
}

type WorkBuddyAccountInput struct {
	Name           string   `json:"name"`
	Notes          string   `json:"notes"`
	Platform       string   `json:"platform"`
	Type           string   `json:"type"`
	ProxyID        *int64   `json:"proxy_id"`
	Concurrency    int      `json:"concurrency"`
	Priority       int      `json:"priority"`
	RateMultiplier *float64 `json:"rate_multiplier"`
	GroupIDs       []int64  `json:"group_ids"`
	ExpiresAt      *int64   `json:"expires_at"`
}

type WorkBuddySignInRequest struct {
	Site    string                 `json:"site" binding:"required"`
	Account *WorkBuddyAccountInput `json:"account"`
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

type workBuddyAPIError struct {
	Code   int64
	Status int
}

func (e *workBuddyAPIError) Error() string {
	return fmt.Sprintf("WorkBuddy authorization failed (HTTP %d, code %d)", e.Status, e.Code)
}

func NewWorkBuddyAuthService(accounts AdminService) *WorkBuddyAuthService {
	return &WorkBuddyAuthService{accounts: accounts, client: &http.Client{Timeout: 20 * time.Second}, now: time.Now, sessions: make(map[string]*workBuddyAuthSession)}
}

func (s *WorkBuddyAuthService) Start(ctx context.Context, siteID string, account *CreateAccountInput) (*WorkBuddyAuthSessionView, error) {
	site, ok := workBuddyAuthSites[strings.ToLower(strings.TrimSpace(siteID))]
	if !ok {
		return nil, errors.New("site must be cn or ai")
	}
	if account != nil {
		if account.Platform != "" && account.Platform != PlatformWorkBuddy {
			return nil, errors.New("account platform must be workbuddy")
		}
		if account.Type != "" && account.Type != AccountTypeOAuth && account.Type != AccountTypeAPIKey {
			return nil, errors.New("account type must be oauth")
		}
		copy := *account
		copy.GroupIDs = append([]int64(nil), account.GroupIDs...)
		account = &copy
	}
	client := s.client
	if account != nil && account.ProxyID != nil {
		proxy, err := s.accounts.GetProxy(ctx, *account.ProxyID)
		if err != nil || proxy == nil {
			return nil, errors.New("WorkBuddy login proxy is unavailable")
		}
		proxyURL, err := url.Parse(proxy.URL())
		if err != nil {
			return nil, errors.New("WorkBuddy login proxy is invalid")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = http.ProxyURL(proxyURL)
		copy := *client
		copy.Transport = transport
		client = &copy
	}
	var envelope struct {
		Code json.Number `json:"code"`
		Data struct {
			State   string `json:"state"`
			AuthURL string `json:"authUrl"`
		} `json:"data"`
	}
	headers := make(http.Header)
	for _, key := range []string{"X-No-Authorization", "X-No-User-Id", "X-No-Enterprise-Id", "X-No-Department-Info"} {
		headers.Set(key, "true")
	}
	if err := s.call(ctx, client, site, http.MethodPost, "/v2/plugin/auth/state?platform="+url.QueryEscape(site.Platform), headers, map[string]any{}, &envelope); err != nil {
		return nil, err
	}
	if envelope.Data.State == "" || envelope.Data.AuthURL == "" {
		return nil, errors.New("WorkBuddy returned no browser authorization URL")
	}
	authURL, err := url.Parse(envelope.Data.AuthURL)
	if err != nil || authURL.Scheme != "https" || authURL.Host == "" || authURL.User != nil {
		return nil, errors.New("WorkBuddy returned an unsafe authorization URL")
	}
	query := authURL.Query()
	query.Set("version", site.App)
	query.Set("loginSessionId", randomWorkBuddyID())
	authURL.RawQuery = query.Encode()
	session := &workBuddyAuthSession{ID: randomWorkBuddyID(), Site: site, State: envelope.Data.State, AuthURL: authURL.String(), Account: account, CreatedAt: s.now(), client: client}
	s.mu.Lock()
	for id, existing := range s.sessions {
		if s.now().Sub(existing.CreatedAt) > 10*time.Minute {
			delete(s.sessions, id)
		}
	}
	s.sessions[session.ID] = session
	s.mu.Unlock()
	return session.view(), nil
}

func (session *workBuddyAuthSession) view() *WorkBuddyAuthSessionView {
	return &WorkBuddyAuthSessionView{ID: session.ID, Site: session.Site.ID, AuthURL: session.AuthURL, Status: "pending", ExpiresAt: session.CreatedAt.Add(5 * time.Minute)}
}

func (s *WorkBuddyAuthService) Status(ctx context.Context, id string) (*WorkBuddyAuthSessionView, error) {
	s.mu.Lock()
	session := s.sessions[id]
	s.mu.Unlock()
	if session == nil {
		return nil, ErrWorkBuddySignInNotFound
	}
	session.mu.Lock()
	if session.completed != nil {
		copy := *session.completed
		session.mu.Unlock()
		return &copy, nil
	}
	view := session.view()
	if !s.now().Before(view.ExpiresAt) {
		view.Status = "expired"
		session.mu.Unlock()
		return view, nil
	}
	if session.polling {
		session.mu.Unlock()
		return view, nil
	}
	session.polling = true
	token := session.token
	session.mu.Unlock()
	defer func() { session.mu.Lock(); session.polling = false; session.mu.Unlock() }()

	if token == nil {
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		if err := s.call(ctx, session.client, session.Site, http.MethodGet, "/v2/plugin/auth/token?state="+url.QueryEscape(session.State), nil, nil, &envelope); err != nil {
			return s.authPollError(session, view, err, 11217)
		}
		token = envelope.Data
		if len(token) == 0 {
			return view, nil
		}
		if workBuddyString(token["accessToken"], token["access_token"]) == "" {
			return s.failSignIn(session, view, "WorkBuddy未返回访问令牌，请重新登录"), nil
		}
		session.mu.Lock()
		session.token = token
		session.mu.Unlock()
	}
	access := workBuddyString(token["accessToken"], token["access_token"])
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+access)
	authSite := session.Site
	domain := workBuddyString(token["domain"])
	authSite.Endpoint = workBuddyEndpoint(authSite.Endpoint, domain, AccountTypeOAuth)
	if domain == "" {
		if endpoint, err := url.Parse(authSite.Endpoint); err == nil {
			domain = endpoint.Host
		}
	}
	headers.Set("X-Domain", domain)
	headers.Set("X-No-User-Id", "true")
	headers.Set("X-No-Enterprise-Id", "true")
	var who struct {
		Data map[string]any `json:"data"`
	}
	if err := s.call(ctx, session.client, authSite, http.MethodGet, "/v2/plugin/login/account?state="+url.QueryEscape(session.State), headers, nil, &who); err != nil {
		return s.authPollError(session, view, err, 12151)
	}
	uid := workBuddyString(who.Data["uid"])
	if uid == "" {
		return s.failSignIn(session, view, "WorkBuddy未返回有效的账号身份，请重新登录"), nil
	}
	name := workBuddyString(who.Data["name"], who.Data["nickname"], who.Data["email"], who.Data["accountName"])
	if name == "" {
		name = session.Site.Name + " " + uid
	}
	credentials := workBuddyTokenCredentials(token, s.now())
	credentials["site"] = session.Site.ID
	credentials["base_url"] = authSite.Endpoint
	credentials["uid"] = uid
	credentials["api_protocol"] = APIProtocolChatCompletions
	enterpriseID := workBuddyString(who.Data["enterpriseId"], who.Data["enterprise_id"], token["enterpriseId"], token["enterprise_id"])
	if enterpriseID == "" && workBuddyString(who.Data["type"]) != "" && !strings.EqualFold(workBuddyString(who.Data["type"]), "personal") {
		var list struct {
			Data struct {
				Accounts []map[string]any `json:"accounts"`
			} `json:"data"`
		}
		if err := s.call(ctx, session.client, authSite, http.MethodGet, "/v2/plugin/accounts", headers, nil, &list); err != nil {
			return s.authPollError(session, view, err, 0)
		}
		enterpriseID = workBuddySelectedEnterprise(who.Data, list.Data.Accounts)
		if enterpriseID == "" {
			return s.failSignIn(session, view, "无法确认所选企业账号，请在WorkBuddy登录页重新选择账号"), nil
		}
	}
	if enterpriseID != "" {
		credentials["enterprise_id"] = enterpriseID
	}
	input := &CreateAccountInput{Name: name, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: credentials, Concurrency: 1, Priority: 1}
	if session.Account != nil {
		copy := *session.Account
		input = &copy
		if strings.TrimSpace(input.Name) == "" {
			input.Name = name
		} else {
			input.Name = strings.TrimSpace(input.Name)
		}
		input.Platform = PlatformWorkBuddy
		input.Type = AccountTypeOAuth
		input.Credentials = credentials
	}
	if input.Concurrency <= 0 {
		input.Concurrency = 1
	}
	if input.Priority <= 0 {
		input.Priority = 1
	}
	account, err := s.accounts.CreateAccount(ctx, input)
	if err != nil {
		// A save can fail after creating the row (for example group binding);
		// never automatically replay a non-idempotent account creation.
		return s.failSignIn(session, view, "账号保存未完成，请先检查账号列表，再重新登录添加账号"), nil
	}
	view.Status = "complete"
	view.AccountID = account.ID
	view.Message = "账号已创建"
	session.mu.Lock()
	saved := *view
	session.completed = &saved
	session.token = nil
	session.mu.Unlock()
	return view, nil
}

func workBuddySelectedEnterprise(who map[string]any, accounts []map[string]any) string {
	uid, typ := workBuddyString(who["uid"]), workBuddyString(who["type"])
	var same, last, all []string
	for _, account := range accounts {
		id := workBuddyString(account["enterpriseId"], account["enterprise_id"])
		if id == "" || workBuddyString(account["uid"]) != uid {
			continue
		}
		all = append(all, id)
		if strings.EqualFold(workBuddyString(account["type"]), typ) {
			same = append(same, id)
		}
		if account["lastLogin"] == true {
			last = append(last, id)
		}
	}
	for _, candidate := range [][]string{same, last, all} {
		if len(candidate) == 1 {
			return candidate[0]
		}
	}
	return ""
}

func (s *WorkBuddyAuthService) failSignIn(session *workBuddyAuthSession, view *WorkBuddyAuthSessionView, message string) *WorkBuddyAuthSessionView {
	view.Status = "failed"
	view.Message = message
	session.mu.Lock()
	saved := *view
	session.completed = &saved
	session.token = nil
	session.mu.Unlock()
	return view
}

func (s *WorkBuddyAuthService) authPollError(session *workBuddyAuthSession, view *WorkBuddyAuthSessionView, err error, pendingCode int64) (*WorkBuddyAuthSessionView, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, err
	}
	var apiErr *workBuddyAPIError
	if errors.As(err, &apiErr) {
		if apiErr.Code == pendingCode && pendingCode != 0 {
			return view, nil
		}
		return s.failSignIn(session, view, apiErr.Error()), nil
	}
	view.Message = "暂时无法读取WorkBuddy登录状态，正在重试…"
	return view, nil
}

func (s *WorkBuddyAuthService) call(ctx context.Context, client *http.Client, site WorkBuddyAuthSite, method, path string, headers http.Header, body, target any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(site.Endpoint, "/")+path, reader)
	if err != nil {
		return errors.New("WorkBuddy authorization URL is invalid")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "WorkBuddy/"+site.App)
	for key, values := range headers {
		req.Header[key] = append([]string(nil), values...)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("WorkBuddy authorization request failed")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return errors.New("WorkBuddy authorization response could not be read")
	}
	if len(data) > 1<<20 {
		return errors.New("WorkBuddy authorization response is too large")
	}
	var envelope struct {
		Code json.Number `json:"code"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return errors.New("WorkBuddy authorization response is not JSON")
	}
	code, err := envelope.Code.Int64()
	if err != nil {
		return errors.New("WorkBuddy authorization response has no valid status code")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || code != 0 {
		return &workBuddyAPIError{Code: code, Status: resp.StatusCode}
	}
	return json.Unmarshal(data, target)
}

func workBuddyTokenCredentials(data map[string]any, now time.Time) map[string]any {
	out := map[string]any{"access_token": workBuddyString(data["accessToken"], data["access_token"]), "refresh_token": workBuddyString(data["refreshToken"], data["refresh_token"])}
	for _, item := range []struct {
		key    string
		values []string
	}{
		{"domain", []string{"domain"}}, {"uid", []string{"uid"}}, {"enterprise_id", []string{"enterpriseId", "enterprise_id"}}, {"token_type", []string{"tokenType", "token_type"}},
	} {
		if value := workBuddyString(workBuddyFirst(data, item.values...)); value != "" {
			out[item.key] = value
		}
	}
	for _, item := range []struct {
		key                string
		absolute, relative []string
	}{
		{"expires_at", []string{"expiresAt", "expires_at"}, []string{"expiresIn", "expires_in"}},
		{"refresh_expires_at", []string{"refreshExpiresAt", "refresh_expires_at"}, []string{"refreshExpiresIn", "refresh_expires_in"}},
	} {
		expiry := workBuddyInt64(workBuddyFirst(data, item.absolute...))
		if expiry > 0 && expiry < 100000000000 {
			expiry *= 1000
		}
		if expiry == 0 {
			if seconds := workBuddyInt64(workBuddyFirst(data, item.relative...)); seconds > 0 {
				expiry = now.Add(time.Duration(seconds) * time.Second).UnixMilli()
			}
		}
		if expiry > 0 {
			out[item.key] = expiry
		}
	}
	return out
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
