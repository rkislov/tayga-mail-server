// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"slices"
	"strconv"

	"github.com/tayga/tms/internal/storage"
)

const (
	mapiRuleOn   = 1
	mapiRuleStop = 0x10
)

func (b *mapiROPBatch) ownInbox(folder mapiObject) bool {
	return folder.kind == mapiFolderObject && folder.folder == b.tree.special[4]
}

func (b *mapiROPBatch) openRules(r *mapiReader, folder mapiObject) []byte {
	output := int(r.number(1))
	r.take(1)
	if !b.ownInbox(folder) {
		return mapiROPResult(ropGetRulesTable, output, mapiAccessDenied)
	}
	status := b.addHandle(output, mapiObject{kind: mapiRulesTableObject, logon: folder.logon, folder: folder.folder})
	return mapiROPResult(ropGetRulesTable, output, status)
}

func decodeMAPIRules(saved storage.InboxRuleSet) ([]inboxRule, error) {
	var rules []inboxRule
	err := json.Unmarshal([]byte(saved.RulesJSON), &rules)
	return rules, err
}

func (b *mapiROPBatch) inboxRuleRows(ctx context.Context) ([]inboxRule, error) {
	saved, err := b.store.GetInboxRules(ctx, b.user.ID)
	if err != nil {
		return nil, err
	}
	return decodeMAPIRules(saved)
}

func (b *mapiROPBatch) ruleProperty(rule inboxRule, tag uint32) []byte {
	switch tag {
	case 0x66740014:
		return binary.LittleEndian.AppendUint64(nil, mapiObjectID(b.user, "rule", rule.ID))
	case 0x66760003:
		return mapiWords(uint32(rule.Priority))
	case 0x66780003, 0x66830003:
		return mapiWords(0)
	case 0x66840102:
		return []byte{0, 0}
	}
	switch tag >> 16 {
	case 0x6681:
		return mapiTextProperty(uint16(tag), "RuleOrganizer")
	case 0x6682:
		return mapiTextProperty(uint16(tag), rule.Name)
	}
	doc, err := parseProtocolXML([]byte(rule.XML))
	if err != nil {
		return nil
	}
	node := doc.find("Rule")
	if node == nil {
		return nil
	}
	switch tag {
	case 0x66770003:
		var flags uint32
		if rule.Enabled {
			flags |= mapiRuleOn
		}
		if stop, _ := ruleBool(node.child("Actions").value("StopProcessingRules")); stop {
			flags |= mapiRuleStop
		}
		return mapiWords(flags)
	case 0x667900fd:
		if exceptions := node.child("Exceptions"); exceptions != nil && len(exceptions.Children) != 0 {
			return nil
		}
		condition := node.child("Conditions")
		if condition == nil || len(condition.Children) != 1 {
			return nil
		}
		test := condition.Children[0]
		if len(test.Children) != 1 || test.Children[0].Name.Local != "String" {
			return nil
		}
		var property uint32
		switch test.Name.Local {
		case "ContainsSubjectStrings":
			property = 0x0037001f
		case "ContainsBodyStrings":
			property = 0x1000001f
		default:
			return nil
		}
		wire := append([]byte{0x03}, mapiWords(0x00010001, property, property)...)
		return mapiUnicode(wire, test.Children[0].Text)
	case 0x668000fe:
		out := []byte{0, 0}
		for _, action := range node.child("Actions").Children {
			on, _ := ruleBool(action.Text)
			var kind byte
			var data []byte
			switch action.Name.Local {
			case "MoveToFolder", "CopyToFolder":
				id := nodeAttr(action.child("FolderId"), "Id")
				var fid uint64
				for _, folder := range b.tree.folders {
					if id != "" && folder.mailbox == id && !folder.shared {
						fid = folder.fid
						break
					}
				}
				if fid == 0 {
					return nil
				}
				on, kind = true, 1
				if action.Name.Local == "CopyToFolder" {
					kind = 2
				}
				// Same mailbox, one ignored StoreEID byte, then a 21-byte ServerEID.
				data = binary.LittleEndian.AppendUint64([]byte{1, 1, 0, 0, 21, 0, 1}, fid)
				data = append(data, make([]byte, 12)...)
			case "Delete":
				kind = 0x0a
			case "MarkAsRead":
				kind = 0x0b
			case "StopProcessingRules":
				continue
			default:
				return nil
			}
			if on {
				out = binary.LittleEndian.AppendUint16(out, uint16(9+len(data)))
				out = append(out, kind, 0, 0, 0, 0, 0, 0, 0, 0)
				out = append(out, data...)
				out[0]++
			}
		}
		if out[0] != 0 {
			return out
		}
	}
	return nil
}

