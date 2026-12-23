package ru.tayga.workspace;

import android.content.res.ColorStateList;
import android.graphics.Canvas;
import android.graphics.Color;
import android.graphics.Paint;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.RippleDrawable;
import android.text.TextUtils;
import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import java.time.Instant;
import java.time.LocalDate;
import java.time.ZoneId;
import java.time.format.DateTimeFormatter;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.function.Consumer;
import org.json.JSONObject;

final class WorkspaceCalendar {
    private static final int PAPER = 0xfff1f7f3;
    private static final int INK = 0xff172e2a;
    private static final int MUTED = 0xff536963;
    private static final int GREEN = 0xff106955;
    private static final int SELECTED = 0xffe1f1ea;
    private static final int LINE = 0xffe0eae6;
    private static final int AXIS_DP = 38;
    private static final int HOUR_DP = 48;
    private static final Locale RU = Locale.forLanguageTag("ru");
    private static final DateTimeFormatter MONTH = DateTimeFormatter.ofPattern("LLLL yyyy", RU);
    private static final DateTimeFormatter DAY = DateTimeFormatter.ofPattern("d MMMM", RU);
    private static final DateTimeFormatter WEEKDAY = DateTimeFormatter.ofPattern("EE", RU);
    private static final DateTimeFormatter CLOCK = DateTimeFormatter.ofPattern("HH:mm", RU);
    private final WorkspaceActivity activity;
    private CalendarPeriod.Mode mode = CalendarPeriod.Mode.MONTH;
    private LocalDate anchor = LocalDate.now();

    void today() { anchor = LocalDate.now(); mode = CalendarPeriod.Mode.DAY; }

    record Event(JSONObject data, CalendarPeriod.EventTime time, int color, String calendar) {
        String title() {
            String title = data.optString("summary");
            return title.trim().isEmpty() ? "Событие" : title;
        }
    }

    WorkspaceCalendar(WorkspaceActivity activity) {
        this.activity = activity;
    }

    CalendarPeriod.Range range() {
        return mode.range(anchor);
    }

    void controls(LinearLayout bar, Runnable change) {
        var modes = new LinearLayout(activity);
        modes.setPadding(dp(13), 0, dp(13), 0);
        for (CalendarPeriod.Mode option : CalendarPeriod.Mode.values()) {
            var button = button(option.caption, option == mode);
            button.setOnClickListener(v -> {
                if (option != mode) {
                    mode = option;
                    change.run();
                }
            });
            var weight = new LinearLayout.LayoutParams(0, -2, 1);
            weight.setMargins(dp(2), 0, dp(2), 0);
            modes.addView(button, weight);
        }
        bar.addView(modes);
        var period = new LinearLayout(activity);
        period.setGravity(Gravity.CENTER_VERTICAL);
        period.setPadding(dp(13), dp(6), dp(13), dp(5));
        period.addView(periodButton("Предыдущий период", "previous", () -> {
            anchor = mode.move(anchor, -1);
            change.run();
        }), new LinearLayout.LayoutParams(dp(42), dp(44)));
        TextView heading = text(periodLabel(), 16, INK);
        heading.setPadding(dp(8), 0, dp(5), 0);
        heading.setAccessibilityHeading(true);
        heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        period.addView(heading, new LinearLayout.LayoutParams(0, -2, 1));
        var today = button("Сегодня", false);
        today.setOnClickListener(v -> {
            anchor = LocalDate.now();
            change.run();
        });
        period.addView(today);
        period.addView(periodButton("Следующий период", "next", () -> {
            anchor = mode.move(anchor, 1);
            change.run();
        }), new LinearLayout.LayoutParams(dp(42), dp(44)));
        bar.addView(period);
    }

