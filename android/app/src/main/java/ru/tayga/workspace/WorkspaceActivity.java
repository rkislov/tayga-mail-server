package ru.tayga.workspace;

import android.Manifest;
import android.app.Activity;
import android.app.ActivityManager;
import android.app.KeyguardManager;
import android.app.admin.DevicePolicyManager;
import android.content.RestrictionsManager;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.graphics.Typeface;
import android.hardware.biometrics.BiometricManager;
import android.hardware.biometrics.BiometricPrompt;
import android.net.Uri;
import android.os.Bundle;
import android.os.CancellationSignal;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.os.UserManager;
import android.text.InputType;
import android.view.ActionMode;
import android.view.View;
import android.view.WindowInsets;
import android.view.WindowManager;
import android.webkit.CookieManager;
import android.webkit.PermissionRequest;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.ServiceWorkerController;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceError;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Button;
import android.widget.EditText;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;
import java.net.URI;
import java.util.ArrayList;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import org.json.JSONObject;

public final class WorkspaceActivity extends Activity {
    private static final long CHECK_IN_INTERVAL = 15_000;
    private static final int MEDIA_REQUEST = 1;
    private static final String COOKIE = "__Host-tayga-android";
    private final Handler ui = new Handler(Looper.getMainLooper());
    private final ExecutorService worker = Executors.newSingleThreadExecutor();
    private final ExecutorService apiWorker = Executors.newSingleThreadExecutor();
    private final Runnable poll = this::checkIn;
    private final Runnable idle = this::enforceIdle;
    private FrameLayout content;
    private EnrollmentVault vault;
    private EnrollmentVault.Enrollment enrollment;
    private WorkspaceServer.Policy policy;
    private Future<?> network;
    private CancellationSignal authentication;
    private Runnable authenticatedAction;
    private NativeWorkspace nativeWorkspace;
    private WebView workspace;
    private PermissionRequest mediaRequest;
    private long lastInteraction;
    private int generation;
    private boolean started;
    private boolean resumed;
    private boolean workspaceLoading;

