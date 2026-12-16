package main

import (
	"html"
	"net/url"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	ext "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var chatParser = goldmark.New(goldmark.WithExtensions(extension.Strikethrough, extension.TaskList, extension.Linkify)).Parser()

// Keep links inert until an explicit tap. Never create image segments from
// chat content: those could resolve local files or external URLs.
func chatMarkdown(message string, open func(string)) *widget.RichText {
	if len(message) > 64<<10 || !strings.ContainsAny(message, "*_~#[]`>+-") && !strings.Contains(message, ". ") && !strings.Contains(message, ") ") && !strings.Contains(message, "://") && !strings.Contains(message, "www.") {
		return nil
	}
	source := []byte(message)
	doc := chatParser.Parse(text.NewReader(source))
	var parts []widget.RichTextSegment
	var formatted, overflow bool
	emit := func(s string, style widget.RichTextStyle) {
		if s == "" || overflow {
			return
		}
		if len(parts) >= 1024 {
			overflow = true
			return
		}
		parts = append(parts, &widget.TextSegment{Text: s, Style: style})
	}
	link := func(label, address string, style widget.RichTextStyle) {
		if !webLink(address, true) || open == nil {
			emit(first(label, address), style)
			return
		}
		u, _ := url.Parse(address)
		if label == address || label == "" {
			label = u.Host
		}
		if len(parts) >= 1024 {
			overflow = true
			return
		}
		formatted = true
		parts = append(parts, &widget.HyperlinkSegment{Text: label, URL: u, TextStyle: style.TextStyle, SizeName: style.SizeName, OnTapped: func() { open(address) }})
	}
	newline := func() {
		if len(parts) == 0 {
			return
		}
		if t, ok := parts[len(parts)-1].(*widget.TextSegment); ok {
			t.Style.Inline = false
		} else {
			// HyperlinkSegment is always inline. Finish its line explicitly.
			emit("\u200b", widget.RichTextStyleParagraph)
		}
	}
	var visit func(ast.Node, widget.RichTextStyle, int, int)
	visit = func(node ast.Node, style widget.RichTextStyle, level, depth int) {
		if depth > 64 {
			overflow = true
		}
		if overflow {
			return
		}
		var suffix string
		switch n := node.(type) {
		case *ast.Text:
			value := n.Value(source)
			if !n.IsRaw() {
				value = util.UnescapePunctuations(value)
			}
			emit(html.UnescapeString(string(value)), style)
			if n.SoftLineBreak() || n.HardLineBreak() {
				newline()
			}
			return
		case *ast.String:
			emit(string(n.Value), style)
			return
		case *ast.Heading:
			formatted = true
			style.SizeName = theme.SizeNameSubHeadingText
			style.TextStyle.Bold = true
		case *ast.Emphasis:
			formatted = true
			if n.Level == 2 {
				style.TextStyle.Bold = true
			} else {
				style.TextStyle.Italic = true
			}
		case *ext.Strikethrough:
			formatted = true
			style.TextStyle.Strikethrough = true
		case *ext.TaskCheckBox:
			formatted = true
			if n.IsChecked {
				emit("☑ ", style)
			} else {
				emit("☐ ", style)
			}
			return
		case *ast.Blockquote:
			formatted = true
			style.TextStyle.Italic = true
			style.QuotingDepth++
		case *ast.List:
			formatted = true
			number := n.Start
			for item := n.FirstChild(); item != nil; item = item.NextSibling() {
				newline()
				prefix := "• "
				if n.IsOrdered() {
					prefix = strconv.Itoa(number) + ". "
					number++
				}
				emit(strings.Repeat("  ", level)+prefix, style)
				visit(item, style, level+1, depth+1)
			}
			return
		case *ast.CodeSpan:
			formatted = true
			var code strings.Builder
			for child := n.FirstChild(); child != nil; child = child.NextSibling() {
				if t, ok := child.(*ast.Text); ok {
					code.Write(t.Value(source))
				}
			}
			emit(strings.ReplaceAll(code.String(), "\n", " "), widget.RichTextStyleCodeInline)
			return
		case *ast.CodeBlock, *ast.FencedCodeBlock:
			formatted = true
			emit(strings.TrimSuffix(string(node.Lines().Value(source)), "\n"), widget.RichTextStyleCodeBlock)
			return
		case *ast.ThematicBreak:
			formatted = true
			emit("────────", widget.RichTextStyleParagraph)
			return
		case *ast.Image:
			formatted = true
			emit("[Изображение", style)
			if n.HasChildren() {
				emit(" · ", style)
			}
			suffix = "]"
		case *ast.Link:
			formatted = true
			dest := html.UnescapeString(string(util.UnescapePunctuations(n.Destination)))
			// Collect the title with the same escaping and emphasis as ordinary
			// text, including titles like [**Article**](...).
			start := len(parts)
			for child := n.FirstChild(); child != nil; child = child.NextSibling() {
				visit(child, style, level, depth+1)
			}
			var title strings.Builder
			for _, part := range parts[start:] {
				if t, ok := part.(*widget.TextSegment); ok {
					if title.Len() == 0 {
						style = t.Style
					}
					title.WriteString(t.Text)
					if !t.Style.Inline {
						title.WriteByte(' ')
					}
				}
			}
			parts = parts[:start]
			link(one(title.String()), dest, style)
			return
		case *ast.AutoLink:
			link(string(n.Label(source)), string(n.URL(source)), style)
			return
		case *ast.RawHTML:
			emit(string(n.Segments.Value(source)), style)
			return
		case *ast.HTMLBlock:
			// Preserve literal markup and closing tags in the selectable plain view.
			overflow = true
			return
		}
		for child := node.FirstChild(); child != nil; child = child.NextSibling() {
			visit(child, style, level, depth+1)
		}
		emit(suffix, widget.RichTextStyleInline)
		if node.Type() == ast.TypeBlock {
			newline()
		}
	}
	visit(doc, widget.RichTextStyleInline, 0, 0)
	if !formatted || overflow || len(parts) == 0 {
		return nil
	}
	body := widget.NewRichText(parts...)
	body.Wrapping = fyne.TextWrapWord
	return body
}

func (d *desk) chatPost(author obj, date string, message string, invitation obj) obj {
	header := row(author, stretch(), hint(date))
	if invitation != nil {
		return col(header, invitation, widget.NewSeparator())
	}
	plain := wrap(message)
	plain.Selectable = true
	rich := chatMarkdown(message, func(raw string) {
		if d.c != nil && d.c.offline {
			d.notice("Для перехода по ссылке подключитесь к серверу")
			return
		}
		d.confirmWebLink(raw, true)
	})
	if rich == nil {
		return col(header, plain, widget.NewSeparator())
	}
	plain.Hide()
	toggle := button("Исходник", nil, nil)
	toggle.OnTapped = func() {
		if plain.Visible() {
			plain.Hide()
			rich.Show()
			toggle.SetText("Исходник")
		} else {
			rich.Hide()
			plain.Show()
			toggle.SetText("Оформление")
		}
	}
	header.Add(toggle)
	return col(header, rich, plain, widget.NewSeparator())
}
