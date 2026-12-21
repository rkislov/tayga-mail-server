// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"fmt"
	"strings"
)

// Extract verbatim utterances with explicit cues. A question, suggested
// task or deadline is never converted into a confirmed decision or owner.
var minuteSections = []struct {
	title string
	cues  []string
}{
	{"Цели встречи", []string{"цель встречи", "цели встречи", "наша цель", "цель нашей встречи", "задача встречи", "цель совещания", "мы собрались"}},
	{"Темы обсуждения", []string{"тема", "обсуждаем", "обсудим", "обсудили", "повестка", "предлагаю обсудить", "переходим к"}},
	{"Вопросы", []string{"вопрос", "вопросы", "когда", "как", "где", "почему", "зачем", "кто", "какой", "какая", "какие", "сколько", "можно ли", "нужно ли", "есть ли", "что делать"}},
	{"Решения и результаты", []string{"решили", "мы решили", "решение", "принято решение", "утвердили", "подтвердили", "одобрили", "договорились", "результат", "итоги", "итог встречи", "согласовали"}},
	{"Поручения и следующие шаги", []string{"поручение", "поручаю", "поручить", "прошу", "нужно", "надо", "необходимо", "ответственный", "ответственная", "срок", "следующий шаг", "задача", "подготовить", "проверьте", "подготовьте"}},
}

func sectionFor(s string) int {
	if strings.HasSuffix(s, "?") {
		return 2
	}
	s = strings.ToLower(s) + " "
	for i, section := range minuteSections {
		for _, cue := range section.cues {
			if strings.HasPrefix(s, cue+" ") {
				return i
			}
		}
	}
	return -1
}

func speechTime(ms int64) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

func speechDocuments(job *recordJob, lines []speechLine) (string, string) {
	var transcript, minutes strings.Builder
	labels := make(map[string]int)
	var speakers []string
	for _, l := range lines {
		if _, ok := labels[l.speaker]; !ok {
			speakers = append(speakers, l.speaker)
			labels[l.speaker] = len(speakers)
		}
	}
	header := func(out *strings.Builder, title string) {
		fmt.Fprintf(out, "%s\n\nВстреча %s\nЧасть %d от %s UTC\n", title, job.room, max(1, job.command.Part), job.mediaStart().UTC().Format("02.01.2006 15:04:05"))
		out.WriteString("Время отсчитывается от начала части. Номер микрофона обозначает сеанс подключения.\n")
		for i, sid := range speakers {
			fmt.Fprintf(out, "Микрофон %d — %s\n", i+1, sid)
		}
		if len(lines) == 0 {
			out.WriteString("\nВ этой части не обнаружено распознанной речи.\n")
		}
	}
	header(&transcript, "Стенограмма встречи")
	header(&minutes, "Протокол встречи · черновик")
	if len(lines) == 0 {
		return transcript.String(), minutes.String()
	}
	transcript.WriteString("\nТекст получен автоматически. Сверьте имена, даты и числа с записью.\n\n")
	minutes.WriteString("\nАвтоматическая выборка реплик по явным формулировкам. Сверьте выводы и поручения с участниками.\n")
	sections := make([][]string, len(minuteSections))
	var highlights []string
	seen := map[string]bool{}
	for _, l := range lines {
		source := fmt.Sprintf("%s · Микрофон %d", speechTime(l.start), labels[l.speaker])
		fmt.Fprintf(&transcript, "%s–%s · Микрофон %d\n%s\n\n", speechTime(l.start), speechTime(l.end), labels[l.speaker], l.text)
		if seen[l.text] {
			continue
		}
		seen[l.text] = true
		quote := fmt.Sprintf("• %s  [%s]\n", l.text, source)
		if len(highlights) < 3 && sectionFor(l.text) < 0 {
			highlights = append(highlights, quote)
		}
		if i := sectionFor(l.text); i >= 0 && len(sections[i]) < 12 {
			sections[i] = append(sections[i], quote)
		}
	}
	if len(lines) > 8 {
		minutes.WriteString("\nКраткая сводка\n")
		shown := false
		for _, i := range []int{0, 1, 3, 4} {
			if len(sections[i]) > 0 {
				minutes.WriteString(sections[i][0])
				shown = true
			}
		}
		if !shown && len(sections[2]) > 0 {
			minutes.WriteString(sections[2][0])
			shown = true
		}
		if !shown {
			minutes.WriteString(strings.Join(highlights, ""))
		}
	}
	for i, section := range minuteSections {
		fmt.Fprintf(&minutes, "\n%s\n", section.title)
		switch {
		case len(sections[i]) > 0:
			minutes.WriteString(strings.Join(sections[i], ""))
		case i == 1 && len(highlights) > 0:
			minutes.WriteString("Первые реплики для проверки темы\n" + strings.Join(highlights, ""))
		default:
			minutes.WriteString("Явных формулировок не найдено.\n")
		}
	}
	return transcript.String(), minutes.String()
}
