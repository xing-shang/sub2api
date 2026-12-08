package admin

import (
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
	var input struct {
		Site string `json:"site" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		response.BadRequest(c, "site must be cn or ai")
		return
	}
	result, err := h.auth.Start(c.Request.Context(), strings.ToLower(strings.TrimSpace(input.Site)))
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	response.Success(c, result)
}

func (h *WorkBuddyHandler) Status(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		response.BadRequest(c, "session id is required")
		return
	}
	result, err := h.auth.Status(c.Request.Context(), id)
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
