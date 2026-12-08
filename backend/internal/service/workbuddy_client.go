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
	"regexp"
	"strings"
	"sync"
	"time"
)

type workBuddyClient struct {
	accounts   AccountRepository
	httpClient *http.Client
	send       func(*http.Request) (*http.Response, error)
	locks      *sync.Map
	now        func() time.Time
}

func newWorkBuddyClient(accounts AccountRepository, _ *Account, proxyURL string) *workBuddyClient {
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext, ForceAttemptHTTP2: true, MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 60 * time.Second}
	if proxyURL != "" {
		if parsed, err := url.Parse(proxyURL); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &workBuddyClient{accounts: accounts, httpClient: &http.Client{Transport: transport}, locks: &sync.Map{}, now: time.Now}
}

func (c *workBuddyClient) do(request *http.Request) (*http.Response, error) {
	if c.send != nil {
		return c.send(request)
	}
	return c.httpClient.Do(request)
}

func (c *workBuddyClient) RoundTrip(ctx context.Context, request *http.Request, account *Account) (*http.Response, error) {
	if request == nil || account == nil {
		return nil, errors.New("WorkBuddy请求或账号无效")
	}
	if account.Type == AccountTypeOAuth {
		fresh, err := c.freshAccount(ctx, account, "")
		if err != nil {
			return nil, err
		}
		account = fresh
	}
	outgoing := request.Clone(ctx)
	outgoing.Header = request.Header.Clone()
	outgoing.Host = ""
	outgoing.RequestURI = ""
	for key := range outgoing.Header {
		if strings.HasPrefix(strings.ToLower(key), "x-sub2api-workbuddy-") {
			delete(outgoing.Header, key)
		}
	}
	var toolNames map[string]string
	clientStream := true
	clientModel := ""
	if request.Method == http.MethodPost {
		if request.Body == nil {
			return nil, errors.New("WorkBuddy聊天请求正文不能为空")
		}
		body, err := io.ReadAll(request.Body)
		request.Body.Close()
		if err != nil {
			return nil, err
		}
		var input struct {
			Stream bool   `json:"stream"`
			Model  string `json:"model"`
		}
		if json.Unmarshal(body, &input) == nil {
			clientStream = input.Stream
			clientModel = input.Model
		}
		body, toolNames, err = prepareWorkBuddyChatRequestWithNames(body)
		if err != nil {
			return nil, err
		}
		compressed, err := gzipWorkBuddyBody(body)
		if err != nil {
			return nil, err
		}
		outgoing.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(compressed)), nil }
		outgoing.Body, _ = outgoing.GetBody()
		outgoing.ContentLength = int64(len(compressed))
		outgoing.Header.Set("Content-Type", "application/json")
		outgoing.Header.Set("Content-Encoding", "gzip")
		outgoing.Header.Del("Content-Length")
	}
	workBuddySign(outgoing.Header, account, request.Method == http.MethodPost)
	response, err := c.do(outgoing)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusUnauthorized && account.Type == AccountTypeOAuth && account.GetCredential("refresh_token") != "" {
		io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		response.Body.Close()
		fresh, err := c.freshAccount(ctx, account, account.GetCredential("access_token"))
		if err != nil {
			return nil, err
		}
		retry := outgoing.Clone(ctx)
		retry.Header = outgoing.Header.Clone()
		if outgoing.GetBody != nil {
			retry.Body, err = outgoing.GetBody()
			if err != nil {
				return nil, err
			}
		}
		workBuddySign(retry.Header, fresh, request.Method == http.MethodPost)
		response, err = c.do(retry)
		if err != nil {
			return nil, err
		}
	}
	if len(toolNames) > 0 && response.StatusCode >= 200 && response.StatusCode < 300 && response.Body != nil {
		response.Body = newWorkBuddyToolResponseBody(response.Body, toolNames)
		response.ContentLength = -1
		response.Header.Del("Content-Length")
	}
	if request.Method == http.MethodPost && !clientStream && response.StatusCode >= 200 && response.StatusCode < 300 {
		body, err := bufferWorkBuddyChatCompletion(response.Body, clientModel)
		response.Body.Close()
		if err != nil {
			return nil, err
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
		response.ContentLength = int64(len(body))
		response.Header.Set("Content-Type", "application/json")
		response.Header.Del("Content-Length")
	}
	return response, nil
}

