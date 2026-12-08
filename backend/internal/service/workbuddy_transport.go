package service

import (
	"errors"
	"net/http"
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
	return client.RoundTrip(request.Context(), request, account)
}