    void content(LinearLayout body, LinearLayout bar, ScrollView scroll, List<Event> events,
            Runnable reload, Consumer<Event> open, Consumer<List<Event>> openAllDay) {
        var days = new ArrayList<LocalDate>();
        CalendarPeriod.Range range = range();
        for (LocalDate day = range.start(); day.isBefore(range.end()); day = day.plusDays(1)) days.add(day);
        switch (mode) {
            case MONTH -> body.addView(month(days, events, reload, open));
            case LIST -> body.addView(agenda(days, events, open, true));
            case DAY, WEEK -> timeline(body, bar, scroll, days, events, open, openAllDay);
        }
    }

    private LinearLayout month(List<LocalDate> days, List<Event> events, Runnable reload, Consumer<Event> open) {
        var month = vertical();
        month.setBackground(surface(Color.WHITE, 16));
        fillMonth(month, days, events, reload, open);
        return month;
    }

    private void fillMonth(LinearLayout month, List<LocalDate> days, List<Event> events,
            Runnable reload, Consumer<Event> open) {
        month.removeAllViews();
        var weekdays = new LinearLayout(activity);
        for (int index = 0; index < 7; index++) {
            var label = text(weekday(days.get(index)), 12, MUTED);
            label.setGravity(Gravity.CENTER);
            weekdays.addView(label, new LinearLayout.LayoutParams(0, dp(32), 1));
        }
        month.addView(weekdays);
        var details = vertical();
        for (int first = 0; first < days.size(); first += 7) {
            var row = new LinearLayout(activity);
            for (int index = first; index < first + 7; index++) {
                LocalDate day = days.get(index);
                List<Event> entries = eventsOn(events, day);
                var tile = monthTile(day, entries, day.equals(anchor));
                tile.setOnClickListener(v -> {
                    boolean sameMonth = day.getYear() == anchor.getYear() && day.getMonth() == anchor.getMonth();
                    anchor = day;
                    if (!sameMonth) {
                        reload.run();
                    } else {
                        fillMonth(month, days, events, reload, open);
                    }
                });
                row.addView(tile, new LinearLayout.LayoutParams(0, dp(39), 1));
            }
            month.addView(row);
        }
        details.setPadding(dp(8), dp(14), dp(8), dp(10));
        details.addView(agenda(List.of(anchor), events, open, false));
        month.addView(details);
    }

