// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestMinuteEvidence(t *testing.T) {
	people := participantNames(map[string]string{"a": "Анна", "b": "Борис", "v": "Виктор"})
	for _, tc := range []struct {
		text       string
		choice     minuteChoice
		section    int
		owner, due string
	}{
		{"сегодня мы проверяем качество звука на встрече решили провести проверку в пятницу", minuteChoice{}, decisionSection, "", "в пятницу"},
		{"поручаю Анне подготовить отчёт до пятницы", minuteChoice{Kind: "task", Owner: "Виктор", Due: "до среды"}, taskSection, "Анна", "до пятницы"},
		{"Борис подготовит список участников до среды", minuteChoice{}, taskSection, "Борис", "до среды"},
		{"я проверю журнал до пятнадцатого марта", minuteChoice{}, taskSection, "автор реплики", "до пятнадцатого марта"},
		{"беру на себя согласование до пятницы в 16:00", minuteChoice{Kind: "task", Due: "до пятницы"}, taskSection, "автор реплики", "до пятницы в 16:00"},
		{"если получится я подготовлю смету", minuteChoice{Kind: "task"}, -1, "", ""},
		{"я не беру на себя согласование", minuteChoice{Kind: "task"}, -1, "", ""},
		{"прошу Бориса связаться с Анной до вторника", minuteChoice{}, taskSection, "Борис", "до вторника"},
		{"прошу Анну отправить отчёт до завтра", minuteChoice{Kind: "task", Owner: "Анну"}, taskSection, "Анна", "до завтра"},
		{"нужно обновить текст на следующем слайде", minuteChoice{Kind: "task", Due: "на следующем слайде"}, taskSection, "", ""},
		{"нужно к 15 марта отправить отчёт", minuteChoice{Kind: "task", Due: "к 15 марта отправить отчёт"}, taskSection, "", "к 15 марта"},
		{"Виктор, отправь план до четверга", minuteChoice{}, taskSection, "Виктор", "до четверга"},
		{"ответственная анна срок до вторника", minuteChoice{}, clarificationSection, "Анна", "до вторника"},
		{"Анне отправили отчёт в пятницу", minuteChoice{Kind: "task", Owner: "Анне"}, -1, "", ""},
		{"не поручаю Анне готовить отчёт", minuteChoice{Kind: "task", Owner: "Анне"}, -1, "", ""},
		{"не надо отправлять отчёт", minuteChoice{Kind: "task"}, -1, "", ""},
		{"Анна не обязана выполнить сверку", minuteChoice{Kind: "task", Owner: "Анна"}, -1, "", ""},
		{"вчера Анна должна была проверить смету", minuteChoice{Kind: "task", Owner: "Анна"}, -1, "", ""},
		{"Борис был обязан отправить договор до среды", minuteChoice{Kind: "task"}, -1, "", ""},
		{"нужно было подготовить материалы", minuteChoice{Kind: "task"}, -1, "", ""},
		{"Анна и Борис не должны отправлять отчёт", minuteChoice{Kind: "task"}, -1, "", ""},
		{"при условии оплаты Анна подготовит договор", minuteChoice{Kind: "task", Owner: "Анна"}, -1, "", ""},
		{"Анна должна проверить хотя бы две заявки", minuteChoice{Kind: "task"}, taskSection, "Анна", ""},
		{"поручаю подготовить отчёт", minuteChoice{Kind: "task", Owner: "подготовить", Due: "утром"}, taskSection, "", ""},
		{"нужно отправить Борису отчёт", minuteChoice{Kind: "task", Owner: "Борису"}, taskSection, "", ""},
		{"нужно обновить документацию", minuteChoice{Kind: "task", Owner: "Анна", Due: "до завтра"}, taskSection, "", ""},
		{"если решим запускать пилот Анна подготовит план", minuteChoice{Kind: "task", Owner: "Анна"}, -1, "", ""},
		{"мы не решили запускать сегодня", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"решили не запускать обновление", minuteChoice{}, decisionSection, "", ""},
		{"предлагаю перенести запуск на январь", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"решение о замене платформы не принято", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"нужно ли нам обновить документацию", minuteChoice{Kind: "task"}, questionSection, "", ""},
		{"Борис подготовит отчёт завтра?", minuteChoice{Kind: "decision"}, questionSection, "", ""},
		{"переходим на новый тариф", minuteChoice{Kind: "decision"}, decisionSection, "", ""},
		{"в случае отказа переходим на другой тариф", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"мы не выбрали поставщика", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"мы не переносим запуск на пятницу", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"переносим запуск на пятницу", minuteChoice{Kind: "task"}, decisionSection, "", "на пятницу"},
		{"переносим данные на диск", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"подтверждаем бюджет на квартал", minuteChoice{}, decisionSection, "", ""},
		{"подтверждаем получение письма", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"мы переходим на гибридный график", minuteChoice{Kind: "task"}, decisionSection, "", ""},
		{"переходим на следующий слайд", minuteChoice{Kind: "decision"}, -1, "", ""},
		{"мы переходим на вторую страницу", minuteChoice{Kind: "task"}, -1, "", ""},
		{"Елена должна собрать отзывы к 15 марта", minuteChoice{Kind: "task", Owner: "елена", Due: "к 15 марта"}, taskSection, "Елена", "к 15 марта"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			got := classifyMinute(tc.text, people, tc.choice)
			if got.section != tc.section || got.owner != tc.owner || got.due != tc.due {
				t.Fatalf("got %+v", got)
			}
		})
	}
	dup := participantNames(map[string]string{"a": "Анна Орлова", "b": "Анна Смирнова"})
	if f := classifyMinute("поручаю Анне проверить отчёт", dup, minuteChoice{Kind: "task", Owner: "Анне"}); f.owner != "" {
		t.Fatal("guessed which Anna", f)
	}
}

