package panel

// A safe subset of Markdown for plugin READMEs and markdown blocks: headings,
// paragraphs, lists, fenced code, `code`, **bold**, *italic* and links. Every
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
	mdInlineRe = regexp.MustCompile("`([^`\n]+)`" + `|\[([^\]\n]+)\]\(([^)\s]+)\)|\*\*([^*\n]+)\*\*|\*([^*\n]+)\*`)
	mdOrdered  = regexp.MustCompile(`^\d{1,3}[.)]\s+`)
)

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
			text, target := sub(2), sub(3)
			if href, ok := safeHref(target); ok {
				ext := ""
				if !strings.HasPrefix(href, "/") {
					ext = ` target="_blank"`
				}
				b.WriteString(`<a href="` + html.EscapeString(href) + `" rel="noopener noreferrer"` + ext + `>` + html.EscapeString(text) + `</a>`)
			} else {
				b.WriteString(html.EscapeString(text + " (" + target + ")"))
			}
		case m[8] >= 0:
			b.WriteString("<strong>" + html.EscapeString(sub(4)) + "</strong>")
		case m[10] >= 0:
			b.WriteString("<em>" + html.EscapeString(sub(5)) + "</em>")
		}
	}
	b.WriteString(html.EscapeString(s[last:]))
	return b.String()
}

// renderMarkdown renders the safe subset. The output holds only the tags it
// writes itself: h3-h5, p, ul, ol, li, pre, code, strong, em and a.
func renderMarkdown(src string) template.HTML {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var b strings.Builder
	var para []string
	list := "" // "ul" or "ol" while a list is open
	flush := func() {
		if len(para) > 0 {
			b.WriteString("<p>" + mdInline(strings.Join(para, " ")) + "</p>\n")
			para = nil
		}
	}
	closeList := func() {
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
			b.WriteString("<li>" + mdInline(strings.TrimSpace(trim[2:])) + "</li>\n")
		case mdOrdered.MatchString(trim):
			flush()
			if list != "ol" {
				closeList()
				list = "ol"
				b.WriteString("<ol>\n")
			}
			b.WriteString("<li>" + mdInline(mdOrdered.ReplaceAllString(trim, "")) + "</li>\n")
		default:
			closeList()
			para = append(para, trim)
		}
	}
	flush()
	closeList()
	return template.HTML(b.String())
}
