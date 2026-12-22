package ru.tayga.workspace;

import android.content.res.ColorStateList;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.RippleDrawable;
import android.net.Uri;
import android.os.Handler;
import android.os.Looper;
import android.text.Html;
import android.text.InputType;
import android.view.Gravity;
import android.view.View;
import android.view.inputmethod.EditorInfo;
import android.widget.Button;
import android.widget.Toast;
import android.widget.EditText;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import java.time.Instant;
import java.time.ZoneId;
import java.time.format.DateTimeParseException;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.EnumMap;
import java.util.List;
import java.util.LinkedHashSet;
import java.util.Set;
import java.util.concurrent.ExecutorService;
import java.util.function.Consumer;
import org.json.JSONArray;
import org.json.JSONObject;

final class NativeWorkspace {
    private static final int PAPER = 0xfff1f7f3;
    private static final int INK = 0xff172e2a;
    private static final int MUTED = 0xff536963;
    private static final int GREEN = 0xff106955;
    private static final int SELECTED = 0xffe1f1ea;
    private static final int LINE = 0xffe0eae6;
    private static final String API = "/api/v1/";
    private final WorkspaceActivity activity;
    private final FrameLayout root;
    private final ExecutorService worker;
    private final WorkspaceClient client;
    private final WorkspaceCalendar calendarView;
    private final EnrollmentVault calendarSettings;
    private final EnrollmentVault drafts;
    private final ArrayDeque<Runnable> backStack = new ArrayDeque<>();
    private final Handler badgeHandler = new Handler(Looper.getMainLooper());
    private final Runnable badgeRefresh = this::refreshBadges;
    private final EnumMap<Badge, Integer> badgeCounts = new EnumMap<>(Badge.class);
    private final List<BadgeView> badgeViews = new ArrayList<>();
    private LinearLayout body;
    private LinearLayout calendarBar;
    private ScrollView bodyScroll;
    private TextView status;
    private android.media.MediaPlayer voicePlayer;
    private MediaPage mediaPage;
    private PhonePanel phonePanel;
    private String dialNumber = "";
    private JSONObject profile;
    private Runnable current;
    private Tab activeTab = Tab.TODAY;
    private WorkspaceDrawer drawer;
    private String mailboxId = "";
    private Set<String> visibleCalendars;
    private boolean calendarVisibilityDirty;
    private String bookId = "";
    private ChatFilter chatFilter = ChatFilter.ALL;
    private int revision;
    private boolean closed;
    private boolean offline;
    private TextView offlineLabel;
    private boolean badgeLoading;

    NativeWorkspace(WorkspaceActivity activity, FrameLayout root, ExecutorService worker,
            EnrollmentVault.Enrollment enrollment) {
        this.activity = activity;
        this.root = root;
        this.worker = worker;
        client = new WorkspaceClient(activity, enrollment);
        calendarView = new WorkspaceCalendar(activity);
        calendarSettings = new EnrollmentVault(activity, "calendar-settings", false);
        drafts = new EnrollmentVault(activity, "mail-draft", false, 131072);
    }

    void open(boolean offline) {
        this.offline = offline;
        client.setOffline(offline);
        screen("Тайга", false);
        action("Повторить подключение", false, () -> open(this.offline));
        run(client::resume, account -> {
            if (account == null) signIn();
            else signedIn(account);
        });
    }

    void setOffline(boolean value) {
        if (offline == value) return;
        offline = value;
        client.setOffline(value);
        showConnection();
        if (!value) {
            if (profile == null) open(false);
            else syncPending(false);
        }
    }

    private void showConnection() {
        if (offlineLabel != null) offlineLabel.setVisibility(offline ? View.VISIBLE : View.GONE);
    }

    private void syncPending(boolean interactive) {
        if (offline) return;
        worker.execute(() -> {
            try {
                client.syncChanges();
                if (interactive) activity.runOnUiThread(() -> { if (!closed) synchronization(); });
            } catch (Exception error) {
                if (interactive) activity.runOnUiThread(() -> { if (!closed) notice("Не удалось закончить синхронизацию."); });
            }
        });
    }

    void close() {
        stopVoice();
        disconnectMedia();
        closed = true;
        badgeHandler.removeCallbacks(badgeRefresh);
        closeDrawer();
        backStack.clear();
        root.removeAllViews();
    }

    boolean back() {
        if (drawer != null) {
            dismissDrawer();
            return true;
        }
        if (backStack.isEmpty()) return false;
        current = backStack.pop();
        current.run();
        return true;
    }

    boolean authenticated() {
        return profile != null;
    }

    private void signedIn(JSONObject account) {
        profile = account;
        activity.updateScreenCapture();
        selectTab(Tab.TODAY);
        queueBadgeRefresh(0);
        syncPending(false);
    }

