// SPDX-License-Identifier: Apache-2.0
package sieve

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// QuoteRuleString encodes one literal in the managed Outlook Sieve script.
func QuoteRuleString(v string) (string, error) {
	if len(v) > 4096 || strings.ContainsAny(v, "\x00\r\n") {
		return "", errors.New("Invalid rule text")
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`, nil
}

// OutlookRules resolves the managed Sieve destinations for delivery and preview.
// FolderId is stable across renames, while a saved fileinto name can already
// refer to another folder. Never rewrite the stored rules or the personal script.
func OutlookRules(ctx context.Context, st storage.Driver, userID string) (storage.InboxRuleSet, error) {
	saved, err := st.GetInboxRules(ctx, userID)
	if err != nil || !strings.Contains(saved.Script, "\n fileinto ") ||
		(!strings.Contains(saved.RulesJSON, "MoveToFolder") && !strings.Contains(saved.RulesJSON, "CopyToFolder")) {
		return saved, err
	}
	folders, err := st.ListMailboxes(ctx, userID)
	if err != nil {
		return storage.InboxRuleSet{}, err
	}
	names := make(map[string]string, len(folders))
	for _, folder := range folders {
		if folder.UserID == userID {
			names[folder.ID] = folder.Name
		}
	}
	saved.Script, err = bindOutlookFolders(saved, names)
	return saved, err
}

func bindOutlookFolders(saved storage.InboxRuleSet, names map[string]string) (string, error) {
	var rules []struct {
		Enabled bool   `json:"enabled"`
		XML     string `json:"xml"`
	}
	if err := json.Unmarshal([]byte(saved.RulesJSON), &rules); err != nil {
		return "", err
	}
	// inboxRulesPayload emits one top-level if per enabled rule in priority
	// order. Literals cannot contain line breaks, including in older revisions.
	blocks := strings.Split(saved.Script, "\nif ")
	var out strings.Builder
	out.WriteString(blocks[0])
	blocks = blocks[1:]
	mismatch := errors.New("Outlook rules and managed Sieve script disagree")
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if len(blocks) == 0 {
			return "", mismatch
		}
		block, err := bindOutlookBlock(blocks[0], rule.XML, names)
		blocks = blocks[1:]
		if err != nil {
			return "", err
		}
		if block == "" {
			continue
		}
		out.WriteString("\nif ")
		out.WriteString(block)
	}
	if len(blocks) != 0 {
		return "", mismatch
	}
	return out.String(), nil
}

// bindOutlookBlock binds at most one move and one copy in a compiler-generated
// block. The independent Delete action also uses fileinto, but has no FolderId.
func bindOutlookBlock(block, metadata string, names map[string]string) (string, error) {
	type folderID struct {
		ID string `xml:"Id,attr"`
	}
	var targets struct {
		Move *folderID `xml:"Actions>MoveToFolder>FolderId"`
		Copy *folderID `xml:"Actions>CopyToFolder>FolderId"`
	}
	if err := xml.Unmarshal([]byte(metadata), &targets); err != nil {
		return "", err
	}
	lines := strings.Split(block, "\n")
	for i, line := range lines {
		var target *folderID
		prefix := " fileinto "
		switch {
		case strings.HasPrefix(line, ` fileinto :copy "`):
			target, targets.Copy = targets.Copy, nil
			prefix += ":copy "
		case strings.HasPrefix(line, ` fileinto "`):
			target, targets.Move = targets.Move, nil
		}
		if target == nil {
			continue
		}
		name := names[target.ID]
		// Protect a literal INBOX.* name from the namespace normalization
		// in resultFromRuntime. Personal script names keep their usual meaning.
		if strings.HasPrefix(name, "INBOX.") || strings.HasPrefix(name, "INBOX/") {
			name = "INBOX/" + name
		}
		quoted, err := QuoteRuleString(name)
		if name == "" || err != nil {
			// Skip this rule as a unit, including its stop or discard.
			return "", nil
		}
		lines[i] = prefix + quoted + ";"
	}
	if targets.Move != nil || targets.Copy != nil {
		return "", errors.New("missing Outlook fileinto action")
	}
	return strings.Join(lines, "\n"), nil
}
