// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"strings"
	"time"
)

func changedDAVProperties(body string, fields map[string]string) map[string]bool {
	changed := map[string]bool{}
	doc, err := parseProtocolXML([]byte(body))
	if err != nil {
		return changed
	}
	for field, property := range fields {
		if doc.find(field) != nil {
			changed[property] = true
		}
	}
	return changed
}

// Replace only explicitly edited properties in the master component. Preserve
// timezone definitions, recurrence, alarms, photos and additional contact data.
func mergeDAVProperties(original, generated, component string, changed map[string]bool) string {
	unfold := func(raw string) []string {
		var lines []string
		for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
			if len(lines) > 0 && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
				lines[len(lines)-1] += line[1:]
			} else if line != "" {
				lines = append(lines, line)
			}
		}
		return lines
	}
	name := func(line string) string {
		return strings.ToUpper(strings.SplitN(strings.SplitN(line, ":", 2)[0], ";", 2)[0])
	}
	replacements := map[string]string{}
	for _, line := range unfold(generated) {
		if changed[name(line)] {
			replacements[name(line)] = line
		}
	}
	lines := unfold(original)
	target := -1
	// CalDAV permits detached exceptions before the recurring master.
	for i, line := range lines {
		if !strings.EqualFold(line, "BEGIN:"+component) {
			continue
		}
		if target < 0 {
			target = i
		}
		if component != "VEVENT" {
			break
		}
		exception, nested := false, 1
		for _, candidate := range lines[i+1:] {
			if strings.HasPrefix(strings.ToUpper(candidate), "BEGIN:") {
				nested++
			}
			if strings.HasPrefix(strings.ToUpper(candidate), "END:") {
				nested--
			}
			if nested == 0 {
				break
			}
			if nested == 1 && name(candidate) == "RECURRENCE-ID" {
				exception = true
			}
		}
		if !exception {
			target = i
			break
		}
	}
	var out []string
	depth, completed := 0, false
	for i, line := range lines {
		if !completed && i == target {
			depth = 1
			out = append(out, line)
			continue
		}
		if depth > 0 && strings.HasPrefix(strings.ToUpper(line), "BEGIN:") {
			depth++
		}
		if depth == 1 && strings.EqualFold(line, "END:"+component) {
			for property, replacement := range replacements {
				if changed[property] {
					out = append(out, replacement)
				}
			}
			completed = true
		}
		if depth == 1 && changed[name(line)] {
			if replacement := replacements[name(line)]; replacement != "" {
				out = append(out, replacement)
			}
			delete(changed, name(line))
			continue
		}
		out = append(out, line)
		if depth > 0 && strings.HasPrefix(strings.ToUpper(line), "END:") {
			depth--
		}
	}
	return strings.Join(out, "\r\n") + "\r\n"
}

func ewsDate(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

var calendarPropertyTextReplacer = strings.NewReplacer(`\n`, "\n", `\N`, "\n", `\,`, ",", `\;`, ";", `\\`, `\`)

func davTextProperty(data, property string) string {
	return davTextPropertyLines(unfoldICS(data), property)
}

func davTextPropertyLines(lines []string, property string) string {
	for _, line := range lines {
		name := line
		if end := strings.IndexAny(line, ":;"); end >= 0 {
			name = line[:end]
		}
		if strings.EqualFold(name, property) {
			return calendarPropertyTextReplacer.Replace(icsValue(line))
		}
	}
	return ""
}
