package main

import "testing"

func TestCalendarLabels(t *testing.T) {
	for _, tt := range []struct {
		name, display string
		shared        bool
		want          string
	}{
		{"default", "Calendar", false, "Календарь"},
		{"personal", "Personal calendar", false, "Личный календарь"},
		{"work", "Work calendar", false, "Рабочий календарь"},
		{"work", "Work calendar · Анна · Отдел", true, "Рабочий календарь · Анна · Отдел"},
		{"personal", "Personal calendar · Борис", true, "Личный календарь · Борис"},
		{"personal", "", false, "Личный календарь"},
		{"work", "Проекты", false, "Проекты"},
		{"work", "Work calendar · план", false, "Work calendar · план"},
		{"custom", "Personal calendar", false, "Personal calendar"},
	} {
		c := calendarInfo{ID: "test", Name: tt.name, Display: tt.display, Shared: tt.shared}
		if got := c.label(); got != tt.want {
			t.Errorf("%+v => %q, want %q", c, got, tt.want)
		}
		data := c.propertiesPayload(tt.want, "Описание")
		if _, changed := data["display_name"]; changed || data["description"] != "Описание" {
			t.Errorf("unexpected PATCH for %+v: %v", c, data)
		}
	}
	for _, c := range []calendarInfo{{}, {ID: "1", Name: "work", Display: "Work calendar"}} {
		if got := c.propertiesPayload("  Календарь  ", "")["display_name"]; got != "Календарь" {
			t.Errorf("create or rename: %q", got)
		}
	}
}
