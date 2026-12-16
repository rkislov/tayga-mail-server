package ru.tayga.workspace;

import android.content.Context;
import org.json.JSONObject;

final class WorkspaceClient {
    private final EnrollmentVault.Enrollment enrollment;
    private final EnrollmentVault session;
    private JSONObject tokens;
    private volatile boolean offline;
    private final OfflineWorkspace storage;
    private final MattermostChat chat;
    private static final String CHANNELS = "mattermost-channels";

    WorkspaceClient(Context context, EnrollmentVault.Enrollment enrollment) {
        this.enrollment = enrollment;
        session = new EnrollmentVault(context, "session", false);
        storage = new OfflineWorkspace(context, enrollment);
        chat = new MattermostChat((method, path, body) -> {
            if (offline) throw new OfflineUnavailable();
            return authorized(token -> WorkspaceServer.chatAPI(enrollment, token, method, path, body));
        });
    }

    JSONObject resume() throws Exception {
        tokens = session.readRecord();
        return tokens == null ? null : get("/api/v1/me");
    }

    JSONObject login(String email, String password) throws Exception {
        if (offline) throw new OfflineUnavailable();
        JSONObject result = WorkspaceServer.api(enrollment, null, "POST", "/api/v1/auth/login",
                new JSONObject().put("email", email).put("password", password));
        if (result.optBoolean("mfa_required")) {
            return result;
        }
        save(result.getJSONObject("tokens"));
        return get("/api/v1/me");
    }

    JSONObject verify(String challenge, String code) throws Exception {
        save(WorkspaceServer.api(enrollment, null, "POST", "/api/v1/auth/mfa/verify",
                new JSONObject().put("challenge", challenge).put("code", code)));
        return get("/api/v1/me");
    }

    void setOffline(boolean value) { offline = value; }

    JSONObject get(String path) throws Exception {
        if (offline) {
            JSONObject cached = cacheable(path) ? storage.snapshot(path) : null;
            if (cached == null && path.matches("/api/v1/calendar/calendars/[^/]+/events\\?.*")) {
                cached = storage.snapshot(path.substring(0, path.indexOf('?')) + "?offline-range");
            }
            if (cached == null) throw new OfflineUnavailable();
            overlay(path, cached);
            return cached;
        }
        try {
            JSONObject response = authorized(token -> WorkspaceServer.api(enrollment, token, "GET", path, null));
            if (cacheable(path)) storage.remember(path, response);
            return response;
        } catch (WorkspaceServer.Rejected rejected) {
            if (rejected.status == 403 || rejected.status == 404) storage.forget(path);
            throw rejected;
        }
    }

    JSONObject request(String method, String path, JSONObject data) throws Exception {
        if (!offline) return authorized(token -> WorkspaceServer.api(enrollment, token, method, path, data));
        if (!queueable(method, path, data)) throw new OfflineUnavailable();
        return storage.addChange(method, path, data);
    }

    byte[] download(String path) throws Exception { return document(path).content(); }

    WorkspaceServer.Document document(String path) throws Exception {
        if (offline) {
            WorkspaceServer.Document doc = storage.file(path);
            if (doc == null) throw new OfflineUnavailable();
            return doc;
        }
        var fresh = authorized(token -> WorkspaceServer.download(enrollment, token, path));
        if (cacheable(path)) storage.rememberFile(path, fresh);
        return fresh;
    }

    WorkspaceServer.Document localDocument(String path) throws Exception {
        var local = storage.file(path);
        if (local == null) throw new OfflineUnavailable();
        return local;
    }

    enum DocumentSave { SAVED, QUEUED, CONFLICT }

    DocumentSave saveDocument(String path, WorkspaceServer.Document doc) throws Exception {
        if (offline) {
            storage.addFile(path, doc);
            return DocumentSave.QUEUED;
        }
        try {
            var saved = authorized(token -> WorkspaceServer.upload(enrollment, token, path, doc));
            storage.rememberFile(path, saved);
            return DocumentSave.SAVED;
        } catch (WorkspaceServer.Rejected rejected) {
            if (rejected.status != 409 && rejected.status != 412) throw rejected;
            storage.state(storage.addFile(path, doc), "conflict");
            return DocumentSave.CONFLICT;
        } catch (java.io.IOException error) {
            if (!WorkspaceServer.transportUnavailable(error)) throw error;
            storage.addFile(path, doc);
            return DocumentSave.QUEUED;
        }
    }

