package mattermost

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentFailureCategory(t *testing.T) {
	for _, test := range []struct {
		err    error
		reason string
		status int
	}{
		{agentProviderError{status: 429, code: "insufficient_quota"}, "quota", 429},
		{agentProviderError{status: 401, code: "untrusted text"}, "provider_http", 401},
		{&url.Error{Op: "Post", URL: "private", Err: context.DeadlineExceeded}, "timeout", 0},
		{&url.Error{Op: "Post", URL: "private", Err: errors.New("private")}, "transport", 0},
		{errors.New("private"), "other", 0},
	} {
		got, code := agentFailureCategory(test.err)
		if got != test.reason || code != test.status {
			t.Fatalf("expected %s/%d", test.reason, test.status)
		}
	}
}

func TestAgentScheduleFailureAudit(t *testing.T) {
	f, _, _ := agentsFixture(t)
	var audit bytes.Buffer
	f.api.log = slog.New(slog.NewJSONHandler(&audit, nil))
	var hits atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		write(w, 429, map[string]any{"error": map[string]string{"code": "insufficient_quota", "message": "private-provider-details"}})
	}))
	defer provider.Close()
	cfg := emptyAgentConfig()
	if err := f.api.agentLoad(t.Context(), agentConfigKey(f.users[0]), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Providers[0].URL = provider.URL + "/v1"
	f.call(t, "PUT", "/tms/agents/config", f.tokens[0], cfg, 200)
	conv := f.call(t, "POST", "/tms/agents/conversations", f.tokens[0], map[string]string{"agent_id": "helper"}, 201)
	form := map[string]any{"conversation_id": conv["id"], "prompt": "confidential-digest-request", "frequency": "daily", "timezone": "UTC", "local_time": time.Now().UTC().Add(5 * time.Minute).Format(agentScheduleTimeFormat)}
	f.call(t, "POST", "/tms/agents/schedules", f.tokens[0], form, 204)
	owner := f.users[0]
	items, err := f.store.ListAgentSchedules(t.Context(), owner.ID, userScope(owner).Key())
	if err != nil || len(items) != 1 {
		t.Fatal("missing scheduled job", err)
	}
	due := time.UnixMilli(items[0].NextAt).Add(time.Second)
	for _, when := range []time.Time{due, due.Add(time.Minute)} {
		if err = f.api.runDueAgentSchedules(t.Context(), when); err != nil {
			t.Fatal(err)
		}
	}
	items, err = f.store.ListAgentSchedules(t.Context(), owner.ID, userScope(owner).Key())
	if err != nil || len(items) != 1 || items[0].Status != "error" || items[0].NextAt <= due.Add(time.Hour).UnixMilli() || hits.Load() != 1 {
		t.Fatal("unexpected failure or retry policy", err)
	}
	for _, field := range []string{`"event":"turn_failed"`, `"scheduled":true`, `"stage":"completion"`, `"reason":"quota"`, `"provider_http":429`} {
		if !strings.Contains(audit.String(), field) {
			t.Fatal("missing diagnostic", field)
		}
	}
	for _, value := range []string{"private-provider-details", "confidential-digest-request", provider.URL} {
		if strings.Contains(audit.String(), value) {
			t.Fatal("private data in scheduled audit")
		}
	}
}