// Keep one refresh lane per account on the gateway, not one per HTTP request.
// Waiting is cancellable; the lane is released before streaming begins.
func acquireWorkBuddyAccountLane(ctx context.Context, locks *sync.Map, id int64) (func(), error) {
	value, _ := locks.LoadOrStore(id, make(chan struct{}, 1))
	lane := value.(chan struct{})
	select {
	case lane <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return func() { <-lane }, nil
}

func (c *workBuddyClient) freshAccount(ctx context.Context, account *Account, rejectedToken string) (*Account, error) {
	release, err := acquireWorkBuddyAccountLane(ctx, c.locks, account.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	fresh, err := c.accounts.GetByID(ctx, account.ID)
	if err != nil {
		return nil, err
	}
	if fresh == nil || fresh.Platform != PlatformWorkBuddy || fresh.Type != AccountTypeOAuth {
		return nil, errors.New("WorkBuddy账号不存在或类型已变更")
	}
	force := rejectedToken != "" && fresh.GetCredential("access_token") == rejectedToken
	if workBuddyNeedsRefresh(fresh, c.now()) || force {
		if until := workBuddyCredentialInt64(fresh, "refresh_expires_at"); until > 0 && c.now().UnixMilli() >= until {
			return nil, errors.New("WorkBuddy刷新令牌已过期，请重新登录")
		}
		if err := c.refresh(ctx, fresh); err != nil {
			return nil, err
		}
		fresh, err = c.accounts.GetByID(ctx, account.ID)
		if err != nil {
			return nil, err
		}
		if fresh == nil {
			return nil, errors.New("WorkBuddy刷新后的账号不可用")
		}
	}
	if strings.TrimSpace(fresh.GetCredential("access_token")) == "" {
		return nil, errors.New("WorkBuddy账号没有访问令牌，请重新登录")
	}
	return fresh, nil
}

func (c *workBuddyClient) refresh(ctx context.Context, account *Account) error {
	token := account.GetCredential("refresh_token")
	if token == "" {
		return errors.New("WorkBuddy账号没有刷新令牌，请重新登录")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, workBuddyBaseURL(account)+"/v2/plugin/auth/token/refresh", strings.NewReader("{}"))
	if err != nil {
		return err
	}
	workBuddySign(request.Header, account, false)
	request.Header.Del("Authorization")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Refresh-Token", token)
	request.Header.Set("X-Auth-Refresh-Source", "plugin")
	response, err := c.do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, (4<<20)+1))
	if err != nil {
		return err
	}
	if len(body) > 4<<20 {
		return errors.New("WorkBuddy令牌刷新响应过大")
	}
	var envelope struct {
		Code json.Number    `json:"code"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return errors.New("WorkBuddy令牌刷新响应不是JSON")
	}
	code, err := envelope.Code.Int64()
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 || code != 0 {
		return fmt.Errorf("WorkBuddy令牌刷新失败（HTTP %d，code %s）", response.StatusCode, envelope.Code)
	}
	credentials := workBuddyTokenCredentials(envelope.Data, c.now())
	if credentials["access_token"] == "" {
		return errors.New("WorkBuddy未返回新的访问令牌")
	}
	serialized, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	return (&OpenAIGatewayService{accountRepo: c.accounts}).PersistWorkBuddyCredentials(ctx, account.ID, serialized)
}

func workBuddyNeedsRefresh(account *Account, now time.Time) bool {
	if account == nil || account.Type != AccountTypeOAuth || account.GetCredential("refresh_token") == "" {
		return false
	}
	expiry := workBuddyCredentialInt64(account, "expires_at")
	return expiry > 0 && now.Add(time.Minute).UnixMilli() >= expiry
}

var workBuddyCloudHostedDomain = regexp.MustCompile(`^(?:[a-z0-9-]+\.sso\.copilot\.tencent\.com|[a-z0-9-]+\.copilot\.qq\.com|[a-z0-9-]+\.sso\.codebuddy\.cn)$`)

func workBuddyEndpoint(base, domain, accountType string) string {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if accountType == AccountTypeOAuth && domain != "tencent.sso.copilot.tencent.com" && domain != "tencent.sso.codebuddy.cn" && workBuddyCloudHostedDomain.MatchString(domain) {
		return "https://" + domain
	}
	return strings.TrimRight(base, "/")
}

func workBuddyBaseURL(account *Account) string {
	base := strings.TrimRight(strings.TrimSpace(account.GetCredential("base_url")), "/")
	if base != "" && base != "https://copilot.tencent.com" && base != "https://www.workbuddy.ai" {
		return base
	}
	if base == "" {
		base = "https://copilot.tencent.com"
		if account.GetCredential("site") == WorkBuddySiteAI {
			base = "https://www.workbuddy.ai"
		}
	}
	return workBuddyEndpoint(base, account.GetCredential("domain"), account.Type)
}

func workBuddyUserAgent(account *Account) string {
	if account.GetCredential("site") == WorkBuddySiteAI {
		return "WorkBuddy/5.6.2 WorkBuddy AI/5.6.2 CLI/2.177.0"
	}
	return "WorkBuddy/5.9.3 WorkBuddy/5.9.3 CLI/2.165.0"
}

func workBuddySign(headers http.Header, account *Account, chat bool) {
	for _, key := range []string{"Authorization", "X-API-Key", "X-User-Id", "X-Domain", "X-Enterprise-Id", "X-Tenant-Id", "X-No-Authorization"} {
		headers.Del(key)
	}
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
	if account.Type != AccountTypeAPIKey {
		domain := strings.TrimSpace(account.GetCredential("domain"))
		if domain == "" {
			if endpoint, err := url.Parse(workBuddyBaseURL(account)); err == nil {
				domain = endpoint.Host
			}
		}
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
