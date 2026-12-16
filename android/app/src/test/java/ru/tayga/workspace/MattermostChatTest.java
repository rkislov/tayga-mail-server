package ru.tayga.workspace;

import java.util.ArrayList;
import java.util.List;
import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.Test;

import static org.junit.Assert.*;

public class MattermostChatTest {
    private static final String ME = "a".repeat(26);
    private static final String OTHER = "b".repeat(26);
    private static final String TEAM = "c".repeat(26);
    private static final String CHANNEL = "d".repeat(26);
    private static final String DM = "e".repeat(26);

    private static JSONObject channel(String owner, String id) throws Exception {
        return new JSONObject().put("id", id).put("owner", owner);
    }

    private static JSONObject items(JSONObject... items) throws Exception {
        return new JSONObject().put("items", new JSONArray(List.of(items)));
    }

    private static JSONObject queued(String path, JSONObject body) throws Exception {
        return new JSONObject().put("kind", "api").put("path", path).put("method", "POST")
                .put("body", body).put("state", "queued");
    }

    @Test public void channelsIncludeSavedMessagesAndUseDirectoryNames() throws Exception {
        MattermostChat chat = new MattermostChat((method, path, payload) -> switch (path) {
            case "/api/v4/users/me" -> new JSONObject().put("id", ME);
            case "/api/v4/users/me/teams" -> items(new JSONObject().put("id", TEAM));
            case "/api/v4/users/ids" -> {
                assertEquals("POST", method);
                assertEquals(OTHER, ((JSONArray) payload).getString(0));
                yield items(new JSONObject().put("id", OTHER).put("nickname", "Коллега"));
            }
            default -> {
                assertEquals("/api/v4/users/me/teams/" + TEAM + "/channels", path);
                yield items(new JSONObject().put("id", CHANNEL).put("type", "P").put("display_name", "Проект"),
                        new JSONObject().put("id", DM).put("type", "D").put("name", ME + "__" + OTHER),
                        new JSONObject().put("id", ME).put("type", "D").put("name", ME + "__" + ME),
                        new JSONObject().put("id", TEAM).put("type", "D").put("name", OTHER + "__" + OTHER));
            }
        });
        var channels = chat.channels().getJSONArray("channels");
        assertEquals(3, channels.length());
        assertTrue(channels.getJSONObject(0).getBoolean("group"));
        assertEquals("Коллега", channels.getJSONObject(1).getString("name"));
        assertEquals("Избранное", channels.getJSONObject(2).getString("name"));
    }

    @Test public void offlinePrefetchDoesNotMarkViewedOrMixChannels() throws Exception {
        var calls = new ArrayList<String>();
        MattermostChat chat = new MattermostChat((method, path, payload) -> {
            calls.add(path);
            if (path.equals("/api/v4/users/ids")) return items(new JSONObject().put("id", ME));
            if (path.equals("/api/v4/channels/members/me/view")) return new JSONObject();
            assertEquals("/api/v4/channels/" + CHANNEL + "/posts?per_page=40&page=0", path);
            return new JSONObject().put("order", new JSONArray().put("one").put("two"))
                    .put("posts", new JSONObject()
                            .put("one", new JSONObject().put("user_id", ME).put("channel_id", CHANNEL).put("message", "Hi"))
                            .put("two", new JSONObject().put("user_id", OTHER).put("channel_id", DM).put("message", "Private")));
        });
        var visible = channel(ME, CHANNEL);
        var history = chat.history(visible).getJSONArray("messages");
        assertEquals(1, history.length());
        assertEquals("Hi", history.getJSONObject(0).getString("message"));
        assertFalse(calls.contains("/api/v4/channels/members/me/view"));
        chat.markViewed(visible);
        assertTrue(calls.contains("/api/v4/channels/members/me/view"));
    }

