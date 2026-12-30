// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"regexp"
	"strings"
	"unicode"
)

// Keep the original text and position for citations. Changes to the minutes
// must not split, rewrite or renumber the transcript itself.
type minuteRow struct {
	text string
	line int
}

func minuteRows(lines []speechLine, names map[string]string) []minuteRow {
	var rows []minuteRow
	seen := make(map[[2]string]bool)
	for i := 0; i < len(lines); i++ {
		first := i
		text := strings.TrimSpace(lines[i].text)
		if text == "" {
			continue
		}
		// A 30-second ASR boundary can split a single instruction. Only join
		// adjacent fragments from the exact same microphone and voice.
		for i+1 < len(lines) {
			a, b := lines[i], lines[i+1]
			if a.speaker != b.speaker || b.start < a.end || b.start-a.end > 1100 || len(text)+len(b.text) > 1536 || strings.HasSuffix(text, ".") || strings.HasSuffix(text, "!") || strings.HasSuffix(text, "?") || a.speaker == "" {
				break
			}
			next := strings.ToLower(b.text)
			if !strings.HasPrefix(next, "срок ") && !strings.HasPrefix(next, "ответствен") &&
				!(a.end%30000 > 28800 || a.end > 0 && a.end%30000 == 0 || a.end-a.start >= 14000 || len(a.text) >= 512) {
				break
			}
			text += " " + b.text
			i++
		}
		for _, clause := range minuteClauses(text, names) {
			key := [2]string{lines[first].speaker, clause}
			if !seen[key] {
				rows = append(rows, minuteRow{clause, first})
				seen[key] = true
			}
		}
	}
	return rows
}

// Keep each assignee with their own deadline, even when the recognizer
// emits two successive instructions in one line. Never split off a verb
// after a qualifying "если" or "не".
func minuteClauses(text string, names map[string]string) []string {
	fields := strings.Fields(text)
	var clauses []string
	start := 0
	for i, f := range fields {
		if i >= start+2 && startsTask(fields, i, names) {
			prefix := strings.Join(fields[start:i], " ")
			n := norm(strings.Join(minuteWords(prefix), " "))
			if !nonBinding.MatchString(n) && n != "мы решили" && (decisionCue.MatchString(n) || taskCue.MatchString(n) || actionVerb.MatchString(norm(cleanWord(fields[start+1])))) {
				clauses = append(clauses, strings.TrimRight(strings.TrimSuffix(prefix, " и"), ", "))
				start = i
			}
		}
		if strings.HasSuffix(f, "?") || strings.HasSuffix(f, "!") || strings.HasSuffix(f, ";") || strings.HasSuffix(f, ".") && len([]rune(f)) > 2 {
			clauses = append(clauses, strings.Join(fields[start:i+1], " "))
			start = i + 1
		}
	}
	if start < len(fields) {
		clauses = append(clauses, strings.Join(fields[start:], " "))
	}
	return clauses
}

func startsTask(words []string, i int, names map[string]string) bool {
	word := norm(cleanWord(words[i]))
	if word == "поручаю" || word == "прошу" {
		return true
	}
	if names[word] == "" || i+1 >= len(words) {
		return false
	}
	if taskCue.MatchString(norm(cleanWord(words[i-1]))) {
		return false
	}
	verb := norm(cleanWord(words[i+1]))
	return actionVerb.MatchString(verb) && !strings.HasSuffix(verb, "ть")
}

// Match complete words. Russian ASR may produce a whole turn without a
// single punctuation mark, including an explicit decision after the topic.
const changeVerbs = `выбрали|отказываемся от|оставляем|переходим на|утверждаем|принимаем|останавливаемся на`
const obligationWords = `должен|должна|должны|обязан|обязана|обязаны|нужно|надо|необходимо`