type mapiRuleChange struct {
	operation byte
	id        uint64
	name      *string
	priority  int
	state     *uint32
	condition *protocolNode
	actions   *protocolNode
	invalid   bool
}

func (b *mapiROPBatch) modifyRules(ctx context.Context, r *mapiReader, index int, folder mapiObject) []byte {
	flags, count := r.number(1), int(r.number(2))
	if count > 100 {
		r.bad = true
		return nil
	}
	changes := make([]mapiRuleChange, count)
	for i := range changes {
		changes[i] = b.readMAPIRuleChange(r)
		if r.bad {
			return nil
		}
	}
	if !b.ownInbox(folder) {
		return mapiROPResult(ropModifyRules, index, mapiAccessDenied)
	}
	// Wholesale replacement can silently erase rules which have richer EWS
	// conditions than this endpoint can round-trip.
	if flags != 0 {
		return mapiROPResult(ropModifyRules, index, mapiNotSupported)
	}
	saved, err := b.store.GetInboxRules(ctx, b.user.ID)
	if err != nil {
		return mapiROPResult(ropModifyRules, index, mapiCallFailed)
	}
	rules, err := decodeMAPIRules(saved)
	if err != nil {
		return mapiROPResult(ropModifyRules, index, mapiCallFailed)
	}
	handler := ewsHandler{store: b.store}
	for _, change := range changes {
		rules, err = b.applyMAPIRule(ctx, &handler, rules, change)
		if err != nil {
			return mapiROPResult(ropModifyRules, index, mapiNotSupported)
		}
	}
	data, script, err := handler.inboxRulesPayload(ctx, b.user, rules)
	if err != nil {
		return mapiROPResult(ropModifyRules, index, mapiNotSupported)
	}
	b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
		err := b.store.SaveInboxRules(ctx, b.user.ID, saved.Revision, data, script)
		if errors.Is(err, storage.ErrRulesConflict) {
			return mapiMessageChanged
		}
		if err != nil {
			return mapiCallFailed
		}
		return 0
	}})
	return mapiROPResult(ropModifyRules, index, 0)
}

func (b *mapiROPBatch) readMAPIRuleChange(r *mapiReader) mapiRuleChange {
	change := mapiRuleChange{operation: byte(r.number(1))}
	count := int(r.number(2))
	if count > mapiMaxColumns {
		r.bad = true
		return change
	}
	for range count {
		tag := uint32(r.number(4))
		switch tag {
		case 0x66740014:
			change.id = r.number(8)
		case 0x66760003:
			change.priority = int(min(r.number(4), 101))
		case 0x66770003:
			flags := uint32(r.number(4))
			change.state = &flags
			change.invalid = change.invalid || flags & ^uint32(mapiRuleOn|mapiRuleStop) != 0
		case 0x6682001e, 0x6682001f:
			value := mapiDraftString(r, uint16(tag) == 0x1f, 1252)
			change.name = &value
		case 0x667900fd:
			change.condition = readMAPIRuleCondition(r)
			change.invalid = change.invalid || change.condition == nil
		case 0x668000fe:
			change.actions = b.readMAPIRuleActions(r)
			change.invalid = change.invalid || change.actions == nil
		default:
			value := mapiReadDraftValue(r, uint16(tag), 1252)
			switch tag {
			case 0x6681001e, 0x6681001f:
				change.invalid = change.invalid || value.text != "RuleOrganizer"
			case 0x66780003, 0x66830003, 0x66840102:
			default:
				change.invalid = true
			}
		}
		if r.bad {
			return change
		}
	}
	return change
}

func readMAPIRuleCondition(r *mapiReader) *protocolNode {
	if r.number(1) != 0x03 {
		r.bad = true // The restriction has no enclosing length to skip safely.
		return nil
	}
	fuzzy, property, valueTag := r.number(4), r.number(4), r.number(4)
	value := mapiReadDraftValue(r, uint16(valueTag), 1252)
	if fuzzy != 0x00010001 || property != valueTag || value.text == "" {
		return nil
	}
	switch property {
	case 0x0037001e, 0x0037001f:
		return ruleNode("Conditions", "", ruleNode("ContainsSubjectStrings", "", ruleNode("String", value.text)))
	case 0x1000001e, 0x1000001f:
		return ruleNode("Conditions", "", ruleNode("ContainsBodyStrings", "", ruleNode("String", value.text)))
	}
	return nil
}

