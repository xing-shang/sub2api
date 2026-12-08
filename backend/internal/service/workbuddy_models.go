package service

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// WorkBuddy's /v3/config nests account-specific models under agents/models.
// Keep every model object carrying an id, including custom enterprise models.
func parseWorkBuddyModelIDs(body []byte) ([]string, error) {
	var envelope struct {
		Code json.Number     `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	if code, _ := envelope.Code.Int64(); code != 0 {
		return nil, fmt.Errorf("WorkBuddy config error %d: %s", code, envelope.Msg)
	}
	var root any
	if err := json.Unmarshal(envelope.Data, &root); err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	models := make([]string, 0)
	var walk func(any)
	walk = func(value any) {
		switch item := value.(type) {
		case []any:
			for _, child := range item {
				walk(child)
			}
		case map[string]any:
			id, _ := item["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				id, _ = item["model"].(string)
				id = strings.TrimSpace(id)
			}
			if id != "" && !seen[id] && workBuddyModelObject(item) {
				seen[id] = true
				models = append(models, id)
			}
			for _, key := range []string{"models", "agents", "providers"} {
				if child, ok := item[key]; ok {
					walk(child)
				}
			}
		}
	}
	walk(root)
	if len(models) == 0 {
		return nil, fmt.Errorf("WorkBuddy returned no usable models")
	}
	sort.Strings(models)
	return models, nil
}

func workBuddyModelObject(item map[string]any) bool {
	for _, key := range []string{"name", "maxInputTokens", "contextWindow", "supportsImages", "maxOutputTokens"} {
		if _, ok := item[key]; ok {
			return true
		}
	}
	return false
}