    static final class OfflineUnavailable extends java.io.IOException {}

    private static boolean cacheable(String path) {
        String route = path.split("\\?", 2)[0];
        if (route.equals("/api/v1/me") || route.equals("/api/v1/directory")) return true;
        for (String root : java.util.List.of("mail", "calendar", "contacts", "tasks", "notes", "files", "travel", "sieve")) {
            String prefix = "/api/v1/" + root;
            if (route.equals(prefix) || route.startsWith(prefix + "/")) return true;
        }
        return route.equals("/api/v1/sip/calls") || route.equals("/api/v1/sip/directory") || route.equals("/api/v1/vks/meetings");
    }

    private static boolean queueable(String method, String path, JSONObject body) {
        if (body == null) return false;
        if ("POST".equals(method)) {
            return java.util.Set.of("/api/v1/mail/send", "/api/v1/tasks", "/api/v1/notes",
                    "/api/v1/files/mkdir").contains(path) || path.matches("/api/v1/(calendar/calendars/[^/]+/events|contacts/books/[^/]+/cards|mail/messages/[^/]+/move)");
        }
        if (!"PATCH".equals(method)) return false;
        return (path.startsWith("/api/v1/notes/") && !body.optString("etag").isBlank()) ||
                (path.matches("/api/v1/mail/messages/[^/]+") && body.has("seen"));
    }

    private void overlay(String path, JSONObject cached) throws Exception {
        String key = switch (path) {
            case "/api/v1/tasks" -> "tasks";
            case "/api/v1/notes" -> "notes";
            default -> "";
        };
        if (key.isEmpty()) return;
        org.json.JSONArray items = cached.optJSONArray(key);
        if (items == null) items = new org.json.JSONArray();
        for (JSONObject entry : storage.queue()) {
            if (path.equals(entry.optString("path")) && "POST".equals(entry.optString("method"))) {
                var local = new JSONObject(entry.getJSONObject("body").toString());
                local.put("pending", true).put("pending_id", entry.getString("id"));
                items.put(local);
            }
        }
        cached.put(key, items);
    }

    JSONObject chatChannels() throws Exception {
        if (offline) {
            var cached = storage.snapshot(CHANNELS);
            if (cached == null) throw new OfflineUnavailable();
            return cached;
        }
        try {
            var directory = chat.channels();
            storage.remember(CHANNELS, directory);
            return directory;
        } catch (WorkspaceServer.Rejected rejected) {
            if (rejected.status == 403 || rejected.status == 404) storage.forget(CHANNELS);
            throw rejected;
        }
    }

    private static String historyKey(JSONObject channel) {
        return "mattermost-posts/" + channel.optString("owner") + "/" + channel.optString("id");
    }

    private JSONObject fetchChat(JSONObject channel) throws Exception {
        String key = historyKey(channel);
        try {
            JSONObject data = chat.history(channel);
            storage.remember(key, data);
            return data;
        } catch (WorkspaceServer.Rejected rejected) {
            if (rejected.status == 403 || rejected.status == 404) storage.forget(key);
            throw rejected;
        }
    }

    JSONObject chatMessages(JSONObject channel) throws Exception {
        JSONObject data = offline ? storage.snapshot(historyKey(channel)) : fetchChat(channel);
        if (data == null) throw new OfflineUnavailable();
        if (!offline) {
            try { chat.markViewed(channel); }
            catch (java.io.IOException ignored) { /* Viewing does not affect the downloaded messages. */ }
        }
        return overlayChat(channel, data, storage.queue());
    }

