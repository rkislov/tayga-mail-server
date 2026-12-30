// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRecordingMinutesClassifier(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	tool := filepath.Join(t.TempDir(), "classify")
	lines := []speechLine{{1, 3300, "a", "переходим на новый тариф"}, {5000, 6900, "b", "Анна должна согласовать проект до среды"}, {9000, 11000, "b", "поручаю Анне подготовить смету до пятницы"}, {12000, 13500, "a", "предлагаю перенести запуск"}}
	names := map[string]string{"a": "Анна", "b": "Пётр"}
	job := &recordJob{store: &recordStore{classifier: tool}}
	for _, tc := range []struct {
		out string
		ok  bool
	}{
		{`["decision","task","other","decision"]`, true},
		{`["decision"]`, false},
		{`["decision","task","task","unknown"]`, false},
		{"invalid", false},
	} {
		if err := os.WriteFile(tool, []byte("#!/bin/sh\nread -r input || true\ncase \"$input\" in *Пётр*) exit 7;; esac\nprintf '%s' '"+tc.out+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		_, doc := namedDocuments(context.Background(), job, lines, names, "")
		if strings.Contains(doc, "сводка ИИ") != tc.ok || strings.Contains(doc, "на новый тариф") != tc.ok || strings.Contains(doc, "Ответственный — Анна. Срок — до среды.") != tc.ok || strings.Contains(doc, "предлагаю перенести") || !strings.Contains(doc, "Ответственный — Анна. Срок — до пятницы.") {
			t.Fatal(doc)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if classifyArchive(ctx, tool, []minuteRow{{"проверка", 0}}) != nil {
		t.Fatal("cancelled")
	}
	if _, err := openRecordStore(Options{RecordClassifier: tool}); err == nil {
		t.Fatal("speech must be enabled")
	}
}

func TestArchiveClassifierKeepsEndOfLongMeeting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	rows := make([]minuteRow, 2500)
	for i := range rows {
		rows[i].text = "обычная реплика"
	}
	rows[0].text = "начало"
	rows[len(rows)-1].text = "завершение"
	tool := filepath.Join(t.TempDir(), "classify")
	// The argument order must survive sampling, including the final item.
	script := `#!/bin/sh
IFS= read -r rows || true
case "$rows" in
  '["начало",'*',"завершение"]') ;;
  *) exit 2 ;;
esac
printf '%s' '["decision",` + strings.Repeat(`"other",`, 1022) + `"task"]'
`
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	got := classifyArchive(context.Background(), tool, rows)
	if len(got) != 2 || got[0].Kind != "decision" || got[len(rows)-1].Kind != "task" {
		t.Fatalf("unexpected selections %v", got)
	}
}
