package ui

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
)

type itemKind int

const (
	kindNote itemKind = iota
	kindFolder
	kindTag
	kindAll       // every note
	kindTodos     // every to-do
	kindTrash     // the trash
	kindConflicts // copies kept after sync conflicts
	kindLink      // links dialog entry
	kindHeader    // non-selectable section heading
)

// item is one row in a list.
type item struct {
	kind   itemKind
	id     string
	title  string
	right  string         // right-aligned column (age, count)
	accent lipgloss.Color // header color
	unsent bool           // has changes the server doesn't have

	// Notebooks in the sidebar.
	indent int
	parent bool // has notebooks inside
	folded bool

	// Entries of the note list are two lines: the second shows where the
	// note is (if that isn't obvious) and how it begins.
	card  bool
	where string
	note  *joplin.Item
}

func (it item) key() string { return fmt.Sprint(it.kind, it.id) }

func (it item) height() int {
	if it.card {
		return 2
	}
	return 1
}

// list is a scrollable cursor over items.
type list struct {
	items  []item
	cursor int
	offset int // first visible item
}

func (l *list) selected() *item {
	if l.cursor < 0 || l.cursor >= len(l.items) || l.items[l.cursor].kind == kindHeader {
		return nil
	}
	return &l.items[l.cursor]
}

// move shifts the cursor by delta, skipping headers.
func (l *list) move(delta int) {
	if len(l.items) == 0 {
		return
	}
	step := 1
	if delta < 0 {
		step = -1
	}
	target := max(0, min(len(l.items)-1, l.cursor+delta))
	for _, dir := range []int{step, -step} { // past the end: search the other way
		for c := target; c >= 0 && c < len(l.items); c += dir {
			if l.items[c].kind != kindHeader {
				l.cursor = c
				return
			}
		}
	}
}

func (l *list) top()    { l.cursor = 0; l.move(0) }
func (l *list) bottom() { l.cursor = len(l.items) - 1; l.move(0) }

// setItems replaces the items, keeping the same one selected if it is still
// there and the cursor in place otherwise.
func (l *list) setItems(items []item) {
	key := ""
	if sel := l.selected(); sel != nil {
		key = sel.key()
	}
	l.items = items
	if key == "" || !l.selectKey(key) {
		l.cursor = max(0, min(l.cursor, len(items)-1))
		l.move(0)
	}
}

func (l *list) selectKey(key string) bool {
	for i, it := range l.items {
		if it.key() == key {
			l.cursor = i
			return true
		}
	}
	return false
}

// scroll picks the offset that keeps the cursor visible within height lines.
func (l *list) scroll(height int) {
	if len(l.items) == 0 {
		l.offset = 0
		return
	}
	l.offset = max(0, min(l.offset, l.cursor))
	lines := func(from, to int) (n int) {
		for _, it := range l.items[from : to+1] {
			n += it.height()
		}
		return n
	}
	used := lines(l.offset, l.cursor)
	for used > height && l.offset < l.cursor {
		used -= l.items[l.offset].height()
		l.offset++
	}
	// Show the heading above the first entry, and don't leave the bottom
	// empty while there is more above.
	if o := l.offset; o > 0 && l.items[o-1].kind == kindHeader && used < height {
		l.offset--
	}
	for total := lines(l.offset, len(l.items)-1); l.offset > 0; l.offset-- {
		if total += l.items[l.offset-1].height(); total > height {
			break
		}
	}
}

// at returns the index of the item drawn on a line, or -1.
func (l *list) at(line int) int {
	for i := l.offset; i < len(l.items) && line >= 0; i++ {
		if line < l.items[i].height() {
			return i
		}
		line -= l.items[i].height()
	}
	return -1
}

func (l *list) render(width, height int, accent lipgloss.Color, focused bool) string {
	l.scroll(height)
	var rows []string
	for i, used := l.offset, 0; i < len(l.items) && used < height; i++ {
		it := l.items[i]
		used += it.height()
		if it.card {
			rows = append(rows, renderCard(it, width, i == l.cursor, accent, focused))
		} else {
			rows = append(rows, renderRow(it, width, i == l.cursor, accent, focused))
		}
	}
	return clampLines(strings.Join(rows, "\n"), height)
}

