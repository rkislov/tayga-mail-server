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
    private static final int INK = 0xff142e25;
    private static final int MUTED = 0xff465e54;
    private static final int GREEN = 0xff17664f;
    private static final int SELECTED = 0xffd9eee3;
    private static final int LINE = 0xffd7e3dc;
    private static final String API = "/api/v1/";
    private final WorkspaceActivity activity;
    private final FrameLayout root;
    private final ExecutorService worker;
    private final WorkspaceClient client;
    private final WorkspaceCalendar calendarView;
    private final EnrollmentVault calendarSettings;
    private final ArrayDeque<Runnable> backStack = new ArrayDeque<>();
    private final Handler badgeHandler = new Handler(Looper.getMainLooper());
    private final Runnable badgeRefresh = this::refreshBadges;
    private final EnumMap<Badge, Integer> badgeCounts = new EnumMap<>(Badge.class);
    private final List<BadgeView> badgeViews = new ArrayList<>();
    private LinearLayout body;
    private LinearLayout calendarBar;
    private ScrollView bodyScroll;
    private TextView status;
    private JSONObject profile;
    private Runnable current;
    private Tab activeTab = Tab.MAIL;
    private WorkspaceDrawer drawer;
    private String mailboxId = "";
    private Set<String> visibleCalendars;
    private boolean calendarVisibilityDirty;
    private String bookId = "";
    private ChatFilter chatFilter = ChatFilter.ALL;
    private int revision;
    private boolean closed;
    private boolean badgeLoading;

    NativeWorkspace(WorkspaceActivity activity, FrameLayout root, ExecutorService worker,
            EnrollmentVault.Enrollment enrollment) {
        this.activity = activity;
        this.root = root;
        this.worker = worker;
        client = new WorkspaceClient(activity, enrollment);
        calendarView = new WorkspaceCalendar(activity);
        calendarSettings = new EnrollmentVault(activity, "calendar-settings", false);
    }

    void open() {
        screen("Тайга", false);
        action("Повторить подключение", false, this::open);
        run(client::resume, account -> {
            if (account == null) signIn();
            else signedIn(account);
        });
    }

    void close() {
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

    void restore() {
        if (current != null) current.run();
    }

    boolean authenticated() {
        return profile != null;
    }

    private void signedIn(JSONObject account) {
        profile = account;
        activity.updateScreenCapture();
        selectTab(Tab.MAIL);
        queueBadgeRefresh(0);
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
        activity.updateScreenCapture();
        screen("Войти в Тайгу", false);
        EditText email = field("Корпоративная почта", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_EMAIL_ADDRESS);
        EditText password = field("Пароль", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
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

    private void applications() {
        screen("Приложения", false);
        appGroup("Совместная работа", java.util.List.of(
                new Module("Контакты", "contacts", this::contacts),
                new Module("Задачи", "tasks", this::tasks),
                new Module("Заметки", "notes", this::notes),
                new Module("Файлы", "files", () -> files("")),
                new Module("Поездки", "travel", this::travel)));
        var communications = new java.util.ArrayList<Module>();
        if (profile.optBoolean("can_use_meetings")) {
            communications.add(new Module("Встречи", "video", this::meetings));
        }
        var features = profile.optJSONObject("features");
        if (features != null && features.optBoolean("sip")) {
            communications.add(new Module("Телефон", "phone", this::phone));
        }
        if (!communications.isEmpty()) appGroup("Связь", communications);
        appGroup("Аккаунт", java.util.List.of(new Module("Профиль", "profile", this::account),
                new Module("Блокировка", "lock", activity::lockFromWorkspace)));
    }

    private void appGroup(String title, java.util.List<Module> apps) {
        var heading = text(title, 15, MUTED);
        heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        heading.setAccessibilityHeading(true);
        heading.setPadding(dp(6), dp(12), dp(6), dp(6));
        body.addView(heading);
        int rowHeight = dp(Math.max(94, Math.round(78 + 16 * activity.getResources().getConfiguration().fontScale)));
        for (int first = 0; first < apps.size(); first += 3) {
            var row = new LinearLayout(activity);
            body.addView(row, new LinearLayout.LayoutParams(-1, rowHeight));
            for (int column = 0; column < 3; column++) {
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
                tile.setTextSize(15);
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
        menu.entry("mail", "Расширенная почта", "", "", false,
                () -> choose(() -> moduleSession("mail", "")));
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
        load(API + "mail/messages/" + id(message), data -> {
            queueBadgeRefresh(0);
            paragraph(value(data, "from", ""));
            paragraph(value(data, "text", plain(data.optString("html"))));
            JSONArray attachments = data.optJSONArray("attachments");
            if (attachments != null && attachments.length() > 0) module("Вложения и формат письма", "mail", message.optString("id"));
        });
    }

    private void compose() {
        screen("Новое письмо", true, false);
        EditText to = field("Получатели через запятую", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_EMAIL_ADDRESS);
        EditText subject = field("Тема", InputType.TYPE_CLASS_TEXT);
        EditText message = field("Текст письма", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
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
                        Toast.makeText(activity, "Письмо отправлено.", Toast.LENGTH_SHORT).show();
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
        menu.entry("mail", "Приглашения и редактирование", "", "", false,
                () -> choose(() -> moduleSession("calendar", "")));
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
        String query = "?expand=true&from=" + Uri.encode(range.requestStart(zone).toString())
                + "&to=" + Uri.encode(range.requestEnd(zone).toString());
        run(() -> {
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
        }, data -> {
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
            if (data.optBoolean("incomplete")) notice("Часть событий не удалось загрузить.");
            calendarView.content(body, calendarBar, bodyScroll, events, this::calendar, this::openCalendarEvent,
                    allDay -> navigate(() -> {
                        screen("События на весь день", true);
                        for (var event : allDay) item(event.title(), event.calendar(), () -> openCalendarEvent(event));
                    }));
        });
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
            module("Открыть календарь с редактированием", "calendar");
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
        menu.heading("Настройки");
        menu.entry("contacts", "Оргструктура и редактирование", "", "", false,
                () -> choose(() -> moduleSession("contacts", "")));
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
        list(API + "contacts/books/" + id(book) + "/cards", "cards", contact -> item(
                value(contact, "fn", value(contact, "email", "Контакт")), contact.optString("email"),
                () -> navigate(() -> {
                    screen(value(contact, "fn", "Контакт"), true);
                    load(API + "contacts/cards/" + id(contact), data -> {
                        paragraph(value(data, "email", contact.optString("email")));
                        paragraph(value(data, "tel", contact.optString("tel")));
                        module(book.optBoolean("readonly") ? "Открыть контакты" : "Редактировать контакт",
                                "contacts", contact.optString("id"));
                    });
                })));
    }

    private void directory() {
        list(API + "directory", "users", user -> item(value(user, "name", user.optString("email")),
                user.optString("email"), null));
    }

    private void tasks() {
        screen("Задачи", true);
        action("Новая задача", true, () -> navigate(this::newTask));
        list(API + "tasks", "tasks", task -> item(task.optString("title"),
                (task.optBoolean("completed") ? "Выполнена" : "В работе") + " · " + task.optInt("percent_complete") + "%",
                () -> navigate(() -> taskDetail(task))));
        module("Назначения и история задач", "tasks");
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
        module("Открыть управление задачами", "tasks", task.optString("id"));
    }

    private void notes() {
        screen("Заметки", true);
        action("Новая заметка", true, () -> navigate(this::newNote));
        list(API + "notes", "notes", note -> item(value(note, "title", "Без названия"), date(note.optString("updated_at")),
                () -> navigate(() -> {
                    screen(value(note, "title", "Заметка"), true);
                    load(API + "notes/" + id(note), detail -> paragraph(plain(detail.optString("body_html"))));
                    module("Редактор заметки", "notes", note.optString("id"));
                })));
        module("Папки и форматирование заметок", "notes");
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
                    folder ? () -> navigate(() -> files(child)) : () -> moduleSession("files", child));
        });
        module("Файловые пространства и офис", "files");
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
        load(API + "chat/roster", data -> {
            List<JSONObject> contacts = objects(data, "roster");
            contacts.removeIf(contact -> switch (chatFilter) {
                case ALL -> false;
                case DIRECT -> contact.optBoolean("group");
                case GROUP -> !contact.optBoolean("group");
            });
            if (contacts.isEmpty()) paragraph("Переписок пока нет.");
            for (JSONObject contact : contacts) {
                item(chatName(contact), contact.optBoolean("group") ? "Канал" : contact.optString("jid"),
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
        List<JSONObject> contacts = objects(data, "roster");
        chatMenuGroup(menu, contacts, true, "Каналы");
        chatMenuGroup(menu, contacts, false, "Личные");
        menu.heading("Управление");
        menu.entry("chat", "Каналы и переписки", "", "", false,
                () -> choose(() -> moduleSession("chat", "")));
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
        return value(contact, "name", contact.optString("jid"));
    }

    private void conversation(JSONObject contact) {
        String jid = contact.optString("jid");
        screen(value(contact, "name", jid), true);
        module("Ответить и открыть OMEMO", "chat", jid);
        list(API + "chat/history?with=" + Uri.encode(jid) + "&limit=40", "messages", message -> {
            String text = message.optString("body");
            boolean encrypted = message.optBoolean("encrypted");
            if (encrypted || !text.isEmpty()) item(message.optString("from"),
                    encrypted ? "Зашифрованное сообщение" : text, null);
        });
    }

    private void meetings() {
        screen("Встречи и вебинары", true);
        module("Создать или открыть встречу", "meetings");
        list(API + "meetings", "rooms", room -> item(value(room, "title", "Встреча"), "",
                () -> moduleSession("meetings", room.optString("id"))));
    }

    private void phone() {
        screen("Телефон", true);
        module("Открыть рабочий телефон", "phone");
        list(API + "sip/directory", "entries", entry -> item(
                value(entry, "display_name", value(entry, "name", entry.optString("extension"))),
                entry.optString("extension"), null));
    }

    private void travel() {
        screen("Поездки", true);
        list(API + "travel", "candidates", trip -> {
            JSONObject ticket = trip.optJSONObject("ticket");
            if (ticket == null) return;
            String route = value(ticket, "origin", "—") + " → " + value(ticket, "destination", "—");
            item(route, ticket.optString("number") + " · " + ticket.optString("departure"), null);
        });
        module("Открыть настройки поездок", "profile");
    }

    private void account() {
        screen("Профиль", true);
        paragraph(profile.optString("display_name"));
        paragraph(profile.optString("email"));
        action("Заблокировать Тайгу", false, activity::lockFromWorkspace);
        module("Настройки аккаунта", "profile");
        module("Почтовые фильтры", "filters");
        action("Выйти из аккаунта", false, () -> run(() -> {
            client.logout();
            return new JSONObject();
        }, ignored -> {
            backStack.clear();
            current = null;
            profile = null;
            signIn();
        }));
    }

    private void module(String caption, String name) {
        module(caption, name, "");
    }

    private void module(String caption, String name, String item) {
        action(caption, false, () -> moduleSession(name, item));
    }

    private void moduleSession(String name, String item) {
        run(() -> client.request("POST", API + "android/module-session", new JSONObject()),
                pair -> activity.showModule(name, item, pair));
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
                JSONObject data = section == Section.CALENDAR ? calendarDirectory(loadCalendarPreferences) :
                        client.get(API + section.path);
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

    private void screen(String title, boolean navigation, boolean showTabs, Section section) {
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
        body.addView(status);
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
        bar.setPadding(dp(10), dp(5), dp(10), dp(6));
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
            button.setTextSize(13);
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
            params.setMargins(dp(3), 0, dp(3), 0);
            View tabView = switch (tab) {
                case MAIL -> withBadge(button, tab.caption, Badge.MAIL);
                case CALENDAR -> withBadge(button, tab.caption, Badge.CALENDAR);
                case APPS -> withBadge(button, tab.caption, Badge.TASKS);
                case CHAT -> button;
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
        button.setBackgroundTintList(ColorStateList.valueOf(primary ? GREEN : Color.WHITE));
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

    private void run(DataRequest call, Consumer<JSONObject> render) {
        run(call, render, null);
    }

    private void run(DataRequest call, Consumer<JSONObject> render, String unauthorizedMessage) {
        if (closed || Boolean.TRUE.equals(status.getTag())) return;
        int view = revision;
        status.setTag(true);
        notice("Загрузка…");
        disableActions(body, false);
        worker.execute(() -> {
            JSONObject data = null;
            Exception failure = null;
            try {
                data = call.get();
            } catch (Exception e) {
                failure = e;
            }
            JSONObject result = data;
            Exception error = failure;
            activity.runOnUiThread(() -> {
                if (closed || view != revision) return;
                status.setTag(false);
                notice("");
                disableActions(body, true);
                if (error == null) {
                    render.accept(result);
                } else if (error instanceof WorkspaceServer.Rejected rejected && rejected.status == 401) {
                    if (unauthorizedMessage != null) notice(unauthorizedMessage);
                    else signIn();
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
        CHAT("Меню чатов", "chat/roster"), CONTACTS("Адресные книги", "contacts/books");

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
        MAIL("Почта", "mail"), CALENDAR("Календарь", "calendar"),
        CHAT("Чат", "chat"), APPS("Приложения", "apps");

        final String caption;
        final String icon;

        Tab(String caption, String icon) {
            this.caption = caption;
            this.icon = icon;
        }
    }
}
