package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type workBuddyClient struct {
	accounts   AccountRepository
	httpClient *http.Client
	locks      sync.Map
	now        func() time.Time
}

func newWorkBuddyClient(accounts AccountRepository, account *Account, proxyURL string) *workBuddyClient {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	if proxyURL != "" {
		if parsed, err := url.Parse(proxyURL); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &workBuddyClient{accounts: accounts, httpClient: &http.Client{Transport: transport}, now: time.Now}
}

func (c *workBuddyClient) RoundTrip(ctx context.Context, request *http.Request, account *Account) (*http.Response, error) {
	if account.Type == AccountTypeOAuth && workBuddyNeedsRefresh(account, c.now()) {
		lock := c.accountLock(account.ID)
		lock.Lock()
		defer lock.Unlock()
		fresh, err := c.accounts.GetByID(ctx, account.ID)
		if err != nil {
			return nil, err
		}
		if fresh == nil || fresh.Platform != PlatformWorkBuddy {
			return nil, errors.New("WorkBuddy账号不存在")
		}
		if workBuddyNeedsRefresh(fresh, c.now()) {
			if err := c.refresh(ctx, fresh); err != nil {
				return nil, err
			}
		}
		account = fresh
	}
	outgoing := request.Clone(ctx)
	outgoing.Header = request.Header.Clone()
	outgoing.Host = ""
	outgoing.RequestURI = ""
	for name := range outgoing.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-sub2api-workbuddy-") {
			delete(outgoing.Header, name)
		}
	}
	workBuddySign(outgoing.Header, account, request.Method == http.MethodPost)
	if request.Method == http.MethodPost {
		body, err := io.ReadAll(io.LimitReader(request.Body, 64<<20))
		if err != nil {
			return nil, err
		}
		body, err = prepareWorkBuddyChatRequest(body)
		if err != nil {
			return nil, err
		}
		compressed, err := gzipWorkBuddyBody(body)
		if err != nil {
			return nil, err
		}
		outgoing.Body = io.NopCloser(bytes.NewReader(compressed))
		outgoing.ContentLength = int64(len(compressed))
		outgoing.Header.Set("Content-Type", "application/json")
		outgoing.Header.Set("Content-Encoding", "gzip")
	}
	return c.httpClient.Do(outgoing)
}

