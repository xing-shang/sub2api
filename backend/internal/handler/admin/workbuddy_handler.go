package admin

import (
	"errors"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type WorkBuddyHandler struct{ auth *service.WorkBuddyAuthService }

func NewWorkBuddyHandler(auth *service.WorkBuddyAuthService) *WorkBuddyHandler {
	return &WorkBuddyHandler{auth: auth}
}

func (h *WorkBuddyHandler) Start(c *gin.Context) {
	var input service.WorkBuddySignInRequest
	if err := c.ShouldBindJSON(&input); err != nil {
		response.BadRequest(c, "site must be cn or ai")
		return
	}
	if input.Account != nil && input.Account.Platform != "" && input.Account.Platform != service.PlatformWorkBuddy {
		response.BadRequest(c, "account platform must be workbuddy")
		return
	}
	if input.Account != nil && input.Account.Type != "" && input.Account.Type != service.AccountTypeOAuth && input.Account.Type != service.AccountTypeAPIKey {
		response.BadRequest(c, "account type must be oauth")
		return
	}
	result, err := h.auth.Start(c.Request.Context(), strings.ToLower(strings.TrimSpace(input.Site)), workBuddyAccountInput(input.Account))
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	response.Success(c, result)
}

func workBuddyAccountInput(input *service.WorkBuddyAccountInput) *service.CreateAccountInput {
	if input == nil {
		return nil
	}
	notes := input.Notes
	return &service.CreateAccountInput{
		Name: input.Name, Notes: &notes, Platform: service.PlatformWorkBuddy, Type: service.AccountTypeOAuth,
		ProxyID: input.ProxyID, Concurrency: input.Concurrency, Priority: input.Priority,
		RateMultiplier: input.RateMultiplier, GroupIDs: input.GroupIDs, ExpiresAt: input.ExpiresAt,
	}
}

func (h *WorkBuddyHandler) Status(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		response.BadRequest(c, "session id is required")
		return
	}
	result, err := h.auth.Status(c.Request.Context(), id)
	if errors.Is(err, service.ErrWorkBuddySignInNotFound) {
		response.NotFound(c, "WorkBuddy sign-in session not found")
		return
	}
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if result.Status == "expired" {
		c.JSON(http.StatusGone, gin.H{"error": "workbuddy_signin_expired", "message": "WorkBuddy sign-in expired", "data": result})
		return
	}
	response.Success(c, result)
}
