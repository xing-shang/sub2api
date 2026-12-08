package service

import (
	"encoding/json"
	"strconv"
)

func workBuddyInt64(values ...any) int64 {
	for _, value := range values {
		switch item := value.(type) {
		case int64:
			if item > 0 {
				return item
			}
		case float64:
			if item > 0 {
				return int64(item)
			}
		case json.Number:
			parsed, err := item.Int64()
			if err == nil && parsed > 0 {
				return parsed
			}
		case string:
			parsed, err := strconv.ParseInt(item, 10, 64)
			if err == nil && parsed > 0 {
				return parsed
			}
		}
	}
	return 0
}
