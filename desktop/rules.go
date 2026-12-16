package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const visualName = "visual-rules"
const ruleHeader = "# tayga-rules-v1 "
const scriptsAPI = api + "sieve/scripts"

type ruleCondition struct {
	Field string `json:"field"`
	Op    string `json:"operator"`
	Value string `json:"value"`
}
type mailRule struct {
	Name       string          `json:"name"`
	Enabled    bool            `json:"enabled"`
	Match      string          `json:"match"`
	Conditions []ruleCondition `json:"conditions"`
	Action     string          `json:"action"`
	Folder     string          `json:"destination"`
	Stop       bool            `json:"stop"`
}
type ruleSnapshot struct{ Script, Active, ActiveBody string }

var unsafeText = regexp.MustCompile("[\\x00-\\x1f\\x7f]")

func ruleQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(strings.TrimSpace(s)) + `"`
}

var ruleFields = map[string]string{"From": "Отправитель", "To": "Получатель", "Cc": "Копия", "Subject": "Тема"}
var ruleOps = map[string]string{"contains": "содержит", "not_contains": "не содержит", "is": "совпадает с"}
var ruleActions = map[string]string{"fileinto": "Переместить в папку", "keep": "Оставить во входящих", "discard": "Удалить навсегда"}

// Same metadata and executable syntax as frontend/src/rule-builder.js.
func ruleScript(rules []mailRule) (string, error) {
	if rules == nil {
		rules = []mailRule{}
	}
	meta, err := json.Marshal(rules)
	if err != nil {
		return "", err
	}
	lines := []string{ruleHeader + string(meta), `require ["fileinto"];`}
	for _, r := range rules {
		if strings.TrimSpace(r.Name) == "" || unsafeText.MatchString(r.Name) {
			return "", errors.New("Укажите название правила")
		}
		if len(r.Conditions) == 0 || r.Match != "all" && r.Match != "any" {
			return "", errors.New("Добавьте условие")
		}
		var tests []string
		for _, c := range r.Conditions {
			if ruleFields[c.Field] == "" || ruleOps[c.Op] == "" || strings.TrimSpace(c.Value) == "" || unsafeText.MatchString(c.Value) {
				return "", errors.New("Заполните все условия без переносов строк")
			}
			op := "header :contains"
			if c.Op == "not_contains" {
				op = "not " + op
			} else if c.Op == "is" {
				op = "header :is"
			}
			tests = append(tests, op+` :comparator "i;ascii-casemap" `+ruleQuote(c.Field)+" "+ruleQuote(c.Value))
		}
		if ruleActions[r.Action] == "" || unsafeText.MatchString(r.Folder) || r.Action == "fileinto" && strings.TrimSpace(r.Folder) == "" {
			return "", errors.New("Выберите действие и папку")
		}
		if !r.Enabled {
			continue
		}
		when := tests[0]
		if len(tests) > 1 {
			when = r.Match + "of (" + strings.Join(tests, ", ") + ")"
		}
		what := r.Action
		if what == "fileinto" {
			what += " " + ruleQuote(r.Folder)
		}
		lines = append(lines, "if "+when+" {", "  "+what+";")
		if r.Stop {
			lines = append(lines, "  stop;")
		}
		lines = append(lines, "}")
	}
	if len(lines) == 2 {
		lines = append(lines, "keep;")
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func (s ruleSnapshot) parse() ([]mailRule, error) {
	if s.Script == "" {
		return nil, nil
	}
	invalid := errors.New("Сценарий изменён вручную или имеет другой формат. Откройте расширенный редактор Тайги. Исходный сценарий сохранён.")
	line, body, ok := strings.Cut(s.Script, "\n")
	if !ok || !strings.HasPrefix(line, ruleHeader) {
		return nil, invalid
	}
	var rules []mailRule
	dec := json.NewDecoder(strings.NewReader(strings.TrimPrefix(line, ruleHeader)))
	dec.DisallowUnknownFields()
	if dec.Decode(&rules) != nil || rules == nil || dec.More() {
		return nil, invalid
	}
	generated, err := ruleScript(rules)
	_, actual, _ := strings.Cut(generated, "\n")
	if err != nil || body != actual {
		return nil, invalid
	}
	return rules, nil
}

func (c *client) ruleState() (ruleSnapshot, error) {
	var s ruleSnapshot
	data, err := c.authorized("GET", scriptsAPI, nil)
	if err != nil {
		return s, err
	}
	var response struct {
		Scripts []struct {
			Name, Script string
			Active       bool
		}
	}
	if json.Unmarshal(data, &response) != nil || response.Scripts == nil {
		return s, errors.New("Не удалось прочитать список правил")
	}
	for _, sc := range response.Scripts {
		if sc.Name == visualName {
			s.Script = sc.Script
		}
		if sc.Active {
			s.Active = sc.Name
			s.ActiveBody = sc.Script
		}
	}
	return s, nil
}

func (c *client) putRules(before ruleSnapshot, rules []mailRule) (ruleSnapshot, error) {
	if _, err := before.parse(); err != nil {
		return before, err
	}
	body, err := ruleScript(rules)
	if err != nil {
		return before, err
	}
	now, err := c.ruleState()
	if err != nil {
		return before, err
	}
	if now != before {
		return before, errors.New("Правила изменились на другом устройстве. Обновите список перед сохранением.")
	}
	var result struct {
		Name, Script string
		Active       bool
	}
	if err = c.call("PUT", scriptsAPI+"/"+visualName, map[string]any{"script": body, "active": true}, &result); err != nil {
		return before, err
	}
	if !result.Active || result.Script != body || result.Name != visualName {
		return before, fmt.Errorf("Сервер не подтвердил активацию правил")
	}
	return ruleSnapshot{body, visualName, body}, nil
}
