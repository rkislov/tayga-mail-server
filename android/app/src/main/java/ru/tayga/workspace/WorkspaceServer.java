package ru.tayga.workspace;

import android.os.Build;
import android.util.Base64;
import java.io.IOException;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import javax.net.ssl.HttpsURLConnection;
import org.json.JSONException;
import org.json.JSONObject;

final class WorkspaceServer {
    record Policy(String status, int idleSeconds, boolean camera, boolean microphone, boolean screenCapture) {}

    static final class Rejected extends IOException {
        final int status;
        Rejected(int status) {
            this.status = status;
        }
    }

    static String origin(String input) {
        var uri = URI.create(input.trim());
        int port = uri.getPort();
        if (!"https".equalsIgnoreCase(uri.getScheme()) || uri.getHost() == null ||
                uri.getRawUserInfo() != null || uri.getRawQuery() != null || uri.getRawFragment() != null ||
                !(uri.getRawPath().isEmpty() || "/".equals(uri.getRawPath())) ||
                port == 0 || port > 65535) {
            throw new IllegalArgumentException("Expected HTTPS origin");
        }
        return "https://" + uri.getHost().toLowerCase(java.util.Locale.ROOT) +
                (port == -1 || port == 443 ? "" : ":" + port);
    }

    static String credential() {
        var bytes = new byte[32];
        new SecureRandom().nextBytes(bytes);
        return Base64.encodeToString(bytes, Base64.NO_PADDING | Base64.NO_WRAP | Base64.URL_SAFE);
    }

    static void enroll(EnrollmentVault.Enrollment enrollment, String invite) throws IOException, JSONException {
        request(enrollment, "enroll", deviceInfo()
                .put("credential", enrollment.credential()).put("invite", invite));
    }

    static Policy checkIn(EnrollmentVault.Enrollment enrollment) throws IOException, JSONException {
        var response = request(enrollment, "check-in", deviceInfo());
        var policy = response.getJSONObject("policy");
        int timeout = policy.getInt("idle_seconds");
        if (timeout < 30 || timeout > 1800) {
            throw new IOException("Invalid policy");
        }
        return new Policy(response.getString("status"), timeout,
                policy.getBoolean("allow_camera"), policy.getBoolean("allow_microphone"),
                policy.optBoolean("allow_screen_capture", false));
    }

    private static JSONObject deviceInfo() throws JSONException {
        return new JSONObject().put("os_version", String.valueOf(Build.VERSION.SDK_INT))
                .put("app_version", BuildConfig.VERSION_NAME)
                .put("model", Build.MODEL);
    }

    record Document(byte[] content, String etag) {}

    static boolean transportUnavailable(Exception error) {
        return error instanceof java.net.ConnectException || error instanceof java.net.SocketTimeoutException ||
                error instanceof java.net.UnknownHostException || error instanceof java.net.NoRouteToHostException ||
                error instanceof java.io.EOFException || error instanceof java.net.SocketException;
    }

    static JSONObject api(EnrollmentVault.Enrollment enrollment, String token, String method,
            String path, JSONObject payload) throws IOException, JSONException {
        byte[] body = payload == null ? null : payload.toString().getBytes(StandardCharsets.UTF_8);
        return json(exchangeAPI(enrollment, token, method, path, body, "application/json", "", 4_194_304, "application/json").content());
    }

    static JSONObject chatAPI(EnrollmentVault.Enrollment enrollment, String token, String method,
            String path, Object payload) throws IOException, JSONException {
        if (!path.startsWith("/api/v4/") || path.contains("..")) throw new IllegalArgumentException("Invalid Mattermost route");
        byte[] body = payload == null ? null : payload.toString().getBytes(StandardCharsets.UTF_8);
        var response = exchange(enrollment.origin() + path, method, "Bearer " + token,
                "__Host-tayga-android=" + enrollment.credential(), body, "application/json", "", 4_194_304, "application/json");
        String text = new String(response.content(), StandardCharsets.UTF_8).trim();
        if (text.startsWith("[")) return new JSONObject().put("items", new org.json.JSONArray(text));
        return text.isEmpty() ? new JSONObject() : new JSONObject(text);
    }