    private void signIn() {
        backStack.clear();
        current = null;
        profile = null;
        badgeHandler.removeCallbacks(badgeRefresh);
        badgeCounts.clear();
        mailboxId = "";
        visibleCalendars = null;
        bookId = "";
        chatFilter = ChatFilter.ALL;
        dialNumber = "";
        activity.updateScreenCapture();
        screen("Войти в Тайгу", false);
        EditText email = field("Корпоративная почта", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_EMAIL_ADDRESS);
        EditText password = field("Пароль", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        action(activity.getString(R.string.privacy_title), false, activity::showPrivacy);
        action("Войти", true, () -> {
            String address = email.getText().toString().trim();
            String secret = password.getText().toString();
            if (address.isEmpty() || secret.isEmpty()) {
                notice("Введите почту и пароль.");
                return;
            }
            password.setText("");
            run(() -> client.login(address, secret), result -> {
                if (result.optBoolean("mfa_required")) mfa(result.optString("challenge"));
                else signedIn(result);
            }, "Проверьте почту и пароль.");
        });
    }

    private void mfa(String challenge) {
        screen("Подтверждение входа", false);
        EditText code = field("Код приложения или резервный код", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        action("Подтвердить", true, () -> {
            String value = code.getText().toString().trim();
            if (value.isEmpty()) return;
            code.setText("");
            run(() -> client.verify(challenge, value), this::signedIn, "Проверьте код подтверждения.");
        });
        action("Вернуться ко входу", false, this::signIn);
    }

    private void selectTab(Tab tab) {
        backStack.clear();
        activeTab = tab;
        current = switch (tab) {
            case TODAY -> this::today;
            case MAIL -> this::mail;
            case CALENDAR -> this::calendar;
            case CHAT -> this::chat;
            case APPS -> this::applications;
        };
        current.run();
        if (tab == Tab.APPS) queueBadgeRefresh(0);
    }

    private void queueBadgeRefresh(long delay) {
        badgeHandler.removeCallbacks(badgeRefresh);
        if (!closed && profile != null) badgeHandler.postDelayed(badgeRefresh, delay);
    }

    private void refreshBadges() {
        JSONObject account = profile;
        if (closed || account == null || badgeLoading) return;
        badgeLoading = true;
        worker.execute(() -> {
            var result = new EnumMap<Badge, Integer>(Badge.class);
            loadBadge(result, Badge.MAIL, () -> client.get(API + "mail/mailboxes"), data ->
                    objects(data, "mailboxes").stream()
                            .filter(box -> !Set.of("trash", "junk", "drafts").contains(
                                    box.optString("role").toLowerCase(java.util.Locale.ROOT)))
                            .mapToInt(box -> Math.max(0, box.optInt("unread"))).sum());
            loadBadge(result, Badge.CALENDAR, () -> client.get(API + "calendar/invites"), data ->
                    (int) objects(data, "invites").stream().filter(invite ->
                            !invite.optBoolean("cancelled") && invite.optBoolean("can_reply", true)
                                    && Set.of("NEEDS-ACTION", "TENTATIVE").contains(
                                    invite.optString("partstat", "NEEDS-ACTION").toUpperCase(java.util.Locale.ROOT)))
                            .count() + objects(data, "proposals").size());
            loadBadge(result, Badge.TASKS, () -> client.get(API + "tasks/notifications?limit=1"),
                    data -> data.optInt("unread"));
            activity.runOnUiThread(() -> {
                badgeLoading = false;
                if (profile == account) {
                    badgeCounts.putAll(result);
                    for (BadgeView view : badgeViews) updateBadge(view);
                }
                queueBadgeRefresh(profile == account ? 30_000 : 0);
            });
        });
    }

    private void loadBadge(EnumMap<Badge, Integer> result, Badge badge, DataRequest request,
            java.util.function.ToIntFunction<JSONObject> parse) {
        try {
            result.put(badge, Math.max(0, parse.applyAsInt(request.get())));
        } catch (Exception ignored) {
            // A temporary failure in one section leaves its last known count visible.
        }
    }

    private View withBadge(Button control, String caption, Badge kind) {
        var cell = new FrameLayout(activity);
        cell.addView(control, new FrameLayout.LayoutParams(-1, -1));
        var count = text("", 11, Color.WHITE);
        count.setGravity(Gravity.CENTER);
        count.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        count.setMinimumWidth(dp(20));
        count.setMinHeight(dp(20));
        count.setPadding(dp(5), 0, dp(5), 0);
        count.setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO);
        var shape = new GradientDrawable();
        shape.setColor(0xffad2935);
        shape.setCornerRadius(dp(12));
        count.setBackground(shape);
        var params = new FrameLayout.LayoutParams(-2, -2, Gravity.TOP | Gravity.END);
        params.setMarginEnd(dp(6));
        params.topMargin = dp(3);
        cell.addView(count, params);
        var view = new BadgeView(control, count, caption, kind);
        badgeViews.add(view);
        updateBadge(view);
        return cell;
    }

    private void updateBadge(BadgeView view) {
        int count = badgeCounts.getOrDefault(view.kind(), 0);
        view.counter().setVisibility(count > 0 ? View.VISIBLE : View.GONE);
        view.counter().setText(count > 99 ? "99+" : String.valueOf(count));
        view.control().setContentDescription(count > 0 ? view.caption() + ". "
                + view.kind().description + " — " + count : view.caption());
    }

    private void today() {
        var header = screen("Сегодня", false, true, null);
        header.addView(toolbarButton("Обновить обзор", "refresh", () -> selectTab(Tab.TODAY)), toolbarButtonLayout());
        var now = java.time.ZonedDateTime.now();
        var hero = new FrameLayout(activity);
        var sky = new android.widget.ImageView(activity);
        // Do not let the landscape bitmap dictate the height of the greeting.
        sky.setImageResource(R.drawable.dawn_day);
        sky.setScaleType(android.widget.ImageView.ScaleType.CENTER_CROP);
        hero.addView(sky, new FrameLayout.LayoutParams(-1, dp(150)));
        hero.setBackground(clickableSurface(Color.WHITE, 22));
        hero.setClipToOutline(true);
        var welcome = new LinearLayout(activity);
        welcome.setOrientation(LinearLayout.VERTICAL);
        welcome.setMinimumHeight(dp(150));
        welcome.setPadding(dp(18), dp(17), dp(16), dp(66));
        welcome.setBackground(new GradientDrawable(GradientDrawable.Orientation.TOP_BOTTOM,
                new int[]{0xcaffffff, 0x00ffffff}));
        var date = java.time.format.DateTimeFormatter.ofPattern("EEEE, d MMMM", java.util.Locale.forLanguageTag("ru"));
        String day = now.format(date);
        welcome.addView(text(Character.toUpperCase(day.charAt(0)) + day.substring(1), 14, INK));
        int hour = now.getHour();
        String hello = hour < 5 ? "Доброй ночи" : hour < 12 ? "Доброе утро" : hour < 18 ? "Добрый день" : "Добрый вечер";
        String name = profile.optString("display_name").trim().split("\\s+")[0];
        var greeting = text(hello + (name.isEmpty() ? "" : ", " + name) + "!", 24, INK);
        greeting.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        welcome.addView(greeting);
        hero.addView(welcome, new FrameLayout.LayoutParams(-1, -2));
        body.addView(hero, new LinearLayout.LayoutParams(-1, -2));

        var agenda = overviewCard("Встречи", null, "Календарь ↗", () -> {
            calendarView.today();
            selectTab(Tab.CALENDAR);
        });
        var inbox = overviewCard("Входящие ↗", () -> { mailboxId = ""; selectTab(Tab.MAIL); }, "Написать", () -> navigate(this::compose));
        var tasks = overviewCard("Задачи ↗", () -> navigate(this::tasks), "Создать", () -> navigate(this::newTask));
        loadOverview(agenda, () -> calendarDirectory(true), data -> {
            var calendars = objects(data, "calendars");
            initializeCalendarVisibility(data, calendars);
            var enabled = new ArrayList<JSONObject>();
            for (var c : calendars) if (visibleCalendars.contains(c.optString("id"))) enabled.add(c);
            var dateToday = now.toLocalDate();
            loadOverview(agenda, () -> calendarEvents(enabled, CalendarPeriod.Mode.DAY.range(dateToday), now.getZone()), result -> {
                var clock = java.time.format.DateTimeFormatter.ofPattern("HH:mm");
                for (var event : parseEvents(result)) {
                    if (!event.time().on(dateToday, now.getZone())) continue;
                    String time = event.time().allDay() ? "Весь день" : event.time().start().atZone(now.getZone()).format(clock);
                    overviewRow(agenda, event.title(), time + " · " + event.calendar(), () -> openCalendarEvent(event));
                    if (agenda.getChildCount() == 5) break;
                }
                if (result.optBoolean("incomplete")) overviewRow(agenda, "Часть встреч недоступна", "", this::today);
                overviewEmpty(agenda, "Сегодня встреч нет");
            });
        });
        overviewMail(inbox);
        overviewTasks(tasks);
    }

    private void overviewMail(LinearLayout inbox) {
        loadOverview(inbox, () -> {
            for (var box : objects(client.get(API + "mail/mailboxes"), "mailboxes")) {
                if (!box.optBoolean("shared") && "inbox".equalsIgnoreCase(box.optString("role"))) {
                    return client.get(API + "mail/mailboxes/" + id(box) + "/messages?limit=30&offset=0");
                }
            }
            return new JSONObject();
        }, data -> {
            for (var message : objects(data, "messages")) {
                overviewRow(inbox, value(message, "from", "Отправитель"), value(message, "subject", "Без темы"),
                        () -> navigate(() -> readMail(message)), true);
                if (inbox.getChildCount() == 4) break;
            }
            overviewEmpty(inbox, "Нет входящих писем");
        });
    }

    private void overviewTasks(LinearLayout tasks) {
        loadOverview(tasks, () -> client.get(API + "tasks"), data -> {
            for (var task : objects(data, "tasks")) {
                if (task.optBoolean("completed")) continue;
                boolean pending = task.optBoolean("pending");
                overviewRow(tasks, task.optString("title"), pending ? "Ожидает синхронизации" :
                        "В работе · " + task.optInt("percent_complete") + "%",
                        pending ? null : () -> navigate(() -> taskDetail(task)));
                if (tasks.getChildCount() == 5) break;
            }
            overviewEmpty(tasks, "Нет открытых задач");
        });
    }

    private LinearLayout overviewCard(String title, Runnable open, String action, Runnable click) {
        var card = new LinearLayout(activity);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setBackground(clickableSurface(Color.WHITE, 20));
        card.setPadding(dp(15), dp(5), dp(12), dp(8));
        var params = new LinearLayout.LayoutParams(-1, -2);
        params.topMargin = dp(13);
        body.addView(card, params);
        var row = new LinearLayout(activity);
        row.setGravity(Gravity.CENTER_VERTICAL);
        var heading = text(title, 19, INK);
        heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        heading.setAccessibilityHeading(true);
        if (open != null) {
            heading.setMinHeight(dp(48));
            heading.setGravity(Gravity.CENTER_VERTICAL);
            heading.setOnClickListener(v -> open.run());
        }
        row.addView(heading, new LinearLayout.LayoutParams(0, -2, 1));
        var link = text(action, 14, GREEN);
        link.setGravity(Gravity.CENTER);
        link.setMinHeight(dp(48));
        link.setOnClickListener(v -> click.run());
        row.addView(link);
        card.addView(row);
        return card;
    }

    private void overviewEmpty(LinearLayout card, String label) {
        if (card.getChildCount() == 1) overviewRow(card, label, "", null);
    }

    private void overviewRow(LinearLayout card, String title, String subtitle, Runnable click) {
        overviewRow(card, title, subtitle, click, false);
    }

    private void overviewRow(LinearLayout card, String title, String subtitle, Runnable click, boolean avatar) {
        var row = new LinearLayout(activity);
        row.setOrientation(LinearLayout.VERTICAL);
        row.setMinimumHeight(dp(46));
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(0, dp(7), dp(4), dp(7));
        var name = text(title, 15, click == null ? MUTED : INK);
        name.setSingleLine();
        name.setEllipsize(android.text.TextUtils.TruncateAt.END);
        row.addView(name);
        if (!subtitle.isEmpty()) {
            var detail = text(subtitle, 13, MUTED);
            detail.setMaxLines(2);
            detail.setEllipsize(android.text.TextUtils.TruncateAt.END);
            row.addView(detail);
        }
        if (click != null) {
            row.setBackground(clickableSurface(Color.WHITE, 10));
            row.setOnClickListener(v -> click.run());
        }
        if (!avatar) {
            card.addView(row);
            return;
        }
        var line = new LinearLayout(activity);
        line.setGravity(Gravity.CENTER_VERTICAL);
        int[] colors = { SELECTED, 0xffe8e2fa, 0xffffe5bd };
        String sender = title.trim();
        var face = text(sender.isEmpty() ? "•" : sender.substring(0, sender.offsetByCodePoints(0, 1))
                .toUpperCase(java.util.Locale.ROOT), 15, INK);
        face.setGravity(Gravity.CENTER);
        face.setBackground(clickableSurface(colors[(card.getChildCount() - 1) % colors.length], 20));
        var icon = new LinearLayout.LayoutParams(dp(38), dp(38));
        icon.setMarginEnd(dp(10));
        line.addView(face, icon);
        line.addView(row, new LinearLayout.LayoutParams(0, -2, 1));
        face.setOnClickListener(v -> row.performClick());
        card.addView(line);
    }

    private void loadOverview(LinearLayout card, DataRequest request, Consumer<JSONObject> render) {
        int view = revision;
        var progress = text("Загрузка…", 14, MUTED);
        card.addView(progress);
        worker.execute(() -> {
            JSONObject data;
            try {
                data = request.get();
            } catch (Exception error) {
                activity.runOnUiThread(() -> {
                    if (closed || view != revision) return;
                    if (error instanceof WorkspaceServer.Rejected rejected && rejected.status == 401) {
                        signIn();
                        return;
                    }
                    progress.setMinHeight(dp(48));
                    progress.setGravity(Gravity.CENTER_VERTICAL);
                    progress.setText(offline ? "Нет сохранённых данных" : "Повторить загрузку");
                    if (!offline) progress.setOnClickListener(v -> {
                        card.removeView(progress);
                        loadOverview(card, request, render);
                    });
                });
                return;
            }
            activity.runOnUiThread(() -> {
                if (closed || view != revision) return;
                card.removeView(progress);
                render.accept(data);
            });
        });
    }

    private void applications() {
        screen("Меню", false);
        var search = new EditText(activity);
        search.setHint("Поиск в меню");
        search.setSingleLine();
        search.setSaveEnabled(false);
        search.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        search.setImeOptions(EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING | EditorInfo.IME_ACTION_DONE);
        search.setTextSize(16);
        search.setPadding(dp(16), 0, dp(16), 0);
        search.setBackground(clickableSurface(Color.WHITE, 17));
        body.addView(search, new LinearLayout.LayoutParams(-1, dp(50)));
        int first = body.getChildCount();
        int badges = badgeViews.size();
        search.addTextChangedListener(new android.text.TextWatcher() {
            public void beforeTextChanged(CharSequence s, int start, int count, int after) {}
            public void afterTextChanged(android.text.Editable s) {}
            public void onTextChanged(CharSequence s, int start, int before, int count) {
                if (search.getParent() != body) return;
                body.removeViews(first, body.getChildCount() - first);
                badgeViews.subList(badges, badgeViews.size()).clear();
                menuGroups(s.toString().trim().toLowerCase(java.util.Locale.ROOT), first);
            }
        });
        menuGroups("", first);
    }

    private void menuGroups(String query, int first) {
        appGroup(query, "Совместная работа", java.util.List.of(
                new Module("Контакты", "contacts", this::contacts),
                new Module("Задачи", "tasks", this::tasks),
                new Module("Заметки", "notes", this::notes),
                new Module("Файлы", "files", () -> files("")),
                new Module("Поездки", "travel", this::travel)));
        var communications = new java.util.ArrayList<Module>();
        if (profile.optBoolean("can_create_tayga_meeting")) {
            communications.add(new Module("Видеовызов", "video", () -> newMeeting(true)));
            communications.add(new Module("Встречи", "calendar", this::meetings));
        }
        var features = profile.optJSONObject("features");
        if (features != null && features.optBoolean("sip")) {
            communications.add(new Module("Телефон", "phone", this::phone));
        }
        if (!communications.isEmpty()) appGroup(query, "Связь", communications);
        appGroup(query, "Аккаунт", java.util.List.of(new Module("Профиль", "profile", this::account),
                new Module("Синхронизация", "send", this::synchronization),
                new Module("Блокировка", "lock", activity::lockFromWorkspace)));
        if (body.getChildCount() == first) paragraph("Ничего не найдено");
    }

    private void appGroup(String query, String title, List<Module> modules) {
        var apps = new ArrayList<Module>();
        for (var module : modules) {
            if (module.name().toLowerCase(java.util.Locale.ROOT).contains(query)) apps.add(module);
        }
        if (apps.isEmpty()) return;
        var heading = text(title, 15, MUTED);
        heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        heading.setAccessibilityHeading(true);
        heading.setPadding(dp(6), dp(12), dp(6), dp(6));
        body.addView(heading);
        int columns = activity.getResources().getConfiguration().screenWidthDp < 365 ||
                activity.getResources().getConfiguration().fontScale > 1.15f ? 2 : 3;
        int rowHeight = dp(Math.max(94, Math.round(78 + 16 * activity.getResources().getConfiguration().fontScale)));
        for (int first = 0; first < apps.size(); first += columns) {
            var row = new LinearLayout(activity);
            body.addView(row, new LinearLayout.LayoutParams(-1, rowHeight));
            for (int column = 0; column < columns; column++) {
                int index = first + column;
                var spacing = new LinearLayout.LayoutParams(0, -1, 1);
                spacing.setMargins(dp(4), dp(4), dp(4), dp(4));
                if (index >= apps.size()) {
                    row.addView(new View(activity), spacing);
                    continue;
                }
                Module app = apps.get(index);
                var tile = new Button(activity);
                tile.setAllCaps(false);
                tile.setGravity(Gravity.CENTER);
                tile.setPadding(dp(6), dp(12), dp(6), dp(10));
                tile.setMinimumHeight(dp(86));
                tile.setText(app.name());
                if ("send".equals(app.icon())) {
                    tile.setMaxLines(1);
                    tile.setPadding(dp(2), dp(12), dp(2), dp(10));
                }
                tile.setTextSize(14);
                tile.setAutoSizeTextTypeUniformWithConfiguration(10, 14, 1, android.util.TypedValue.COMPLEX_UNIT_SP);
                if (!"send".equals(app.icon())) tile.setMaxLines(2);
                tile.setTextColor(INK);
                tile.setStateListAnimator(null);
                tile.setBackground(clickableSurface(Color.WHITE, 18));
                tile.setCompoundDrawablesWithIntrinsicBounds(null, new WorkspaceIcon(app.icon(), GREEN, dp(24)), null, null);
                tile.setCompoundDrawablePadding(dp(8));
                tile.setOnClickListener(v -> navigate(app.open()));
                row.addView("tasks".equals(app.icon()) ? withBadge(tile, app.name(), Badge.TASKS) : tile, spacing);
            }
        }
    }

    private void mail() {
        sectionScreen("Почта", Section.MAIL);
        action("Написать письмо", true, () -> navigate(this::compose));
        load(API + "mail/mailboxes", data -> {
            List<JSONObject> boxes = objects(data, "mailboxes");
            JSONObject inbox = null;
            for (JSONObject box : boxes) {
                if (!box.optBoolean("shared") && "inbox".equalsIgnoreCase(box.optString("role"))) {
                    inbox = box;
                    break;
                }
            }
            JSONObject box = selected(boxes, mailboxId, inbox == null ? "" : inbox.optString("id"));
            if (box == null) {
                paragraph("Почтовых папок пока нет.");
                return;
            }
            mailboxId = box.optString("id");
            paragraph(mailboxLabel(box));
            load(API + "mail/mailboxes/" + id(box) + "/messages?limit=30&offset=0", messages -> {
                each(messages, "messages", this::messageRow);
                if (messages.optInt("total") > 30) {
                    action("Следующие письма", false, () -> navigate(() -> messages(box, 30)));
                }
            });
        });
    }

    private void mailMenu(WorkspaceDrawer menu, JSONObject data) {
        List<JSONObject> boxes = objects(data, "mailboxes");
        List<String> roles = List.of("inbox", "drafts", "sent", "archive", "junk", "trash");
        boxes.sort(Comparator.comparingInt(box -> {
            int order = roles.indexOf(box.optString("role"));
            return order < 0 ? roles.size() : order;
        }));
        menu.heading("Мои папки");
        if (boxes.stream().allMatch(box -> box.optBoolean("shared"))) menu.message("Личных папок пока нет.");
        for (JSONObject box : boxes) {
            if (!box.optBoolean("shared")) mailboxOption(menu, box);
        }
        if (boxes.stream().anyMatch(box -> box.optBoolean("shared"))) {
            menu.heading("Общие ящики");
            for (JSONObject box : boxes) {
                if (box.optBoolean("shared")) mailboxOption(menu, box);
            }
        }
        menu.heading("Настройки");
        menu.entry("mail", "Почтовые фильтры", "", "", false, () -> choose(() -> navigate(this::filters)));
    }

    private void mailboxOption(WorkspaceDrawer menu, JSONObject box) {
        String role = box.optString("role");
        String detail = box.optBoolean("shared") ? box.optString("owner_email") : "";
        int unread = box.optInt("unread");
        menu.entry(switch (role) {
            case "inbox" -> "inbox";
            case "sent" -> "send";
            case "drafts" -> "notes";
            case "trash" -> "trash";
            default -> "files";
        }, mailboxLabel(box), detail, unread > 0 ? String.valueOf(unread) : "",
                box.optString("id").equals(mailboxId), () -> choose(() -> {
                    mailboxId = box.optString("id");
                    mail();
                }));
    }

    private static String mailboxLabel(JSONObject box) {
        return switch (box.optString("role")) {
            case "inbox" -> "Входящие";
            case "sent" -> "Отправленные";
            case "drafts" -> "Черновики";
            case "trash" -> "Корзина";
            case "junk" -> "Спам";
            case "archive" -> "Архив";
            default -> box.optString("name");
        };
    }

    private void messageRow(JSONObject message) {
        item(value(message, "subject", "Без темы"), value(message, "from", ""),
                () -> navigate(() -> readMail(message)));
    }

    private void messages(JSONObject box, int offset) {
        screen(mailboxLabel(box), true);
        if (offset > 0) action("Предыдущие письма", false, () -> navigate(() -> messages(box, offset - 30)));
        load(API + "mail/mailboxes/" + id(box) + "/messages?limit=30&offset=" + offset, data -> {
            each(data, "messages", this::messageRow);
            if (data.optInt("total") > offset + 30) {
                action("Следующие письма", false, () -> navigate(() -> messages(box, offset + 30)));
            }
        });
    }

    private void readMail(JSONObject message) {
        screen(value(message, "subject", "Без темы"), true);
        String path = API + "mail/messages/" + id(message);
        run(() -> {
            JSONObject data = client.get(path);
            if (offline && data.optBoolean("can_manage", false) && !data.optString("flags").toUpperCase(java.util.Locale.ROOT).contains("\\SEEN")) {
                client.request("PATCH", path, new JSONObject().put("seen", true));
                data.put("flags", data.optString("flags") + " \\Seen");
            }
            return data;
        }, data -> {
            queueBadgeRefresh(0);
            paragraph(value(data, "from", ""));
            paragraph(value(data, "text", plain(data.optString("html"))));
            action("Переместить письмо", false, () -> navigate(() -> moveMail(message)));
            for (JSONObject attachment : objects(data, "attachments")) {
                String name = value(attachment, "filename", "Вложение");
                String attachmentPath = path + "/attachments/" + id(attachment);
                item(name, android.text.format.Formatter.formatFileSize(activity, attachment.optLong("size")),
                        () -> navigate(() -> preview(name, attachmentPath)));
            }
        });
    }

    private void moveMail(JSONObject message) {
        screen("Переместить письмо", true, false);
        list(API + "mail/mailboxes", "mailboxes", box -> {
            if (box.optBoolean("shared")) return;
            item(mailboxLabel(box), "", () -> {
                String target = box.optString("id");
                run(() -> client.request("POST", API + "mail/messages/" + id(message) + "/move",
                        new JSONObject().put("mailbox_id", target)), moved -> {
                    selectTab(Tab.MAIL);
                    if (moved.optBoolean("queued")) Toast.makeText(activity, "Перенос добавлен в очередь.", Toast.LENGTH_SHORT).show();
                });
            });
        });
    }

    private void compose() {
        screen("Новое письмо", true, false);
        EditText to = field("Получатели через запятую", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_EMAIL_ADDRESS);
        EditText subject = field("Тема", InputType.TYPE_CLASS_TEXT);
        EditText message = field("Текст письма", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        String owner = profile.optString("id");
        action("Открыть черновик с устройства", false, () -> run(drafts::readRecord, saved -> {
            if (saved == null || !owner.equals(saved.optString("owner"))) {
                notice("На устройстве нет сохранённого черновика.");
                return;
            }
            to.setText(saved.optString("to"));
            subject.setText(saved.optString("subject"));
            message.setText(saved.optString("text"));
        }));
        action("Сохранить на устройстве", false, () -> {
            String recipient = content(to), subjectText = content(subject), body = content(message);
            run(() -> {
                drafts.writeRecord(new JSONObject().put("owner", owner).put("to", recipient)
                        .put("subject", subjectText).put("text", body));
                return true;
            }, saved -> notice("Черновик сохранён на устройстве."));
        });
        action("Отправить", true, () -> {
            JSONArray recipients = new JSONArray();
            for (String address : to.getText().toString().split("[,;]")) {
                if (!address.trim().isEmpty()) recipients.put(address.trim());
            }
            if (recipients.length() == 0) {
                notice("Укажите получателя.");
                return;
            }
            String subjectText = subject.getText().toString(), messageText = message.getText().toString();
            run(() -> client.request("POST", API + "mail/send",
                    new JSONObject().put("to", recipients).put("subject", subjectText).put("text", messageText)),
                    result -> {
                        back();
                        Toast.makeText(activity, result.optBoolean("queued") ? "Письмо в очереди отправки." : "Письмо отправлено.", Toast.LENGTH_SHORT).show();
                    });
        });
    }

    private void calendar() {
        sectionScreen("Календарь", Section.CALENDAR);
        calendarView.controls(calendarBar, this::calendar);
        boolean loadPreferences = visibleCalendars == null;
        run(() -> calendarDirectory(loadPreferences), data -> {
            List<JSONObject> calendars = objects(data, "calendars");
            initializeCalendarVisibility(data, calendars);
            var enabled = new ArrayList<JSONObject>();
            for (JSONObject calendar : calendars) {
                if (visibleCalendars.contains(calendar.optString("id"))) enabled.add(calendar);
            }
            if (enabled.isEmpty()) {
                paragraph(calendars.isEmpty() ? "Календарей пока нет." : "Все календари скрыты.");
                if (!calendars.isEmpty()) action("Выбрать календари", false, () -> openDrawer(Section.CALENDAR));
            }
            action("Новое событие", true, () -> navigate(() -> pickEventCalendar(calendars)));
            showCalendarEvents(enabled);
        });
    }

    private JSONObject calendarDirectory(boolean loadPreferences) throws Exception {
        JSONObject data = client.get(API + "calendar/calendars");
        if (loadPreferences) {
            try {
                JSONObject saved = calendarSettings.readRecord();
                if (saved != null && saved.optJSONArray("visible") != null) {
                    data.put("visible", saved.getJSONArray("visible"));
                }
            } catch (Exception ignored) {
                // Use the server's default when the local preference is unavailable.
            }
        }
        return data;
    }

    private void initializeCalendarVisibility(JSONObject data, List<JSONObject> calendars) {
        if (visibleCalendars != null) return;
        visibleCalendars = new LinkedHashSet<>();
        JSONArray saved = data.optJSONArray("visible");
        if (saved != null) {
            for (int i = 0; i < saved.length(); i++) {
                String id = saved.optString(i);
                if (!id.isEmpty()) visibleCalendars.add(id);
            }
            return;
        }
        JSONObject defaultCalendar = selected(calendars, "", data.optString("default_calendar_id"));
        if (defaultCalendar != null) visibleCalendars.add(defaultCalendar.optString("id"));
    }

    private void calendarMenu(WorkspaceDrawer menu, JSONObject data) {
        List<JSONObject> calendars = objects(data, "calendars");
        initializeCalendarVisibility(data, calendars);
        menu.heading("Мои календари");
        if (calendars.stream().allMatch(cal -> cal.optBoolean("shared"))) menu.message("Личных календарей пока нет.");
        for (JSONObject cal : calendars) {
            if (!cal.optBoolean("shared")) calendarOption(menu, cal);
        }
        if (calendars.stream().anyMatch(cal -> cal.optBoolean("shared"))) {
            menu.heading("Общие календари");
            for (JSONObject cal : calendars) {
                if (cal.optBoolean("shared")) calendarOption(menu, cal);
            }
        }
        menu.heading("Встречи");
        menu.entry("calendar", "Новое событие", "", "", false,
                () -> choose(() -> navigate(() -> pickEventCalendar(calendars))));
    }

    private void calendarOption(WorkspaceDrawer menu, JSONObject cal) {
        String id = cal.optString("id");
        int color = WorkspaceCalendar.color(cal.optString("color"), id);
        menu.toggle(calendarName(cal), cal.optBoolean("is_default") ? "По умолчанию" : "", color,
                visibleCalendars.contains(id), enabled -> {
                    if (enabled) visibleCalendars.add(id);
                    else visibleCalendars.remove(id);
                    calendarVisibilityDirty = true;
                    List<String> snapshot = List.copyOf(visibleCalendars);
                    worker.execute(() -> {
                        try {
                            calendarSettings.writeRecord(new JSONObject().put("visible", new JSONArray(snapshot)));
                        } catch (Exception e) {
                            activity.runOnUiThread(() -> {
                                if (drawer == menu) menu.message("Не удалось сохранить видимость календарей.");
                            });
                        }
                    });
                });
    }

    private static String calendarName(JSONObject cal) {
        return value(cal, "display_name", value(cal, "name", "Календарь"));
    }

    private void showCalendarEvents(List<JSONObject> calendars) {
        var range = calendarView.range();
        var zone = ZoneId.systemDefault();
        run(() -> calendarEvents(calendars, range, zone), data -> {
            var events = parseEvents(data);
            if (data.optBoolean("incomplete")) notice("Часть событий не удалось загрузить.");
            calendarView.content(body, calendarBar, bodyScroll, events, this::calendar, this::openCalendarEvent,
                    allDay -> navigate(() -> {
                        screen("События на весь день", true);
                        for (var event : allDay) item(event.title(), event.calendar(), () -> openCalendarEvent(event));
                    }));
        });
    }

    private JSONObject calendarEvents(List<JSONObject> calendars, CalendarPeriod.Range range, ZoneId zone) throws Exception {
        String query = "?expand=true&from=" + Uri.encode(range.requestStart(zone).toString())
                + "&to=" + Uri.encode(range.requestEnd(zone).toString());
        var events = new JSONArray();
        boolean incomplete = false;
        for (JSONObject calendar : calendars) {
            JSONObject response;
            try {
                response = client.get(API + "calendar/calendars/" + id(calendar) + "/events" + query);
            } catch (WorkspaceServer.Rejected e) {
                if (e.status == 401) throw e;
                incomplete = true;
                continue;
            } catch (java.io.IOException e) {
                incomplete = true;
                continue;
            }
            JSONArray warnings = response.optJSONArray("warnings");
            if (warnings != null && warnings.length() > 0) incomplete = true;
            String name = calendarName(calendar);
            int color = WorkspaceCalendar.color(calendar.optString("color"), calendar.optString("id"));
            for (JSONObject event : objects(response, "events")) {
                event.put("source_calendar", name).put("source_color", color);
                events.put(event);
            }
        }
        return new JSONObject().put("events", events).put("incomplete", incomplete);
    }

    private List<WorkspaceCalendar.Event> parseEvents(JSONObject data) {
        var events = new ArrayList<WorkspaceCalendar.Event>();
        for (JSONObject event : objects(data, "events")) {
            try {
                Instant start = Instant.parse(event.optString("start"));
                Instant end = Instant.parse(value(event, "end", event.optString("start")));
                events.add(new WorkspaceCalendar.Event(event,
                        new CalendarPeriod.EventTime(start, end, event.optBoolean("all_day")),
                        event.optInt("source_color", GREEN), event.optString("source_calendar")));
            } catch (DateTimeParseException ignored) {
                // A legacy event without a valid start has no position in the calendar.
            }
        }
        events.sort(Comparator.comparing(event -> event.time().start()));
        return events;
    }

    private void openCalendarEvent(WorkspaceCalendar.Event event) {
        navigate(() -> {
            screen(event.title(), true);
            if (event.time().allDay()) {
                var date = event.time().start().atZone(java.time.ZoneOffset.UTC).toLocalDate();
                var last = event.time().end().atZone(java.time.ZoneOffset.UTC).toLocalDate().minusDays(1);
                paragraph("Весь день · " + date + (last.isAfter(date) ? " – " + last : ""));
            } else {
                paragraph(date(event.data().optString("start")) + " — " + date(event.data().optString("end")));
            }
            paragraph(event.calendar());
            paragraph(event.data().optString("location"));
            paragraph(event.data().optString("description"));

        });
    }

    private void contacts() {
        sectionScreen("Контакты", Section.CONTACTS);
        load(API + "contacts/books", data -> {
            List<JSONObject> books = objects(data, "books");
            boolean hasGal = books.stream().anyMatch(book -> "gal".equals(book.optString("id")));
            if ("@directory".equals(bookId) && hasGal) {
                paragraph("Сотрудники организации");
                directory();
                return;
            }
            JSONObject book = selected(books, bookId, "");
            if (book == null) {
                paragraph("Адресных книг пока нет.");
                return;
            }
            bookId = book.optString("id");
            paragraph(bookName(book));
            cards(book);
        });
    }

    private void contactsMenu(WorkspaceDrawer menu, JSONObject data) {
        List<JSONObject> books = objects(data, "books");
        menu.heading("Адресные книги");
        if (books.stream().allMatch(book -> "gal".equals(book.optString("id")))) menu.message("Личных книг пока нет.");
        for (JSONObject book : books) {
            if (!"gal".equals(book.optString("id"))) bookOption(menu, book);
        }
        if (books.stream().anyMatch(book -> "gal".equals(book.optString("id")))) {
            menu.heading("Организация");
            for (JSONObject book : books) {
                if ("gal".equals(book.optString("id"))) bookOption(menu, book);
            }
            menu.entry("profile", "Сотрудники организации", "", "", "@directory".equals(bookId),
                    () -> choose(() -> {
                        bookId = "@directory";
                        contacts();
                    }));
        }

    }

    private void bookOption(WorkspaceDrawer menu, JSONObject book) {
        menu.entry("contacts", bookName(book), "", "", book.optString("id").equals(bookId), () -> choose(() -> {
            bookId = book.optString("id");
            contacts();
        }));
    }

    private static String bookName(JSONObject book) {
        if ("gal".equals(book.optString("id"))) return "Корпоративный справочник";
        return value(book, "display_name", value(book, "name", "Контакты"));
    }

    private void cards(JSONObject book) {
        if (!book.optBoolean("readonly")) action("Новый контакт", true,
                () -> navigate(() -> editContact(book, new JSONObject())));
        list(API + "contacts/books/" + id(book) + "/cards", "cards", contact -> item(
                value(contact, "fn", value(contact, "email", "Контакт")), contact.optString("email"),
                () -> navigate(() -> {
                    screen(value(contact, "fn", "Контакт"), true);
                    load(API + "contacts/cards/" + id(contact), data -> {
                        paragraph(value(data, "email", contact.optString("email")));
                        paragraph(value(data, "tel", contact.optString("tel")));
                        paragraph(data.optString("org"));
                        paragraph(data.optString("note"));
                        if (!book.optBoolean("readonly") && simpleContact(data.optString("vcard"))) {
                            action("Редактировать", true, () -> navigate(() -> editContact(book, data)));
                        }
                    });
                })));
    }

    private static boolean simpleContact(String vcard) {
        if (vcard.isBlank()) return false;
        var fields = new java.util.HashSet<String>();
        var supported = Set.of("BEGIN", "VERSION", "UID", "FN", "EMAIL;TYPE=INTERNET", "TEL", "ORG", "NOTE", "END");
        for (String line : vcard.split("\r?\n")) {
            int colon = line.indexOf(':');
            if (colon < 1) return false;
            String field = line.substring(0, colon);
            if (!supported.contains(field) || !fields.add(field)) return false;
        }
        return fields.containsAll(Set.of("BEGIN", "VERSION", "UID", "FN", "END"));
    }

    private void directory() {
        list(API + "directory", "users", user -> item(value(user, "name", user.optString("email")),
                user.optString("email"), null));
    }

    private void tasks() {
        screen("Задачи", true);
        action("Новая задача", true, () -> navigate(this::newTask));
        list(API + "tasks", "tasks", task -> item(task.optString("title"),
                task.optBoolean("pending") ? "Ожидает синхронизации" :
                        (task.optBoolean("completed") ? "Выполнена" : "В работе") + " · " + task.optInt("percent_complete") + "%",
                task.optBoolean("pending") ? null : () -> navigate(() -> taskDetail(task))));

    }

    private void newTask() {
        screen("Новая задача", true, false);
        EditText title = field("Название", InputType.TYPE_CLASS_TEXT);
        EditText details = field("Описание", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        action("Создать", true, () -> {
            String name = title.getText().toString().trim(), description = details.getText().toString();
            if (name.isEmpty()) {
                notice("Укажите название.");
                return;
            }
            run(() -> client.request("POST", API + "tasks",
                    new JSONObject().put("title", name).put("body", description).put("status", "NotStarted")),
                    result -> back());
        });
    }

    private void taskDetail(JSONObject task) {
        screen(task.optString("title"), true);
        paragraph(task.optString("body"));
        paragraph(date(task.optString("due")));
        if (!task.optBoolean("completed") && task.optBoolean("can_update", true)) {
            action("Отметить выполненной", true, () -> run(() -> client.request("PUT", API + "tasks/" + id(task),
                    new JSONObject(task.toString()).put("completed", true).put("status", "Completed")
                            .put("percent_complete", 100)), result -> back()));
        }

    }

    private void notes() {
        screen("Заметки", true);
        action("Новая заметка", true, () -> navigate(this::newNote));
        list(API + "notes", "notes", note -> item(value(note, "title", "Без названия"),
                note.optBoolean("pending") ? "Ожидает синхронизации" : date(note.optString("updated_at")),
                note.optBoolean("pending") ? null : () -> navigate(() -> {
                    screen(value(note, "title", "Заметка"), true);
                    load(API + "notes/" + id(note), detail -> {
                        paragraph(value(detail, "body_text", plain(detail.optString("body_html"))));
                        if ("write".equals(detail.optString("rights")) && !detail.optString("etag").isEmpty()) {
                            action("Изменить название", false, () -> navigate(() -> renameNote(detail)));
                        }
                    });
                })));

    }

    private void newNote() {
        screen("Новая заметка", true, false);
        EditText title = field("Название", InputType.TYPE_CLASS_TEXT);
        EditText details = field("Заметка", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        action("Сохранить", true, () -> {
            String name = title.getText().toString().trim(), description = details.getText().toString();
            if (name.isEmpty() && description.trim().isEmpty()) {
                notice("Укажите название или текст заметки.");
                return;
            }
            run(() -> client.request("POST", API + "notes",
                    new JSONObject().put("title", name).put("body_text", description)), result -> back());
        });
    }

    private void files(String path) {
        screen(path.isEmpty() ? "Файлы" : path.substring(path.lastIndexOf('/') + 1), true);
        action("Создать папку", true, () -> navigate(() -> newFolder(path)));
        list(API + "files?path=" + Uri.encode(path), "entries", entry -> {
            String name = entry.optString("name");
            String child = path.isEmpty() ? name : path + "/" + name;
            boolean folder = entry.optBoolean("is_dir");
            item(name, folder ? "Папка" : android.text.format.Formatter.formatFileSize(activity, entry.optLong("size")),
                    () -> navigate(() -> {
                        if (folder) files(child);
                        else {
                            String filePath = API + "files/content?path=" + Uri.encode(child);
                            if (OfficeDocument.supports(name)) officeFile(name, filePath);
                            else preview(name, filePath);
                        }
                    }));
        });

    }

    private void newFolder(String parent) {
        screen("Новая папка", true, false);
        EditText name = field("Название", InputType.TYPE_CLASS_TEXT);
        action("Создать", true, () -> {
            String text = name.getText().toString().trim();
            if (text.isEmpty() || text.equals(".") || text.equals("..") || text.contains("/") || text.contains("\\")) {
                notice("Укажите название папки без разделителей пути.");
                return;
            }
            String path = parent.isEmpty() ? text : parent + "/" + text;
            run(() -> client.request("POST", API + "files/mkdir", new JSONObject().put("path", path)),
                    result -> back());
        });
    }

    private void chat() {
        sectionScreen("Чат", Section.CHAT);
        paragraph(chatFilter.caption);
        run(client::chatChannels, data -> {
            List<JSONObject> contacts = objects(data, "channels");
            contacts.removeIf(contact -> switch (chatFilter) {
                case ALL -> false;
                case DIRECT -> contact.optBoolean("group");
                case GROUP -> !contact.optBoolean("group");
            });
            if (contacts.isEmpty()) paragraph("Переписок пока нет.");
            for (JSONObject contact : contacts) {
                item(chatName(contact), contact.optBoolean("group") ? "Канал" : "Личная переписка",
                        () -> navigate(() -> conversation(contact)));
            }
        });
    }

    private void chatMenu(WorkspaceDrawer menu, JSONObject data) {
        menu.heading("Переписки");
        for (ChatFilter filter : ChatFilter.values()) {
            menu.entry(filter == ChatFilter.DIRECT ? "profile" : "chat", filter.caption, "", "",
                    filter == chatFilter, () -> choose(() -> {
                        chatFilter = filter;
                        chat();
                    }));
        }
        List<JSONObject> contacts = objects(data, "channels");
        chatMenuGroup(menu, contacts, true, "Каналы");
        chatMenuGroup(menu, contacts, false, "Личные");
        if (offline) return;
        menu.heading("Управление");
        menu.entry("profile", "Новый диалог", "", "", false,
                () -> choose(() -> navigate(this::newDirect)));
        menu.entry("chat", "Новый канал", "", "", false,
                () -> choose(() -> navigate(this::newChannel)));
    }

    private void chatMenuGroup(WorkspaceDrawer menu, List<JSONObject> contacts, boolean group, String title) {
        menu.heading(title);
        if (contacts.stream().noneMatch(contact -> contact.optBoolean("group") == group)) {
            menu.message(group ? "Каналов пока нет." : "Личных переписок пока нет.");
        }
        for (JSONObject contact : contacts) {
            if (contact.optBoolean("group") == group) {
                menu.entry(group ? "chat" : "profile", chatName(contact), "", "", false,
                        () -> choose(() -> navigate(() -> conversation(contact))));
            }
        }
    }

    private static String chatName(JSONObject contact) {
        return value(contact, "name", contact.optString("id"));
    }

    private void conversation(JSONObject channel) {
        screen(chatName(channel), true);
        run(() -> client.chatMessages(channel), data -> {
            EditText reply = field("Сообщение", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
            action("Отправить", true, () -> {
                String body = content(reply);
                if (body.isBlank()) return;
                run(() -> client.sendChat(channel, body), result -> {
                    if (result.optBoolean("queued")) Toast.makeText(activity, "Сообщение в очереди.", Toast.LENGTH_SHORT).show();
                    conversation(channel);
                });
            });
            action("Обновить", false, () -> conversation(channel));
            each(data, "messages", message -> item(message.optString("from"), message.optString("message"), null));
        });
    }

    private void meetings() {
        screen("Встречи и вебинары", true);
        action("Создать встречу", true, () -> navigate(() -> newMeeting(false)));
        list(API + "vks/meetings", "meetings", room -> item(value(room, "title", "Встреча"), "",
                () -> navigate(() -> meeting(room))));
    }

    private void phone() {
        screen("Телефон", true, false);
        var dialer = new PhonePanel();
        phonePanel = dialer;
        dialer.state = text("Подключение к телефонии…", 14, MUTED);
        dialer.state.setGravity(Gravity.CENTER);
        body.addView(dialer.state);
        dialer.number = field("Номер или добавочный", InputType.TYPE_CLASS_PHONE);
        dialer.number.setText(dialNumber);
        dialer.number.setGravity(Gravity.CENTER);
        dialer.number.setTextSize(27);
        dialer.number.setShowSoftInputOnFocus(false);
        dialer.number.setFilters(new android.text.InputFilter[]{ new android.text.InputFilter.LengthFilter(25) });
        var keys = new LinearLayout(activity);
        keys.setOrientation(LinearLayout.VERTICAL);
        body.addView(keys);
        String[] letters = {"", "ABC", "DEF", "GHI", "JKL", "MNO", "PQRS", "TUV", "WXYZ", "", "+", ""};
        String digits = "123456789*0#";
        for (int first = 0; first < 12; first += 3) {
            var row = new LinearLayout(activity);
            keys.addView(row);
            for (int col = 0; col < 3; col++) {
                int index = first + col;
                String digit = digits.substring(index, index + 1);
                Button key = dialButton(letters[index].isEmpty() ? digit : digit + "\n" + letters[index]);
                key.setContentDescription(digit);
                key.setTextSize(18);
                row.addView(key, dialCell(56));
                key.setOnClickListener(v -> dialDigit(dialer, digit));
                if ("0".equals(digit)) key.setOnLongClickListener(v -> {
                    if (mediaPage == null || mediaPage.callId.isEmpty()) dialer.number.append("+");
                    return true;
                });
            }
        }
        var commands = new LinearLayout(activity);
        body.addView(commands);
        dialer.call = dialButton("Подключить");
        dialer.call.setTextColor(Color.WHITE);
        dialer.call.setBackground(clickableSurface(GREEN, 16));
        dialer.call.setEnabled(false);
        commands.addView(dialer.call, dialCell(54));
        var erase = dialButton("⌫");
        erase.setContentDescription("Удалить последний символ");
        commands.addView(erase, dialCell(54));
        erase.setOnClickListener(v -> {
            var text = dialer.number.getText();
            if (text.length() > 0) text.delete(text.length() - 1, text.length());
        });
        dialer.hangup = dialButton("Завершить");
        dialer.hangup.setTextColor(Color.WHITE);
        dialer.hangup.setBackground(clickableSurface(0xffa63841, 16));
        commands.addView(dialer.hangup, dialCell(54));
        dialer.hangup.setVisibility(View.GONE);
        dialer.hangup.setOnClickListener(v -> {
            var media = mediaPage;
            if (media == null || media.callId.isEmpty()) return;
            String id = media.callId;
            run(() -> media.phoneCommand("hangup", new JSONObject().put("call_id", id)),
                    data -> applyPhoneStatus(media, dialer.state, data));
        });
        dialer.mute = dialButton("Микрофон");
        dialer.mute.setVisibility(View.GONE);
        commands.addView(dialer.mute, dialCell(54));
        dialer.mute.setOnClickListener(v -> {
            var media = mediaPage;
            if (media == null || !media.active) return;
            boolean muted = !media.muted;
            media.muted = muted;
            dialer.mute.setText(muted ? "Включить звук" : "Микрофон");
            worker.execute(() -> { if (!media.detached && media.rtc != null) media.rtc.microphone(!muted); });
        });
        var shortcuts = new LinearLayout(activity);
        body.addView(shortcuts);
        dialShortcut(shortcuts, "Контакты", () -> phoneNumbers(dialer, false));
        dialShortcut(shortcuts, "Недавние", () -> phoneNumbers(dialer, true));
        dialShortcut(shortcuts, "Голосовая почта", () -> {
            if (phoneCanNavigate()) navigate(this::voicemail);
        });
        dialer.call.setOnClickListener(v -> {
            var media = mediaPage;
            if (media == null) {
                startPhone(dialer);
            } else {
                phoneCall(media, content(dialer.number).replaceAll("[\\s()-]", ""), media.ringing);
            }
        });
        load(API + "sip/web", info -> {
            dialer.call.setEnabled(info.optBoolean("available"));
            dialer.state.setText(info.optBoolean("available") ? "Добавочный " + info.optString("extension") : "Рабочий телефон недоступен.");
        });
    }

    private void dialDigit(PhonePanel panel, String digit) {
        var media = mediaPage;
        if (media != null && media.active) {
            String id = media.callId;
            run(() -> media.phoneCommand("dtmf", new JSONObject().put("call_id", id).put("digit", digit)), done -> {});
        } else if (media == null || media.callId.isEmpty()) {
            panel.number.append(digit);
        }
    }

    private Button dialButton(String title) {
        var button = new Button(activity);
        button.setAllCaps(false);
        button.setText(title);
        button.setTextColor(INK);
        button.setBackground(clickableSurface(SELECTED, 16));
        return button;
    }

    private LinearLayout.LayoutParams dialCell(int height) {
        var size = new LinearLayout.LayoutParams(0, dp(height), 1);
        size.setMargins(dp(4), dp(4), dp(4), dp(4));
        return size;
    }

    private void dialShortcut(LinearLayout row, String title, Runnable open) {
        var button = dialButton(title);
        button.setTextSize(11);
        row.addView(button, dialCell(55));
        button.setOnClickListener(v -> open.run());
    }

    private boolean phoneCanNavigate() {
        if (mediaPage == null || mediaPage.callId.isEmpty()) return true;
        notice("Завершите текущий вызов, чтобы открыть этот раздел.");
        return false;
    }

    private void phoneNumbers(PhonePanel panel, boolean history) {
        if (!phoneCanNavigate()) return;
        dialNumber = content(panel.number);
        navigate(() -> {
            screen(history ? "Недавние звонки" : "Телефонный справочник", true, false);
            if (history) {
                list(API + "sip/calls", "calls", call -> {
                    boolean incoming = "inbound".equals(call.optString("direction")) ||
                            (call.optString("direction").isEmpty() && profile.optString("id").equals(call.optString("callee_id")));
                    String number = call.optString(incoming ? "caller_extension" : "callee_extension");
                    String started = Instant.ofEpochSecond(call.optLong("started_at")).toString();
                    item(number, (incoming ? "Входящий · " : "Исходящий · ") + date(started),
                            number.isBlank() ? null : () -> { dialNumber = number; back(); });
                });
            } else {
                EditText search = field("Имя, почта или добавочный", InputType.TYPE_CLASS_TEXT);
                load(API + "sip/directory", data -> {
                    var results = new LinearLayout(activity);
                    results.setOrientation(LinearLayout.VERTICAL);
                    body.addView(results);
                    var contacts = objects(data, "entries");
                    Consumer<String> filter = term -> {
                        results.removeAllViews();
                        String needle = term.strip().toLowerCase(java.util.Locale.ROOT);
                        for (JSONObject entry : contacts) {
                            String number = entry.optString("extension");
                            String name = value(entry, "name", value(entry, "display_name", entry.optString("email")));
                            String searchable = name + " " + entry.optString("email") + " " + number;
                            if (!searchable.toLowerCase(java.util.Locale.ROOT).contains(needle)) continue;
                            Button result = dialButton(name + "  ·  " + number);
                            result.setOnClickListener(v -> { dialNumber = number; back(); });
                            results.addView(result, new LinearLayout.LayoutParams(-1, dp(52)));
                        }
                    };
                    search.addTextChangedListener(new android.text.TextWatcher() {
                        @Override public void beforeTextChanged(CharSequence s, int start, int count, int after) {}
                        @Override public void onTextChanged(CharSequence s, int start, int before, int count) { filter.accept(s.toString()); }
                        @Override public void afterTextChanged(android.text.Editable s) {}
                    });
                    filter.accept(content(search));
                });
            }
        });
    }

    private static final class PhonePanel {
        TextView state;
        EditText number;
        Button call;
        Button hangup;
        Button mute;
    }

    private void travel() {
        screen("Поездки", true);
        list(API + "travel", "candidates", trip -> {
            JSONObject ticket = trip.optJSONObject("ticket");
            if (ticket == null) return;
            String route = value(ticket, "origin", "—") + " → " + value(ticket, "destination", "—");
            item(route, ticket.optString("number") + " · " + ticket.optString("departure"), null);
        });

    }

    private void account() {
        screen("Профиль", true);
        paragraph(profile.optString("display_name"));
        paragraph(profile.optString("email"));
        action(activity.getString(R.string.privacy_title), false, activity::showPrivacy);
        action("Заблокировать Тайгу", false, activity::lockFromWorkspace);
        action("Изменить имя", false, () -> navigate(this::editDisplayName));
        action("Почтовые фильтры", false, () -> navigate(this::filters));
        action("Выйти из аккаунта", false, () -> run(() -> {
            client.logout();
            drafts.deleteRecord();
            return new JSONObject();
        }, ignored -> {
            backStack.clear();
            current = null;
            profile = null;
            signIn();
        }));
    }

    private void synchronization() {
        screen("Синхронизация", true);
        if (!offline) {
            action("Синхронизировать", true, () -> syncPending(true));
            action("Подготовить данные для работы без сети", false, () -> run(client::prepareOffline,
                    count -> notice("Локальные данные обновлены. Загружено писем из входящих: " + count + ".")));
        }
        run(client::pendingChanges, entries -> {
            if (entries.length() == 0) paragraph("Локальные изменения синхронизированы.");
            for (int i = 0; i < entries.length(); i++) {
                JSONObject change = entries.optJSONObject(i);
                if (change == null) continue;
                String status = !WorkspaceClient.supportedChange(change) ? "Только на устройстве · отправка недоступна" : switch (change.optString("state")) {
                    case "queued" -> "В очереди";
                    case "conflict" -> "Файл или запись изменились на сервере";
                    case "failed" -> "Сервер отклонил изменение";
                    default -> "Результат отправки требует проверки";
                };
                item(changeName(change), status, () -> navigate(() -> localChange(change)));
            }
        });
    }

    private static String changeName(JSONObject change) {
        String path = change.optString("path");
        if (MattermostChat.POSTS.equals(path)) return "Сообщение Mattermost";
        if ("file".equals(change.optString("kind"))) {
            String file = Uri.parse(path).getQueryParameter("path");
            if (file != null) return file.substring(file.lastIndexOf('/') + 1);
        }
        JSONObject body = change.optJSONObject("body");
        if (body != null) return value(body, "title", value(body, "summary", value(body, "subject",
                value(body, "fn", value(body, "to", "Изменение")))));
        return "Локальное изменение";
    }

    private void localChange(JSONObject change) {
        screen(changeName(change), true, false);
        JSONObject payload = change.optJSONObject("body");
        if ("file".equals(change.optString("kind")) && OfficeDocument.supports(changeName(change))) {
            action("Открыть локальную версию", true, () -> navigate(() -> officeFileLocal(changeName(change), change.optString("path"))));
        }
        if (!WorkspaceClient.supportedChange(change)) {
            paragraph("Старая операция сохранена на устройстве. Проверьте получателя и при необходимости создайте новое сообщение вручную.");
        }
        if (payload != null) paragraph(value(payload, "message", value(payload, "text", value(payload, "body", payload.optString("body_text")))));
        action("Удалить из очереди", false, () -> new android.app.AlertDialog.Builder(activity)
                .setMessage("Удалить локальную копию этого изменения?")
                .setNegativeButton("Отмена", null).setPositiveButton("Удалить", (dialog, button) -> run(() -> {
                    client.discardChange(change.optString("id"));
                    return true;
                }, ignored -> back())).show());
    }

    private void editDisplayName() {
        screen("Имя в профиле", true, false);
        EditText name = field("Отображаемое имя", InputType.TYPE_CLASS_TEXT);
        name.setText(profile.optString("display_name"));
        action("Сохранить", true, () -> {
            String display = content(name).trim();
            run(() -> {
                client.request("PATCH", API + "me", new JSONObject().put("display_name", display));
                return client.get(API + "me");
            }, updated -> {
                profile = updated;
                back();
            });
        });
    }

    private void pickEventCalendar(List<JSONObject> calendars) {
        screen("Календарь события", true, false);
        boolean available = false;
        for (JSONObject calendar : calendars) {
            if (!calendar.optBoolean("writable") || calendar.optBoolean("busy_only")) continue;
            available = true;
            item(calendarName(calendar), "", () -> navigate(() -> newEvent(calendar)));
        }
        if (!available) paragraph("Нет доступных календарей для создания события.");
    }

    private void newEvent(JSONObject calendar) {
        screen("Новое событие", true, false);
        EditText title = field("Название", InputType.TYPE_CLASS_TEXT);
        EditText start = field("Начало (дд.мм.гггг чч:мм)", InputType.TYPE_CLASS_TEXT);
        EditText end = field("Окончание (дд.мм.гггг чч:мм)", InputType.TYPE_CLASS_TEXT);
        EditText location = field("Место", InputType.TYPE_CLASS_TEXT);
        EditText description = field("Описание", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        var formatter = java.time.format.DateTimeFormatter.ofPattern("dd.MM.uuuu HH:mm", java.util.Locale.ROOT)
                .withResolverStyle(java.time.format.ResolverStyle.STRICT);
        var now = java.time.LocalDateTime.now().withSecond(0).withNano(0);
        start.setText(now.format(formatter));
        end.setText(now.plusHours(1).format(formatter));
        var video = new android.widget.CheckBox(activity);
        video.setText("Создать видеовстречу Тайга");
        if (profile.optBoolean("can_create_tayga_meeting")) body.addView(video);
        action("Сохранить", true, () -> {
            var zone = ZoneId.systemDefault();
            Instant from;
            Instant to;
            try {
                from = java.time.LocalDateTime.parse(content(start).trim(), formatter).atZone(zone).toInstant();
                to = java.time.LocalDateTime.parse(content(end).trim(), formatter).atZone(zone).toInstant();
            } catch (DateTimeParseException e) {
                notice("Введите дату и время в формате дд.мм.гггг чч:мм.");
                return;
            }
            String name = content(title).trim(), place = content(location), details = content(description);
            boolean createVideo = video.isChecked();
            if (name.isEmpty() || !to.isAfter(from)) {
                notice("Укажите название и время окончания позже начала.");
                return;
            }
            run(() -> client.request("POST", API + "calendar/calendars/" + id(calendar) + "/events",
                    new JSONObject().put("summary", name).put("start", from.toString()).put("end", to.toString())
                            .put("timezone", zone.getId()).put("location", place).put("description", details)
                            .put("create_video_meeting", createVideo)), done -> selectTab(Tab.CALENDAR));
        });
    }

    private void editContact(JSONObject book, JSONObject contact) {
        screen(contact.has("id") ? "Редактировать контакт" : "Новый контакт", true, false);
        EditText name = field("Имя", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_CAP_WORDS);
        EditText email = field("Электронная почта", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_EMAIL_ADDRESS);
        EditText tel = field("Телефон", InputType.TYPE_CLASS_PHONE);
        EditText org = field("Организация", InputType.TYPE_CLASS_TEXT);
        EditText note = field("Заметка", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        name.setText(contact.optString("fn"));
        email.setText(contact.optString("email"));
        tel.setText(contact.optString("tel"));
        org.setText(contact.optString("org"));
        note.setText(contact.optString("note"));
        action("Сохранить", true, () -> {
            String fullName = content(name).trim(), address = content(email).trim(), phone = content(tel).trim();
            String organization = content(org).trim(), details = content(note);
            if (fullName.isEmpty()) {
                notice("Укажите имя контакта.");
                return;
            }
            run(() -> client.request(contact.has("id") ? "PUT" : "POST", API + "contacts/books/" + id(book) + "/cards",
                    new JSONObject().put("id", contact.optString("id")).put("fn", fullName).put("email", address)
                            .put("tel", phone).put("org", organization).put("note", details)), done -> back());
        });
    }

    private void renameNote(JSONObject note) {
        screen("Изменить название", true, false);
        EditText name = field("Название", InputType.TYPE_CLASS_TEXT);
        name.setText(note.optString("title"));
        action("Сохранить", true, () -> {
            String title = content(name).trim();
            if (title.isEmpty()) return;
            run(() -> client.request("PATCH", API + "notes/" + id(note),
                    new JSONObject().put("title", title).put("etag", note.optString("etag"))), done -> back());
        });
    }

    private void newDirect() {
        screen("Новый диалог", true, false);
        EditText recipient = field("Электронная почта", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_EMAIL_ADDRESS);
        action("Создать диалог", true, () -> {
            String address = content(recipient).trim();
            if (address.isEmpty()) return;
            run(() -> { client.openDirect(address); return true; }, done -> selectTab(Tab.CHAT));
        });
    }

    private void newChannel() {
        screen("Новый закрытый канал", true, false);
        EditText title = field("Название", InputType.TYPE_CLASS_TEXT);
        EditText members = field("Участники через запятую", InputType.TYPE_CLASS_TEXT);
        action("Создать", true, () -> {
            String name = content(title).trim();
            JSONArray users = addresses(content(members));
            if (name.isEmpty()) return;
            run(() -> client.createChannel(name, users), remaining -> {
                selectTab(Tab.CHAT);
                if (remaining > 0) Toast.makeText(activity, "Канал создан. Не удалось подтвердить добавление участников: " + remaining,
                        Toast.LENGTH_LONG).show();
            });
        });
    }

    private void newMeeting(boolean videoCall) {
        screen(videoCall ? "Видеовызов" : "Новая встреча", true, false);
        EditText title = field("Название", InputType.TYPE_CLASS_TEXT);
        EditText members = field("Участники через запятую", InputType.TYPE_CLASS_TEXT);
        var webinar = new android.widget.CheckBox(activity);
        webinar.setText("Вебинар");
        if (videoCall) title.setText("Видеовызов");
        else body.addView(webinar);
        action(videoCall ? "Начать видеовызов" : "Создать", true, () -> {
            String name = content(title).trim();
            JSONArray users = addresses(content(members));
            boolean webinarMode = webinar.isChecked();
            if (name.isEmpty()) return;
            run(() -> client.request("POST", API + "vks/meetings",
                    new JSONObject().put("title", name).put("participants", users).put("webinar", webinarMode)),
                    done -> { if (videoCall) navigate(() -> enterMeeting(done)); else back(); });
        });
    }

    private void meeting(JSONObject room) {
        screen(value(room, "title", "Встреча"), true);
        paragraph(room.optBoolean("webinar") ? "Вебинар" : "Видеовстреча");
        paragraph(date(room.optString("created_at")));
        if ("kontur_talk".equals(room.optString("provider")) || !room.optString("kontur_url").isEmpty()) {
            paragraph("Эту встречу проводит внешний видеосервис.");
        } else action("Подключиться", true, () -> navigate(() -> enterMeeting(room)));
    }

    private void voicemail() {
        screen("Голосовая почта", true);
        list(API + "sip/voicemail", "items", entry -> item(value(entry, "caller", "Голосовое сообщение"),
                entry.optInt("seconds") + " сек.", () -> navigate(() -> voiceMessage(entry))));
    }

    private void voiceMessage(JSONObject entry) {
        screen(value(entry, "caller", "Голосовое сообщение"), true);
        action("Воспроизвести", true, () -> run(() -> client.download(API + "sip/voicemail/" + id(entry)), this::playVoice));
        action("Остановить", false, this::stopVoice);
    }

    private void filters() {
        screen("Почтовые фильтры", true);
        action("Новый фильтр Sieve", true, () -> navigate(() -> editFilter(new JSONObject())));
        list(API + "sieve/scripts", "scripts", filter -> item(filter.optString("name"),
                filter.optBoolean("active") ? "Активен" : "", () -> navigate(() -> editFilter(filter))));
    }

    private void editFilter(JSONObject filter) {
        screen("Фильтр Sieve", true, false);
        EditText name = field("Название", InputType.TYPE_CLASS_TEXT);
        name.setText(filter.optString("name"));
        name.setEnabled(!filter.has("name"));
        EditText script = field("Код Sieve", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        script.setText(filter.optString("script"));
        var active = new android.widget.CheckBox(activity);
        if (filter.optBoolean("active")) {
            active.setText("Фильтр уже активен");
            active.setEnabled(false);
        } else active.setText("Активировать после сохранения");
        active.setChecked(filter.optBoolean("active"));
        body.addView(active);
        action("Сохранить", true, () -> {
            String key = content(name).trim(), source = content(script);
            boolean activate = active.isChecked();
            if (key.isEmpty() || key.contains("/") || source.isBlank()) {
                notice("Укажите название без косой черты и текст фильтра.");
                return;
            }
            run(() -> client.request("PUT", API + "sieve/scripts/" + Uri.encode(key),
                    new JSONObject().put("script", source).put("active", activate)), done -> back());
        });
    }

    private static String content(EditText edit) {
        return edit.getText().toString();
    }

    private static JSONArray addresses(String text) {
        var result = new JSONArray();
        for (String value : text.split("[,;\\s]+")) if (!value.isBlank()) result.put(value);
        return result;
    }

    private void officeFile(String name, String path) {
        screen(name, true, false);
        openOffice(name, path, false);
    }

    private void officeFileLocal(String name, String path) {
        screen(name, true, false);
        openOffice(name, path, true);
    }

    private void openOffice(String name, String path, boolean local) {
        run(() -> {
            var file = local ? client.localDocument(path) : client.document(path);
            return new OfficeEdit(name, path, file.etag(), OfficeDocument.open(name, file.content()), local);
        }, edit -> officeEditor(edit, 0, 0));
    }

    private void officeEditor(OfficeEdit edit, int sectionIndex, int page) {
        screen(edit.name, true, false);
        if (edit.document.signed) paragraph("Подписанный файл доступен для чтения.");
        if (edit.local) paragraph("Локальная версия из очереди синхронизации.");
        List<OfficeDocument.Section> sections = edit.document.sections;
        if (sections.size() > 1) {
            var labels = sections.stream().map(OfficeDocument.Section::title).toArray(String[]::new);
            action(sections.get(sectionIndex).title(), false, () -> new android.app.AlertDialog.Builder(activity)
                    .setTitle("Листы или слайды").setSingleChoiceItems(labels, sectionIndex, (dialog, selected) -> {
                        dialog.dismiss();
                        officeEditor(edit, selected, 0);
                    }).show());
        }
        List<OfficeDocument.Field> fields = sections.get(sectionIndex).fields();
        if (fields.isEmpty()) paragraph("Нет доступных для просмотра текстовых элементов.");
        if (page > 0) action("Назад по странице", false, () -> officeEditor(edit, sectionIndex, page - 1));
        int pageSize = 24;
        for (int i = page * pageSize; i < Math.min(fields.size(), (page + 1) * pageSize); i++) {
            var cell = fields.get(i);
            String label = edit.name.toLowerCase(java.util.Locale.ROOT).endsWith(".xlsx") ? cell.label : "Абзац " + cell.label;
            if (!cell.editable) {
                item(label, cell.value(), null);
                continue;
            }
            var input = field(label, InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
            input.setContentDescription(label);
            input.setText(cell.value());
            input.addTextChangedListener(new android.text.TextWatcher() {
                @Override public void beforeTextChanged(CharSequence value, int start, int count, int after) {}
                @Override public void onTextChanged(CharSequence value, int start, int before, int count) {
                    cell.set(value.toString());
                    edit.dirty = true;
                }
                @Override public void afterTextChanged(android.text.Editable value) {}
            });
        }
        if ((page + 1) * pageSize < fields.size()) {
            action("Следующая страница", false, () -> officeEditor(edit, sectionIndex, page + 1));
        }
        if (edit.document.signed) return;
        if (!edit.local) {
            action(offline ? "Сохранить на устройстве" : "Сохранить", true, () -> saveOffice(edit));
        } else {
            action("Сохранить отдельной копией", true, () -> copyOffice(edit));
        }
    }

    private void saveOffice(OfficeEdit edit) {
        if (!edit.dirty) {
            notice("Изменений нет.");
            return;
        }
        run(() -> client.saveDocument(edit.path, new WorkspaceServer.Document(edit.document.save(), edit.etag)), saved -> {
            edit.dirty = false;
            back();
            String text = switch (saved) {
                case SAVED -> "Файл сохранён.";
                case QUEUED -> "Правки сохранены для синхронизации.";
                case CONFLICT -> "Серверная версия изменилась. Локальная версия сохранена в разделе «Синхронизация».";
            };
            Toast.makeText(activity, text, Toast.LENGTH_LONG).show();
        });
    }

    private void copyOffice(OfficeEdit edit) {
        final var input = new EditText(activity);
        int extension = edit.name.lastIndexOf('.');
        input.setText(edit.name.substring(0, extension) + " — копия" + edit.name.substring(extension));
        input.setSingleLine(true);
        new android.app.AlertDialog.Builder(activity).setTitle("Имя копии").setView(input).setNegativeButton("Отмена", null)
                .setPositiveButton("Сохранить", (dialog, pressed) -> {
                    String name = content(input).strip();
                    if (name.isBlank() || name.contains("/") || name.contains("\\") || !OfficeDocument.supports(name) ||
                            !name.toLowerCase(java.util.Locale.ROOT).endsWith(edit.name.substring(extension).toLowerCase(java.util.Locale.ROOT))) {
                        notice("Укажите имя файла с тем же расширением.");
                        return;
                    }
                    String source = Uri.parse(edit.path).getQueryParameter("path");
                    if (source == null) return;
                    String target = source.substring(0, source.lastIndexOf('/') + 1) + name;
                    run(() -> client.saveDocument(API + "files/content?path=" + Uri.encode(target),
                            new WorkspaceServer.Document(edit.document.save(), "")), saved -> {
                        notice(switch (saved) {
                            case SAVED -> "Копия сохранена.";
                            case QUEUED -> "Копия добавлена в очередь.";
                            case CONFLICT -> "Имя занято. В очереди сохранена локальная копия.";
                        });
                    });
                }).show();
    }

    private static final class OfficeEdit {
        final String name;
        final String path;
        final String etag;
        final OfficeDocument document;
        final boolean local;
        volatile boolean dirty;

        OfficeEdit(String name, String path, String etag, OfficeDocument document, boolean local) {
            this.name = name;
            this.path = path;
            this.etag = etag;
            this.document = document;
            this.local = local;
        }
    }

    private void preview(String name, String path) {
        screen(name, true);
        String lower = name.toLowerCase(java.util.Locale.ROOT);
        if (lower.matches(".*\\.(txt|csv|md|log|json|xml|ics|vcf|html|htm)")) {
            run(() -> client.download(path), bytes -> {
                String value = new String(bytes, 0, Math.min(bytes.length, 262144), java.nio.charset.StandardCharsets.UTF_8);
                paragraph(lower.endsWith(".html") || lower.endsWith(".htm") ? plain(value) : value);
                if (bytes.length > 262144) paragraph("Показано начало файла.");
            });
        } else if (lower.matches(".*\\.(png|jpe?g|gif|webp|bmp|heic|avif)")) {
            run(() -> {
                byte[] bytes = client.download(path);
                var options = new android.graphics.BitmapFactory.Options();
                options.inJustDecodeBounds = true;
                android.graphics.BitmapFactory.decodeByteArray(bytes, 0, bytes.length, options);
                options.inJustDecodeBounds = false;
                options.inSampleSize = 1;
                while (Math.max(options.outWidth, options.outHeight) / options.inSampleSize > 2048) options.inSampleSize *= 2;
                return android.graphics.BitmapFactory.decodeByteArray(bytes, 0, bytes.length, options);
            }, bitmap -> {
                if (bitmap == null) {
                    notice("Не удалось прочитать изображение.");
                    return;
                }
                var image = new android.widget.ImageView(activity);
                image.setAdjustViewBounds(true);
                image.setContentDescription(name);
                image.setImageBitmap(bitmap);
                body.addView(image, new LinearLayout.LayoutParams(-1, -2));
            });
        } else {
            paragraph("Просмотр этого формата пока недоступен.");
        }
    }

    private void playVoice(byte[] audio) {
        stopVoice();
        voicePlayer = new android.media.MediaPlayer();
        voicePlayer.setAudioAttributes(new android.media.AudioAttributes.Builder()
                .setUsage(android.media.AudioAttributes.USAGE_MEDIA)
                .setContentType(android.media.AudioAttributes.CONTENT_TYPE_SPEECH).build());
        try {
            voicePlayer.setDataSource(new android.media.MediaDataSource() {
                @Override public int readAt(long position, byte[] destination, int offset, int size) {
                    if (position >= audio.length) return -1;
                    int count = Math.min(size, audio.length - (int) position);
                    System.arraycopy(audio, (int) position, destination, offset, count);
                    return count;
                }
                @Override public long getSize() { return audio.length; }
                @Override public void close() {}
            });
            voicePlayer.setOnPreparedListener(player -> { if (player == voicePlayer) player.start(); });
            voicePlayer.setOnCompletionListener(player -> { if (player == voicePlayer) stopVoice(); });
            voicePlayer.setOnErrorListener((player, code, extra) -> {
                if (player == voicePlayer) {
                    stopVoice();
                    notice("Не удалось воспроизвести сообщение.");
                }
                return true;
            });
            voicePlayer.prepareAsync();
        } catch (IllegalArgumentException | IllegalStateException error) {
            stopVoice();
            notice("Не удалось воспроизвести сообщение.");
        }
    }

    private void stopVoice() {
        if (voicePlayer != null) {
            voicePlayer.release();
            voicePlayer = null;
        }
    }

    private void enterMeeting(JSONObject room) {
        var header = screen(value(room, "title", "Встреча"), true, true, null);
        String path = API + "vks/sfu/" + Uri.encode(room.optString("room"));
        var media = new MediaPage(path);
        mediaPage = media;
        // Keep the indicator above the scrollable video list for everyone,
        // including viewers without permission to control the recording.
        media.recording = text("● Идёт запись", 13, Color.WHITE);
        media.recording.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        media.recording.setContentDescription("Идёт запись встречи");
        media.recording.setAccessibilityLiveRegion(View.ACCESSIBILITY_LIVE_REGION_POLITE);
        media.recording.setPadding(dp(9), dp(5), dp(9), dp(5));
        var badge = new GradientDrawable();
        badge.setCornerRadius(dp(14));
        badge.setColor(0xffad2935);
        media.recording.setBackground(badge);
        media.recording.setVisibility(View.GONE);
        header.addView(media.recording);
        TextView state = text("Подключение…", 14, MUTED);
        body.addView(state);
        action("Выйти из встречи", false, this::back);
        run(() -> {
            JSONObject joined = client.request("POST", path + "/join", new JSONObject());
            media.remotePath = path + "/participants/" + Uri.encode(joined.getString("session"));
            media.slot = joined.getInt("slot");
            media.seats = joined.getJSONObject("room").getInt("stage_size");
            if (media.detached) throw new java.io.IOException("Meeting closed");
            media.rtc = new WorkspaceMedia(activity, WorkspaceMedia.iceServers(joined), videoReceiver(media));
            media.rtc.prepareMeeting(media.slot, media.seats);
            media.offer();
            return MeetingWatermark.decode(joined.optString("watermark"));
        }, logo -> {
            if (mediaPage != media) return;
            if (logo != null) {
                media.watermark = new MeetingWatermark(activity, logo);
                root.addView(media.watermark, new FrameLayout.LayoutParams(-1, -1));
            }
            if (media.slot >= 0) {
                action("Микрофон", false, () -> toggleMeetingMedia(media, false));
                action("Камера", false, () -> toggleMeetingMedia(media, true));
            }
            if (media.large()) {
                var bar = new LinearLayout(activity);
                media.previous = dialButton("Назад");
                media.next = dialButton("Далее");
                media.previous.setOnClickListener(v -> turnMeetingPage(media, state, -1));
                media.next.setOnClickListener(v -> turnMeetingPage(media, state, 1));
                bar.addView(media.previous, dialCell(50));
                bar.addView(media.next, dialCell(50));
                body.addView(bar);
                body.addView(text("Докладчик и демонстрация остаются на экране. Звук сохраняется при смене страницы.", 13, MUTED));
            }
            media.videoPanel = new LinearLayout(activity);
            media.videoPanel.setOrientation(LinearLayout.VERTICAL);
            body.addView(media.videoPanel);
            media.refresh = () -> pollMeeting(media, state);
            media.refresh.run();
        }, null, () -> {
            state.setText("Не удалось подключиться.");
            disconnectMedia();
        });
    }

    private java.util.function.BiConsumer<String, org.webrtc.VideoTrack> videoReceiver(MediaPage media) {
        int epoch = media.epoch;
        return (mid, track) -> activity.runOnUiThread(() -> {
            if (mediaPage != media || media.detached || media.epoch != epoch ||
                    media.tracks.size() >= media.videoCount() || media.tracks.containsKey(mid)) return;
            media.tracks.put(mid, track);
            if (media.showVideos) renderVideo(media, mid, track);
        });
    }

    private void renderVideo(MediaPage media, String mid, org.webrtc.VideoTrack track) {
        if (media.videos.containsKey(mid)) return;
        var source = media.sources.get(track.id());
        if (media.large() && source == null) return;
        var renderer = new org.webrtc.SurfaceViewRenderer(activity);
        renderer.setVisibility(View.GONE);
        renderer.init(media.rtc.videoContext(), new org.webrtc.RendererCommon.RendererEvents() {
            @Override public void onFirstFrameRendered() {
                activity.runOnUiThread(() -> {
                    var attached = media.videos.get(mid);
                    if (mediaPage == media && attached != null && attached.renderer() == renderer) {
                        renderer.setVisibility(View.VISIBLE);
                    }
                });
            }
            @Override public void onFrameResolutionChanged(int width, int height, int rotation) {}
        });
        renderer.setEnableHardwareScaler(true);
        media.videos.put(mid, new RemoteVideo(track, renderer));
        track.addSink(renderer);
        int height = 170;
        if (source != null) {
            if (source.featured()) height = 230;
            media.videoPanel.addView(text(source.caption(), source.featured() ? 17 : 14, source.featured() ? GREEN : INK));
        }
        media.videoPanel.addView(renderer, new LinearLayout.LayoutParams(-1, dp(height)));
    }

    private void turnMeetingPage(MediaPage media, TextView state, int step) {
        int page = media.page + step;
        if (mediaPage != media || page < 0 || page * media.pageSize() >= media.people.size()) return;
        media.page = page;
        media.clearVideos();
        state.setText("Переключение участников…");
        media.refresh.run();
    }

    private void pollMeeting(MediaPage media, TextView state) {
        if (mediaPage != media || closed || media.polling) return;
        badgeHandler.removeCallbacks(media.refresh);
        media.polling = true;
        List<MeetingSeat> requested = media.subscriptions();
        worker.execute(() -> {
            try {
                if (media.detached) return;
                JSONObject report = media.meetingState(requested);
                activity.runOnUiThread(() -> {
                    if (mediaPage != media) return;
                    // A transport restart may omit room state altogether.
                    if (!report.optBoolean("reconnect") || report.has("recording")) {
                        media.recording.setVisibility(report.optBoolean("recording") ? View.VISIBLE : View.GONE);
                    }
                    if (report.optBoolean("reconnect")) {
                        reconnectMeeting(media, state, report);
                        return;
                    }
                    media.polling = false;
                    media.failures = 0;
                    if (media.rtc.connected()) media.restarts = 0;
                    List<JSONObject> people = objects(report, "participants");
                    String speakerId = report.optString("active_speaker");
                    String speaking = people.stream().filter(p -> !speakerId.isEmpty() && speakerId.equals(p.optString("id")))
                            .map(p -> p.optString("name")).findFirst().orElse("");
                    String range = "";
                    if (media.large()) {
                        var rows = new java.util.TreeMap<Integer, JSONObject>();
                        for (var person : people) {
                            int slot = person.optInt("slot", -1);
                            if (slot >= 0 && slot < media.seats && slot != media.slot && !person.optString("id").isEmpty()) {
                                rows.put(slot, person);
                            }
                        }
                        // Screen is carried only by the first lane. Reserve an
                        // additional camera for the speaker on every page.
                        media.fixed.clear();
                        rows.values().stream().filter(p -> p.optBoolean("screen")).findFirst().ifPresent(media.fixed::add);
                        rows.values().stream().filter(p -> speakerId.equals(p.optString("id")) && !media.fixed.contains(p))
                                .findFirst().ifPresent(media.fixed::add);
                        media.people = new ArrayList<>(rows.values());
                        media.people.removeAll(media.fixed);
                        media.page = Math.min(media.page, Math.max(0, media.people.size() - 1) / media.pageSize());
                        int start = media.page * media.pageSize();
                        int end = Math.min(start + media.pageSize(), media.people.size());
                        if (end > start) range = " · " + (start + 1) + "–" + end + " из " + media.people.size();
                        media.previous.setEnabled(start > 0);
                        media.next.setEnabled(end < media.people.size());
                        if (!requested.equals(media.subscriptions())) {
                            // Even the same slot may now belong to a different person.
                            media.clearVideos();
                            state.setText("Переключение участников…");
                            badgeHandler.postDelayed(media.refresh, media.following ? 600 : 0);
                            media.following = true;
                            return;
                        }
                        media.following = false;
                        people = media.visiblePeople();
                        var sources = new java.util.LinkedHashMap<String, VideoSource>();
                        for (int i = 0; i < people.size(); i++) {
                            var person = people.get(i);
                            boolean featured = speakerId.equals(person.optString("id"));
                            String name = person.optString("name", "Участник");
                            if (i == 0 && person.optBoolean("screen")) {
                                sources.put("slot-0-screen", new VideoSource("Демонстрация · " + name, true));
                            }
                            if (person.optBoolean("camera")) {
                                sources.put("slot-" + i + "-camera", new VideoSource((featured ? "Говорит · " : "") + name, featured));
                            }
                        }
                        if (!sources.equals(media.sources)) {
                            media.clearVideos();
                            media.sources.clear();
                            media.sources.putAll(sources);
                        }
                    }
                    String names = people.stream().map(person -> person.optString("name")).filter(name -> !name.isBlank())
                            .collect(java.util.stream.Collectors.joining(", "));
                    JSONObject room = report.optJSONObject("room");
                    int count = room != null ? room.optInt("participants", people.size()) : people.size();
                    state.setText("Участники · " + count + range + (speaking.isEmpty() ? "" : "\nГоворит · " + speaking)
                            + (names.isEmpty() ? "" : "\n" + names));
                    media.showVideos = !media.large() || !people.isEmpty();
                    if (media.showVideos) {
                        if (!media.large()) media.tracks.forEach((mid, track) -> renderVideo(media, mid, track));
                        else media.sources.forEach((id, source) -> media.tracks.forEach((mid, track) -> {
                            if (id.equals(track.id())) renderVideo(media, mid, track);
                        }));
                    }
                    badgeHandler.postDelayed(media.refresh, 2500);
                });
            } catch (Exception error) {
                activity.runOnUiThread(() -> meetingError(media, state, error));
            }
        });
    }

    private void reconnectMeeting(MediaPage media, TextView state, JSONObject report) {
        if (++media.restarts > 3) {
            finishMeeting(media, state);
            return;
        }
        state.setText("Восстанавливаем связь…");
        media.resetReceivers();
        var receiver = videoReceiver(media);
        worker.execute(() -> {
            if (media.detached) return;
            try {
                media.restart = true;
                media.rtc.restartMeeting(WorkspaceMedia.iceServers(report), receiver, media.slot, media.seats);
                media.offer();
                media.restart = false;
                activity.runOnUiThread(() -> {
                    if (mediaPage != media) return;
                    media.polling = false;
                    media.refresh.run();
                });
            } catch (Exception error) {
                activity.runOnUiThread(() -> meetingError(media, state, error));
            }
        });
    }

    private void meetingError(MediaPage media, TextView state, Exception error) {
        if (mediaPage != media) return;
        media.polling = false;
        int code = error instanceof WorkspaceServer.Rejected rejected ? rejected.status : 0;
        if (code == 401 || code == 403 || code == 404 || code == 410 || ++media.failures >= 7) {
            finishMeeting(media, state);
            return;
        }
        state.setText("Связь с сервером прервана. Повторяем подключение…");
        badgeHandler.postDelayed(media.refresh, 2000);
    }

    private void finishMeeting(MediaPage media, TextView state) {
        state.setText("Связь прервалась или встреча завершена.");
        media.remotePath = "";
        disconnectMedia();
    }

    private void toggleMeetingMedia(MediaPage media, boolean camera) {
        boolean enabled = !(camera ? media.camera : media.mic);
        Runnable toggle = () -> {
            if (mediaPage != media) return;
            run(() -> {
                if (media.detached) throw new java.io.IOException("Meeting closed");
                if (camera) media.rtc.camera(enabled);
                else media.rtc.microphone(enabled);
                if (camera) media.camera = enabled;
                else media.mic = enabled;
                return enabled;
            }, data -> {
                if (mediaPage != media) return;
                notice((camera ? "Камера" : "Микрофон") + (enabled ? " включён." : " выключен."));
                media.refresh.run();
            });
        };
        if (enabled) activity.withMediaPermission(camera, toggle, () -> notice("Нет разрешения на " + (camera ? "камеру." : "микрофон.")));
        else toggle.run();
    }

    private void startPhone(PhonePanel dialer) {
        if (mediaPage != null) return;
        var media = new MediaPage("");
        mediaPage = media;
        run(() -> {
            JSONObject connected = client.request("POST", API + "sip/web", new JSONObject().put("action", "start"));
            media.session = connected.getString("session");
            return connected;
        }, connected -> {
            applyPhoneStatus(media, dialer.state, connected);
            media.refresh = () -> pollMedia(media, dialer.state);
            pollMedia(media, dialer.state);
        }, null, this::disconnectMedia);
    }

    private void phoneCall(MediaPage media, String number, boolean incoming) {
        if (incoming && !media.ringing || !incoming && (number.isEmpty() || !media.callId.isEmpty())) {
            notice(incoming ? "Нет входящего вызова." : "Введите номер и завершите текущий вызов.");
            return;
        }
        activity.withMediaPermission(false, () -> {
            if (mediaPage != media) return;
            String previous = media.callId;
            run(() -> {
                if (media.detached) throw new java.io.IOException("Phone closed");
                media.closePeer();
                var rtc = new WorkspaceMedia(activity, List.of(), null);
                media.rtc = rtc;
                String id = incoming ? previous : "";
                try {
                    rtc.preparePhone();
                    String offer = rtc.offer();
                    if (media.detached) throw new java.io.IOException("Phone closed");
                    var data = media.phoneCommand(incoming ? "answer" : "dial", new JSONObject()
                            .put("call_id", id).put("number", number).put("hd_voice", true).put("offer", offer));
                    JSONObject call = data.optJSONObject("call");
                    if (call != null) id = call.optString("id");
                    rtc.accept(data.getString("answer"));
                    return data;
                } catch (Exception e) {
                    media.closePeer();
                    if (!id.isEmpty()) {
                        try { media.phoneCommand("hangup", new JSONObject().put("call_id", id)); }
                        catch (Exception ignored) { /* The lease also expires on connection loss. */ }
                    }
                    throw e;
                }
            }, done -> notice("Вызов подключён."));
        }, () -> notice("Нет разрешения на микрофон."));
    }

    private void pollMedia(MediaPage media, TextView state) {
        if (mediaPage != media || media.detached || closed) return;
        if (Boolean.TRUE.equals(status.getTag())) {
            badgeHandler.postDelayed(media.refresh, 1000);
            return;
        }
        worker.execute(() -> {
            JSONObject data = null;
            try {
                if (!media.detached) {
                    data = media.phoneCommand("status", new JSONObject());
                    JSONObject call = data.optJSONObject("call");
                    if (call == null || "ended".equals(call.optString("state"))) media.closePeer();
                    else if (media.rtc != null) media.rtc.microphone(!media.detached && !media.muted && "active".equals(call.optString("state")));
                }
            } catch (Exception ignored) { /* Retry while the page is open. */ }
            JSONObject result = data;
            activity.runOnUiThread(() -> {
                if (mediaPage != media || media.detached) return;
                if (result == null) state.setText("Связь с сервером прервана. Повторяем подключение…");
                else applyPhoneStatus(media, state, result);
                badgeHandler.postDelayed(media.refresh, 1000);
            });
        });
    }

    private void applyPhoneStatus(MediaPage media, TextView state, JSONObject data) {
        JSONObject call = data.optJSONObject("call");
        String status = call == null ? "" : call.optString("state");
        media.callId = call == null || "ended".equals(status) ? "" : call.optString("id");
        media.ringing = "ringing".equals(status) && "inbound".equals(call.optString("direction"));
        media.active = "active".equals(status);
        if (phonePanel != null) {
            phonePanel.call.setText(media.ringing ? "Ответить" : "Позвонить");
            phonePanel.call.setVisibility(media.callId.isEmpty() || media.ringing ? View.VISIBLE : View.GONE);
            phonePanel.hangup.setVisibility(media.callId.isEmpty() ? View.GONE : View.VISIBLE);
            phonePanel.hangup.setText(media.ringing ? "Отклонить" : "Завершить");
            if (media.callId.isEmpty()) media.muted = false;
            phonePanel.mute.setVisibility(media.active ? View.VISIBLE : View.GONE);
            phonePanel.mute.setText(media.muted ? "Включить звук" : "Микрофон");
        }
        if (media.ringing && media.ringtone == null) {
            media.ringtone = android.media.RingtoneManager.getRingtone(activity,
                    android.media.RingtoneManager.getDefaultUri(android.media.RingtoneManager.TYPE_RINGTONE));
            if (media.ringtone != null) {
                media.ringtone.setLooping(true);
                media.ringtone.play();
            }
        } else if (!media.ringing) media.stopRingtone();
        state.setText(call == null ? "Телефон включён · " + data.optString("extension") :
                value(call, "name", call.optString("number")) + " · " + switch (status) {
                    case "active" -> "разговор";
                    case "ended" -> "завершён";
                    case "ringing" -> media.ringing ? "входящий вызов" : "ожидание ответа";
                    default -> "соединение";
                });
    }

    void revokeMedia() {
        if (mediaPage != null && !back()) selectTab(Tab.APPS);
    }

    private void disconnectMedia() {
        var media = mediaPage;
        if (media == null) return;
        mediaPage = null;
        media.detached = true;
        if (media.recording != null) media.recording.setVisibility(View.GONE);
        if (media.watermark != null) root.removeView(media.watermark);
        var peer = media.rtc;
        if (peer != null && !media.roomPath.isEmpty()) peer.silence();
        media.resetReceivers();
        media.stopRingtone();
        if (media.refresh != null) badgeHandler.removeCallbacks(media.refresh);
        worker.execute(media::leave);
    }

    private record RemoteVideo(org.webrtc.VideoTrack track, org.webrtc.SurfaceViewRenderer renderer) {}

    private record MeetingSeat(int slot, String id) {}
    private record VideoSource(String caption, boolean featured) {}

    private final class MediaPage {
        final String roomPath;
        final java.util.Map<String, RemoteVideo> videos = new java.util.LinkedHashMap<>();
        final java.util.Map<String, org.webrtc.VideoTrack> tracks = new java.util.LinkedHashMap<>();
        List<JSONObject> people = List.of();
        final List<JSONObject> fixed = new ArrayList<>();
        final java.util.Map<String, VideoSource> sources = new java.util.LinkedHashMap<>();
        int slot, seats, page, restarts, failures, epoch;
        boolean polling, showVideos, restart, following;
        Button previous, next;
        TextView recording;
        LinearLayout videoPanel;
        volatile boolean detached;
        String session = "";
        String remotePath = "";
        String callId = "";
        boolean ringing;
        boolean active;
        volatile boolean muted;
        boolean mic;
        boolean camera;
        volatile WorkspaceMedia rtc;
        Runnable refresh;
        android.media.Ringtone ringtone;
        MeetingWatermark watermark;

        MediaPage(String roomPath) { this.roomPath = roomPath; }

        boolean large() { return seats > 20; }
        int videoCount() { return large() ? WorkspaceMedia.PAGE_SIZE + 1 : 2 * WorkspaceMedia.receiverCount(seats, slot); }
        int pageSize() { return WorkspaceMedia.PAGE_SIZE - fixed.size(); }

        void clearVideos() {
            showVideos = false;
            for (RemoteVideo video : videos.values()) {
                video.track().removeSink(video.renderer());
                video.renderer().release();
            }
            videos.clear();
            if (videoPanel != null) videoPanel.removeAllViews();
        }

        void resetReceivers() {
            epoch++;
            clearVideos();
            tracks.clear();
            people = List.of();
            fixed.clear();
            sources.clear();
        }

        List<JSONObject> visiblePeople() {
            var result = new ArrayList<>(fixed);
            int start = page * pageSize();
            if (start < people.size()) result.addAll(people.subList(start, Math.min(start + pageSize(), people.size())));
            return result;
        }

        List<MeetingSeat> subscriptions() {
            var selected = new ArrayList<MeetingSeat>();
            for (var person : visiblePeople()) {
                selected.add(new MeetingSeat(person.optInt("slot"), person.optString("id")));
            }
            return selected;
        }

        void offer() throws Exception {
            String sdp = rtc.offer();
            if (detached) throw new java.io.IOException("Meeting closed");
            var body = new JSONObject().put("sdp", sdp);
            if (large()) body.put("video_windows", WorkspaceMedia.PAGE_SIZE);
            JSONObject answer = client.request("POST", remotePath + "/offer", body);
            if (detached) throw new java.io.IOException("Meeting closed");
            rtc.accept(answer.getString("sdp"));
        }

        JSONObject meetingState(List<MeetingSeat> requested) throws Exception {
            var body = new JSONObject().put("mic", mic).put("camera", camera).put("screen", false);
            if (large()) {
                var slots = new JSONArray();
                for (var person : requested) slots.put(person.slot());
                body.put("subscriptions", slots);
            }
            if (restart || rtc.failed()) body.put("restart", true);
            return client.request("POST", remotePath + "/state", body);
        }

        JSONObject phoneCommand(String action, JSONObject fields) throws Exception {
            return client.request("POST", API + "sip/web", fields.put("session", session).put("action", action));
        }

        void closePeer() {
            if (rtc != null) { rtc.close(); rtc = null; }
        }

        void stopRingtone() {
            if (ringtone != null) { ringtone.stop(); ringtone = null; }
        }

        void leave() {
            closePeer();
            try {
                if (!remotePath.isEmpty()) client.request("DELETE", remotePath, null);
                else if (!session.isEmpty()) phoneCommand("stop", new JSONObject());
            } catch (Exception ignored) { /* Server session expires if the network was lost. */ }
            remotePath = "";
            session = "";
        }
    }

    private void navigate(Runnable next) {
        if (current != null) backStack.push(current);
        current = next;
        next.run();
    }

    private void openDrawer(Section section) {
        if (drawer != null || profile == null) return;
        var menu = new WorkspaceDrawer(activity, root, section.menuTitle, profile.optString("email"), this::dismissDrawer);
        drawer = menu;
        readMenu(section, menu);
    }

    private void readMenu(Section section, WorkspaceDrawer menu) {
        menu.clear();
        menu.message("Загрузка…");
        boolean loadCalendarPreferences = visibleCalendars == null;
        worker.execute(() -> {
            try {
                JSONObject data = switch (section) {
                    case CALENDAR -> calendarDirectory(loadCalendarPreferences);
                    case CHAT -> client.chatChannels();
                    default -> client.get(API + section.path);
                };
                activity.runOnUiThread(() -> {
                    if (drawer != menu) return;
                    menu.clear();
                    switch (section) {
                        case MAIL -> mailMenu(menu, data);
                        case CALENDAR -> calendarMenu(menu, data);
                        case CHAT -> chatMenu(menu, data);
                        case CONTACTS -> contactsMenu(menu, data);
                    }
                });
            } catch (Exception e) {
                activity.runOnUiThread(() -> {
                    if (drawer != menu) return;
                    menu.clear();
                    menu.message("Не удалось загрузить меню.");
                    if (e instanceof WorkspaceServer.Rejected rejected && rejected.status == 401) {
                        choose(this::signIn);
                    } else {
                        menu.entry("menu", "Повторить", "", "", false, () -> readMenu(section, menu));
                    }
                });
            }
        });
    }

    private void dismissDrawer() {
        boolean refreshCalendar = calendarVisibilityDirty;
        closeDrawer();
        if (refreshCalendar) calendar();
    }

    private void closeDrawer() {
        if (drawer == null) return;
        calendarVisibilityDirty = false;
        drawer.close();
        drawer = null;
    }

    private void choose(Runnable onSelected) {
        closeDrawer();
        onSelected.run();
    }

    private void sectionScreen(String title, Section section) {
        screen(title, false, true, section);
    }

    private void screen(String title, boolean navigation) {
        screen(title, navigation, true);
    }

    private void screen(String title, boolean navigation, boolean showTabs) {
        screen(title, navigation, showTabs, null);
    }

    private LinearLayout screen(String title, boolean navigation, boolean showTabs, Section section) {
        stopVoice();
        disconnectMedia();
        phonePanel = null;
        closeDrawer();
        revision++;
        badgeViews.clear();
        root.removeAllViews();
        var column = new LinearLayout(activity);
        column.setOrientation(LinearLayout.VERTICAL);
        column.setBackgroundColor(PAPER);
        var header = new LinearLayout(activity);
        header.setGravity(Gravity.CENTER_VERTICAL);
        header.setPadding(dp(14), dp(6), dp(16), dp(6));
        boolean showBack = navigation && !backStack.isEmpty();
        if (section != null) {
            header.addView(toolbarButton(section.menuTitle, "menu", () -> openDrawer(section)), toolbarButtonLayout());
        } else if (showBack) {
            header.addView(toolbarButton("Назад", "back", this::back), toolbarButtonLayout());
        } else if (profile != null) {
            header.addView(toolbarButton("Профиль", "profile", () -> navigate(this::account)), toolbarButtonLayout());
        }
        var heading = text(title, 23, INK);
        heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        heading.setAccessibilityHeading(true);
        header.addView(heading, new LinearLayout.LayoutParams(0, -2, 1));
        column.addView(header, new LinearLayout.LayoutParams(-1, -2));
        calendarBar = section == Section.CALENDAR ? new LinearLayout(activity) : null;
        if (calendarBar != null) {
            calendarBar.setOrientation(LinearLayout.VERTICAL);
            column.addView(calendarBar, new LinearLayout.LayoutParams(-1, -2));
        }
        var scroll = new ScrollView(activity);
        bodyScroll = scroll;
        scroll.setFillViewport(true);
        body = new LinearLayout(activity);
        body.setOrientation(LinearLayout.VERTICAL);
        body.setPadding(dp(16), dp(12), dp(16), dp(24));
        scroll.addView(body, new ScrollView.LayoutParams(-1, -2));
        column.addView(scroll, new LinearLayout.LayoutParams(-1, 0, 1));
        if (profile != null && showTabs) addNavigationBar(column);
        root.addView(column, new FrameLayout.LayoutParams(-1, -1));
        status = text("", 14, MUTED);
        status.setAccessibilityLiveRegion(View.ACCESSIBILITY_LIVE_REGION_POLITE);
        status.setVisibility(View.GONE);
        offlineLabel = text("Без сети · локальная копия", 13, MUTED);
        body.addView(offlineLabel);
        showConnection();
        body.addView(status);
        return header;
    }

    private Button toolbarButton(String description, String icon, Runnable click) {
        var button = new Button(activity);
        button.setContentDescription(description);
        button.setPadding(dp(12), 0, dp(12), 0);
        button.setStateListAnimator(null);
        button.setBackground(clickableSurface(SELECTED, 16));
        button.setCompoundDrawablesWithIntrinsicBounds(new WorkspaceIcon(icon, GREEN, dp(24)), null, null, null);
        button.setOnClickListener(v -> click.run());
        return button;
    }

    private LinearLayout.LayoutParams toolbarButtonLayout() {
        var params = new LinearLayout.LayoutParams(dp(48), dp(48));
        params.setMarginEnd(dp(10));
        return params;
    }

    private void addNavigationBar(LinearLayout column) {
        var divider = new View(activity);
        divider.setBackgroundColor(LINE);
        column.addView(divider, new LinearLayout.LayoutParams(-1, dp(1)));
        var bar = new LinearLayout(activity);
        bar.setBackgroundColor(Color.WHITE);
        bar.setPadding(dp(4), dp(5), dp(4), dp(6));
        for (Tab tab : Tab.values()) {
            boolean selected = tab == activeTab;
            var button = new Button(activity);
            button.setAllCaps(false);
            button.setGravity(Gravity.CENTER);
            button.setPadding(dp(2), dp(6), dp(2), dp(4));
            button.setMinWidth(0);
            button.setMinimumWidth(0);
            button.setMinHeight(dp(54));
            button.setText(tab.caption);
            button.setTextSize(11);
            button.setSingleLine();
            button.setAutoSizeTextTypeUniformWithConfiguration(9, 12, 1, android.util.TypedValue.COMPLEX_UNIT_SP);
            button.setSelected(selected);
            button.setTextColor(selected ? GREEN : MUTED);
            if (selected) button.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
            button.setCompoundDrawablesWithIntrinsicBounds(null, new WorkspaceIcon(tab.icon, selected ? GREEN : MUTED, dp(21)), null, null);
            button.setCompoundDrawablePadding(dp(4));
            button.setStateListAnimator(null);
            button.setBackground(clickableSurface(selected ? SELECTED : Color.WHITE, 16));
            button.setOnClickListener(v -> {
                if (tab != activeTab || !backStack.isEmpty()) selectTab(tab);
            });
            var params = new LinearLayout.LayoutParams(0, -1, 1);
            params.setMargins(dp(1), 0, dp(1), 0);
            View tabView = switch (tab) {
                case MAIL -> withBadge(button, tab.caption, Badge.MAIL);
                case CALENDAR -> withBadge(button, tab.caption, Badge.CALENDAR);
                case APPS -> withBadge(button, tab.caption, Badge.TASKS);
                case TODAY, CHAT -> button;
            };
            bar.addView(tabView, params);
        }
        column.addView(bar, new LinearLayout.LayoutParams(-1, -2));
    }

    private RippleDrawable clickableSurface(int color, int radius) {
        var shape = new GradientDrawable();
        shape.setColor(color);
        shape.setCornerRadius(dp(radius));
        return new RippleDrawable(ColorStateList.valueOf(0x2217664f), shape, null);
    }

    private EditText field(String label, int type) {
        var caption = text(label, 14, MUTED);
        body.addView(caption);
        var input = new EditText(activity);
        input.setId(View.generateViewId());
        caption.setLabelFor(input.getId());
        input.setInputType(type | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        input.setSingleLine((type & InputType.TYPE_TEXT_FLAG_MULTI_LINE) == 0);
        input.setSaveEnabled(false);
        input.setImeOptions(EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING);
        input.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence value, int start, int count, int after) {}
            @Override public void onTextChanged(CharSequence value, int start, int before, int count) {
                activity.onUserInteraction();
            }
            @Override public void afterTextChanged(android.text.Editable value) {}
        });
        input.setMinHeight(dp(52));
        input.setTextColor(INK);
        body.addView(input);
        return input;
    }

    private void action(String name, boolean primary, Runnable click) {
        var button = new Button(activity);
        button.setAllCaps(false);
        button.setMinHeight(dp(48));
        button.setText(name);
        button.setTextColor(primary ? Color.WHITE : GREEN);
        button.setStateListAnimator(null);
        button.setBackground(clickableSurface(primary ? GREEN : Color.WHITE, 16));
        button.setOnClickListener(v -> {
            if (v.isEnabled()) click.run();
        });
        body.addView(button, new LinearLayout.LayoutParams(-1, -2));
    }

    private void item(String title, String subtitle, Runnable click) {
        var row = new LinearLayout(activity);
        row.setOrientation(LinearLayout.VERTICAL);
        row.setPadding(dp(16), dp(12), dp(16), dp(12));
        row.setMinimumHeight(dp(54));
        var background = new GradientDrawable();
        background.setColor(Color.WHITE);
        background.setCornerRadius(dp(15));
        row.setBackground(background);
        var label = text(title, 16, INK);
        label.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        row.addView(label);
        if (!subtitle.isEmpty()) row.addView(text(subtitle, 14, MUTED));
        if (click != null) {
            row.setFocusable(true);
            row.setOnClickListener(v -> click.run());
        }
        var params = new LinearLayout.LayoutParams(-1, -2);
        params.topMargin = dp(7);
        body.addView(row, params);
    }

    private void paragraph(String text) {
        if (text.isEmpty()) return;
        var paragraph = text(text, 16, INK);
        paragraph.setPadding(0, dp(8), 0, dp(12));
        body.addView(paragraph);
    }

    private TextView text(String value, int size, int color) {
        var view = new TextView(activity);
        view.setText(value);
        view.setTextSize(size);
        view.setTextColor(color);
        return view;
    }

    private void list(String path, String key, Consumer<JSONObject> render) {
        load(path, data -> each(data, key, render));
    }

    private void each(JSONObject data, String key, Consumer<JSONObject> render) {
        JSONArray values = data.optJSONArray(key);
        if (values == null || values.length() == 0) {
            paragraph("Здесь пока пусто.");
            return;
        }
        for (int i = 0; i < values.length(); i++) {
            JSONObject item = values.optJSONObject(i);
            if (item != null) render.accept(item);
        }
    }

    private void load(String path, Consumer<JSONObject> render) {
        run(() -> client.get(path), render);
    }

    private <T> void run(java.util.concurrent.Callable<T> call, Consumer<T> render) {
        run(call, render, null);
    }

    private <T> void run(java.util.concurrent.Callable<T> call, Consumer<T> render, String unauthorizedMessage) {
        run(call, render, unauthorizedMessage, () -> {});
    }

    private <T> void run(java.util.concurrent.Callable<T> call, Consumer<T> render, String unauthorizedMessage, Runnable onError) {
        if (closed || Boolean.TRUE.equals(status.getTag())) return;
        int view = revision;
        status.setTag(true);
        notice("Загрузка…");
        disableActions(body, false);
        worker.execute(() -> {
            T data = null;
            Exception failure = null;
            try {
                data = call.call();
            } catch (Exception e) {
                failure = e;
            }
            T result = data;
            Exception error = failure;
            activity.runOnUiThread(() -> {
                if (closed || view != revision) return;
                status.setTag(false);
                notice("");
                disableActions(body, true);
                if (error == null) {
                    render.accept(result);
                    return;
                }
                onError.run();
                if (error instanceof WorkspaceClient.OfflineUnavailable) {
                    notice("Для этого действия или для первой загрузки данных нужен интернет.");
                } else if (error instanceof WorkspaceServer.Rejected rejected && rejected.status == 401) {
                    if (unauthorizedMessage != null) notice(unauthorizedMessage);
                    else signIn();
                } else if (error instanceof WorkspaceServer.Rejected rejected && rejected.status == 409) {
                    notice("Данные уже изменились на сервере. Откройте запись заново.");
                } else if (error instanceof WorkspaceServer.Rejected rejected && rejected.status == 403) {
                    notice("Этот раздел недоступен.");
                } else {
                    notice("Не удалось выполнить запрос.");
                }
            });
        });
    }

    private void disableActions(LinearLayout view, boolean enabled) {
        for (int i = 0; i < view.getChildCount(); i++) {
            View child = view.getChildAt(i);
            if (child instanceof Button || child.isClickable()) child.setEnabled(enabled);
        }
    }

    private void notice(String value) {
        status.setText(value);
        status.setVisibility(value.isEmpty() ? View.GONE : View.VISIBLE);
    }

    private static List<JSONObject> objects(JSONObject data, String key) {
        var result = new ArrayList<JSONObject>();
        JSONArray values = data.optJSONArray(key);
        if (values != null) {
            for (int i = 0; i < values.length(); i++) {
                JSONObject value = values.optJSONObject(i);
                if (value != null) result.add(value);
            }
        }
        return result;
    }

    private static JSONObject selected(List<JSONObject> options, String id, String defaultId) {
        JSONObject fallback = null;
        for (JSONObject option : options) {
            String candidate = option.optString("id");
            if (candidate.equals(id)) return option;
            if (candidate.equals(defaultId)) fallback = option;
        }
        return fallback != null ? fallback : options.isEmpty() ? null : options.get(0);
    }

    private enum Section {
        MAIL("Папки почты", "mail/mailboxes"), CALENDAR("Календари", "calendar/calendars"),
        CHAT("Меню чатов", null), CONTACTS("Адресные книги", "contacts/books");

        final String menuTitle;
        final String path;

        Section(String menuTitle, String path) {
            this.menuTitle = menuTitle;
            this.path = path;
        }
    }

    private enum ChatFilter {
        ALL("Все переписки"), DIRECT("Личные сообщения"), GROUP("Только каналы");

        final String caption;

        ChatFilter(String caption) {
            this.caption = caption;
        }
    }

    private static String value(JSONObject data, String key, String fallback) {
        String value = data.optString(key);
        return value.isEmpty() ? fallback : value;
    }

    private static String id(JSONObject data) { return Uri.encode(data.optString("id")); }

    private static String plain(String html) { return Html.fromHtml(html, Html.FROM_HTML_MODE_COMPACT).toString().trim(); }

    private static String date(String value) {
        try {
            return java.time.format.DateTimeFormatter.ofPattern("dd.MM.yyyy HH:mm")
                    .withZone(java.time.ZoneId.systemDefault()).format(Instant.parse(value));
        } catch (java.time.format.DateTimeParseException e) {
            return value;
        }
    }

    private int dp(int value) { return Math.round(value * activity.getResources().getDisplayMetrics().density); }

    private interface DataRequest { JSONObject get() throws Exception; }
    private record Module(String name, String icon, Runnable open) {}
    private record BadgeView(Button control, TextView counter, String caption, Badge kind) {}

    private enum Badge {
        MAIL("Непрочитанные письма"), CALENDAR("Приглашения и предложения, ожидающие ответа"),
        TASKS("Непрочитанные уведомления задач");

        final String description;

        Badge(String description) {
            this.description = description;
        }
    }

    private enum Tab {
        TODAY("Сегодня", "home"), MAIL("Почта", "mail"), CALENDAR("Календарь", "calendar"),
        CHAT("Чаты", "chat"), APPS("Меню", "apps");

        final String caption;
        final String icon;

        Tab(String caption, String icon) {
            this.caption = caption;
            this.icon = icon;
        }
    }
}
