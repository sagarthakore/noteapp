package ui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
	"golang.org/x/net/html"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

const (
	// maxTextWidth keeps lines readable on wide terminals.
	maxTextWidth = 100
	// Notes above maxMarkdown bytes are shown as plain text: formatting them
	// would make moving through the list stutter.
	maxMarkdown = 200_000
)

func ptr[T any](v T) *T { return &v }

func markdownStyle() ansi.StyleConfig {
	color := func(c lipgloss.Color) *string { return ptr(string(c)) }
	prim := func(c lipgloss.Color) ansi.StylePrimitive { return ansi.StylePrimitive{Color: color(c)} }
	heading := func(prefix string, c lipgloss.Color) ansi.StyleBlock {
		return ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: prefix, Color: color(c), Bold: ptr(true)}}
	}
	return ansi.StyleConfig{
		Document:   ansi.StyleBlock{StylePrimitive: prim(cText)},
		BlockQuote: ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Color: color(cSubtext0), Italic: ptr(true)}, Indent: ptr(uint(1)), IndentToken: ptr("▎ ")},
		List:       ansi.StyleList{LevelIndent: 2},
		Heading:    ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{BlockSuffix: "\n", Bold: ptr(true)}},
		H1:         heading("◆ ", cMauve),
		H2:         heading("◆ ", cBlue),
		H3:         heading("◇ ", cTeal),
		H4:         heading("◇ ", cGreen),
		H5:         heading("", cPeach),
		H6:         heading("", cYellow),

		Strikethrough:  ansi.StylePrimitive{CrossedOut: ptr(true)},
		Emph:           ansi.StylePrimitive{Color: color(cFlamingo), Italic: ptr(true)},
		Strong:         ansi.StylePrimitive{Color: color(cPeach), Bold: ptr(true)},
		HorizontalRule: ansi.StylePrimitive{Color: color(cSurface2), Format: "\n────────\n"},
		Item:           ansi.StylePrimitive{BlockPrefix: "• "},
		Enumeration:    ansi.StylePrimitive{BlockPrefix: ". "},
		Task:           ansi.StyleTask{Ticked: "✓ ", Unticked: "○ "},
		Link:           ansi.StylePrimitive{Color: color(cOverlay1), Underline: ptr(true)},
		LinkText:       ansi.StylePrimitive{Color: color(cBlue), Bold: ptr(true)},
		Image:          ansi.StylePrimitive{Color: color(cOverlay1), Underline: ptr(true)},
		ImageText:      ansi.StylePrimitive{Color: color(cSapphire), Format: "▣ {{.text}}"},
		Code:           ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: " ", Suffix: " ", Color: color(cGreen), BackgroundColor: color(cSurface0)}},
		CodeBlock: ansi.StyleCodeBlock{
			StyleBlock: ansi.StyleBlock{StylePrimitive: prim(cSubtext1), Margin: ptr(uint(2))},
			Theme:      "catppuccin-mocha",
		},
		Table: ansi.StyleTable{CenterSeparator: ptr("┼"), ColumnSeparator: ptr("│"), RowSeparator: ptr("─")},
	}
}

// renderBody formats a note's text as lines at most width cells wide.
func renderBody(n *joplin.Item, width int) []string {
	width = max(10, min(width, maxTextWidth))
	body := strings.ReplaceAll(n.Body, "\r\n", "\n")
	if n.Get("markup_language") == joplin.MarkupHTML {
		body = htmlText(body)
	}
	body = expandTabs(clean(body))
	plain := func() []string {
		return strings.Split(xansi.Wrap(body, width, ""), "\n")
	}
	if n.Get("markup_language") == joplin.MarkupHTML || len(body) > maxMarkdown {
		return plain()
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(markdownStyle()), glamour.WithWordWrap(width),
		glamour.WithPreservedNewLines(), // as Joplin does by default
		glamour.WithColorProfile(lipgloss.ColorProfile()), glamour.WithChromaFormatter("terminal16m"),
	)
	if err != nil {
		return plain()
	}
	out, err := r.Render(tidyLinks(body))
	if err != nil {
		return plain()
	}
	lines := strings.Split(strings.Trim(out, "\n"), "\n")
	for i, l := range lines {
		lines[i] = cleanStyled(l)
	}
	for len(lines) > 1 && strings.TrimSpace(xansi.Strip(lines[0])) == "" {
		lines = lines[1:]
	}
	return lines
}