func TestMinuteBoundaries(t *testing.T) {
	lines := []speechLine{
		{27600, 29700, "a#1", "поручаю Борису собрать отзывы"},
		{30000, 31000, "a#1", "до понедельника"},
		{31800, 33000, "a#2", "ответственная Анна срок до вторника"},
		{44000, 47000, "b", "решили поручить Борису отправить план до пятницы"},
		{52000, 57000, "b", "Анна проверит отчёт до среды Виктор отправит план до пятницы"},
	}
	text, doc := namedDocuments(context.Background(), &recordJob{}, lines, map[string]string{"a": "Анна", "b": "Борис", "v": "Виктор"}, "")
	for _, want := range []string{"Ответственный — Борис. Срок — до понедельника.", "Требуют уточнения", "Ответственный — Анна. Срок — до вторника.", "Ответственный — Борис. Срок — до пятницы.", "Ответственный — Анна. Срок — до среды.", "Ответственный — Виктор. Срок — до пятницы.", "Решений — 1. Поручений — 4."} {
		if !strings.Contains(doc, want) {
			t.Errorf("missing %q\n%s", want, doc)
		}
	}
	if !strings.Contains(text, "00:00:30.000") || !strings.Contains(text, "Голос 2") || strings.Contains(doc, "сводка ИИ") {
		t.Fatal("transcript or provenance", text, doc)
	}
}

type minutesTransport func(*http.Request) (*http.Response, error)

func (m minutesTransport) RoundTrip(r *http.Request) (*http.Response, error) { return m(r) }

func TestLocalMinutesWindows(t *testing.T) {
	// More than the request budget. Include the last utterance, and don't
	// discard explicit assignments from any skipped or malformed batch.
	var lines []speechLine
	for i := range 401 {
		lines = append(lines, speechLine{int64(i * 10000), int64(i*10000 + 2000), "a", fmt.Sprintf("поручаю Анне проверить заявку номер %d до пятницы", i)})
	}
	lines[len(lines)-1].text = "Елена должна выполнить сверку до среды"
	orig := summaryClient
	defer func() { summaryClient = orig }()
	calls := 0
	summaryClient = &http.Client{Transport: minutesTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != "http://127.0.0.1:11434/api/generate" || req.Method != http.MethodPost {
			t.Fatal("unexpected service")
		}
		var input struct {
			Model, Prompt string
			Format        json.RawMessage
		}
		if json.NewDecoder(req.Body).Decode(&input) != nil || input.Model != "test" || !json.Valid(input.Format) {
			t.Fatal("missing model/schema")
		}
		var rows []minuteInput
		if json.Unmarshal([]byte(input.Prompt), &rows) != nil || len(rows) > 24 || len(rows) == 0 {
			t.Fatal("invalid batch")
		}
		raw := "invalid"
		if strings.Contains(input.Prompt, "сверку") {
			raw = fmt.Sprintf(`{"items":[{"id":%d,"kind":"task","owner":"Елена","due":"до среды"},{"id":1000,"kind":"task","owner":"Фантом"}]}`, len(rows))
		}
		response, _ := json.Marshal(map[string]any{"done": true, "response": raw})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(response)))}, nil
	})}
	names := map[string]string{"a": "Анна"}
	_, doc := namedDocuments(context.Background(), &recordJob{}, lines, names, "test")
	if calls != 12 || !strings.Contains(doc, "сводка ИИ") || !strings.Contains(doc, "Ответственный — Елена. Срок — до среды.") || strings.Contains(doc, "Фантом") || strings.Count(doc, "Ответственный — Анна.") != 400 {
		t.Fatalf("long meeting coverage calls=%d, end=%s", calls, doc[max(0, len(doc)-400):])
	}
	for _, model := range []string{"", "remote:cloud", "CLOUD-llm"} {
		_, fallback := namedDocuments(context.Background(), &recordJob{}, lines[:1], names, model)
		if strings.Contains(fallback, "сводка ИИ") || calls != 12 {
			t.Fatal("opt-in required")
		}
	}
}

func TestMinutesInvalidOutput(t *testing.T) {
	for _, raw := range []string{"", `{"items":null}`, `{"items": [}`, `{"items": [{"id":1,"kind":"task"},{"id":1,"kind":"decision"}]}`} {
		got, _ := decodeMinutes(raw, []minuteInput{{1, "одна реплика"}})
		if got[1].Kind != "" {
			t.Fatal("bad selection")
		}
	}
}
