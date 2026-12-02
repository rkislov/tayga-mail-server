package storage

import (
	"context"
	"encoding/json"
)

func ServiceAllowed(ctx context.Context, store Driver, user *User, feature string) bool {
	if user == nil {
		return false
	}
	if user.ServiceClassID == "" {
		return true
	}
	class, err := store.GetServiceClass(ctx, user.ServiceClassID)
	if err != nil || class.TenantID != user.TenantID {
		return false
	}
	var config struct {
		Features map[string]bool `json:"features"`
	}
	if json.Unmarshal([]byte(class.Config), &config) != nil {
		return false
	}
	enabled, configured := config.Features[feature]
	return !configured || enabled
}
