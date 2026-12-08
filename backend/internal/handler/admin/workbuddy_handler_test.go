package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestWorkBuddyStartRejectsOtherPlatform(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/admin/workbuddy/signin", NewWorkBuddyHandler(nil).Start)
	body, err := json.Marshal(map[string]any{"site": "cn", "account": map[string]any{"platform": "openai"}})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/admin/workbuddy/signin", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("HTTP status = %d, body = %s", response.Code, response.Body.String())
	}
}