var (
	// [text](target "title"), with an optional ! for images.
	mdLink   = regexp.MustCompile(`(!?)\[([^\]\n]*)\]\(<?([^)\s>]+)>?(?:\s+"[^"\n]*")?\)`)
	htmlLink = regexp.MustCompile(`(?i)<(?:img|a)\b[^>]*?\b(?:src|href)\s*=\s*["']([^"']+)["']`)
	bareURL  = regexp.MustCompile(`https?://[^\s<>"')\]]+`)
	internal = regexp.MustCompile(`^:/([0-9a-fA-F]{32})(#.*)?$`)
)

// tidyLinks shows Joplin's internal links by their text only: their target is
// an id that means nothing to the reader. Code blocks are left as they are.
func tidyLinks(body string) string {
	lines := strings.Split(body, "\n")
	fence := ""
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence = t[:3]
			continue
		}
		lines[i] = mdLink.ReplaceAllStringFunc(l, func(s string) string {
			p := mdLink.FindStringSubmatch(s)
			if !internal.MatchString(p[3]) {
				return s
			}
			text := strings.Trim(strings.TrimSpace(p[2]), "*_")
			if text == "" {
				text = "attachment"
			}
			if p[1] == "!" {
				return "*▣ " + text + "*"
			}
			return "*→ " + text + "*"
		})
	}
	return strings.Join(lines, "\n")
}

// link is something a note points to: a web address, another note or an
// attachment.
type link struct {
	text string
	url  string // web address
	id   string // note or attachment
}

// linksIn lists the links in a note, each target once.
func linksIn(body string) []link {
	var out []link
	seen := map[string]bool{}
	add := func(text, target string) {
		if seen[target] {
			return
		}
		seen[target] = true
		text = cleanLine(text)
		if m := internal.FindStringSubmatch(target); m != nil {
			out = append(out, link{text: text, id: strings.ToLower(m[1])})
		} else if l := strings.ToLower(target); strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "mailto:") {
			out = append(out, link{text: text, url: clean(target)})
		}
	}
	for _, m := range mdLink.FindAllStringSubmatch(body, -1) {
		add(m[2], m[3])
	}
	for _, m := range htmlLink.FindAllStringSubmatch(body, -1) {
		add("", html.UnescapeString(m[1]))
	}
	for _, u := range bareURL.FindAllString(body, -1) {
		add("", strings.TrimRight(u, ".,;:!?"))
	}
	return out
}

// htmlText reduces an HTML note, such as a web clipping, to its text.
func htmlText(src string) string {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	skip := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		tok := z.Token()
		switch tt {
		case html.TextToken:
			if skip == 0 {
				text := strings.Join(strings.Fields(tok.Data), " ")
				if text == "" {
					continue
				}
				if strings.TrimLeft(tok.Data, " \t\n") != tok.Data && !strings.HasSuffix(b.String(), "\n") {
					b.WriteByte(' ')
				}
				b.WriteString(text)
				if strings.TrimRight(tok.Data, " \t\n") != tok.Data {
					b.WriteByte(' ')
				}
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			switch tok.Data {
			case "script", "style", "head", "title":
				if tt == html.StartTagToken {
					skip++
				} else if tt == html.EndTagToken && skip > 0 {
					skip--
				}
			case "li":
				if tt == html.StartTagToken {
					b.WriteString("\n• ")
				}
			case "br", "tr":
				b.WriteByte('\n')
			case "p", "div", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "table", "blockquote", "pre", "section", "article":
				b.WriteString("\n\n")
			}
		}
	}
	return strings.TrimSpace(regexp.MustCompile(`[ \t]*\n[ \t]*(\n\s*)+`).ReplaceAllString(b.String(), "\n\n"))
}