var (
	agreedChange     = regexp.MustCompile(`(^| )(` + changeVerbs + `) `)
	confirmation     = regexp.MustCompile(`^(мы )?(утверждаем|подтверждаем) (бюджет|смету|лимит|тариф|сроки?|дату|план|график|расписание|условия|порядок|регламент)( |$)`)
	reschedule       = regexp.MustCompile(`^(мы )?переносим .+ на `)
	collectiveSwitch = regexp.MustCompile(`^(мы )?переходим на `)
	presentationStep = regexp.MustCompile(`(^| )переходим на ([^ ]+ ){0,2}(слайд|страницу|раздел|пункт|вопрос|тему|экран)( |$)`)
	nonBinding       = regexp.MustCompile(`(^| )(если|в случае|при условии|при необходимости|(мы|я|он|она|они|можно|могли|было|хотелось) бы|возможно|наверное|может быть|предлагаю|предлагаем|предложили|давайте|давай|допустим|например|ли|пока не|` +
		`(` + obligationWords + `) (уже )?был[аио]?|был[аио]? (` + obligationWords + `)|` +
		`не (` + changeVerbs + `|` + obligationWords + `|переносим|подтверждаем|решили|договорились|приняли|принято|согласовали|утвердили|подтвердили|одобрили|поручали|поручаю|поручаем|поручили|поручать|беру|обязуюсь|будет|просили|прошу|планируем|собираемся)|` +
		`решение не принято|отменили|обсуждаем возможность|планируем|обсуждали|хотим|отложили решение|не требуется|не будем|не приняты|отказались)( |$)`)
	decisionCue    = regexp.MustCompile(`(^| )(решили|приняли решение|принято решение|решение принято|утвердили|подтвердили|одобрили|договорились|согласовали|договоренность достигнута)( |$)`)
	selfCommitment = regexp.MustCompile("(^| )(беру на себя|обязуюсь|я (подготовлю|сделаю|отправлю|проверю|обновлю|согласую|соберу|пришлю|возьму|составлю|предоставлю|организую|проведу|исправлю|позвоню|уточню|завершу|доработаю|разошлю|передам))( |$)")
	assignmentCue  = regexp.MustCompile(`(^| )(ответственный|ответственная|исполнитель|срок)( |$)`)
	obligationCue  = regexp.MustCompile(`(^| )(обязан|обязана|должен|должна|должны|беру на себя|берет на себя|поручается|обязуется|займется)( |$)`)
	taskCue        = regexp.MustCompile(`(^| )(поручение|поручаю|поручаем|поручили|поручить|прошу|нужно|надо|необходимо|следующий шаг|проверьте|подготовьте)( |$)`)
	// A directive or commitment, in contrast to a bare mention of a person.
	actionVerb = regexp.MustCompile(`^(подготов|сдела|отправ|провер|обнов|соглас|предостав|пришл|доработа|собер|состав|переда|направ|напи[шс]|организу|провед|свер|разошл|покаж|представ|исправ|запусти|возьм|закро|опублику|разработ|настро|созда|позвон|добав|заверш|выгруз|уточн|протестиру)[а-я]*(й|и|ьте|те|ет|ит|ут|ат|ят|ют|ем|им|у|ю|ь)$`)
	dateCue    = regexp.MustCompile(`^(сегодня|завтра|послезавтра|понедельник|вторник|сред(у|ы|е|а)$|четверг|пятниц|суббот|воскресен|утр|вечер|обед|конц|начал|следующ|ближайш|недел|месяц|полудн|выходн|январ|феврал|март|апрел|ма[йяе]|июн|июл|август|сентябр|октябр|ноябр|декабр|перв|второ|треть|четверто|пято|шесто|седьмо|восьмо|девято|десят|[а-я]+надцат|двадцат|тридцат|[0-9])`)
	dateLead   = regexp.MustCompile(`^(до|к|ко|в|во|на|по|не позднее|не позже|срок|сегодня|завтра|послезавтра)( |$)`)
)