    @Test public void retiredRouteIsNeverReplayedAndOfflinePostsStayWithTheirOwnerAndChannel() throws Exception {
        var legacy = queued("/retired/send", new JSONObject().put("to", "a@example.test").put("body", "Old"));
        var post = queued(MattermostChat.POSTS, MattermostChat.newPost(channel(ME, CHANNEL), "New"));
        var differentChat = queued(MattermostChat.POSTS, MattermostChat.newPost(channel(ME, DM), "Private"));
        var differentUser = queued(MattermostChat.POSTS, MattermostChat.newPost(channel(OTHER, CHANNEL), "Other"));
        assertFalse(WorkspaceClient.supportedChange(legacy));
        assertFalse(WorkspaceClient.supportedChange(queued(MattermostChat.POSTS, legacy.getJSONObject("body"))));
        assertTrue(WorkspaceClient.supportedChange(post));
        assertTrue(WorkspaceClient.supportedChange(queued("/api/v1/mail/send", new JSONObject())));
        var data = new JSONObject().put("messages", new JSONArray());
        var messages = WorkspaceClient.overlayChat(channel(ME, CHANNEL), data,
                List.of(legacy, differentChat, differentUser, post)).getJSONArray("messages");
        assertEquals(1, messages.length());
        assertEquals("New", messages.getJSONObject(0).getString("message"));
        assertEquals("Old", legacy.getJSONObject("body").getString("body"));
    }

    @Test public void queuedPostsRequireMatchingAccountAndRetainIdempotencyKey() throws Exception {
        var sent = new ArrayList<String>();
        MattermostChat chat = new MattermostChat((method, path, payload) -> {
            if (path.equals("/api/v4/users/me")) return new JSONObject().put("id", ME);
            assertEquals(MattermostChat.POSTS, path);
            assertEquals("POST", method);
            sent.add(((JSONObject) payload).getString("pending_post_id"));
            return new JSONObject();
        });
        var wrong = MattermostChat.newPost(channel(OTHER, DM), "Other");
        assertThrows(WorkspaceServer.Rejected.class, () -> chat.send(wrong));
        assertTrue(sent.isEmpty());
        var outgoing = MattermostChat.newPost(channel(ME, DM), "Hi");
        chat.send(outgoing);
        chat.send(new JSONObject(outgoing.toString()));
        assertEquals(2, sent.size());
        assertEquals(sent.get(0), sent.get(1));
    }

    @Test public void creatingPrivateChannelsResolvesMembersBeforeWriting() throws Exception {
        var requests = new ArrayList<String>();
        MattermostChat chat = new MattermostChat((method, path, body) -> {
            if (method.equals("POST")) requests.add(path);
            if (path.equals("/api/v4/users/me")) return new JSONObject().put("id", ME);
            if (path.equals("/api/v4/users/me/teams")) return items(new JSONObject().put("id", TEAM));
            if (path.equals("/api/v4/users/email/user%40example.test")) return new JSONObject().put("id", OTHER);
            if (path.equals("/api/v4/channels")) {
                assertEquals("P", ((JSONObject) body).getString("type"));
                assertEquals(TEAM, ((JSONObject) body).getString("team_id"));
                return new JSONObject().put("id", CHANNEL);
            }
            if (path.equals("/api/v4/channels/" + CHANNEL + "/members")) {
                assertEquals(OTHER, ((JSONObject) body).getString("user_id"));
                return new JSONObject();
            }
            throw new WorkspaceServer.Rejected(404);
        });
        var recipients = new JSONArray().put("user@example.test");
        assertThrows(WorkspaceServer.Rejected.class,
                () -> chat.createChannel("Closed", new JSONArray(recipients.toString()).put("unknown@example.test")));
        assertTrue(requests.isEmpty());
        assertEquals(0, chat.createChannel("Closed", recipients));
        assertEquals(List.of("/api/v4/channels", "/api/v4/channels/" + CHANNEL + "/members"), requests);
    }
}