    static JSONObject overlayChat(JSONObject channel, JSONObject data, java.util.List<JSONObject> changes) throws Exception {
        var messages = new org.json.JSONArray();
        for (JSONObject entry : changes) {
            JSONObject payload = entry.optJSONObject("body");
            if (MattermostChat.POSTS.equals(entry.optString("path")) && supportedChange(entry)
                    && payload.optString("channel_id").equals(channel.optString("id"))
                    && payload.optString("pending_post_id").startsWith(channel.optString("owner") + ":")) {
                String status = "queued".equals(entry.optString("state")) ? "В очереди" : "Проверьте синхронизацию";
                messages.put(new JSONObject().put("from", "Вы · " + status).put("message", payload.getString("message")));
            }
        }
        var synced = data.getJSONArray("messages");
        for (int i = 0; i < synced.length(); i++) messages.put(synced.getJSONObject(i));
        return data.put("messages", messages);
    }

    JSONObject sendChat(JSONObject channel, String message) throws Exception {
        var payload = MattermostChat.newPost(channel, message);
        if (offline) return storage.addChange("POST", MattermostChat.POSTS, payload);
        return chat.send(payload);
    }

    int createChannel(String title, org.json.JSONArray emails) throws Exception {
        return chat.createChannel(title, emails);
    }

    void openDirect(String email) throws Exception { chat.direct(email); }

    int prepareOffline() throws Exception {
        if (offline) throw new OfflineUnavailable();
        int downloaded = 0;
        boolean canPeek = get("/api/v1/me").optBoolean("android_mail_peek");
        JSONObject mailboxes = get("/api/v1/mail/mailboxes");
        var boxes = mailboxes.optJSONArray("mailboxes");
        if (boxes != null) for (int i = 0; i < boxes.length(); i++) {
            var box = boxes.getJSONObject(i);
            if (box.optBoolean("shared") || !"inbox".equalsIgnoreCase(box.optString("role"))) continue;
            String base = "/api/v1/mail/mailboxes/" + android.net.Uri.encode(box.getString("id"));
            var recent = get(base + "/messages?limit=30&offset=0").optJSONArray("messages");
            if (canPeek && recent != null) for (int j = 0; j < Math.min(recent.length(), 30); j++) {
                String path = "/api/v1/mail/messages/" + android.net.Uri.encode(recent.getJSONObject(j).getString("id"));
                try {
                    var message = authorized(token -> WorkspaceServer.api(enrollment, token, "GET", path + "?peek=1", null));
                    if (message.optJSONObject("smime") != null && message.getJSONObject("smime").optBoolean("encrypted")) continue;
                    storage.remember(path, message);
                    downloaded++;
                } catch (WorkspaceServer.Rejected rejected) { if (rejected.status == 401) throw rejected; }
            }
            break;
        }
        var calendars = get("/api/v1/calendar/calendars").optJSONArray("calendars");
        if (calendars != null) {
            var now = java.time.Instant.now();
            String range = "?expand=true&from=" + android.net.Uri.encode(now.minus(31, java.time.temporal.ChronoUnit.DAYS).toString())
                    + "&to=" + android.net.Uri.encode(now.plus(62, java.time.temporal.ChronoUnit.DAYS).toString());
            for (int i = 0; i < calendars.length(); i++) {
                String path = "/api/v1/calendar/calendars/" + android.net.Uri.encode(calendars.getJSONObject(i).getString("id")) + "/events";
                try { storage.remember(path + "?offline-range", get(path + range)); }
                catch (WorkspaceServer.Rejected rejected) { if (rejected.status == 401) throw rejected; }
            }
        }
        for (String path : java.util.List.of("/api/v1/contacts/books", "/api/v1/tasks", "/api/v1/notes", "/api/v1/files?path=")) {
            try {
                JSONObject page = get(path);
                if (path.endsWith("/books") && page.optJSONArray("books") != null) {
                    var books = page.getJSONArray("books");
                    for (int i = 0; i < books.length(); i++) get(path + "/" + android.net.Uri.encode(books.getJSONObject(i).getString("id")) + "/cards");
                }
            } catch (WorkspaceServer.Rejected rejected) { if (rejected.status == 401) throw rejected; }
        }
        try {
            var channels = chatChannels().getJSONArray("channels");
            // Preload a bounded number of conversations without marking posts as read.
            for (int i = 0; i < Math.min(channels.length(), 5); i++) {
                try { fetchChat(channels.getJSONObject(i)); }
                catch (WorkspaceServer.Rejected rejected) { if (rejected.status == 401) throw rejected; }
            }
        } catch (WorkspaceServer.Rejected rejected) { if (rejected.status == 401) throw rejected; }
        return downloaded;
    }

