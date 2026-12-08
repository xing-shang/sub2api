package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"net/http"
	"strings"
)

func (s *AccountTestService) testWorkBuddyAccountConnection(c *gin.Context, account *Account, modelID, prompt string) error {
	if s.openaiGatewayService == nil {
		return s.sendErrorAndEnd(c, "WorkBuddy网关未配置")
	}
	model := strings.TrimSpace(modelID)
	if model == "" {
		models, _, err := s.fetchUpstreamModelList(c.Request.Context(), account)
		if err != nil || len(models) == 0 {
			return s.sendErrorAndEnd(c, "无法读取WorkBuddy模型列表，请先同步并选择模型")
		}
		model = models[0]
	}
	model = account.GetMappedModel(model)
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.Flush()
	s.sendEvent(c, TestEvent{Type: "test_start", Model: model})
	body, err := json.Marshal(createOpenAIChatCompletionsTestPayload(model, prompt))
	if err != nil {
		return s.sendErrorAndEnd(c, "无法构造WorkBuddy测试请求")
	}
	request, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, workBuddyBaseURL(account)+"/v2/chat/completions", bytes.NewReader(body))
	if err != nil {
		return s.sendErrorAndEnd(c, "WorkBuddy测试地址无效")
	}
	response, err := s.openaiGatewayService.doWorkBuddyUpstream(request, upstreamModelsProxyURL(account), account)
	if err != nil {
		return s.sendErrorAndEnd(c, "WorkBuddy测试请求失败")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return s.sendErrorAndEnd(c, fmt.Sprintf("WorkBuddy测试返回HTTP%d", response.StatusCode))
	}
	return s.processOpenAIChatCompletionsStream(c, response.Body)
}