func selectionBar(selected bool, accent lipgloss.Color, focused bool) string {
	switch {
	case selected && focused:
		return fg(accent).Render("▌")
	case selected:
		return fg(cSurface2).Render("▌")
	}
	return " "
}

func titleStyle(selected, done bool, accent lipgloss.Color, focused bool) lipgloss.Style {
	switch {
	case selected && focused:
		return fg(accent).Bold(true)
	case selected:
		return sText.Bold(true)
	case done:
		return sDim
	}
	return sText
}

// renderRow draws a one-line entry: bar | icon title | count.
func renderRow(it item, width int, selected bool, accent lipgloss.Color, focused bool) string {
	if it.kind == kindHeader {
		return renderHeader(it, width)
	}
	icon, c := "", cOverlay1
	switch it.kind {
	case kindAll:
		icon, c = "≡ ", cMauve
	case kindTodos:
		icon, c = "○ ", cPeach
	case kindTag:
		icon, c = "# ", cTeal
	case kindTrash:
		icon = "⊘ "
	case kindConflicts:
		icon, c = "! ", cRed
	case kindFolder:
		icon, c = "▪ ", cBlue
		if it.parent && it.folded {
			icon = "▸ "
		} else if it.parent {
			icon = "▾ "
		}
	}
	icon = strings.Repeat("  ", min(it.indent, 6)) + icon
	right := it.right
	if right != "" {
		right = " " + right
	}
	titleW := max(0, width-2-lipgloss.Width(icon)-lipgloss.Width(right)-1)
	row := selectionBar(selected, accent, focused) + " " + fg(c).Render(icon) +
		titleStyle(selected, false, accent, focused).Render(fit(it.title, titleW)) + sFaint.Render(right) + " "
	return selection(fit(row, width), width, selected)
}

// renderCard draws a note in the note list:
//
//	▌ ○ Title                 2h
//	▌ Notebook · how it begins
func renderCard(it item, width int, selected bool, accent lipgloss.Color, focused bool) string {
	bar := selectionBar(selected, accent, focused)
	icon := ""
	done := false
	switch {
	case it.kind == kindFolder:
		icon = fg(cBlue).Render("▪ ")
	case it.note.IsTodo() && it.note.Done():
		icon, done = fg(cGreen).Render("✓ "), true
	case it.note.IsTodo():
		icon = fg(cPeach).Render("○ ")
	}
	right := sDim.Render(it.right)
	if it.unsent {
		right = fg(cYellow).Render("• ") + right
	}
	titleW := max(0, width-4-lipgloss.Width(icon)-lipgloss.Width(right))
	first := bar + " " + icon + titleStyle(selected, done, accent, focused).Render(fit(it.title, titleW)) + " " + right + " "

	second := ""
	if it.where != "" {
		second = fg(cBlue).Render(it.where)
	}
	if s := snippet(it.note, width); s != "" {
		if second != "" {
			second += sFaint.Render(" · ")
		}
		second += sDim.Render(s)
	} else if second == "" {
		second = sFaint.Render("no text")
	}
	return selection(fit(first, width), width, selected) + "\n" +
		selection(bar+" "+fit(second, width-3)+" ", width, selected)
}

func selection(row string, width int, selected bool) string {
	if selected {
		return paint(row, cSurface0, width)
	}
	return row
}

// renderHeader draws a section heading: " Tags ─────────".
func renderHeader(it item, width int) string {
	label := " " + it.title + " "
	ruleW := width - lipgloss.Width(label) - 1
	if ruleW < 1 {
		return fg(it.accent).Bold(true).Render(fit(label, width))
	}
	return fg(it.accent).Bold(true).Render(label) + fg(cSurface1).Render(strings.Repeat("─", ruleW)) + " "
}

// --- item constructors ---

func headerItem(title string, accent lipgloss.Color) item {
	return item{kind: kindHeader, title: title, accent: accent}
}

// noteCard is a note's (or trashed notebook's) entry in the note list.
func (m *Model) noteCard(n *joplin.Item, showWhere bool) item {
	it := item{
		kind: kindNote, id: n.ID(), title: titleOf(n), right: age(n.UserUpdated()),
		unsent: m.opts.Store.Unsent(n.ID()), card: true, note: n,
	}
	if n.Type == joplin.TypeFolder {
		it.kind, it.where = kindFolder, "notebook"
	} else if showWhere {
		if f := m.opts.Store.Item(n.ParentID()); f != nil {
			it.where = titleOf(f)
		}
	}
	return it
}