    @Override public void onCreate(Bundle state) {
        super.onCreate(state);
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_SECURE);
        if (android.os.Build.VERSION.SDK_INT >= 33) setRecentsScreenshotEnabled(false);
        getWindow().setDecorFitsSystemWindows(false);
        content = new FrameLayout(this);
        content.setBackgroundColor(Color.rgb(241, 247, 243));
        content.setImportantForAutofill(View.IMPORTANT_FOR_AUTOFILL_NO_EXCLUDE_DESCENDANTS);
        content.setOnApplyWindowInsetsListener((view, insets) -> {
            var bars = insets.getInsets(WindowInsets.Type.systemBars() | WindowInsets.Type.displayCutout()
                    | WindowInsets.Type.ime());
            view.setPadding(bars.left, bars.top, bars.right, bars.bottom);
            return WindowInsets.CONSUMED;
        });
        setContentView(content);
        vault = new EnrollmentVault(this);
        if (android.os.Build.VERSION.SDK_INT >= 33) {
            getOnBackInvokedDispatcher().registerOnBackInvokedCallback(
                    android.window.OnBackInvokedDispatcher.PRIORITY_DEFAULT, this::goBack);
        }
    }

    @Override protected void onStart() {
        super.onStart();
        started = true;
        if (authenticatedAction != null) {
            var action = authenticatedAction;
            authenticatedAction = null;
            action.run();
        } else if (authentication == null) {
            showLocked("Подтвердите пароль, PIN-код или графический ключ рабочего профиля.");
        }
    }

    @Override protected void onResume() {
        super.onResume();
        resumed = true;
        updateScreenCapture();
    }

    @Override protected void onPause() {
        resumed = false;
        updateScreenCapture();
        super.onPause();
    }

    void updateScreenCapture() {
        if (resumed && nativeWorkspace != null && nativeWorkspace.authenticated() &&
                policy != null && policy.screenCapture()) {
            getWindow().clearFlags(WindowManager.LayoutParams.FLAG_SECURE);
        } else {
            getWindow().addFlags(WindowManager.LayoutParams.FLAG_SECURE);
        }
    }

    @Override protected void onStop() {
        started = false;
        if (authentication == null) {
            lock();
        }
        super.onStop();
    }

    @Override protected void onDestroy() {
        lock();
        worker.shutdownNow();
        apiWorker.shutdownNow();
        super.onDestroy();
    }

    @Override public void onUserInteraction() {
        super.onUserInteraction();
        if (nativeWorkspace != null && policy != null) {
            lastInteraction = SystemClock.elapsedRealtime();
            ui.removeCallbacks(idle);
            ui.postDelayed(idle, policy.idleSeconds() * 1000L);
        }
    }

    @Override public ActionMode onWindowStartingActionMode(ActionMode.Callback callback, int type) {
        if (workspace != null) {
            return null;
        }
        return super.onWindowStartingActionMode(callback, type);
    }

    private boolean ready() {
        var users = getSystemService(UserManager.class);
        var keyguard = getSystemService(KeyguardManager.class);
        var devices = getSystemService(DevicePolicyManager.class);
        if (!users.isManagedProfile() || devices.getStorageEncryptionStatus() !=
                DevicePolicyManager.ENCRYPTION_STATUS_ACTIVE_PER_USER) {
            screen("Рабочий профиль Android", "Установите Тайгу через администратора в рабочий профиль с шифрованием Android.");
            return false;
        }
        if (!keyguard.isDeviceSecure()) {
            screen("Настройте блокировку", "Для открытия Тайги нужен пароль, PIN-код или графический ключ.");
            return false;
        }
        if (getSystemService(RestrictionsManager.class).hasRestrictionsProvider() &&
                getSystemService(RestrictionsManager.class).getApplicationRestrictions()
                        .getBoolean(UserManager.KEY_RESTRICTIONS_PENDING)) {
            screen("Настройка рабочего профиля", "Дождитесь применения настроек вашей организации.");
            return false;
        }
        return true;
    }

    private void showLocked(String message) {
        if (ready()) {
            var panel = screen("Тайга Workspace", message);
            addButton(panel, "Разблокировать", () -> authenticate(this::openVault));
        }
    }

    private void authenticate(Runnable onSuccess) {
        if (authentication != null || !ready()) {
            return;
        }
        var signal = new CancellationSignal();
        authentication = signal;
        var prompt = new BiometricPrompt.Builder(this)
                .setTitle("Открыть Тайгу").setAllowedAuthenticators(BiometricManager.Authenticators.DEVICE_CREDENTIAL)
                .build();
        prompt.authenticate(signal, getMainExecutor(), new BiometricPrompt.AuthenticationCallback() {
            @Override public void onAuthenticationSucceeded(BiometricPrompt.AuthenticationResult result) {
                if (authentication != signal) {
                    return;
                }
                authentication = null;
                if (started) {
                    onSuccess.run();
                } else {
                    authenticatedAction = onSuccess;
                }
            }

            @Override public void onAuthenticationError(int code, CharSequence error) {
                if (authentication == signal) {
                    authentication = null;
                }
            }
        });
    }

    private void openVault() {
        try {
            enrollment = vault.read();
            String managed = managedOrigin();
            if (enrollment == null) {
                showEnrollment(null, "");
                return;
            }
            if (managed != null && !managed.equals(enrollment.origin())) {
                showReset("Администратор изменил сервер Тайги. Очистите контейнер, чтобы подключить новый сервер.");
                return;
            }
            checkIn();
        } catch (Exception e) {
            showReset("Не удалось открыть защищённые данные или применить настройки организации.");
        }
    }

    private String managedOrigin() {
        String server = getSystemService(RestrictionsManager.class).getApplicationRestrictions().getString("server_url");
        return server == null || server.trim().isEmpty() ? null : WorkspaceServer.origin(server);
    }

    private void showEnrollment(EnrollmentVault.Enrollment pending, String message) {
        String managed = managedOrigin();
        String prefill = managed != null ? managed : pending == null ? "" : pending.origin();
        var panel = screen("Подключить Тайгу", message.isEmpty() ? "Введите адрес сервера и код, выданный администратором." : message);
        var server = input(panel, "https://tayga.example.ru", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        server.setText(prefill);
        server.setEnabled(managed == null && pending == null);
        var invite = input(panel, "Одноразовый код", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        addButton(panel, "Подключить", () -> {
            String origin;
            try {
                origin = WorkspaceServer.origin(server.getText().toString());
            } catch (IllegalArgumentException e) {
                message("Укажите HTTPS-адрес сервера без пути.");
                return;
            }
            String code = invite.getText().toString().trim();
            if (!code.matches("[A-Za-z0-9_-]{43}")) {
                message("Проверьте одноразовый код.");
                return;
            }
            authenticate(() -> {
                invite.setText("");
                enroll(pending == null ? new EnrollmentVault.Enrollment(origin, WorkspaceServer.credential()) : pending, code);
            });
        });
        if (pending != null) {
            addButton(panel, "Сбросить подключение", this::confirmReset);
        }
    }

    private void enroll(EnrollmentVault.Enrollment candidate, String invite) {
        try {
            vault.write(candidate);
        } catch (Exception e) {
            showReset("Не удалось сохранить данные подключения в защищённом контейнере.");
            return;
        }
        enrollment = candidate;
        screen("Подключение", "Проверяем одноразовый код.");
        int request = generation;
        network = worker.submit(() -> {
            try {
                WorkspaceServer.enroll(candidate, invite);
            } catch (Exception ignored) {
                // Check the saved credential even when the enrollment response was lost.
            }
            ui.post(() -> {
                if (current(request)) {
                    checkIn();
                }
            });
        });
    }

    private boolean current(int request) {
        return started && generation == request;
    }

    private void checkIn() {
        if (!started || enrollment == null) {
            return;
        }
        try {
            String managed = managedOrigin();
            if (managed != null && !managed.equals(enrollment.origin())) {
                lock();
                showReset("Администратор изменил адрес сервера Тайги.");
                return;
            }
        } catch (IllegalArgumentException e) {
            lock();
            showReset("Администратор указал недопустимый адрес сервера Тайги.");
            return;
        }
        if (nativeWorkspace == null) {
            screen("Тайга Workspace", "Проверяем доступ к рабочему пространству.");
        }
        var candidate = enrollment;
        int request = generation;
        network = worker.submit(() -> {
            try {
                var response = WorkspaceServer.checkIn(candidate);
                ui.post(() -> {
                    if (current(request)) {
                        applyPolicy(response);
                    }
                });
            } catch (Exception e) {
                ui.post(() -> {
                    if (current(request)) {
                        closeWorkspace();
                        if (e instanceof WorkspaceServer.Rejected rejected && rejected.status == 401) {
                            showEnrollment(candidate, "Подключение не подтверждено. Введите действительный код регистрации.");
                        } else {
                            showRetry("Сервер недоступен. Для открытия Тайги требуется проверить политику устройства.");
                        }
                    }
                });
            }
        });
    }

    private void applyPolicy(WorkspaceServer.Policy next) {
        switch (next.status()) {
            case "wipe_sent" -> clearContainer();
            case "active" -> {
                boolean mediaRevoked = policy != null && (policy.camera() && !next.camera() ||
                        policy.microphone() && !next.microphone());
                policy = next;
                if (nativeWorkspace == null) {
                    nativeWorkspace = new NativeWorkspace(this, content, apiWorker, enrollment);
                    lastInteraction = SystemClock.elapsedRealtime();
                    nativeWorkspace.open();
                } else if (mediaRevoked && workspace != null) {
                    closeModule();
                    nativeWorkspace.restore();
                    message("Администратор обновил разрешения камеры и микрофона.");
                }
                updateScreenCapture();
                enforceIdle();
                if (enrollment != null) {
                    ui.postDelayed(poll, CHECK_IN_INTERVAL);
                }
            }
            case "blocked" -> {
                closeWorkspace();
                showRetry("Администратор заблокировал доступ с этого устройства.");
            }
            default -> {
                lock();
                showReset("Регистрация этого устройства отозвана.");
            }
        }
    }

    private void showRetry(String text) {
        var panel = screen("Тайга заблокирована", text);
        addButton(panel, "Проверить доступ", () -> {
            ui.removeCallbacks(poll);
            checkIn();
        });
        ui.postDelayed(poll, CHECK_IN_INTERVAL);
    }

    private void enforceIdle() {
        if (nativeWorkspace == null || policy == null) {
            return;
        }
        ui.removeCallbacks(idle);
        long remaining = policy.idleSeconds() * 1000L - (SystemClock.elapsedRealtime() - lastInteraction);
        if (remaining > 0) {
            ui.postDelayed(idle, remaining);
            return;
        }
        lock();
        showLocked("Рабочее пространство заблокировано из-за бездействия.");
    }

    void showModule(String module, String item, JSONObject pair) {
        if (workspaceLoading || enrollment == null || nativeWorkspace == null) {
            return;
        }
        workspaceLoading = true;
        var candidate = enrollment;
        int request = generation;
        String sessionCookie = COOKIE + "=" + candidate.credential() + "; Path=/; Secure; HttpOnly; SameSite=Lax";
        CookieManager.getInstance().setCookie(candidate.origin(), sessionCookie, accepted -> {
            if (!current(request)) {
                return;
            }
            workspaceLoading = false;
            if (!accepted) {
                message("Не удалось открыть защищённую сессию.");
                return;
            }
            mountWorkspace(candidate.origin(), module, item, pair);
        });
    }

    private void mountWorkspace(String origin, String module, String item, JSONObject pair) {
        final String bootstrap = origin + "/api/v1/android/module-bootstrap";
        final String params = "module=" + Uri.encode(module) + "&item=" + Uri.encode(item);
        final String target = "meetings".equals(module) && !item.isEmpty()
                ? "/#meeting=" + Uri.encode(item) : "/#android=" + params;

        workspace = new WebView(this);
        workspace.setSaveEnabled(false);
        workspace.setImportantForAutofill(View.IMPORTANT_FOR_AUTOFILL_NO_EXCLUDE_DESCENDANTS);
        workspace.setHapticFeedbackEnabled(false);
        workspace.setOnLongClickListener(view -> true);
        var settings = workspace.getSettings();
        settings.setJavaScriptEnabled(true);
        settings.setDomStorageEnabled(true);
        settings.setAllowFileAccess(false);
        settings.setAllowContentAccess(false);
        settings.setMixedContentMode(WebSettings.MIXED_CONTENT_NEVER_ALLOW);
        settings.setCacheMode(WebSettings.LOAD_NO_CACHE);
        settings.setMediaPlaybackRequiresUserGesture(true);
        settings.setSupportMultipleWindows(false);
        settings.setGeolocationEnabled(false);
        settings.setUserAgentString(settings.getUserAgentString() + " TaygaWorkspace/" + BuildConfig.VERSION_NAME);
        CookieManager.getInstance().setAcceptThirdPartyCookies(workspace, false);
        ServiceWorkerController.getInstance().getServiceWorkerWebSettings().setBlockNetworkLoads(true);
        ServiceWorkerController.getInstance().getServiceWorkerWebSettings().setAllowFileAccess(false);
        ServiceWorkerController.getInstance().getServiceWorkerWebSettings().setAllowContentAccess(false);
        workspace.setDownloadListener((url, agent, disposition, mime, size) ->
                message("Выгрузка за пределы Тайги отключена. Используйте предпросмотр."));
        workspace.setWebViewClient(new WebViewClient() {
            @Override public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                Uri url = request.getUrl();
                if (request.isForMainFrame()) {
                    boolean blocked = !sameOrigin(origin, url);
                    if (blocked) {
                        message("Эта ссылка открывается за пределами рабочего пространства.");
                    }
                    return blocked;
                }
                return !"https".equals(url.getScheme()) && !"about".equals(url.getScheme())
                        && !"blob".equals(url.getScheme());
            }

            @Override public void onPageStarted(WebView view, String url, android.graphics.Bitmap icon) {
                if (!sameOrigin(origin, Uri.parse(url))) {
                    view.stopLoading();
                    lock();
                    showLocked("Переход за пределы Тайги заблокирован.");
                }
            }

            @Override public void onPageFinished(WebView view, String url) {
                if (view != workspace || !bootstrap.equals(url)) {
                    return;
                }
                view.evaluateJavascript("localStorage.setItem('tayga.tokens'," + JSONObject.quote(pair.toString()) +
                        ");location.replace(" + JSONObject.quote(target) + ");", null);
            }

            @Override public void onReceivedError(WebView view, WebResourceRequest request, WebResourceError error) {
                if (view == workspace && request.isForMainFrame()) {
                    closeModule();
                    nativeWorkspace.restore();
                    message("Не удалось открыть модуль Тайги.");
                }
            }

            @Override public void onReceivedHttpError(WebView view, WebResourceRequest request,
                    android.webkit.WebResourceResponse response) {
                if (view == workspace && request.isForMainFrame()) {
                    closeModule();
                    nativeWorkspace.restore();
                    message("Модуль недоступен.");
                }
            }

            @Override public boolean onRenderProcessGone(WebView view, RenderProcessGoneDetail detail) {
                lock();
                showLocked("Рабочее пространство закрыто.");
                return true;
            }
        });
        workspace.setWebChromeClient(new WebChromeClient() {
            @Override public void onPermissionRequest(PermissionRequest request) {
                requestMedia(origin, request);
            }

            @Override public void onPermissionRequestCanceled(PermissionRequest request) {
                if (mediaRequest == request) {
                    mediaRequest = null;
                }
            }
        });
        content.removeAllViews();
        var panel = new LinearLayout(this);
        panel.setOrientation(LinearLayout.VERTICAL);
        addButton(panel, "‹  Рабочее пространство", this::goBack);
        panel.addView(workspace, new LinearLayout.LayoutParams(-1, 0, 1));
        content.addView(panel, new FrameLayout.LayoutParams(-1, -1));
        lastInteraction = SystemClock.elapsedRealtime();
        enforceIdle();
        workspace.loadUrl(bootstrap);
    }

    private static boolean sameOrigin(String origin, Uri url) {
        try {
            URI uri = URI.create(url.toString());
            return uri.getHost() != null && uri.getRawUserInfo() == null &&
                    origin.equals(WorkspaceServer.origin(uri.getScheme() + "://" + uri.getRawAuthority()));
        } catch (IllegalArgumentException e) {
            return false;
        }
    }

    private void requestMedia(String origin, PermissionRequest request) {
        if (mediaRequest != null || !sameOrigin(origin, request.getOrigin()) || workspace == null) {
            request.deny();
            return;
        }
        var permissions = new ArrayList<String>();
        for (String resource : request.getResources()) {
            String permission = mediaPermission(resource);
            if (permission != null && checkSelfPermission(permission) != PackageManager.PERMISSION_GRANTED) {
                permissions.add(permission);
            }
        }
        mediaRequest = request;
        if (permissions.isEmpty()) {
            completeMediaRequest();
        } else {
            requestPermissions(permissions.toArray(new String[0]), MEDIA_REQUEST);
        }
    }

    private String mediaPermission(String resource) {
        if (policy == null) {
            return null;
        }
        return switch (resource) {
            case PermissionRequest.RESOURCE_AUDIO_CAPTURE -> policy.microphone() ? Manifest.permission.RECORD_AUDIO : null;
            case PermissionRequest.RESOURCE_VIDEO_CAPTURE -> policy.camera() ? Manifest.permission.CAMERA : null;
            default -> null;
        };
    }

    @Override public void onRequestPermissionsResult(int code, String[] permissions, int[] results) {
        super.onRequestPermissionsResult(code, permissions, results);
        if (code == MEDIA_REQUEST) {
            completeMediaRequest();
        }
    }

    private void completeMediaRequest() {
        var request = mediaRequest;
        mediaRequest = null;
        if (request == null) {
            return;
        }
        var granted = new ArrayList<String>();
        for (String resource : request.getResources()) {
            String permission = mediaPermission(resource);
            if (permission != null && checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED) {
                granted.add(resource);
            }
        }
        if (granted.isEmpty()) {
            request.deny();
        } else {
            request.grant(granted.toArray(new String[0]));
        }
    }

    private void lock() {
        generation++;
        authenticatedAction = null;
        workspaceLoading = false;
        ui.removeCallbacks(poll);
        closeWorkspace();
        if (authentication != null) {
            authentication.cancel();
            authentication = null;
        }
        if (network != null) {
            network.cancel(true);
            network = null;
        }
        enrollment = null;
        policy = null;
        content.removeAllViews();
    }

    private void closeWorkspace() {
        ui.removeCallbacks(idle);
        closeModule();
        if (nativeWorkspace != null) {
            nativeWorkspace.close();
            nativeWorkspace = null;
        }
        updateScreenCapture();
    }

    private void closeModule() {
        if (mediaRequest != null) {
            mediaRequest.deny();
            mediaRequest = null;
        }
        if (workspace != null) {
            WebView closing = workspace;
            workspace = null;
            if (closing.getParent() instanceof android.view.ViewGroup parent) parent.removeView(closing);
            closing.destroy();
        }
    }

    // Android 12 dispatches back through Activity; Android 13+ uses the registered callback.
    @android.annotation.SuppressLint("GestureBackNavigation")
    @Override public void onBackPressed() {
        goBack();
    }

    private void goBack() {
        if (workspace != null) {
            closeModule();
            nativeWorkspace.restore();
        } else if (nativeWorkspace != null && nativeWorkspace.back()) {
            return;
        } else {
            finish();
        }
    }

    void lockFromWorkspace() {
        lock();
        showLocked("Рабочее пространство заблокировано.");
    }

    private void showReset(String reason) {
        var pane = screen("Подключение недоступно", reason);
        addButton(pane, "Очистить данные Тайги", this::confirmReset);
    }

    private void confirmReset() {
        new android.app.AlertDialog.Builder(this).setTitle("Очистить контейнер Тайги?")
                .setMessage("Локальная сессия и данные приложения будут удалены. Для входа потребуется новый код.")
                .setNegativeButton("Отмена", null).setPositiveButton("Очистить", (dialog, button) -> clearContainer()).show();
    }

    private void clearContainer() {
        lock();
        if (!getSystemService(ActivityManager.class).clearApplicationUserData()) {
            showReset("Android не подтвердил запуск очистки. Повторите очистку контейнера.");
        }
    }

    private LinearLayout screen(String title, String detail) {
        content.removeAllViews();
        var scroll = new ScrollView(this);
        scroll.setFillViewport(true);
        var wrapper = new LinearLayout(this);
        wrapper.setGravity(android.view.Gravity.CENTER);
        wrapper.setPadding(dp(24), dp(24), dp(24), dp(24));
        var panel = new LinearLayout(this);
        panel.setOrientation(LinearLayout.VERTICAL);
        panel.setPadding(dp(24), dp(24), dp(24), dp(24));
        panel.setBackgroundColor(Color.WHITE);
        wrapper.addView(panel, new LinearLayout.LayoutParams(
                Math.max(dp(180), Math.min(dp(440), getResources().getDisplayMetrics().widthPixels - dp(48))), -2));
        scroll.addView(wrapper);
        content.addView(scroll, new FrameLayout.LayoutParams(-1, -1));
        var heading = new TextView(this);
        heading.setText(title);
        heading.setTextColor(Color.rgb(18, 53, 44));
        heading.setTextSize(25);
        heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        heading.setAccessibilityHeading(true);
        panel.addView(heading);
        var description = new TextView(this);
        description.setText(detail);
        description.setTextColor(Color.rgb(51, 74, 64));
        description.setTextSize(16);
        description.setPadding(0, dp(12), 0, dp(14));
        panel.addView(description);
        return panel;
    }

    private EditText input(LinearLayout panel, String hint, int type) {
        var input = new EditText(this);
        input.setHint(hint);
        input.setInputType(type | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        input.setSingleLine(true);
        input.setSaveEnabled(false);
        input.setImeOptions(android.view.inputmethod.EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING);
        panel.addView(input);
        return input;
    }

    private void addButton(LinearLayout panel, String text, Runnable action) {
        var button = new Button(this);
        button.setAllCaps(false);
        button.setText(text);
        button.setOnClickListener(view -> action.run());
        panel.addView(button);
    }

    private void message(String text) {
        Toast.makeText(this, text, Toast.LENGTH_SHORT).show();
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }
}
