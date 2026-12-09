package flowsync

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type ewsMailShape struct {
	idOnly, mime bool
	fields       map[string]bool
	extended     map[string]bool
	subjectTags  []string
}

func parseEWSMailShape(request string) (ewsMailShape, error) {
	doc, err := parseProtocolXML([]byte(request))
	if err != nil {
		return ewsMailShape{}, err
	}
	return ewsMailShapeFromXML(doc.find("ItemShape")), nil
}

func ewsMailShapeFromXML(shape *protocolNode) ewsMailShape {
	s := ewsMailShape{fields: map[string]bool{}, extended: map[string]bool{}}
	if shape == nil {
		return s // preserve the legacy default shape
	}
	s.idOnly = shape.value("BaseShape") == "IdOnly"
	s.mime = strings.EqualFold(shape.value("IncludeMimeContent"), "true") || shape.value("IncludeMimeContent") == "1"
	if properties := shape.child("AdditionalProperties"); properties != nil {
		for _, field := range properties.Children {
			switch field.Name.Local {
			case "FieldURI":
				uri := nodeAttr(field, "FieldURI")
				if uri == "item:MimeContent" {
					s.mime = true
				} else {
					s.fields[uri] = true
				}
			case "ExtendedFieldURI":
				key := extendedKey(field)
				if len(field.Attr) == 2 && nodeAttr(field, "PropertyType") == "String" && !s.extended[key] {
					tag := nodeAttr(field, "PropertyTag")
					if value, ok := ewsNumericPropertyTag(tag); ok && (value == 0x37 || value == 0x0e1d || value == 0x3d) {
						s.subjectTags = append(s.subjectTags, tag)
					}
				}
				s.extended[key] = true
			}
		}
	}
	return s
}

func ewsNumericPropertyTag(tag string) (uint64, bool) {
	if strings.HasPrefix(strings.ToLower(tag), "0x") {
		value, err := strconv.ParseUint(tag[2:], 16, 16)
		return value, err == nil
	}
	value, err := strconv.ParseUint(tag, 10, 16)
	return value, err == nil
}

func (s ewsMailShape) subjectProperties(subject string) string {
	if len(s.subjectTags) == 0 {
		return ""
	}
	var out strings.Builder
	prefix, normalized := ewsSubjectParts(subject)
	for _, tag := range s.subjectTags {
		prop, _ := ewsNumericPropertyTag(tag)
		value := subject
		switch prop {
		case 0x0e1d:
			value = normalized
		case 0x3d:
			value = prefix
		}
		fmt.Fprintf(&out, `<t:ExtendedProperty><t:ExtendedFieldURI PropertyTag="%s" PropertyType="String"/><t:Value>%s</t:Value></t:ExtendedProperty>`, xmlEscape(tag), xmlEscape(value))
	}
	return out.String()
}

var ewsSubjectPrefix = regexp.MustCompile(`(?i)^((re|fw|fwd|aw|sv|ответ|пересл):[ \t]*)+`)

func ewsSubjectParts(subject string) (string, string) {
	prefix := ewsSubjectPrefix.FindString(subject)
	return prefix, strings.TrimPrefix(subject, prefix)
}

func (s ewsMailShape) wants(field string) bool { return !s.idOnly || s.fields[field] }

func (s ewsMailShape) project(response string) (string, error) {
	if !s.idOnly {
		return response, nil
	}
	doc, err := parseProtocolXML([]byte(response))
	if err != nil {
		return "", err
	}
	s.projectMessage(doc.find("Message"))
	return doc.render(), nil
}

func (s ewsMailShape) projectMessage(message *protocolNode) bool {
	if !s.idOnly || message == nil {
		return false
	}
	originalCount := len(message.Children)
	children := message.Children[:0]
	for _, child := range message.Children {
		name := child.Name.Local
		keep := name == "ItemId" || (name == "MimeContent" && s.mime)
		if name == "ExtendedProperty" {
			keep = s.extended[extendedKey(child.child("ExtendedFieldURI"))]
		} else {
			keep = keep || s.fields["item:"+name] || s.fields["message:"+name]
		}
		if keep {
			children = append(children, child)
		}
	}
	message.Children = children
	return len(children) != originalCount
}

// Replies stored by older versions may contain properties outside IdOnly.
// Preserve byte-for-byte replay for responses which already match the shape.
func (s ewsMailShape) projectCachedMailSync(response string) (string, error) {
	if !s.idOnly {
		return response, nil
	}
	doc, err := parseProtocolXML([]byte(response))
	if err != nil {
		return "", err
	}
	changed := false
	var visit func(*protocolNode)
	visit = func(n *protocolNode) {
		if n.Name.Local == "Message" {
			if s.projectMessage(n) {
				changed = true
			}
			return
		}
		for _, c := range n.Children {
			visit(c)
		}
	}
	visit(doc)
	if changed {
		return doc.render(), nil
	}
	return response, nil
}
