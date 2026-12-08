package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountHandlerGetAvailableModels_WorkBuddyOwnCatalog(t *testing.T) {
	for _, accountType := range []string{service.AccountTypeOAuth, service.AccountTypeAPIKey} {
		t.Run(accountType, func(t *testing.T) {
			svc := &availableModelsAdminService{stubAdminService: newStubAdminService(), account: service.Account{
				ID: 6328, Platform: service.PlatformWorkBuddy, Type: accountType, Status: service.StatusActive,
				Credentials: map[string]any{"model_mapping": map[string]any{"hy4flash-free": "hy4flash-free", "hy-rd2": "hy-rd2", "workbuddy-fast": "hy4flash-free", "blind-model-*": "blind-model-*"}},
				Extra:       map[string]any{service.UpstreamModelMetadataExtraKey: service.UpstreamModelMetadataSnapshot{Models: map[string]service.UpstreamModelMetadata{"hy4flash-free": {ID: "hy4flash-free", DisplayName: "HY4 Flash Free"}}}},
			}}
			router := setupAvailableModelsRouter(svc)
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/6328/models", nil))
			require.Equal(t, http.StatusOK, recorder.Code)
			var result struct {
				Data []struct {
					ID          string `json:"id"`
					Type        string `json:"type"`
					OwnedBy     string `json:"owned_by"`
					DisplayName string `json:"display_name"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
			require.Len(t, result.Data, 3)
			require.Equal(t, []string{"hy-rd2", "hy4flash-free", "workbuddy-fast"}, []string{result.Data[0].ID, result.Data[1].ID, result.Data[2].ID})
			require.Equal(t, "HY4 Flash Free", result.Data[1].DisplayName)
			require.Equal(t, "workbuddy-fast", result.Data[2].DisplayName)
			for _, model := range result.Data {
				require.Equal(t, "model", model.Type)
				require.Equal(t, service.PlatformWorkBuddy, model.OwnedBy)
			}
		})
	}
}

func TestAccountHandlerGetAvailableModels_WorkBuddyEmptyDoesNotFallBackToClaude(t *testing.T) {
	for _, accountType := range []string{service.AccountTypeOAuth, service.AccountTypeAPIKey} {
		t.Run(accountType, func(t *testing.T) {
			svc := &availableModelsAdminService{stubAdminService: newStubAdminService(), account: service.Account{ID: 6328, Platform: service.PlatformWorkBuddy, Type: accountType, Status: service.StatusActive}}
			router := setupAvailableModelsRouter(svc)
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/6328/models", nil))
			require.Equal(t, http.StatusOK, recorder.Code)
			var result struct {
				Data []any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
			require.NotNil(t, result.Data)
			require.Empty(t, result.Data)
		})
	}
}