func (m *Model) folderItem(f store.Folder) item {
	it := item{kind: kindFolder, id: f.ID(), title: titleOf(f.Item), indent: f.Depth}
	if f.Notes > 0 {
		it.right = commas(f.Notes)
	}
	return it
}

func titleOf(it *joplin.Item) string {
	switch t := cleanLine(it.Title); {
	case it.Encrypted() && it.Type == joplin.TypeFolder:
		return "Encrypted notebook"
	case it.Encrypted():
		return "Encrypted note"
	case t == "":
		return "Untitled"
	default:
		return t
	}
}

var (
	snippetSkip = regexp.MustCompile("^(```|~~~|---|===|[* ]+$|\\|?[-: |]+\\|?$)")
	snippetMark = regexp.MustCompile(`^(#{1,6} |> ?|[-*+] \[[ xX]\] |[-*+] |\d+[.)] )+|\*\*|__|` + "`")
)

var snippetEmph = regexp.MustCompile(`\*([^\s*](?:[^*]*[^\s*])?)\*`)

// snippet returns the first words of a note's text, without Markdown marks
// and without repeating the title.
func snippet(n *joplin.Item, width int) string {
	if n == nil || n.Type != joplin.TypeNote || n.Encrypted() || n.Locked() {
		return ""
	}
	// Enough for any screen; notes can be megabytes long.
	body := n.Body
	if len(body) > 4000 {
		body = strings.ToValidUTF8(body[:4000], "")
	}
	if n.Get("markup_language") == joplin.MarkupHTML {
		body = htmlText(body)
	}
	out := ""
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || snippetSkip.MatchString(l) {
			continue
		}
		l = mdLink.ReplaceAllString(l, "$2")
		l = snippetEmph.ReplaceAllString(snippetMark.ReplaceAllString(l, ""), "$1")
		l = cleanLine(l)
		if l == "" || (out == "" && strings.EqualFold(l, cleanLine(n.Title))) {
			continue
		}
		if out != "" {
			out += " "
		}
		if out += l; lipgloss.Width(out) >= width {
			break
		}
	}
	return out
}

// --- formatting ---

// clean removes control characters. Notes can come from web pages or other
// people, and escape sequences in them must not reach the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069') {
			return -1
		}
		return r
	}, s)
}

var sgrCode = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// cleanStyled is clean for a line with colors: those stay. Rendering Markdown
// brings back control characters written as entities, such as &#27;.
func cleanStyled(s string) string {
	var b strings.Builder
	text := func(s string) { b.WriteString(strings.ReplaceAll(clean(s), "\t", " ")) }
	at := 0
	for _, m := range sgrCode.FindAllStringIndex(s, -1) {
		text(s[at:m[0]])
		b.WriteString(s[m[0]:m[1]])
		at = m[1]
	}
	text(s[at:])
	return b.String()
}

// expandTabs replaces tabs by spaces. The terminal would move on to its next
// tab stop, which makes a line wider than it was measured to be; it then wraps
// and shifts the whole screen.
func expandTabs(s string) string {
	if !strings.Contains(s, "\t") {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		var b strings.Builder
		col := 0
		for j, part := range strings.Split(l, "\t") {
			if j > 0 {
				n := tabWidth - col%tabWidth
				b.WriteString(strings.Repeat(" ", n))
				col += n
			}
			b.WriteString(part)
			col += ansi.StringWidth(part)
		}
		lines[i] = b.String()
	}
	return strings.Join(lines, "\n")
}

func cleanLine(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

// age formats how long ago a time (Unix milliseconds) was: 5m, 3h, 2d, 4w or
// a date.
func age(ms int64) string {
	if ms <= 0 {
		return ""
	}
	t := time.UnixMilli(ms)
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 14*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dw", int(d.Hours()/24/7))
	}
	return t.Format("Jan 2006")
}

func ago(ms int64) string {
	switch a := age(ms); {
	case a == "":
		return ""
	case a == "now":
		return "just now"
	case strings.Contains(a, " "):
		return "in " + a
	default:
		return a + " ago"
	}
}

func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return commas(n) + " " + many
}