func (b *mapiROPBatch) readMAPIRuleActions(r *mapiReader) *protocolNode {
	count := int(r.number(2))
	if count > 32 {
		r.bad = true
		return nil
	}
	actions := ruleNode("Actions", "")
	for range count {
		block := r.take(int(r.number(2)))
		if len(block) < 9 || binary.LittleEndian.Uint32(block[1:]) != 0 {
			actions = nil
			continue
		}
		if actions == nil {
			continue
		}
		switch block[0] {
		case 1, 2:
			target := mapiReader{data: block[9:]}
			sameMailbox := target.number(1) != 0
			target.take(int(target.number(2))) // StoreEID has no meaning in the same mailbox.
			entryID := target.take(int(target.number(2)))
			if !sameMailbox || target.bad || len(target.data) != 0 || len(entryID) != 21 || entryID[0] != 1 ||
				binary.LittleEndian.Uint64(entryID[9:]) != 0 || binary.LittleEndian.Uint32(entryID[17:]) != 0 {
				actions = nil
				continue
			}
			id := binary.LittleEndian.Uint64(entryID[1:])
			folder, exists := b.tree.folders[id]
			if !exists || folder.shared || folder.mailbox == "" {
				actions = nil
				continue
			}
			name := "MoveToFolder"
			if block[0] == 2 {
				name = "CopyToFolder"
			}
			node := ruleNode("FolderId", "")
			node.Attr = []xml.Attr{{Name: xml.Name{Local: "Id"}, Value: folder.mailbox}}
			actions.Children = append(actions.Children, ruleNode(name, "", node))
		case 0x0a:
			if len(block) != 9 {
				actions = nil
				continue
			}
			actions.Children = append(actions.Children, ruleNode("Delete", "true"))
		case 0x0b:
			if len(block) != 9 {
				actions = nil
				continue
			}
			actions.Children = append(actions.Children, ruleNode("MarkAsRead", "true"))
		default:
			actions = nil
		}
	}
	return actions
}

func ruleNode(name, text string, children ...*protocolNode) *protocolNode {
	return &protocolNode{Name: xml.Name{Local: name}, Text: text, Children: children}
}

func setRuleNode(node, value *protocolNode) {
	node.Children = slices.DeleteFunc(node.Children, func(child *protocolNode) bool { return child.Name.Local == value.Name.Local })
	node.Children = append(node.Children, value)
}

func (b *mapiROPBatch) applyMAPIRule(ctx context.Context, h *ewsHandler, rules []inboxRule, change mapiRuleChange) ([]inboxRule, error) {
	invalid := errors.New("unsupported rule change")
	if change.invalid {
		return nil, invalid
	}
	index := slices.IndexFunc(rules, func(r inboxRule) bool {
		return mapiObjectID(b.user, "rule", r.ID) == change.id
	})
	var node *protocolNode
	var id string
	switch change.operation {
	case 1:
		if change.id != 0 || change.name == nil || change.condition == nil || change.actions == nil {
			return nil, invalid
		}
		id = storage.NewID()
		node = ruleNode("Rule", "", ruleNode("Priority", strconv.Itoa(len(rules)+1)), ruleNode("IsEnabled", "true"))
	case 2, 4:
		if index < 0 {
			return nil, invalid
		}
		if change.operation == 4 {
			return slices.Delete(rules, index, index+1), nil
		}
		id = rules[index].ID
		doc, err := parseProtocolXML([]byte(rules[index].XML))
		if err != nil {
			return nil, err
		}
		node = doc.find("Rule")
	default:
		return nil, invalid
	}
	if node == nil {
		return nil, invalid
	}
	if change.name != nil {
		setRuleNode(node, ruleNode("DisplayName", *change.name))
	}
	if change.priority > 0 {
		setRuleNode(node, ruleNode("Priority", strconv.Itoa(change.priority)))
	}
	if change.condition != nil {
		setRuleNode(node, change.condition)
	}
	if change.actions != nil {
		if existing := node.child("Actions"); existing != nil && existing.child("StopProcessingRules") != nil {
			setRuleNode(change.actions, existing.child("StopProcessingRules"))
		}
		setRuleNode(node, change.actions)
	}
	if change.state != nil {
		setRuleNode(node, ruleNode("IsEnabled", strconv.FormatBool(*change.state&mapiRuleOn != 0)))
		actions := node.child("Actions")
		if actions == nil {
			return nil, invalid
		}
		setRuleNode(actions, ruleNode("StopProcessingRules", strconv.FormatBool(*change.state&mapiRuleStop != 0)))
	}
	rule, _, err := h.compileInboxRule(ctx, b.user, node, id)
	if err != nil {
		return nil, err
	}
	if index >= 0 {
		rules = slices.Delete(rules, index, index+1)
	}
	return slices.Insert(rules, min(rule.Priority-1, len(rules)), rule), nil
}