func (c *workBuddyClient) accountLock(id int64) *sync.Mutex {
	lock, _ := c.locks.LoadOrStore(id, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (c *workBuddyClient) refresh(ctx context.Context, account *Account) error {
	refreshToken := account.GetCredential("refresh_token")
	if refreshToken == "" {
		return errors.New("WorkBuddy账号没有刷新令牌，请重新登录")
	}
	endpoint := workBuddyBaseURL(account)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v2/plugin/auth/token/refresh", bytes.NewReader([]byte("{}")))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Refresh-Token", refreshToken)
	request.Header.Set("User-Agent", workBuddyUserAgent(account))
	response, err := c.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return err
	}
	var envelope struct {
		Code json.Number    `json:"code"`
		Msg  string         `json:"msg"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("WorkBuddy令牌刷新响应不是JSON: %w", err)
	}
	code, _ := envelope.Code.Int64()
	if response.StatusCode < 200 || response.StatusCode >= 300 || code != 0 {
		return fmt.Errorf("WorkBuddy令牌刷新失败（HTTP %d）：%s", response.StatusCode, workBuddyErrorMessage(body))
	}
	credentials := workBuddyCredentialSnapshot{
		AccessToken:      workBuddyString(envelope.Data["accessToken"], envelope.Data["access_token"]),
		RefreshToken:     workBuddyString(envelope.Data["refreshToken"], envelope.Data["refresh_token"]),
		UID:              workBuddyString(envelope.Data["uid"]),
		Domain:           workBuddyString(envelope.Data["domain"]),
		EnterpriseID:     workBuddyString(envelope.Data["enterpriseId"], envelope.Data["enterprise_id"]),
		TokenType:        workBuddyString(envelope.Data["tokenType"], envelope.Data["token_type"]),
		ExpiresAt:        workBuddyInt64(envelope.Data["expiresAt"], envelope.Data["expires_at"]),
		RefreshExpiresAt: workBuddyInt64(envelope.Data["refreshExpiresAt"], envelope.Data["refresh_expires_at"]),
	}
	if credentials.ExpiresAt == 0 {
		if seconds := workBuddyInt64(envelope.Data["expiresIn"], envelope.Data["expires_in"]); seconds > 0 {
			credentials.ExpiresAt = c.now().Add(time.Duration(seconds) * time.Second).UnixMilli()
		}
	}
	if credentials.RefreshExpiresAt == 0 {
		if seconds := workBuddyInt64(envelope.Data["refreshExpiresIn"], envelope.Data["refresh_expires_in"]); seconds > 0 {
			credentials.RefreshExpiresAt = c.now().Add(time.Duration(seconds) * time.Second).UnixMilli()
		}
	}
	if credentials.AccessToken == "" {
		return errors.New("WorkBuddy未返回新的访问令牌")
	}
	serialized, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	return s_persistWorkBuddyCredentials(ctx, c.accounts, account.ID, serialized)
}

// s_persistWorkBuddyCredentials is kept separate to make the repository update
// and account invariants explicit in the built-in integration.
func s_persistWorkBuddyCredentials(ctx context.Context, accounts AccountRepository, id int64, raw []byte) error {
	return (&OpenAIGatewayService{accountRepo: accounts}).PersistWorkBuddyCredentials(ctx, id, raw)
}

func workBuddyNeedsRefresh(account *Account, now time.Time) bool {
	if account == nil || account.Type != AccountTypeOAuth || account.GetCredential("refresh_token") == "" || account.GetCredential("access_token") == "" {
		return false
	}
	expiresAt := workBuddyCredentialInt64(account, "expires_at")
	return expiresAt > 0 && now.Add(time.Minute).UnixMilli() >= expiresAt
}

func workBuddyBaseURL(account *Account) string {
	baseURL := strings.TrimRight(strings.TrimSpace(account.GetCredential("base_url")), "/")
	if baseURL != "" {
		return baseURL
	}
	if account.GetCredential("site") == WorkBuddySiteAI {
		return "https://www.workbuddy.ai"
	}
	return "https://copilot.tencent.com"
}

func workBuddyUserAgent(account *Account) string {
	if account.GetCredential("site") == WorkBuddySiteAI {
		return "WorkBuddy/5.6.2 WorkBuddy AI/5.6.2 CLI/2.177.0"
	}
	return "WorkBuddy/5.9.3 WorkBuddy/5.9.3 CLI/2.165.0"
}

func workBuddySign(headers http.Header, account *Account, chat bool) {
	accessToken := account.GetCredential("access_token")
	uid := account.GetCredential("uid")
	if account.Type == AccountTypeAPIKey {
		accessToken = account.GetCredential("api_key")
		headers.Set("X-API-Key", accessToken)
		if uid == "" {
			key := accessToken
			if len(key) > 8 {
				key = key[len(key)-8:]
			}
			uid = "anonymous_" + key
		}
	}
	headers.Set("Authorization", "Bearer "+accessToken)
	headers.Set("X-User-Id", uid)
	if domain := account.GetCredential("domain"); domain != "" && account.Type != AccountTypeAPIKey {
		headers.Set("X-Domain", domain)
	}
	if enterpriseID := account.GetCredential("enterprise_id"); enterpriseID != "" {
		headers.Set("X-Enterprise-Id", enterpriseID)
		headers.Set("X-Tenant-Id", enterpriseID)
	}
	headers.Set("Accept", "application/json")
	headers.Set("User-Agent", workBuddyUserAgent(account))
	headers.Set("X-Product", "SaaS")
	headers.Set("X-IDE-Type", "WorkBuddy")
	headers.Set("X-IDE-Name", "WorkBuddy")
	headers.Set("X-IDE-Version", map[bool]string{true: "5.6.2", false: "5.9.3"}[account.GetCredential("site") == WorkBuddySiteAI])
	headers.Set("X-Requested-With", "XMLHttpRequest")
	headers.Set("X-Agent-Intent", "craft")
	headers.Set("X-Agent-Purpose", "conversation")
	if chat {
		headers.Set("Accept", "text/event-stream")
		headers.Set("X-Agent-Type", "main")
		if account.GetCredential("site") != WorkBuddySiteAI {
			headers.Set("X-Agent-Runtime", "local-agent")
		}
		headers.Set("X-Stainless-Retry-Count", "0")
		headers.Set("X-Stainless-Timeout", "1200")
		headers.Set("X-Stainless-Lang", "js")
		headers.Set("X-Stainless-Package-Version", "6.25.0")
		headers.Set("X-Stainless-Runtime", "node")
		headers.Set("X-Stainless-Runtime-Version", "v22.21.1")
	}
}

func gzipWorkBuddyBody(body []byte) ([]byte, error) {
	var out bytes.Buffer
	writer := gzip.NewWriter(&out)
	if _, err := writer.Write(body); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
