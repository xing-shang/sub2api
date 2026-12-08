package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The cli agent's model IDs are authoritative. Other agents can list image,
// video or local-only models that /v2/chat/completions cannot serve.
func parseWorkBuddyModelIDs(body []byte) ([]string, error) {
	var envelope struct {
		Code json.Number     `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	code, err := envelope.Code.Int64()
	if err != nil || code != 0 {
		return nil, fmt.Errorf("WorkBuddy config status is invalid: %s", envelope.Code)
	}
	var config struct {
		Models []json.RawMessage `json:"models"`
		Agents []struct {
			Name   string            `json:"name"`
			Models []json.RawMessage `json:"models"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(envelope.Data, &config); err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	add := func(raw json.RawMessage) {
		if id := workBuddyModelID(raw); id != "" {
			seen[id] = true
		}
	}
	cli := false
	for _, agent := range config.Agents {
		if agent.Name == "cli" {
			cli = true
			for _, model := range agent.Models {
				add(model)
			}
		}
	}
	for _, model := range config.Models {
		id := workBuddyModelID(model)
		if !cli || strings.HasPrefix(id, "custom:") {
			add(model)
		}
	}
	// Legacy configs nest complete model objects under unnamed agents.
	if !cli && len(config.Models) == 0 {
		for _, agent := range config.Agents {
			for _, model := range agent.Models {
				add(model)
			}
		}
	}
	models := make([]string, 0, len(seen))
	for id := range seen {
		models = append(models, id)
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("WorkBuddy returned no usable chat models")
	}
	sort.Strings(models)
	return models, nil
}

func workBuddyModelID(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) == nil {
		return strings.TrimSpace(id)
	}
	var model struct {
		ID    string `json:"id"`
		Model string `json:"model"`
	}
	if json.Unmarshal(raw, &model) != nil {
		return ""
	}
	return workBuddyString(model.ID, model.Model)
}

func extractWorkBuddyModelMetadata(body []byte, selected []string) map[string]UpstreamModelMetadata {
	var envelope struct {
		Data struct {
			Models []map[string]any `json:"models"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil
	}
	allowed := make(map[string]bool, len(selected))
	for _, id := range selected {
		allowed[id] = true
	}
	metadata := make(map[string]UpstreamModelMetadata)
	for _, model := range envelope.Data.Models {
		id := workBuddyString(model["id"], model["model"])
		if !allowed[id] {
			continue
		}
		entry := UpstreamModelMetadata{ID: id, DisplayName: workBuddyString(model["name"]), ContextWindow: workBuddyInt64(model["maxInputTokens"], model["contextWindow"]), MaxOutputTokens: workBuddyInt64(model["maxOutputTokens"]), InputModalities: []string{"text"}}
		entry.MaxContextWindow = entry.ContextWindow
		if model["supportsImages"] == true {
			entry.InputModalities = append(entry.InputModalities, "image")
		}
		if reasoning, ok := model["reasoning"].(map[string]any); ok {
			yes := true
			entry.Reasoning = &yes
			entry.DefaultReasoningLevel = workBuddyString(reasoning["defaultEffort"], reasoning["default"])
		} else if only, ok := model["onlyReasoning"].(bool); ok {
			entry.Reasoning = &only
		}
		metadata[id] = entry
	}
	return metadata
}

func (s *AccountTestService) persistWorkBuddyDiscoveredModels(ctx context.Context, account *Account, models []string) error {
	if s.accountRepo == nil || account.ID <= 0 {
		return nil
	}
	if s.openaiGatewayService != nil {
		release, err := acquireWorkBuddyAccountLane(ctx, &s.openaiGatewayService.workBuddyRefreshLocks, account.ID)
		if err != nil {
			return err
		}
		defer release()
	}
	fresh, err := s.accountRepo.GetByID(ctx, account.ID)
	if err != nil {
		return err
	}
	if fresh == nil || fresh.Platform != PlatformWorkBuddy {
		return fmt.Errorf("WorkBuddy account is unavailable")
	}
	// Preserve an operator's existing aliases and whitelist. New logins start
	// with only the chat models the account's own config actually lists.
	if len(fresh.GetModelMapping()) != 0 {
		return nil
	}
	credentials := make(map[string]any, len(fresh.Credentials)+1)
	for key, value := range fresh.Credentials {
		credentials[key] = value
	}
	mapping := make(map[string]any, len(models))
	for _, id := range models {
		mapping[id] = id
	}
	credentials["model_mapping"] = mapping
	fresh.Credentials = credentials
	return s.accountRepo.Update(ctx, fresh)
}
