package panel

// A safe subset of Markdown for plugin READMEs and markdown blocks: headings,
// paragraphs, lists, tables, fenced code, `code`, **bold**, *italic* and links. Every
// piece of text is HTML-escaped; no raw HTML passes. A link is kept only when
// it goes to https: or to a panel path (/...); other links become text.

import (
	"html"
	"html/template"
	"net/url"
	"regexp"
	"strings"
)

var (
	mdInlineRe = regexp.MustCompile("``\\s?(.+?)\\s?``|`([^`\n]+)`" + `|\[([^\]\n]+)\]\(([^)\s]+)\)|\*\*([^*\n]+)\*\*|\*([^*\n]+)\*`)
	mdOrdered  = regexp.MustCompile(`^\d{1,3}[.)]\s+`)
	mdTableSep = regexp.MustCompile(`^\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?$`)
)

// mdCells splits a table row on "|". A pipe inside `code` or written as \| stays in the cell.
func mdCells(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimPrefix(row, "|")
	if strings.HasSuffix(row, "|") && !strings.HasSuffix(row, "\\|") {
		row = row[:len(row)-1]
	}
	var cells []string
	var cur strings.Builder
	inCode := false
	for i := 0; i < len(row); i++ {
		c := row[i]
		switch {
		case c == '\\' && i+1 < len(row) && row[i+1] == '|':
			cur.WriteByte('|')
			i++
		case c == '`':
			inCode = !inCode
			cur.WriteByte(c)
		case c == '|' && !inCode:
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

// mdIsTable reports whether lines[i] starts a table: a row with "|" and a separator line below it.
func mdIsTable(lines []string, i int) bool {
	return i+1 < len(lines) && strings.Contains(lines[i], "|") && mdTableSep.MatchString(strings.TrimSpace(lines[i+1]))
}

// safeHref returns the link target if it is https: or a panel path.
func safeHref(raw string) (string, bool) {
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") && !strings.HasPrefix(raw, "/\\") {
		if u, err := url.Parse(raw); err == nil && u.Scheme == "" && u.Host == "" {
			return raw, true
		}
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", false
	}
	return u.String(), true
}

// mdInline renders one line of text with inline marks.
func mdInline(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range mdInlineRe.FindAllStringSubmatchIndex(s, -1) {
		b.WriteString(html.EscapeString(s[last:m[0]]))
		last = m[1]
		sub := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return s[m[2*i]:m[2*i+1]]
		}
		switch {
		case m[2] >= 0:
			b.WriteString("<code>" + html.EscapeString(sub(1)) + "</code>")
		case m[4] >= 0:
			b.WriteString("<code>" + html.EscapeString(sub(2)) + "</code>")
		case m[6] >= 0:
			text, target := sub(3), sub(4)
			if href, ok := safeHref(target); ok {
				ext := ""
				if !strings.HasPrefix(href, "/") {
					ext = ` target="_blank"`
				}
				b.WriteString(`<a href="` + html.EscapeString(href) + `" rel="noopener noreferrer"` + ext + `>` + html.EscapeString(text) + `</a>`)
			} else {
				b.WriteString(html.EscapeString(text + " (" + target + ")"))
			}
		case m[10] >= 0:
			b.WriteString("<strong>" + html.EscapeString(sub(5)) + "</strong>")
		case m[12] >= 0:
			b.WriteString("<em>" + html.EscapeString(sub(6)) + "</em>")
		}
	}
	b.WriteString(html.EscapeString(s[last:]))
	return b.String()
}

// renderMarkdown renders the safe subset. The output holds only the tags it
// writes itself: h3-h5, p, ul, ol, li, table, thead, tbody, tr, th, td, pre, code, strong, em and a.
func renderMarkdown(src string) template.HTML {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var b strings.Builder
	var para []string
	list := ""        // "ul" or "ol" while a list is open
	var item []string // text of the open list item
	flushItem := func() {
		if item != nil {
			b.WriteString("<li>" + mdInline(strings.Join(item, " ")) + "</li>\n")
			item = nil
		}
	}
	flush := func() {
		if len(para) > 0 {
			b.WriteString("<p>" + mdInline(strings.Join(para, " ")) + "</p>\n")
			para = nil
		}
	}
	closeList := func() {
		flushItem()
		if list != "" {
			b.WriteString("</" + list + ">\n")
			list = ""
		}
	}
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], " \t")
		trim := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trim, "```"):
			flush()
			closeList()
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
				code = append(code, lines[i])
			}
			b.WriteString("<pre><code>" + html.EscapeString(strings.Join(code, "\n")) + "</code></pre>\n")
		case trim == "":
			flush()
			closeList()
		case mdIsTable(lines, i):
			flush()
			closeList()
			head := mdCells(trim)
			b.WriteString("<div class=\"md-table\"><table>\n<thead><tr>")
			for _, c := range head {
				b.WriteString("<th>" + mdInline(c) + "</th>")
			}
			b.WriteString("</tr></thead>\n<tbody>\n")
			for i += 2; i < len(lines) && strings.TrimSpace(lines[i]) != "" && strings.Contains(lines[i], "|"); i++ {
				row := mdCells(lines[i])
				b.WriteString("<tr>")
				for j := range head {
					c := ""
					if j < len(row) {
						c = row[j]
					}
					b.WriteString("<td>" + mdInline(c) + "</td>")
				}
				b.WriteString("</tr>\n")
			}
			i--
			b.WriteString("</tbody></table></div>\n")
		case strings.HasPrefix(trim, "#"):
			flush()
			closeList()
			n := len(trim) - len(strings.TrimLeft(trim, "#"))
			text := strings.TrimSpace(trim[n:])
			if n > 3 {
				n = 3
			}
			tag := []string{"", "h3", "h4", "h5"}[n]
			b.WriteString("<" + tag + ">" + mdInline(text) + "</" + tag + ">\n")
		case strings.HasPrefix(trim, "- ") || strings.HasPrefix(trim, "* "):
			flush()
			if list != "ul" {
				closeList()
				list = "ul"
				b.WriteString("<ul>\n")
			}
			flushItem()
			item = []string{strings.TrimSpace(trim[2:])}
		case mdOrdered.MatchString(trim):
			flush()
			if list != "ol" {
				closeList()
				list = "ol"
				b.WriteString("<ol>\n")
			}
			flushItem()
			item = []string{mdOrdered.ReplaceAllString(trim, "")}
		case item != nil && line != trim:
			item = append(item, trim) // an indented line continues the open list item
		default:
			closeList()
			para = append(para, trim)
		}
	}
	flush()
	closeList()
	return template.HTML(b.String())
}
