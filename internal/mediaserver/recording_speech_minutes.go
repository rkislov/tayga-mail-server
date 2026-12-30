// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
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
	s = strings.TrimRight(strings.ToLower(s), ".!, ") + " "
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
	return namedDocuments(context.Background(), job, lines, nil, "")
}
func namedDocuments(ctx context.Context, job *recordJob, lines []speechLine, names map[string]string, model string) (string, string) {
	var transcript, minutes strings.Builder
	labels := make(map[string]int)
	var speakers []string
	for _, l := range lines {
		mic, _, _ := strings.Cut(l.speaker, "#")
		if _, ok := labels[mic]; !ok {
			speakers = append(speakers, mic)
			labels[mic] = len(speakers)
		}
	}
	header := func(out *strings.Builder, title string) {
		fmt.Fprintf(out, "%s\n\nВстреча %s\nЧасть %d от %s UTC\n", title, job.room, max(1, job.command.Part), job.mediaStart().UTC().Format("02.01.2006 15:04:05"))
		out.WriteString("Время отсчитывается от начала части. Номер микрофона обозначает сеанс подключения.\n")
		for i, sid := range speakers {
			label := sid
			if name := voiceLabel(sid, names); name != "" {
				label = name
			}
			fmt.Fprintf(out, "Микрофон %d — %s\n", i+1, label)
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
	source := func(l speechLine) string {
		mic, _, _ := strings.Cut(l.speaker, "#")
		label := fmt.Sprintf("Микрофон %d", labels[mic])
		if name := voiceLabel(l.speaker, names); name != "" {
			label = name + " · " + label
		}
		return label
	}
	for _, l := range lines {
		fmt.Fprintf(&transcript, "%s–%s · %s\n%s\n\n", speechTime(l.start), speechTime(l.end), source(l), l.text)
	}

	people := participantNames(names)
	rows := minuteRows(lines, people)
	var choices map[int]minuteChoice
	if job.store != nil && job.store.classifier != "" {
		// A separate offline classifier only affects the archive. Do not
		// send meeting text to another provider when it fails.
		choices = classifyArchive(ctx, job.store.classifier, rows)
		model = ""
	} else {
		choices = selectMinutes(ctx, model, rows)
	}
	sections := make([][]string, len(minuteSections)+1)
	var highlights []string
	var assisted, unassigned, undated int
	for i, row := range rows {
		line := lines[row.line]
		fact := classifyMinute(row.text, people, choices[i])
		quote := fmt.Sprintf("• %s  [%s · %s]\n", row.text, speechTime(line.start), source(line))
		if fact.section < 0 {
			if len(highlights) < 3 && !nonBinding.MatchString(norm(row.text)) {
				highlights = append(highlights, quote)
			}
			continue
		}
		if fact.ai {
			assisted++
		}
		if fact.section == decisionSection {
			decision := quote
			if fact.due != "" && !fact.alsoTask {
				decision += "  Срок — " + fact.due + ".\n"
			}
			sections[decisionSection] = append(sections[decisionSection], decision)
			if !fact.alsoTask {
				continue
			}
			fact.section = taskSection
		}
		if fact.section == taskSection || fact.section == clarificationSection {
			if fact.owner == "" {
				fact.owner = "не указан"
				if fact.section == taskSection {
					unassigned++
				}
			}
			if fact.due == "" {
				fact.due = "не указан"
				if fact.section == taskSection {
					undated++
				}
			}
			quote += fmt.Sprintf("  Ответственный — %s. Срок — %s.\n", fact.owner, fact.due)
		}
		sections[fact.section] = append(sections[fact.section], quote)
	}
	var summary string
	if len(sections[decisionSection])+len(sections[taskSection]) == 0 && model != "" {
		summary = languageSummary(ctx, model, lines, names)
	}
	if assisted > 0 || summary != "" {
		minutes.WriteString("\nИтоги встречи · сводка ИИ\n")
	} else {
		minutes.WriteString("\nКраткая сводка\n")
	}
	if len(sections[decisionSection])+len(sections[taskSection]) > 0 {
		fmt.Fprintf(&minutes, "Решений — %d. Поручений — %d.\n", len(sections[decisionSection]), len(sections[taskSection]))
		if unassigned+undated > 0 {
			fmt.Fprintf(&minutes, "Без ответственного — %d. Без срока — %d.\n", unassigned, undated)
		}
	} else if summary != "" {
		minutes.WriteString(summary + "\n")
	} else if len(sections[0])+len(sections[1])+len(sections[2]) == 0 {
		minutes.WriteString(strings.Join(highlights, ""))
	}
	minutes.WriteString("Сверьте формулировки, ответственных и сроки с участниками. В скобках указаны время и автор реплики.\n")
	for _, i := range []int{decisionSection, taskSection, clarificationSection, 0, 1, questionSection} {
		if len(sections[i]) == 0 {
			continue
		}
		title := "Требуют уточнения · действие не указано"
		if i != clarificationSection {
			title = minuteSections[i].title
		}
		fmt.Fprintf(&minutes, "\n%s\n%s", title, strings.Join(sections[i], ""))
	}
	return transcript.String(), minutes.String()
}