    org.json.JSONArray pendingChanges() throws Exception { return new org.json.JSONArray(storage.queue()); }

    void discardChange(String id) throws Exception { storage.remove(id); }

    static boolean supportedChange(JSONObject change) {
        if ("file".equals(change.optString("kind"))) return "PUT".equals(change.optString("method"))
                && change.optString("path").startsWith("/api/v1/files/content?path=");
        if (!"api".equals(change.optString("kind"))) return false;
        String method = change.optString("method"), path = change.optString("path");
        var payload = change.optJSONObject("body");
        return MattermostChat.POSTS.equals(path)
                ? "POST".equals(method) && MattermostChat.validPost(payload)
                : queueable(method, path, payload);
    }

    void syncChanges() throws Exception {
        if (offline) return;
        for (JSONObject change : storage.queue()) {
            if (offline) return;
            String id = change.optString("id");
            String type = change.optString("kind");
            String path = change.optString("path");
            String method = change.optString("method");
            if (!"queued".equals(change.optString("state"))) continue;
            // Revalidate the persisted route after upgrades. Never retarget old recipient addresses.
            if (!supportedChange(change)) {
                storage.state(id, "unsupported");
                continue;
            }
            // Persist dispatch before requesting a non-idempotent server operation.
            storage.state(id, "sending");
            try {
                if ("file".equals(type)) {
                    var document = storage.file(path);
                    var saved = authorized(token -> WorkspaceServer.upload(enrollment, token, path, document));
                    storage.rememberFile(path, saved);
                } else if (MattermostChat.POSTS.equals(path)) {
                    chat.send(change.getJSONObject("body"));
                } else authorized(token -> WorkspaceServer.api(enrollment, token, method, path, change.getJSONObject("body")));
                storage.remove(id);
            } catch (WorkspaceServer.Rejected e) {
                if (e.status == 401) { storage.state(id, "queued"); throw e; }
                storage.state(id, e.status == 409 || e.status == 412 ? "conflict" : "failed");
            } catch (Exception e) {
                storage.state(id, "uncertain");
                throw e;
            }
        }
    }

    @FunctionalInterface
    private interface AuthorizedRequest<T> {
        T send(String token) throws Exception;
    }

    private <T> T authorized(AuthorizedRequest<T> request) throws Exception {
        if (tokens == null) {
            throw new WorkspaceServer.Rejected(401);
        }
        try {
            return request.send(tokens.getString("access_token"));
        } catch (WorkspaceServer.Rejected rejected) {
            if (rejected.status != 401) {
                throw rejected;
            }
        }
        try {
            save(WorkspaceServer.api(enrollment, null, "POST", "/api/v1/auth/token",
                    new JSONObject().put("grant_type", "refresh_token")
                            .put("refresh_token", tokens.getString("refresh_token"))));
        } catch (WorkspaceServer.Rejected rejected) {
            if (rejected.status == 401) {
                clearSession();
            }
            throw rejected;
        }
        return request.send(tokens.getString("access_token"));
    }

    void logout() throws Exception {
        if (offline) throw new OfflineUnavailable();
        request("POST", "/api/v1/android/logout", new JSONObject());
        clearSession();
    }

    private void clearSession() {
        storage.clear();
        session.deleteRecord();
        tokens = null;
    }

    private void save(JSONObject pair) throws Exception {
        pair.getString("access_token");
        pair.getString("refresh_token");
        session.writeRecord(pair);
        tokens = pair;
    }
}
