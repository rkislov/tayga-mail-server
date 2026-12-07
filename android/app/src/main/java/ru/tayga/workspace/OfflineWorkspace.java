package ru.tayga.workspace;

import android.content.Context;
import android.os.SystemClock;
import java.io.File;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Comparator;
import java.util.List;
import java.util.UUID;
import org.json.JSONArray;
import org.json.JSONObject;

final class OfflineWorkspace {
    private static final long LEASE = 8 * 60 * 60 * 1000L;
    private static final long STORAGE_BUDGET = 80 * 1024 * 1024L;
    private static final int DOCUMENT_LIMIT = 12 * 1024 * 1024 + 4096;
    private static final int JSON_LIMIT = 5 * 1024 * 1024;
    private final File cache;
    private final File changes;
    private final EnrollmentVault lease;
    private final EnrollmentVault journal;
    private final String key;
    private JSONArray pending;

    OfflineWorkspace(Context context, EnrollmentVault.Enrollment enrollment) {
        key = "offline-" + hash(enrollment.origin() + "\n" + enrollment.credential());
        var root = new File(context.getNoBackupFilesDir(), key);
        cache = new File(root, "cache");
        changes = new File(root, "changes");
        lease = vault(root, "lease", 4096);
        journal = vault(root, "journal", JSON_LIMIT);
    }