    static Document download(EnrollmentVault.Enrollment enrollment, String token, String path) throws IOException {
        return exchangeAPI(enrollment, token, "GET", path, null, "", "", 12 * 1024 * 1024, "*/*");
    }

    static Document upload(EnrollmentVault.Enrollment enrollment, String token, String path, Document doc) throws IOException {
        var response = exchangeAPI(enrollment, token, "PUT", path, doc.content(), "application/octet-stream",
                doc.etag().isBlank() ? "__new_file__" : doc.etag(), 4096, "application/json");
        return new Document(doc.content(), response.etag());
    }

    private static Document exchangeAPI(EnrollmentVault.Enrollment enrollment, String token, String method,
            String path, byte[] payload, String contentType, String etag, int maxBytes, String accept) throws IOException {
        if (!path.startsWith("/api/v1/")) throw new IllegalArgumentException("Expected Tayga API path");
        String authorization = token == null ? null : "Bearer " + token;
        String cookie = "__Host-tayga-android=" + enrollment.credential();
        return exchange(enrollment.origin() + path, method, authorization, cookie, payload, contentType, etag, maxBytes, accept);
    }

    private static JSONObject request(EnrollmentVault.Enrollment enrollment, String action, JSONObject payload)
            throws IOException, JSONException {
        String authorization = "check-in".equals(action) ? "TaygaDevice " + enrollment.credential() : null;
        byte[] body = payload.toString().getBytes(StandardCharsets.UTF_8);
        return json(exchange(enrollment.origin() + "/api/v1/android/" + action, "POST", authorization, null, body,
                "application/json", "", 4096, "application/json").content());
    }

    private static JSONObject json(byte[] response) throws JSONException {
        return response.length == 0 ? new JSONObject() : new JSONObject(new String(response, StandardCharsets.UTF_8));
    }

    private static Document exchange(String url, String method, String authorization, String cookie,
            byte[] payload, String contentType, String etag, int maxBytes, String accept) throws IOException {
        var connection = (HttpsURLConnection) URI.create(url).toURL().openConnection();
        try {
            connection.setInstanceFollowRedirects(false);
            connection.setConnectTimeout(6000);
            connection.setReadTimeout(6000);
            connection.setUseCaches(false);
            connection.setRequestMethod(method);
            connection.setRequestProperty("Accept", accept);
            if (authorization != null) connection.setRequestProperty("Authorization", authorization);
            if (cookie != null) connection.setRequestProperty("Cookie", cookie);
            if ("__new_file__".equals(etag)) connection.setRequestProperty("If-None-Match", "*");
            else if (!etag.isBlank()) connection.setRequestProperty("If-Match", etag);
            if (payload != null) {
                connection.setRequestProperty("Content-Type", contentType);
                connection.setDoOutput(true);
                connection.setFixedLengthStreamingMode(payload.length);
                try (var stream = connection.getOutputStream()) { stream.write(payload); }
            }
            int status = connection.getResponseCode();
            String revision = connection.getHeaderField("ETag");
            if (revision == null) revision = "";
            if (status == 204) return new Document(new byte[0], revision);
            if (status < 200 || status >= 300) throw new Rejected(status);
            try (var stream = connection.getInputStream()) {
                var output = new java.io.ByteArrayOutputStream();
                var buffer = new byte[8192];
                int count;
                while (output.size() <= maxBytes && (count = stream.read(buffer)) != -1) output.write(buffer, 0, count);
                if (output.size() > maxBytes) throw new IOException("Response too large");
                return new Document(output.toByteArray(), revision);
            }
        } finally {
            connection.disconnect();
        }
    }
}
