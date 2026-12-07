package ru.tayga.workspace;

import android.content.Context;
import org.json.JSONObject;

final class WorkspaceClient {
    private final EnrollmentVault.Enrollment enrollment;
    private final EnrollmentVault session;
    private JSONObject tokens;

    WorkspaceClient(Context context, EnrollmentVault.Enrollment enrollment) {
        this.enrollment = enrollment;
        session = new EnrollmentVault(context, "session", false);
    }

    JSONObject resume() throws Exception {
        tokens = session.readRecord();
        return tokens == null ? null : get("/api/v1/me");
    }

    JSONObject login(String email, String password) throws Exception {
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

    JSONObject get(String path) throws Exception {
        return request("GET", path, null);
    }

    JSONObject request(String method, String path, JSONObject data) throws Exception {
        if (tokens == null) {
            throw new WorkspaceServer.Rejected(401);
        }
        try {
            return WorkspaceServer.api(enrollment, tokens.getString("access_token"), method, path, data);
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
        return WorkspaceServer.api(enrollment, tokens.getString("access_token"), method, path, data);
    }

    void logout() throws Exception {
        request("POST", "/api/v1/android/logout", new JSONObject());
        clearSession();
    }

    private void clearSession() {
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
