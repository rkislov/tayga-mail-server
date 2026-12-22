package ru.tayga.workspace;

import android.app.Activity;
import android.app.ActivityManager;
import android.app.KeyguardManager;
import android.app.admin.DevicePolicyManager;
import android.content.RestrictionsManager;
import android.graphics.Color;
import android.graphics.Typeface;
import android.hardware.biometrics.BiometricManager;
import android.hardware.biometrics.BiometricPrompt;
import android.os.Bundle;
import android.os.CancellationSignal;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.os.UserManager;
import android.text.InputType;
import android.view.View;
import android.view.WindowInsets;
import android.view.WindowManager;
import android.widget.Button;
import android.widget.EditText;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;

public final class WorkspaceActivity extends Activity {
    private static final long CHECK_IN_INTERVAL = 15_000;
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
    private MediaPermission pendingMedia;
    private long lastInteraction;
    private int generation;
    private boolean started;
    private boolean resumed;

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
        apiWorker.shutdown();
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

    void withMediaPermission(boolean camera, Runnable granted, Runnable denied) {
        if (policy == null || !(camera ? policy.camera() : policy.microphone()) || pendingMedia != null) {
            denied.run();
            return;
        }
        String permission = camera ? android.Manifest.permission.CAMERA : android.Manifest.permission.RECORD_AUDIO;
        if (checkSelfPermission(permission) == android.content.pm.PackageManager.PERMISSION_GRANTED) {
            granted.run();
            return;
        }
        pendingMedia = new MediaPermission(camera, granted, denied);
        requestPermissions(new String[]{permission}, 1);
    }

    @Override public void onRequestPermissionsResult(int code, String[] permissions, int[] results) {
        super.onRequestPermissionsResult(code, permissions, results);
        if (code != 1 || pendingMedia == null) return;
        var requested = pendingMedia;
        pendingMedia = null;
        if (started && policy != null && (requested.camera() ? policy.camera() : policy.microphone()) &&
                results.length == 1 && results[0] == android.content.pm.PackageManager.PERMISSION_GRANTED) {
            requested.granted().run();
        } else if (started) requested.denied().run();
    }

    private record MediaPermission(boolean camera, Runnable granted, Runnable denied) {}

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
            var panel = screen("Тайга — рабочее пространство", message);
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
            screen("Тайга — рабочее пространство", "Проверяем доступ к рабочему пространству.");
        }
        var candidate = enrollment;
        int request = generation;
        network = worker.submit(() -> {
            var offline = new OfflineWorkspace(this, candidate);
            try {
                var response = WorkspaceServer.checkIn(candidate);
                if ("active".equals(response.status())) {
                    try { offline.allow(response); } catch (Exception ignored) { /* Online access does not require a disk cache. */ }
                } else offline.revoke();
                ui.post(() -> { if (current(request)) applyPolicy(response); });
            } catch (Exception failure) {
                WorkspaceServer.Policy local = WorkspaceServer.transportUnavailable(failure) ? offline.allowedOffline() : null;
                if (failure instanceof WorkspaceServer.Rejected || failure instanceof javax.net.ssl.SSLException) offline.revoke();
                ui.post(() -> {
                    if (!current(request)) return;
                    if (local != null) {
                        applyPolicy(local);
                        return;
                    }
                    closeWorkspace();
                    if (failure instanceof WorkspaceServer.Rejected rejected && rejected.status == 401) {
                        showEnrollment(candidate, "Подключение не подтверждено. Введите действительный код регистрации.");
                    } else showRetry("Нужна связь с сервером для подтверждения доступа к Тайге.");
                });
            }
        });
    }

    private void applyPolicy(WorkspaceServer.Policy next) {
        switch (next.status()) {
            case "wipe_sent" -> clearContainer();
            case "active", "offline" -> {
                boolean offline = "offline".equals(next.status());
                boolean revoked = policy != null && (policy.microphone() && !next.microphone() || policy.camera() && !next.camera());
                policy = next;
                if (revoked && nativeWorkspace != null) nativeWorkspace.revokeMedia();
                if (nativeWorkspace == null) {
                    nativeWorkspace = new NativeWorkspace(this, content, apiWorker, enrollment);
                    lastInteraction = SystemClock.elapsedRealtime();
                    nativeWorkspace.open(offline);
                } else nativeWorkspace.setOffline(offline);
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

    private void lock() {
        generation++;
        authenticatedAction = null;
        pendingMedia = null;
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
        if (nativeWorkspace != null) {
            nativeWorkspace.close();
            nativeWorkspace = null;
        }
        updateScreenCapture();
    }

    // Android 12 dispatches back through Activity; Android 13+ uses the registered callback.
    @android.annotation.SuppressLint("GestureBackNavigation")
    @Override public void onBackPressed() {
        goBack();
    }

    private void goBack() {
        if (nativeWorkspace == null || !nativeWorkspace.back()) finish();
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
        var surface = new android.graphics.drawable.GradientDrawable();
        surface.setCornerRadius(dp(22));
        surface.setColor(Color.WHITE);
        panel.setBackground(surface);
        var landscape = new android.widget.ImageView(this);
        landscape.setImageResource(R.drawable.dawn_day);
        landscape.setScaleType(android.widget.ImageView.ScaleType.CENTER_CROP);
        landscape.setOutlineProvider(new android.view.ViewOutlineProvider() {
            @Override public void getOutline(View view, android.graphics.Outline outline) {
                outline.setRoundRect(0, 0, view.getWidth(), view.getHeight(), dp(16));
            }
        });
        landscape.setClipToOutline(true);
        var cover = new LinearLayout.LayoutParams(-1, dp(96));
        cover.bottomMargin = dp(18);
        panel.addView(landscape, cover);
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
        addButton(panel, getString(R.string.privacy_title), this::showPrivacy);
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
        boolean privacy = text.equals(getString(R.string.privacy_title));
        var surface = new android.graphics.drawable.GradientDrawable();
        surface.setCornerRadius(dp(15));
        surface.setColor(privacy ? 0xffe1f1ea : 0xff106955);
        button.setTextColor(privacy ? 0xff095947 : Color.WHITE);
        button.setBackground(surface);
        button.setMinHeight(dp(48));
        var layout = new LinearLayout.LayoutParams(-1, -2);
        layout.topMargin = dp(8);
        panel.addView(button, layout);
    }

    void showPrivacy() {
        String url = getString(R.string.privacy_url);
        String policy;
        try (var reader = new java.io.BufferedReader(new java.io.InputStreamReader(
                getAssets().open("privacy.txt"), java.nio.charset.StandardCharsets.UTF_8))) {
            policy = reader.lines().collect(java.util.stream.Collectors.joining("\n"));
        } catch (java.io.IOException | java.io.UncheckedIOException unavailable) {
            policy = "Текст политики доступен по ссылке ниже.";
        }
        new android.app.AlertDialog.Builder(this)
                .setTitle(R.string.privacy_title)
                .setMessage(policy + "\n\n" + url)
                .setPositiveButton("Закрыть", null)
                .setNeutralButton("Открыть на сайте", (dialog, which) -> {
                    try {
                        startActivity(new android.content.Intent(android.content.Intent.ACTION_VIEW,
                                android.net.Uri.parse(url)));
                    } catch (android.content.ActivityNotFoundException | SecurityException blocked) {
                        message("Браузер недоступен в рабочем профиле.");
                    }
                }).show();
    }

    private void message(String text) {
        Toast.makeText(this, text, Toast.LENGTH_SHORT).show();
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }
}
