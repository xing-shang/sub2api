package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	workBuddyCredentialHeader = "X-Sub2API-WorkBuddy-Credentials"
)

type workBuddyCredentialSnapshot struct {
	AccessToken      string `json:"access_token,omitempty"`
	RefreshToken     string `json:"refresh_token,omitempty"`
	APIKey           string `json:"api_key,omitempty"`
	UID              string `json:"uid,omitempty"`
	Domain           string `json:"domain,omitempty"`
	EnterpriseID     string `json:"enterprise_id,omitempty"`
	ExpiresAt        int64  `json:"expires_at,omitempty"`
	RefreshExpiresAt int64  `json:"refresh_expires_at,omitempty"`
	TokenType        string `json:"token_type,omitempty"`
}

func workBuddyCredentialString(account *Account, key string) string {
	if account == nil {
		return ""
	}
	return strings.TrimSpace(account.GetCredential(key))
}

func workBuddyCredentialInt64(account *Account, key string) int64 {
	value := workBuddyCredentialString(account, key)
	if value == "" {
		return 0
	}
	parsed, _ := time.Parse(time.RFC3339, value)
	if !parsed.IsZero() {
		return parsed.UnixMilli()
	}
	parsedInt, _ := strconv.ParseInt(value, 10, 64)
	if parsedInt > 0 && parsedInt < 100000000000 {
		parsedInt *= 1000
	}
	return parsedInt
}

// workBuddyIdentityHeaders supplies the complete credential snapshot to the
// host transport integration. Client-supplied headers are never trusted.
func workBuddyIdentityHeaders(account *Account, token string) http.Header {
	headers := make(http.Header)
	credentials := workBuddyCredentialSnapshot{
		AccessToken:      token,
		RefreshToken:     workBuddyCredentialString(account, "refresh_token"),
		APIKey:           workBuddyCredentialString(account, "api_key"),
		UID:              workBuddyCredentialString(account, "uid"),
		Domain:           workBuddyCredentialString(account, "domain"),
		EnterpriseID:     workBuddyCredentialString(account, "enterprise_id"),
		ExpiresAt:        workBuddyCredentialInt64(account, "expires_at"),
		RefreshExpiresAt: workBuddyCredentialInt64(account, "refresh_expires_at"),
		TokenType:        workBuddyCredentialString(account, "token_type"),
	}
	data, err := json.Marshal(credentials)
	if err == nil {
		headers.Set(workBuddyCredentialHeader, base64.RawStdEncoding.EncodeToString(data))
	}
	headers.Set("X-Sub2API-WorkBuddy-Site", workBuddyCredentialString(account, "site"))
	headers.Set("X-Sub2API-WorkBuddy-Base-Url", workBuddyCredentialString(account, "base_url"))
	return headers
}

// PersistWorkBuddyCredentials is called only through the scoped host service's
// reserved KV namespace. It updates the original account rather than keeping a
// separate credential store.
func (s *OpenAIGatewayService) PersistWorkBuddyCredentials(ctx context.Context, accountID int64, raw []byte) error {
	if s == nil || s.accountRepo == nil || accountID <= 0 {
		return fmt.Errorf("WorkBuddy account repository is unavailable")
	}
	var next workBuddyCredentialSnapshot
	if err := json.Unmarshal(raw, &next); err != nil {
		return fmt.Errorf("invalid WorkBuddy credential update: %w", err)
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return err
	}
	if account == nil || account.Platform != PlatformWorkBuddy || (account.Type != AccountTypeOAuth && account.Type != AccountTypeAPIKey) {
		return fmt.Errorf("WorkBuddy account not found")
	}
	credentials := account.Credentials
	if credentials == nil {
		credentials = make(map[string]any)
	} else {
		clone := make(map[string]any, len(credentials))
		for key, value := range credentials {
			clone[key] = value
		}
		credentials = clone
	}
	if next.AccessToken != "" {
		credentials["access_token"] = next.AccessToken
	}
	if next.RefreshToken != "" {
		credentials["refresh_token"] = next.RefreshToken
	}
	if next.ExpiresAt != 0 {
		credentials["expires_at"] = strconv.FormatInt(next.ExpiresAt, 10)
	}
	if next.RefreshExpiresAt != 0 {
		credentials["refresh_expires_at"] = strconv.FormatInt(next.RefreshExpiresAt, 10)
	}
	if next.UID != "" {
		credentials["uid"] = next.UID
	}
	if next.Domain != "" {
		credentials["domain"] = next.Domain
	}
	if next.EnterpriseID != "" {
		credentials["enterprise_id"] = next.EnterpriseID
	}
	if next.TokenType != "" {
		credentials["token_type"] = next.TokenType
	}
	account.Credentials = SanitizeStoredCredentials(PlatformWorkBuddy, credentials)
	return s.accountRepo.Update(ctx, account)
}
