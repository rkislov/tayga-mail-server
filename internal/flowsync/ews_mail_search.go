// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"net/mail"
	"slices"
	"strings"
	"unicode"

	"github.com/tayga/tms/internal/storage"
)

type ewsMailSearchTerm struct {
	field string
	value string
	email bool
}

// Outlook sends literal text or AQS terms in FindItem/QueryString. Keep
// phrases intact and reject operators and fields that this search cannot apply.
func parseEWSMailQuery(query string) ([]ewsMailSearchTerm, bool) {
	if len(query) > 4096 || strings.Count(query, `"`)%2 != 0 {
		return nil, false
	}
	var words []string
	var word strings.Builder
	quoted := false
	for _, r := range query {
		if !quoted && unicode.IsSpace(r) {
			if word.Len() > 0 {
				words = append(words, word.String())
				word.Reset()
			}
			continue
		}
		if r == '"' {
			quoted = !quoted
		}
		word.WriteRune(r)
	}
	if word.Len() > 0 {
		words = append(words, word.String())
	}
	if len(words) > 16 {
		return nil, false
	}

	var terms []ewsMailSearchTerm
	for i, word := range words {
		switch word {
		case "AND":
			if i == 0 || i == len(words)-1 || words[i-1] == "AND" {
				return nil, false
			}
			continue
		case "OR", "NOT":
			return nil, false
		}
		field, value := "", word
		if prefix, rest, ok := strings.Cut(word, ":"); ok && !strings.ContainsRune(prefix, '"') {
			field, value = strings.ToLower(prefix), rest
			if field == "" {
				return nil, false
			}
		}
		if strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) && len(value) >= 2 {
			value = value[1 : len(value)-1]
		} else if strings.ContainsAny(value, `"()`) {
			return nil, false
		}
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			return nil, false
		}
		switch field {
		case "", "from", "to", "participants", "subject", "body":
		case "kind":
			if value == "email" {
				continue // This FindItem branch only lists mail.
			}
			return nil, false
		default:
			return nil, false
		}
		address, err := mail.ParseAddress(value)
		terms = append(terms, ewsMailSearchTerm{field, value, err == nil && address.Address == value})
	}
	return terms, true
}

func (term ewsMailSearchTerm) matchesAddress(header string) bool {
	if !strings.Contains(strings.ToLower(header), term.value) {
		return false
	}
	if !term.email {
		return true
	}
	addresses, err := mail.ParseAddressList(header)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(addresses, func(address *mail.Address) bool {
		return strings.EqualFold(address.Address, term.value)
	})
}

func (h *ewsHandler) filterMailQuery(ctx context.Context, mailboxID string, messages []*storage.Message, terms []ewsMailSearchTerm) ([]*storage.Message, error) {
	for _, term := range terms {
		if len(messages) == 0 {
			break
		}
		var bodyMatches map[string]struct{}
		if term.field == "body" || term.field == "" && !term.email {
			var err error
			bodyMatches, err = h.store.MatchMailboxMessageBodies(ctx, mailboxID, term.value)
			if err != nil {
				return nil, err
			}
		}
		messages = slices.DeleteFunc(messages, func(msg *storage.Message) bool {
			if _, found := bodyMatches[msg.ID]; found {
				return false
			}
			from, to, subject := msg.FromAddr, msg.ToAddr, msg.Subject
			// Messages imported before header indexing can still be found.
			if from == "" && to == "" && msg.FilePath != "" && term.field != "body" {
				legacy := readMsgHeaders(h.ms, msg.FilePath)
				from, to = legacy.From, legacy.To
				if subject == "" {
					subject = legacy.Subject
				}
			}
			switch term.field {
			case "from":
				return !term.matchesAddress(from)
			case "to":
				return !term.matchesAddress(to)
			case "participants":
				return !term.matchesAddress(from) && !term.matchesAddress(to)
			case "subject":
				return !strings.Contains(strings.ToLower(subject), term.value)
			case "body":
				return true
			default:
				if term.matchesAddress(from) || term.matchesAddress(to) {
					return false
				}
				return term.email || !strings.Contains(strings.ToLower(subject), term.value)
			}
		})
	}
	return messages, nil
}
