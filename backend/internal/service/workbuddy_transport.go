package service

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
)

// doWorkBuddyUpstream handles authentication, request normalization and HTTP
// transport in the host. No plugin process or plugin account binding is needed.
func (s *OpenAIGatewayService) doWorkBuddyUpstream(request *http.Request, proxyURL string, account *Account) (*http.Response, error) {
	if s == nil || s.accountRepo == nil {
		return nil, errors.New("WorkBuddy账号服务未配置")
	}
	if request == nil || account == nil || account.Platform != PlatformWorkBuddy {
		return nil, errors.New("WorkBuddy请求或账号无效")
	}
	if proxyURL == "" && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	client := newWorkBuddyClient(s.accountRepo, account, proxyURL)
	client.locks = &s.workBuddyRefreshLocks
	if s.httpUpstream != nil {
		client.send = func(req *http.Request) (*http.Response, error) {
			return s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
		}
	}
	return client.RoundTrip(request.Context(), request, account)
}

func applyWorkBuddyConversationID(c *gin.Context, account *Account, headers http.Header, body []byte) {
	apiKeyID := getAPIKeyIDFromContext(c)
	if apiKeyID <= 0 {
		return
	}
	sessionID := resolveOpenCodeSessionID(c, nil, false, append(openCodeInboundBodies(c), body)...)
	if sessionID == "" {
		return
	}
	identity := sha256.Sum256([]byte(fmt.Sprintf("sub2api:workbuddy:%d:%d:%s", apiKeyID, account.ID, sessionID)))
	headers.Set(codeBuddyConversationHeader, fmt.Sprintf("%x", identity[:16]))
}

func applyWorkBuddyChatCacheUsage(account *Account, usage *apicompat.ChatUsage, cacheReadTokens int) {
	if account == nil || account.Platform != PlatformWorkBuddy || usage == nil || cacheReadTokens <= 0 {
		return
	}
	if usage.PromptTokensDetails == nil {
		usage.PromptTokensDetails = &apicompat.ChatTokenDetails{}
	}
	usage.PromptTokensDetails.CachedTokens = cacheReadTokens
}
