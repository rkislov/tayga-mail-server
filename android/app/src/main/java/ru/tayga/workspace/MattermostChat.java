package ru.tayga.workspace;

import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import org.json.JSONArray;
import org.json.JSONObject;

/** Native Mattermost v4 client. Channel IDs never come from a display name or an old address. */
final class MattermostChat {
    static final String POSTS = "/api/v4/posts";
    private static final String ID = "[a-z0-9]{26}";

    @FunctionalInterface
    interface Transport {
        JSONObject send(String method, String path, Object body) throws Exception;
    }

    private final Transport transport;

    MattermostChat(Transport transport) { this.transport = transport; }

    private JSONObject get(String path) throws Exception {
        return transport.send("GET", "/api/v4/" + path, null);
    }

    private JSONObject post(String path, Object payload) throws Exception {
        return transport.send("POST", "/api/v4/" + path, payload);
    }

    private static String id(String value) {
        if (!value.matches(ID)) throw new IllegalArgumentException("Invalid Mattermost id");
        return value;
    }

    private String currentUser() throws Exception { return id(get("users/me").getString("id")); }

    private String team() throws Exception {
        return id(get("users/me/teams").getJSONArray("items").getJSONObject(0).getString("id"));
    }

    private Map<String, String> labels(Set<String> ids) throws Exception {
        var result = new HashMap<String, String>();
        List<String> users = new ArrayList<>(ids);
        for (int i = 0; i < users.size(); i += 200) {
            var batch = new JSONArray(users.subList(i, Math.min(i + 200, users.size())));
            var found = post("users/ids", batch).getJSONArray("items");
            for (int j = 0; j < found.length(); j++) {
                var user = found.getJSONObject(j);
                String label = user.optString("nickname");
                if (label.isBlank()) label = user.optString("username");
                if (!label.isBlank()) result.put(user.getString("id"), label);
            }
        }
        return result;
    }

    JSONObject channels() throws Exception {
        String me = currentUser();
        var rows = get("users/me/teams/" + team() + "/channels").getJSONArray("items");
        var ids = new LinkedHashSet<String>();
        var channels = new JSONArray();
        for (int i = 0; i < rows.length(); i++) {
            var row = rows.getJSONObject(i);
            String type = row.optString("type");
            if (row.optLong("delete_at") != 0 || !Set.of("D", "G", "O", "P").contains(type)) continue;
            var channel = new JSONObject().put("id", id(row.getString("id"))).put("owner", me)
                    .put("group", !"D".equals(type)).put("name", row.optString("display_name"));
            if ("D".equals(type)) {
                String[] pair = row.getString("name").split("__", -1);
                if (pair.length != 2 || !(me.equals(pair[0]) || me.equals(pair[1]))) continue;
                String other = me.equals(pair[0]) ? pair[1] : pair[0];
                if (!other.matches(ID)) continue;
                channel.put("peer", other);
                if (!other.equals(me)) ids.add(other);
            }
            channels.put(channel);
        }
        var names = labels(ids);
        for (int i = 0; i < channels.length(); i++) {
            var channel = channels.getJSONObject(i);
            String peer = channel.optString("peer");
            if (!peer.isEmpty()) channel.put("name", me.equals(peer) ? "Избранное" : names.getOrDefault(peer, peer));
        }
        return new JSONObject().put("channels", channels);
    }

    JSONObject history(JSONObject channel) throws Exception {
        String channelId = id(channel.getString("id"));
        var result = get("channels/" + channelId + "/posts?per_page=40&page=0");
        var order = result.getJSONArray("order");
        var posts = result.getJSONObject("posts");
        var authors = new LinkedHashSet<String>();
        var messages = new JSONArray();
        for (int i = 0; i < order.length(); i++) {
            JSONObject post = posts.optJSONObject(order.getString(i));
            if (post == null || !channelId.equals(post.optString("channel_id")) || post.optLong("delete_at") != 0) continue;
            String author = post.optString("user_id");
            if (author.matches(ID)) authors.add(author);
            String text = post.optString("message");
            if (text.isBlank() && post.optJSONArray("file_ids") != null && post.getJSONArray("file_ids").length() > 0) text = "Вложение";
            if (!text.isBlank()) messages.put(new JSONObject().put("author", author).put("message", text));
        }
        var names = labels(authors);
        for (int i = 0; i < messages.length(); i++) {
            var message = messages.getJSONObject(i);
            String author = message.getString("author");
            message.put("from", author.equals(channel.optString("owner")) ? "Вы" : names.getOrDefault(author, "Участник"));
        }
        return new JSONObject().put("messages", messages);
    }

    void markViewed(JSONObject channel) throws Exception {
        post("channels/members/me/view", new JSONObject().put("channel_id", id(channel.getString("id"))));
    }

    static JSONObject newPost(JSONObject channel, String message) throws Exception {
        if (message.isBlank() || message.getBytes(StandardCharsets.UTF_8).length > 65535) throw new IllegalArgumentException();
        return new JSONObject().put("channel_id", id(channel.getString("id"))).put("message", message)
                .put("pending_post_id", id(channel.getString("owner")) + ":" + UUID.randomUUID());
    }

    static boolean validPost(JSONObject data) {
        return data != null && data.length() == 3 && data.optString("channel_id").matches(ID)
                && data.optString("pending_post_id").matches(ID + ":[0-9a-f-]{36}")
                && data.opt("message") instanceof String message && !message.isBlank();
    }

    JSONObject send(JSONObject data) throws Exception {
        if (!validPost(data) || !data.getString("pending_post_id").startsWith(currentUser() + ":")) {
            throw new WorkspaceServer.Rejected(403);
        }
        return post("posts", data);
    }

    private String findUser(String address) throws Exception {
        if (!address.contains("@")) throw new IllegalArgumentException("Expected an email address");
        return id(get("users/email/" + URLEncoder.encode(address, "UTF-8")).getString("id"));
    }

    void direct(String email) throws Exception {
        post("channels/direct", new JSONArray().put(currentUser()).put(findUser(email)));
    }

    int createChannel(String title, JSONArray addresses) throws Exception {
        String me = currentUser();
        var members = new LinkedHashSet<String>();
        for (int i = 0; i < addresses.length(); i++) members.add(findUser(addresses.getString(i)));
        members.remove(me);
        // Resolve everyone before creating a private channel. Never create it twice on a partial invite.
        var created = post("channels", new JSONObject().put("team_id", team())
                .put("name", "channel-" + UUID.randomUUID()).put("display_name", title).put("type", "P"));
        String channel = id(created.getString("id"));
        int remaining = members.size();
        for (String user : members) {
            try {
                post("channels/" + channel + "/members", new JSONObject().put("user_id", user));
                remaining--;
            } catch (Exception error) { break; }
        }
        return remaining;
    }
}