    private LinearLayout monthTile(LocalDate day, List<Event> entries, boolean current) {
        var tile = vertical();
        tile.setGravity(Gravity.CENTER);
        tile.setFocusable(true);
        tile.setSelected(current);
        tile.setContentDescription(DAY.format(day) + ", " + eventCount(entries.size()));
        tile.setBackground(touchSurface(current ? SELECTED : Color.WHITE, 12));
        var dayLabel = text(String.valueOf(day.getDayOfMonth()), 15, day.getMonth() == anchor.getMonth() ? INK : MUTED);
        dayLabel.setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO);
        if (current || day.equals(LocalDate.now())) dayLabel.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        tile.addView(dayLabel);
        var dots = new LinearLayout(activity);
        dots.setGravity(Gravity.CENTER);
        for (int i = 0; i < Math.min(entries.size(), 3); i++) {
            var dot = new View(activity);
            dot.setBackground(surface(entries.get(i).color(), 4));
            var params = new LinearLayout.LayoutParams(dp(4), dp(4));
            params.setMargins(dp(2), 0, dp(2), 0);
            dots.addView(dot, params);
        }
        tile.addView(dots, new LinearLayout.LayoutParams(-1, dp(7)));
        return tile;
    }

    private LinearLayout agenda(List<LocalDate> days, List<Event> events, Consumer<Event> open, boolean omitEmpty) {
        var list = vertical();
        boolean anyDay = false;
        for (LocalDate date : days) {
            List<Event> entries = eventsOn(events, date);
            if (omitEmpty && entries.isEmpty()) continue;
            anyDay = true;
            var heading = text(weekday(date) + " · " + DAY.format(date), 15, MUTED);
            heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
            heading.setAccessibilityHeading(true);
            heading.setPadding(dp(8), dp(10), dp(8), dp(5));
            list.addView(heading);
            if (entries.isEmpty()) {
                var empty = text("Событий нет", 14, MUTED);
                empty.setPadding(dp(8), dp(8), dp(8), dp(12));
                list.addView(empty);
            }
            for (Event event : entries) {
                var row = new LinearLayout(activity);
                row.setGravity(Gravity.CENTER_VERTICAL);
                row.setMinimumHeight(dp(55));
                row.setPadding(dp(12), dp(8), dp(10), dp(8));
                row.setFocusable(true);
                row.setScreenReaderFocusable(true);
                row.setBackground(touchSurface(tint(event.color()), 11));
                var strip = new View(activity);
                strip.setBackground(surface(event.color(), 3));
                row.addView(strip, new LinearLayout.LayoutParams(dp(3), dp(33)));
                var labels = vertical();
                labels.setPadding(dp(10), 0, 0, 0);
                labels.addView(text(event.title(), 15, INK));
                String detail = event.time().allDay() ? "Весь день" : when(event);
                if (!event.calendar().isEmpty()) detail += " · " + event.calendar();
                labels.addView(text(detail, 12, MUTED));
                row.addView(labels, new LinearLayout.LayoutParams(0, -2, 1));
                row.setOnClickListener(v -> open.accept(event));
                var params = new LinearLayout.LayoutParams(-1, -2);
                params.bottomMargin = dp(4);
                list.addView(row, params);
            }
        }
        if (!anyDay) {
            var empty = text("В этом периоде нет событий", 15, MUTED);
            empty.setPadding(dp(8), dp(16), dp(8), dp(10));
            list.addView(empty);
        }
        return list;
    }

    private void timeline(LinearLayout body, LinearLayout bar, ScrollView scroll, List<LocalDate> days,
            List<Event> events, Consumer<Event> open, Consumer<List<Event>> openAllDay) {
        var headers = new LinearLayout(activity);
        headers.setPadding(dp(16 + AXIS_DP), dp(4), dp(16), dp(3));
        boolean single = days.size() == 1;
        for (LocalDate day : days) {
            var label = text(single ? weekday(day) + " · " + DAY.format(day) : weekday(day) + " " + day.getDayOfMonth(),
                    single ? 15 : 12, INK);
            label.setGravity(Gravity.CENTER);
            if (day.equals(LocalDate.now())) {
                label.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
                label.setBackground(surface(SELECTED, 10));
            }
            headers.addView(label, new LinearLayout.LayoutParams(0, dp(34), 1));
        }
        bar.addView(headers);
        allDayBand(bar, days, events, open, openAllDay);

        int hourHeight = dp(HOUR_DP);
        var lanes = new LinearLayout(activity);
        lanes.setBaselineAligned(false);
        var axis = vertical();
        for (int hour = 0; hour < 24; hour++) {
            var label = text(String.format(RU, "%02d:00", hour), 10, MUTED);
            label.setGravity(Gravity.TOP | Gravity.START);
            axis.addView(label, new LinearLayout.LayoutParams(-1, hourHeight));
        }
        lanes.addView(axis, new LinearLayout.LayoutParams(dp(AXIS_DP), hourHeight * 24));

        int firstMinute = 8 * 60;
        for (LocalDate day : days) {
            var column = new FrameLayout(activity);
            column.setBackgroundColor(Color.WHITE);
            column.addView(new HourLines(hourHeight), new FrameLayout.LayoutParams(-1, -1));
            List<Event> timed = eventsOn(events, day);
            timed.removeIf(event -> event.time().allDay());
            var positioned = CalendarPeriod.place(timed, event -> {
                var slots = event.time().slots(day, ZoneId.systemDefault());
                return new CalendarPeriod.Slots(slots.begin(), Math.min(1440, Math.max(slots.finish(), slots.begin() + 22)));
            });
            for (var entry : positioned) firstMinute = Math.min(firstMinute, entry.slots().begin());
            column.addOnLayoutChangeListener((view, left, top, right, bottom, oldLeft, oldTop, oldRight, oldBottom) -> {
                if (right - left != oldRight - oldLeft && right > left) {
                    column.post(() -> placeEvents(column, positioned, hourHeight, single, open));
                }
            });
            lanes.addView(column, new LinearLayout.LayoutParams(0, hourHeight * 24, 1));
        }
        body.addView(lanes);
        int startHour = Math.max(0, firstMinute / 60 - 1);
        scroll.post(() -> scroll.scrollTo(0, startHour * hourHeight));
    }

    private void allDayBand(LinearLayout bar, List<LocalDate> days, List<Event> events,
            Consumer<Event> open, Consumer<List<Event>> openAllDay) {
        var byDay = new ArrayList<List<Event>>(days.size());
        boolean present = false;
        for (LocalDate day : days) {
            var dayEvents = eventsOn(events, day);
            dayEvents.removeIf(event -> !event.time().allDay());
            byDay.add(dayEvents);
            if (!dayEvents.isEmpty()) present = true;
        }
        if (!present) return;
        var band = new LinearLayout(activity);
        band.setPadding(dp(16), 0, dp(16), dp(5));
        var heading = text("Весь\nдень", 10, MUTED);
        band.addView(heading, new LinearLayout.LayoutParams(dp(AXIS_DP), -2));
        for (int i = 0; i < byDay.size(); i++) {
            List<Event> allDay = byDay.get(i);
            var column = vertical();
            if (!allDay.isEmpty()) {
                Event first = allDay.get(0);
                var label = text(allDay.size() > 1 ? allDay.size() + " событий" : first.title(), 11, INK);
                label.setPadding(dp(4), dp(3), dp(4), dp(3));
                label.setMaxLines(2);
                label.setEllipsize(TextUtils.TruncateAt.END);
                label.setBackground(touchSurface(tint(first.color()), 5));
                label.setFocusable(true);
                label.setOnClickListener(v -> {
                    if (allDay.size() == 1) open.accept(first);
                    else openAllDay.accept(allDay);
                });
                column.addView(label);
            }
            band.addView(column, new LinearLayout.LayoutParams(0, -2, 1));
        }
        bar.addView(band);
    }

    private void placeEvents(FrameLayout column, List<CalendarPeriod.Positioned<Event>> events, int hour,
            boolean single, Consumer<Event> open) {
        if (column.getChildCount() > 1) column.removeViews(1, column.getChildCount() - 1);
        for (var entry : events) {
            Event event = entry.value();
            int x = column.getWidth() * entry.lane() / entry.lanes();
            int right = column.getWidth() * (entry.lane() + 1) / entry.lanes();
            int y = entry.slots().begin() * hour / 60;
            int bottom = entry.slots().finish() * hour / 60;
            var label = text(event.title(), single ? 14 : 11, INK);
            label.setPadding(dp(single ? 8 : 3), dp(3), dp(2), 0);
            label.setMaxLines(2);
            label.setEllipsize(TextUtils.TruncateAt.END);
            label.setFocusable(true);
            label.setContentDescription(event.title() + ", " + when(event));
            label.setBackground(touchSurface(tint(event.color()), 6));
            label.setOnClickListener(v -> open.accept(event));
            var rect = new FrameLayout.LayoutParams(Math.max(1, right - x - dp(2)), Math.max(1, bottom - y - dp(1)));
            rect.leftMargin = x + dp(1);
            rect.topMargin = y;
            column.addView(label, rect);
        }
    }

    private String periodLabel() {
        CalendarPeriod.Range range = range();
        return switch (mode) {
            case DAY -> DAY.format(anchor) + " " + anchor.getYear();
            case MONTH -> MONTH.format(anchor);
            case WEEK, LIST -> DAY.format(range.start()) + " – " + DAY.format(range.end().minusDays(1));
        };
    }

    private String when(Event event) {
        var zone = ZoneId.systemDefault();
        return CLOCK.format(event.time().start().atZone(zone)) + " – " + CLOCK.format(event.time().end().atZone(zone));
    }

    private List<Event> eventsOn(List<Event> events, LocalDate day) {
        var matches = new ArrayList<Event>();
        for (Event event : events) if (event.time().on(day, ZoneId.systemDefault())) matches.add(event);
        return matches;
    }

    static int color(String source, String calendarId) {
        if (source.matches("#[0-9a-fA-F]{6}")) return Color.parseColor(source);
        int[] colors = {GREEN, 0xff385f91, 0xff83526c, 0xff866121, 0xff526d3e};
        return colors[Math.floorMod(calendarId.hashCode(), colors.length)];
    }

    private static int tint(int color) {
        return Color.rgb((Color.red(color) + 4 * 255) / 5,
                (Color.green(color) + 4 * 255) / 5, (Color.blue(color) + 4 * 255) / 5);
    }

    private static String weekday(LocalDate day) {
        return WEEKDAY.format(day).replace(".", "");
    }

    private static String eventCount(int count) {
        if (count % 100 >= 11 && count % 100 <= 14) return count + " событий";
        return count + switch (count % 10) {
            case 1 -> " событие";
            case 2, 3, 4 -> " события";
            default -> " событий";
        };
    }

    private Button periodButton(String description, String icon, Runnable click) {
        var button = button("", false);
        button.setContentDescription(description);
        button.setPadding(dp(10), 0, dp(10), 0);
        button.setCompoundDrawablesWithIntrinsicBounds(new WorkspaceIcon(icon, GREEN, dp(20)), null, null, null);
        button.setOnClickListener(v -> click.run());
        return button;
    }

    private Button button(String title, boolean selected) {
        var button = new Button(activity);
        button.setAllCaps(false);
        button.setText(title);
        button.setTextSize(13);
        button.setTextColor(selected ? GREEN : INK);
        button.setSelected(selected);
        button.setMinWidth(0);
        button.setMinimumWidth(0);
        button.setMinHeight(dp(44));
        button.setPadding(dp(3), dp(5), dp(3), dp(5));
        button.setBackground(touchSurface(selected ? SELECTED : PAPER, 12));
        button.setStateListAnimator(null);
        return button;
    }

    private LinearLayout vertical() {
        var result = new LinearLayout(activity);
        result.setOrientation(LinearLayout.VERTICAL);
        return result;
    }

    private TextView text(String content, int size, int color) {
        var text = new TextView(activity);
        text.setText(content);
        text.setTextSize(size);
        text.setTextColor(color);
        return text;
    }

    private GradientDrawable surface(int color, int radius) {
        var shape = new GradientDrawable();
        shape.setColor(color);
        shape.setCornerRadius(dp(radius));
        return shape;
    }

    private RippleDrawable touchSurface(int color, int radius) {
        return new RippleDrawable(ColorStateList.valueOf(0x2217664f),
                surface(color, radius), surface(Color.WHITE, radius));
    }

    private int dp(int value) {
        return Math.round(value * activity.getResources().getDisplayMetrics().density);
    }

    private final class HourLines extends View {
        private final int hour;
        private final Paint stroke = new Paint();

        HourLines(int hour) {
            super(activity);
            this.hour = hour;
            stroke.setColor(LINE);
            setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO);
        }

        @Override protected void onDraw(Canvas canvas) {
            super.onDraw(canvas);
            canvas.drawLine(0, 0, 0, getHeight(), stroke);
            for (int y = 0; y < getHeight(); y += hour) canvas.drawLine(0, y, getWidth(), y, stroke);
        }
    }
}
