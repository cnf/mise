// Package md renders the small Markdown subset used in step text and part
// notes: headings, bullet and numbered lists, paragraphs, **bold**, *italic*,
// `code` and http(s) links. Nothing else is interpreted.
//
// The input is HTML-escaped before any formatting, so the output can only
// contain the tags this package emits; user text can never add markup.
package md

import (
	"html"
	"html/template"
	"regexp"
	"strings"
)

var (
	codeRe   = regexp.MustCompile("`([^`]+)`")
	boldRe   = regexp.MustCompile(`\*\*(.+?)\*\*`)
	italicRe = regexp.MustCompile(`\*([^*\s](?:[^*]*[^*\s])?)\*`)
	linkRe   = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^\s)]+)\)`)
	headRe   = regexp.MustCompile(`^(#{1,3})\s+(.*)$`)
	bulletRe = regexp.MustCompile(`^\s*[-*]\s+(.*)$`)
	numRe    = regexp.MustCompile(`^\s*\d+[.)]\s+(.*)$`)
)

// Render converts src to HTML.
func Render(src string) template.HTML {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	var out strings.Builder
	var para []string
	list := "" // "ul", "ol" or ""

	flushPara := func() {
		if len(para) > 0 {
			out.WriteString("<p>" + strings.Join(para, "<br>\n") + "</p>\n")
			para = nil
		}
	}
	closeList := func() {
		if list != "" {
			out.WriteString("</" + list + ">\n")
			list = ""
		}
	}
	openList := func(kind string) {
		if list != kind {
			closeList()
			out.WriteString("<" + kind + ">\n")
			list = kind
		}
	}

	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			flushPara()
			closeList()
		case headRe.MatchString(trimmed):
			flushPara()
			closeList()
			m := headRe.FindStringSubmatch(trimmed)
			// # is the step title's level; body headings start one below it
			tag := "h" + string(rune('3'+len(m[1])-1))
			out.WriteString("<" + tag + ">" + inline(m[2]) + "</" + tag + ">\n")
		case bulletRe.MatchString(line):
			flushPara()
			openList("ul")
			out.WriteString("<li>" + inline(bulletRe.FindStringSubmatch(line)[1]) + "</li>\n")
		case numRe.MatchString(line):
			flushPara()
			openList("ol")
			out.WriteString("<li>" + inline(numRe.FindStringSubmatch(line)[1]) + "</li>\n")
		default:
			closeList()
			para = append(para, inline(trimmed))
		}
	}
	flushPara()
	closeList()
	return template.HTML(out.String())
}

// inline escapes s and applies the inline formatting. Code spans are lifted out
// first so their contents are never formatted.
func inline(s string) string {
	s = html.EscapeString(s)
	var codes []string
	s = codeRe.ReplaceAllStringFunc(s, func(m string) string {
		codes = append(codes, "<code>"+codeRe.FindStringSubmatch(m)[1]+"</code>")
		return "\x00" + string(rune('0'+len(codes)-1)) + "\x00"
	})
	s = linkRe.ReplaceAllString(s, `<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>`)
	s = boldRe.ReplaceAllString(s, "<strong>$1</strong>")
	s = italicRe.ReplaceAllString(s, "<em>$1</em>")
	for i, c := range codes {
		s = strings.Replace(s, "\x00"+string(rune('0'+i))+"\x00", c, 1)
	}
	return s
}
