package mattermost

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func configureInsightAgent(t *testing.T, f *fixture) {
	t.Helper()
	catalog := emptyAgentConfig()
	if err := f.api.agentLoad(t.Context(), agentConfigKey(f.users[0]), &catalog); err != nil {
		t.Fatal(err)
	}
	catalog.Agents[0].Tools = []string{"chat_read"}
	if err := f.api.agentSave(t.Context(), agentConfigKey(f.users[0]), catalog); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) conversationRequest(t *testing.T, method, path, token string, payload any, status int, result any) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, "/mattermost/api/v4"+path, bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	WebApp("", f.api).ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, status, response.Body)
	}
	if result != nil {
		if err := json.Unmarshal(response.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWebAppConversationState(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { exerciseConversationState(t, setup(t)) })
	t.Run("postgres", func(t *testing.T) {
		st, _ := postgresfixture.Open(t)
		exerciseConversationState(t, setupStore(t, st))
	})
}

func exerciseConversationState(t *testing.T, f *fixture) {
	t.Helper()
	alice, bob, charlie := f.tokens[0], f.tokens[1], f.tokens[2]
	user := chat.ID(f.users[0].ID)
	bobID := chat.ID(f.users[1].ID)
	team := chat.ID(f.users[0].TenantID)
	inbox := "/users/" + user + "/teams/" + team + "/threads"
	room := f.call(t, "POST", "/channels", alice, map[string]string{
		"team_id": team, "name": "threads-and-reactions", "type": "P", "display_name": "Threads and reactions",
	}, 201)["id"].(string)
	f.call(t, "POST", "/channels/"+room+"/members", alice, map[string]string{"user_id": bobID}, 201)
	root := f.call(t, "POST", "/posts", alice, map[string]any{
		"channel_id": room, "message": "root",
		"metadata": map[string]any{"priority": map[string]any{"priority": "important"}},
	}, 201)["id"].(string)
	reply := f.call(t, "POST", "/posts", bob, map[string]string{"channel_id": room, "root_id": root, "message": "reply"}, 201)
	reaction := map[string]string{"user_id": bobID, "post_id": root, "emoji_name": "fire"}
	f.call(t, "POST", "/reactions", alice, reaction, 403)
	f.call(t, "POST", "/reactions", bob, reaction, 201)
	f.call(t, "POST", "/reactions", bob, reaction, 201)
	f.call(t, "GET", "/posts/"+root+"/reactions", charlie, nil, 404)
	f.call(t, "PUT", "/users/"+bobID+"/teams/"+team+"/threads/"+root+"/following", alice, nil, 403)
	f.call(t, "PUT", "/users/me/teams/"+team+"/threads/"+root+"/following", charlie, nil, 404)

	f.api = New(f.store, f.api.auth, f.api.log, "")
	var history struct {
		Order []string
		Posts map[string]struct {
			IsFollowing bool `json:"is_following"`
			Metadata    struct {
				Reactions []map[string]any
				Priority  struct{ Priority string }
			}
		}
	}
	f.conversationRequest(t, "GET", "/channels/"+room+"/posts?collapsedThreads=true", alice, nil, 200, &history)
	got := history.Posts[root]
	if len(history.Order) != 1 || history.Order[0] != root || !got.IsFollowing ||
		len(got.Metadata.Reactions) != 1 || got.Metadata.Priority.Priority != "important" {
		t.Fatalf("unexpected collapsed history: %+v", history)
	}

	var inboxState struct {
		Total   int
		Threads []struct {
			ID            string
			UnreadReplies int `json:"unread_replies"`
			Participants  []map[string]string
		}
	}
	f.conversationRequest(t, "GET", inbox, alice, nil, 200, &inboxState)
	if inboxState.Total != 1 || len(inboxState.Threads) != 1 {
		t.Fatalf("missing followed thread: %+v", inboxState)
	}
	thread := inboxState.Threads[0]
	if thread.ID != root || thread.UnreadReplies != 1 || len(thread.Participants) != 1 || thread.Participants[0]["id"] != bobID {
		t.Fatalf("incorrect thread: %+v", thread)
	}
	var viewed map[string]any
	f.conversationRequest(t, "PUT", inbox+"/"+root+"/read/"+strconv.FormatInt(int64(reply["create_at"].(float64)), 10), alice, nil, 200, &viewed)
	if viewed["unread_replies"] != float64(0) {
		t.Fatal(viewed)
	}
	latest := f.call(t, "POST", "/posts", bob, map[string]string{"channel_id": room, "root_id": root, "message": "another reply"}, 201)
	var page struct {
		Order   []string
		HasNext bool `json:"has_next"`
	}
	f.conversationRequest(t, "GET", "/posts/"+root+"/thread?perPage=1", alice, nil, 200, &page)
	if len(page.Order) != 2 || page.Order[0] != root || page.Order[1] != latest["id"] || !page.HasNext {
		t.Fatalf("unexpected first replies page: %+v", page)
	}
	cursor := strconv.FormatInt(int64(latest["create_at"].(float64)), 10) + "&fromPost=" + latest["id"].(string)
	f.conversationRequest(t, "GET", "/posts/"+root+"/thread?perPage=1&fromCreateAt="+cursor, alice, nil, 200, &page)
	if len(page.Order) != 2 || page.Order[0] != root || page.Order[1] != reply["id"] || page.HasNext {
		t.Fatalf("unexpected second replies page: %+v", page)
	}
	f.call(t, "PUT", inbox+"/read", alice, nil, 200)
	f.conversationRequest(t, "GET", inbox, alice, nil, 200, &inboxState)
	if len(inboxState.Threads) != 1 || inboxState.Threads[0].UnreadReplies != 0 {
		t.Fatalf("mark all threads read: %+v", inboxState)
	}
	f.call(t, "DELETE", inbox+"/"+root+"/following", alice, nil, 200)
	f.call(t, "POST", "/posts", bob, map[string]string{"channel_id": room, "root_id": root, "message": "new reply after unfollow"}, 201)
	f.conversationRequest(t, "GET", inbox, alice, nil, 200, &inboxState)
	if inboxState.Total != 0 || len(inboxState.Threads) != 0 {
		t.Fatal("a new reply restored an explicit opt-out", inboxState)
	}
	f.call(t, "DELETE", "/users/"+bobID+"/posts/"+root+"/reactions/fire", bob, nil, 200)
	var remaining []map[string]any
	f.conversationRequest(t, "GET", "/posts/"+root+"/reactions", bob, nil, 200, &remaining)
	if len(remaining) != 0 {
		t.Fatal(remaining)
	}
}

func TestChannelInsightsScopeAndPrivacy(t *testing.T) {
	f, _, sent := agentsFixture(t)
	configureInsightAgent(t, f)
	alice, bob := f.tokens[0], f.tokens[1]
	room := f.call(t, "POST", "/channels", alice, map[string]string{
		"team_id": chat.ID(f.users[0].TenantID), "name": "private-insights", "type": "P", "display_name": "Private insights",
	}, 201)["id"].(string)
	f.call(t, "POST", "/posts", alice, map[string]string{"channel_id": room, "message": "Проверить сборку"}, 201)
	data := map[string]string{"channel_id": room, "agent_id": "helper", "action": "tasks", "language": "ru"}
	f.conversationRequest(t, "POST", "/tms/channel-insights", bob, data, 404, nil)
	if len(*sent) != 0 {
		t.Fatal("inaccessible channel reached the provider")
	}
	var result map[string]string
	f.conversationRequest(t, "POST", "/tms/channel-insights", alice, data, 200, &result)
	if result["answer"] != "Ответ модели" || len(*sent) != 2 || !strings.Contains((*sent)[1].Content, "Проверить сборку") {
		t.Fatal("expected a private answer using the channel content", result)
	}
	history := f.call(t, "GET", "/channels/"+room+"/posts", alice, nil, 200)
	if len(history["order"].([]any)) != 1 {
		t.Fatal("generated answer was published into the channel")
	}
}