func cleanWord(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
func norm(s string) string { return strings.ReplaceAll(strings.ToLower(s), "ё", "е") }
func minuteWords(s string) []string {
	fields := strings.Fields(s)
	out := fields[:0]
	for _, f := range fields {
		if w := cleanWord(f); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// Match an unambiguous declined first name against *participants* only.
// A label or a model guess is never sufficient evidence of ownership.
func participantNames(names map[string]string) map[string]string {
	result := make(map[string]string)
	for _, raw := range names {
		label := speakerLabel(raw)
		words := strings.Fields(label)
		if len(words) == 0 {
			continue
		}
		name := norm(words[0])
		runes := []rune(name)
		if len(runes) < 2 {
			continue
		}
		stem := string(runes[:len(runes)-1])
		variants := []string{name}
		switch {
		case strings.HasSuffix(name, "ия"):
			variants = append(variants, stem+"и", stem+"ю")
		case strings.HasSuffix(name, "а"):
			variants = append(variants, stem+"е", stem+"у")
		case strings.HasSuffix(name, "я"):
			variants = append(variants, stem+"е", stem+"ю")
		case strings.HasSuffix(name, "й") || strings.HasSuffix(name, "ь"):
			variants = append(variants, stem+"ю", stem+"я")
		default:
			variants = append(variants, name+"у", name+"а")
		}
		for _, v := range variants {
			if old, ok := result[v]; ok && old != label {
				result[v] = ""
			} else {
				result[v] = label
			}
		}
	}
	return result
}

// The only strings copied into owner/date fields are verified spans of this
// utterance, or the coordinator's spelling of an unambiguous participant.
func sourceSpan(words []string, value string, limit int) (int, string) {
	want := minuteWords(norm(value))
	if len(want) == 0 || len(want) > limit {
		return -1, ""
	}
	for i := 0; i+len(want) <= len(words); i++ {
		ok := true
		for j, w := range want {
			if norm(words[i+j]) != w {
				ok = false
				break
			}
		}
		if ok {
			return i, strings.Join(words[i:i+len(want)], " ")
		}
	}
	return -1, ""
}

func numericTime(word string) bool {
	return len(word) > 0 && word[0] >= '0' && word[0] <= '9'
}

func dueSpan(words []string, suggested string) string {
	// Do not turn a generic preposition, a recipient or an object into a date.
	text := norm(strings.Join(words, " "))
	if at := decisionCue.FindStringIndex(text); at != nil {
		words = words[len(strings.Fields(text[:at[0]])):]
	}
	// The model can disambiguate dates, but cannot extend a deadline with
	// unrelated words or abbreviate "до 15 марта" to "до 15".
	preferred, _ := sourceSpan(words, suggested, 8)
	var relative, explicit string
	for i, w := range words {
		word := norm(w)
		if word == "завтра" || word == "сегодня" || word == "послезавтра" {
			relative = w
			continue
		}
		j := i + 1
		if word == "не" && j < len(words) && (norm(words[j]) == "позже" || norm(words[j]) == "позднее") {
			j++
		} else if !dateLead.MatchString(word) {
			continue
		}
		if j == len(words) || !dateCue.MatchString(norm(words[j])) {
			continue
		}
		k := j + 1
		for k < len(words) && k-j < 5 && dateCue.MatchString(norm(words[k])) {
			k++
		}
		// Avoid taking modifiers on their own ("на следующем слайде").
		if k == j+1 && strings.HasPrefix(norm(words[j]), "следующ") {
			continue
		}
		if k+1 < len(words) && (norm(words[k]) == "в" || norm(words[k]) == "к") && numericTime(words[k+1]) {
			k += 2
		}
		if k < len(words) && strings.HasPrefix(norm(words[k]), "час") && numericTime(words[k-1]) {
			k++
		}
		span := strings.Join(words[i:k], " ")
		if preferred == i {
			return span
		}
		if explicit == "" {
			explicit = span
		}
	}
	if explicit != "" {
		return explicit
	}
	return relative
}

func ownerPosition(words []string, i int, names map[string]string) bool {
	if i < 0 || i >= len(words) {
		return false
	}
	if i > 0 {
		switch norm(words[i-1]) {
		case "прошу":
			if i+1 >= len(words) {
				return false
			}
			verb := strings.TrimSuffix(norm(words[i+1]), "ся")
			return strings.HasSuffix(verb, "ть") || strings.HasSuffix(verb, "ти")
		case "ответственный", "ответственная", "исполнитель", "поручаю", "поручаем", "поручили", "поручить":
			return true
		}
	}
	if i+1 >= len(words) {
		return false
	}
	if name := names[norm(words[i])]; name != "" && norm(strings.Fields(name)[0]) != norm(words[i]) {
		return false
	}
	verb := norm(words[i+1])
	return (actionVerb.MatchString(verb) && !strings.HasSuffix(verb, "ли") && !strings.HasSuffix(verb, "ть")) || obligationCue.MatchString(verb)
}

type minuteFact struct {
	section      int
	owner, due   string
	ai, alsoTask bool
}

const (
	questionSection      = 2
	decisionSection      = 3
	taskSection          = 4
	clarificationSection = 5
)

// Eligibility is checked against the source, independently of the model.
// A standalone name and deadline are not an instruction to perform a task.
func classifyMinute(text string, names map[string]string, choice minuteChoice) minuteFact {
	words := minuteWords(text)
	normalized := norm(strings.Join(words, " "))
	section := sectionFor(text)
	if strings.Contains(text, "?") || section == questionSection || strings.Contains(" "+normalized+" ", " ли ") {
		return minuteFact{section: questionSection}
	}
	if nonBinding.MatchString(normalized) {
		return minuteFact{section: -1}
	}
	decision := decisionCue.MatchString(normalized)
	task := taskCue.MatchString(normalized) || strings.HasPrefix(normalized, "подготовить ") || (section != 0 && strings.HasPrefix(normalized, "задача "))
	// A direct approval names what is approved. A reschedule needs a
	// concrete new date to distinguish it from e.g. moving files to disk.
	if confirmation.MatchString(normalized) || reschedule.MatchString(normalized) && strings.HasPrefix(norm(dueSpan(words, "")), "на ") {
		decision = true
	}
	// A collective change can be classified as an action. It still needs
	// evidence in the wording and must not be a presentation transition.
	collective := choice.Kind == "task" && collectiveSwitch.MatchString(normalized)
	modelChange := (collective || choice.Kind == "decision" && agreedChange.MatchString(normalized)) && !presentationStep.MatchString(normalized)
	if modelChange {
		decision = true
	}
	if choice.Kind == "task" && obligationCue.MatchString(normalized) {
		task = true
	}
	ambiguous := false
	owner := ""
	for i, w := range words {
		if !ownerPosition(words, i, names) {
			continue
		}
		name := names[norm(w)]
		if name == "" {
			continue
		}
		if i+1 < len(words) && actionVerb.MatchString(norm(words[i+1])) && !strings.HasSuffix(norm(words[i+1]), "ть") {
			task = true
		}
		if owner != "" && name != owner {
			ambiguous = true
			owner = ""
			break
		}
		owner = name
	}
	if choice.Kind == "task" && owner == "" && !ambiguous {
		if i, span := sourceSpan(words, choice.Owner, 3); i >= 0 && ownerPosition(words, i, names) && personSpan(span) && !ambiguousName(names, words[i]) {
			owner = span
			if i+1 < len(words) && actionVerb.MatchString(norm(words[i+1])) && !strings.HasSuffix(norm(words[i+1]), "ть") {
				task = true
			}
		}
	}
	// Do not equate the microphone account with a person in a meeting
	// room. An explicit first-person commitment points to the cited voice.
	if !ambiguous && owner == "" && selfCommitment.MatchString(normalized) {
		owner, task = "автор реплики", true
	}
	if !decision && !task && !assignmentCue.MatchString(normalized) {
		if section >= decisionSection {
			section = -1
		}
		return minuteFact{section: section}
	}
	fact := minuteFact{owner: owner, due: dueSpan(words, choice.Due)}
	switch {
	case decision:
		fact.section = decisionSection
		fact.alsoTask = task && (owner != "" || strings.Contains(normalized, "поруч"))
		fact.ai = choice.Kind == "decision" || modelChange || fact.alsoTask && choice.Kind == "task"
	case task:
		fact.section = taskSection
		fact.ai = choice.Kind == "task"
	default:
		if owner == "" && fact.due == "" {
			return minuteFact{section: -1}
		}
		fact.section = clarificationSection
	}
	return fact
}

func ambiguousName(names map[string]string, word string) bool {
	name, present := names[norm(word)]
	return present && name == ""
}

func personSpan(s string) bool {
	for _, part := range strings.Fields(norm(s)) {
		if len([]rune(part)) < 2 || strings.HasSuffix(part, "ть") || strings.HasSuffix(part, "ться") || actionVerb.MatchString(part) || dateCue.MatchString(part) {
			return false
		}
		if strings.IndexFunc(part, func(r rune) bool { return !unicode.IsLetter(r) && r != '-' }) != -1 {
			return false
		}
		switch part {
		case "мы", "вы", "он", "она", "его", "их", "ему", "ей", "меня", "мне", "тебе", "всем", "вам", "нам", "это", "будет", "срок", "за", "до", "для", "по", "на", "из", "не":
			return false
		}
	}
	return s != ""
}
