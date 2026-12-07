package ru.tayga.workspace;

import java.time.DayOfWeek;
import java.time.Instant;
import java.time.LocalDate;
import java.time.LocalTime;
import java.time.ZoneId;
import java.time.ZoneOffset;
import java.time.temporal.TemporalAdjusters;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.List;

final class CalendarPeriod {
    enum Mode {
        DAY("День"), WEEK("Неделя"), MONTH("Месяц"), LIST("Список");

        final String caption;

        Mode(String caption) {
            this.caption = caption;
        }

        Range range(LocalDate day) {
            return switch (this) {
                case DAY -> new Range(day, day.plusDays(1));
                case WEEK -> {
                    LocalDate monday = mondayOf(day);
                    yield new Range(monday, monday.plusWeeks(1));
                }
                case MONTH -> {
                    LocalDate first = mondayOf(day.withDayOfMonth(1));
                    yield new Range(first, first.plusWeeks(6));
                }
                case LIST -> new Range(day, day.plusDays(30));
            };
        }

        LocalDate move(LocalDate day, int step) {
            return switch (this) {
                case DAY -> day.plusDays(step);
                case WEEK -> day.plusWeeks(step);
                case MONTH -> day.plusMonths(step);
                case LIST -> day.plusDays(30L * step);
            };
        }
    }

    record Range(LocalDate start, LocalDate end) {
        Instant requestStart(ZoneId zone) { return start.minusDays(1).atStartOfDay(zone).toInstant(); }
        Instant requestEnd(ZoneId zone) { return end.plusDays(1).atStartOfDay(zone).toInstant(); }
    }

    record EventTime(Instant start, Instant end, boolean allDay) {
        boolean on(LocalDate date, ZoneId zone) {
            if (allDay) {
                // DATE values are serialized as UTC dates by the calendar API.
                LocalDate first = start.atZone(ZoneOffset.UTC).toLocalDate();
                LocalDate last = end.atZone(ZoneOffset.UTC).toLocalDate();
                if (!last.isAfter(first)) last = first.plusDays(1);
                return !date.isBefore(first) && date.isBefore(last);
            }
            Instant dayStart = date.atStartOfDay(zone).toInstant();
            Instant dayEnd = date.plusDays(1).atStartOfDay(zone).toInstant();
            if (!end.isAfter(start)) return !start.isBefore(dayStart) && start.isBefore(dayEnd);
            return start.isBefore(dayEnd) && end.isAfter(dayStart);
        }

        Slots slots(LocalDate date, ZoneId zone) {
            Instant first = date.atStartOfDay(zone).toInstant();
            Instant last = date.plusDays(1).atStartOfDay(zone).toInstant();
            int begin = start.isBefore(first) ? 0 : minutes(start.atZone(zone).toLocalTime());
            int finish = end.isBefore(last) ? minutes(end.atZone(zone).toLocalTime()) : 1440;
            return new Slots(begin, Math.max(begin + 1, finish));
        }
    }

    record Slots(int begin, int finish) {}

    record Positioned<T>(T value, Slots slots, int lane, int lanes) {}

    static <T> List<Positioned<T>> place(List<T> events, java.util.function.Function<T, Slots> getSlots) {
        var ordered = new ArrayList<>(events);
        ordered.sort(Comparator.comparingInt(event -> getSlots.apply(event).begin()));
        var result = new ArrayList<Positioned<T>>();
        var activeLanes = new ArrayList<Integer>();
        int groupStart = 0;
        int groupEnd = -1;
        for (T event : ordered) {
            Slots slots = getSlots.apply(event);
            if (slots.begin() >= groupEnd && !activeLanes.isEmpty()) {
                finishGroup(result, groupStart, activeLanes.size());
                groupStart = result.size();
                groupEnd = -1;
                activeLanes.clear();
            }
            int lane = 0;
            while (lane < activeLanes.size() && activeLanes.get(lane) > slots.begin()) lane++;
            if (lane == activeLanes.size()) activeLanes.add(slots.finish());
            else activeLanes.set(lane, slots.finish());
            result.add(new Positioned<>(event, slots, lane, 0));
            groupEnd = Math.max(groupEnd, slots.finish());
        }
        finishGroup(result, groupStart, activeLanes.size());
        return result;
    }

    private static <T> void finishGroup(List<Positioned<T>> result, int start, int lanes) {
        for (int i = start; i < result.size(); i++) {
            Positioned<T> item = result.get(i);
            result.set(i, new Positioned<>(item.value(), item.slots(), item.lane(), lanes));
        }
    }

    private static LocalDate mondayOf(LocalDate date) {
        return date.with(TemporalAdjusters.previousOrSame(DayOfWeek.MONDAY));
    }

    private static int minutes(LocalTime time) {
        return time.getHour() * 60 + time.getMinute();
    }
}
