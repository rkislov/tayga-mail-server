package mattermost

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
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
	t.Run("quota", func(t *testing.T) { checkScheduleFailure(t, false) })
	t.Run("search fails then model response is invalid", func(t *testing.T) { checkScheduleFailure(t, true) })
}

func checkScheduleFailure(t *testing.T, withSearch bool) {
	f, _, _ := agentsFixture(t)
	var audit bytes.Buffer
	f.api.log = slog.New(slog.NewJSONHandler(&audit, nil))
	var hits atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Error(w, "private-search-error", http.StatusForbidden)
			return
		}
		n := hits.Add(1)
		if withSearch {
			if n == 1 {
				io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"s1","type":"function","function":{"name":"web_search","arguments":{"query":"private-search-term"}}}]}}]}`)
				return
			}
			io.WriteString(w, "private-provider-details")
			return
		}
		write(w, 429, map[string]any{"error": map[string]string{"code": "insufficient_quota", "message": "private-provider-details"}})
	}))
	defer provider.Close()
	cfg := emptyAgentConfig()
	if err := f.api.agentLoad(t.Context(), agentConfigKey(f.users[0]), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Providers[0].URL = provider.URL + "/v1"
	wantHits := int32(1)
	fields := []string{`"reason":"quota"`, `"provider_http":429`, `"model_requests":1`, `"search_requests":0`}
	if withSearch {
		cfg.Search = agentSearchConfig{Kind: "searxng", URL: provider.URL}
		cfg.Agents[0].Tools = []string{"web_search"}
		wantHits = 2
		fields = []string{`"reason":"invalid_response"`, `"provider_http":0`, `"model_requests":2`, `"search_requests":1`, `"search_failures":1`}
	}
	f.call(t, "PUT", "/tms/agents/config", f.tokens[0], cfg, 200)
	conv := f.call(t, "POST", "/tms/agents/conversations", f.tokens[0], map[string]string{"agent_id": "helper"}, 201)
	if withSearch {
		f.call(t, "PATCH", "/tms/agents/conversations/"+conv["id"].(string), f.tokens[0], map[string]bool{"web_enabled": true}, 200)
	}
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
	if err != nil || len(items) != 1 || items[0].Status != "error" || items[0].NextAt <= due.Add(time.Hour).UnixMilli() || hits.Load() != wantHits {
		t.Fatal("unexpected failure or retry policy", err)
	}
	for _, field := range append(fields, `"event":"turn_failed"`, `"scheduled":true`, `"stage":"completion"`, `"elapsed_ms":`) {
		if !strings.Contains(audit.String(), field) {
			t.Fatal("missing diagnostic", field)
		}
	}
	for _, value := range []string{"private-provider-details", "confidential-digest-request", "private-search-term", "private-search-error", "sentinel-provider-secret", provider.URL} {
		if strings.Contains(audit.String(), value) {
			t.Fatal("private data in scheduled audit")
		}
	}
}

func TestAgentProviderFailuresAreClassifiedWithoutTransportDetails(t *testing.T) {
	for _, tc := range []struct {
		reason     string
		requestErr error
		body       io.Reader
	}{
		{"transport", errors.New("private-address"), nil},
		{"timeout", context.DeadlineExceeded, nil},
		{"cancelled", context.Canceled, nil},
		{"timeout", nil, iotest.ErrReader(context.DeadlineExceeded)},
		{"response_read", nil, iotest.ErrReader(errors.New("private-data"))},
		{"response_too_large", nil, strings.NewReader("private-data")},
	} {
		client := &http.Client{Transport: agentFixtureTransport(func(*http.Request) (*http.Response, error) {
			if tc.requestErr != nil {
				return nil, tc.requestErr
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(tc.body)}, nil
		})}
		_, err := sendAgentProviderRequest(t.Context(), agentProvider{}, "https://private-url.invalid", nil, client, 4)
		reason, status := agentFailureCategory(err)
		if reason != tc.reason || status != 0 || strings.Contains(err.Error(), "private") {
			t.Fatalf("want %s, got %s/%d or leaked details", tc.reason, reason, status)
		}
	}
}

func TestAgentIncompleteResponseCategory(t *testing.T) {
	client := &http.Client{Transport: agentFixtureTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"incomplete","output":[]}`))}, nil
	})}
	_, err := openAIResponsesReply(t.Context(), agentProvider{}, nil, nil, client)
	if reason, _ := agentFailureCategory(err); reason != "incomplete_response" {
		t.Fatal(reason)
	}
}