    private static String hash(String value) {
        try {
            // HexFormat is newer than the app's Android 12 minimum.
            byte[] digest = MessageDigest.getInstance("SHA-256").digest(value.getBytes(StandardCharsets.UTF_8));
            StringBuilder result = new StringBuilder(digest.length * 2);
            for (byte b : digest) {
                result.append(Character.forDigit((b & 0xff) >>> 4, 16));
                result.append(Character.forDigit(b & 0xf, 16));
            }
            return result.toString();
        } catch (java.security.NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    void allow(WorkspaceServer.Policy policy) throws Exception {
        ensure(cache.getParentFile());
        lease.writeRecord(new JSONObject().put("time", System.currentTimeMillis()).put("elapsed", SystemClock.elapsedRealtime())
                .put("idle", policy.idleSeconds()));
    }

    WorkspaceServer.Policy allowedOffline() {
        try {
            JSONObject grant = lease.readRecord();
            if (grant == null || snapshot("/api/v1/me") == null) return null;
            long elapsed = SystemClock.elapsedRealtime() - grant.getLong("elapsed");
            long age = System.currentTimeMillis() - grant.getLong("time");
            if (elapsed < 0 || elapsed > LEASE || age < 0 || age > LEASE) return null;
            return new WorkspaceServer.Policy("offline", grant.getInt("idle"), false, false, false);
        } catch (Exception e) {
            return null;
        }
    }

    void revoke() { lease.deleteRecord(); }

    JSONObject snapshot(String path) throws Exception {
        return vault(cache, "json-" + hash(path), JSON_LIMIT).readRecord();
    }

    void forget(String path) { vault(cache, "json-" + hash(path), JSON_LIMIT).deleteRecord(); }

    void remember(String path, JSONObject value) {
        try {
            ensure(cache);
            vault(cache, "json-" + hash(path), JSON_LIMIT).writeRecord(value);
            trimCache();
        } catch (Exception ignored) { /* A local storage error cannot turn a successful request into failure. */ }
    }

    WorkspaceServer.Document file(String path) throws Exception {
        for (JSONObject entry : queue()) {
            if ("file".equals(entry.optString("kind")) && path.equals(entry.optString("path"))) {
                return decode(vault(changes, entry.getString("id"), DOCUMENT_LIMIT).readBytes());
            }
        }
        return decode(vault(cache, "file-" + hash(path), DOCUMENT_LIMIT).readBytes());
    }

    void rememberFile(String path, WorkspaceServer.Document doc) {
        try {
            ensure(cache);
            vault(cache, "file-" + hash(path), DOCUMENT_LIMIT).writeBytes(encode(doc));
            trimCache();
        } catch (Exception ignored) { /* Cached copies are best effort. */ }
    }

    String addFile(String path, WorkspaceServer.Document doc) throws Exception {
        ensure(changes);
        List<JSONObject> all = queue();
        for (JSONObject entry : all) {
            if ("file".equals(entry.optString("kind")) && path.equals(entry.optString("path"))) {
                String id = entry.getString("id");
                vault(changes, id, DOCUMENT_LIMIT).writeBytes(encode(doc));
                return id;
            }
        }
        long documents = all.stream().filter(entry -> "file".equals(entry.optString("kind"))).count();
        if (documents >= 12) throw new IOException("Too many local documents waiting to sync");
        var entry = newEntry("file", "PUT", path);
        var file = vault(changes, entry.getString("id"), DOCUMENT_LIMIT);
        file.writeBytes(encode(doc));
        try { append(entry); }
        catch (Exception e) { file.deleteRecord(); throw e; }
        return entry.getString("id");
    }

    JSONObject addChange(String method, String path, JSONObject body) throws Exception {
        var entry = newEntry("api", method, path).put("body", body);
        append(entry);
        return new JSONObject().put("queued", true);
    }

    private static JSONObject newEntry(String kind, String method, String path) throws Exception {
        return new JSONObject().put("id", UUID.randomUUID().toString()).put("kind", kind).put("method", method)
                .put("path", path).put("state", "queued");
    }

    private void append(JSONObject entry) throws Exception {
        List<JSONObject> all = queue();
        if (all.size() >= 100) throw new IOException("Too many changes waiting to sync");
        all.add(entry);
        save(all);
    }

    List<JSONObject> queue() throws Exception {
        synchronized (this) {
            if (pending == null) {
                JSONObject record = journal.readRecord();
                pending = record == null ? new JSONArray() : record.getJSONArray("items");
            }
            var list = new ArrayList<JSONObject>();
            for (int i = 0; i < pending.length(); i++) list.add(new JSONObject(pending.getJSONObject(i).toString()));
            return list;
        }
    }

    void state(String id, String status) throws Exception {
        var entries = queue();
        for (JSONObject entry : entries) if (id.equals(entry.getString("id"))) entry.put("state", status);
        save(entries);
    }

    void remove(String id) throws Exception {
        if (!id.matches("[0-9a-f-]{36}")) return;
        var entries = queue();
        entries.removeIf(entry -> id.equals(entry.optString("id")));
        save(entries);
        vault(changes, id, DOCUMENT_LIMIT).deleteRecord();
    }

    private void save(List<JSONObject> entries) throws Exception {
        var next = new JSONArray(entries);
        ensure(cache.getParentFile());
        journal.writeRecord(new JSONObject().put("items", next));
        pending = next;
    }

    void clear() {
        revoke();
        journal.deleteRecord();
        pending = null;
        for (File folder : List.of(cache, changes)) {
            File[] files = folder.listFiles();
            if (files != null) for (File file : files) file.delete();
        }
    }

    private static byte[] encode(WorkspaceServer.Document doc) {
        byte[] tag = doc.etag().getBytes(StandardCharsets.UTF_8);
        return ByteBuffer.allocate(Integer.BYTES + tag.length + doc.content().length)
                .putInt(tag.length).put(tag).put(doc.content()).array();
    }

    private static WorkspaceServer.Document decode(byte[] bytes) throws IOException {
        if (bytes == null) return null;
        if (bytes.length < Integer.BYTES) throw new IOException("Invalid local file header");
        var data = ByteBuffer.wrap(bytes);
        int size = data.getInt();
        if (size < 0 || size > 1024 || size > data.remaining()) throw new IOException("Invalid local file revision");
        byte[] tag = new byte[size];
        data.get(tag);
        return new WorkspaceServer.Document(Arrays.copyOfRange(bytes, data.position(), bytes.length), new String(tag, StandardCharsets.UTF_8));
    }

    private void trimCache() {
        File[] files = cache.listFiles(File::isFile);
        if (files == null) return;
        long bytes = Arrays.stream(files).mapToLong(File::length).sum();
        Arrays.sort(files, Comparator.comparingLong(File::lastModified));
        for (File file : files) {
            if (bytes <= STORAGE_BUDGET) return;
            if (file.getName().equals("json-" + hash("/api/v1/me") + ".gcm")) continue;
            long size = file.length();
            if (file.delete()) bytes -= size;
        }
    }

    private EnrollmentVault vault(File directory, String name, int limit) {
        return new EnrollmentVault(directory, name, key, false, limit);
    }

    private static void ensure(File directory) throws IOException {
        if (!directory.isDirectory() && !directory.mkdirs() && !directory.isDirectory()) throw new IOException("Local storage unavailable");
    }
}
