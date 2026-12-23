package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

const (
	threePaneWidth = 110 // from here on all three panes fit side by side
	twoPaneWidth   = 72
	minWidth       = 40
	minHeight      = 10
	noteMargin     = 2
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// View implements tea.Model.
func (m *Model) View() string {
	if !m.hold || m.screen == "" {
		m.screen = m.draw()
	}
	return m.screen
}

func (m *Model) draw() string {
	if m.width == 0 || m.height == 0 {
		return "starting noteapp…"
	}
	if m.width < minWidth || m.height < minHeight {
		return "terminal too small for noteapp"
	}
	h := m.height - 1
	body := clampLines(m.viewPanes(h), h)
	switch {
	case m.dialog != nil:
		body = overlay(body, m.viewDialog(h), m.width)
	case m.showHelp:
		body = overlay(body, m.viewHelp(h), m.width)
	}
	out := body + "\n" + m.viewStatus()
	if !m.opts.OpaqueBackground {
		return out
	}
	return paint(out, cBase, m.width)
}

// panel gives a block a solid background in opaque mode only; in the default
// transparent mode the terminal's own background shows.
func (m *Model) panel(s string, bg lipgloss.Color, width int) string {
	if !m.opts.OpaqueBackground {
		return s
	}
	return paint(s, bg, width)
}

func (m *Model) spinner() string { return spinnerFrames[m.frame%len(spinnerFrames)] }

// --- layout ---

// noteOnly reports whether the note has the window to itself: from when it is
// opened to read or edit until going back to the list.
func (m *Model) noteOnly() bool { return m.focus == paneNote && !m.beside }

// noteLayout returns the width of the text in a note pane, and the margin left
// of it. A note on its own is centered.
func (m *Model) noteLayout(w int) (textW, margin int) {
	inner := w - 2
	textW, margin = min(maxTextWidth, inner-2*noteMargin), noteMargin
	if m.noteOnly() {
		margin = max(noteMargin, (inner-textW)/2)
	}
	return textW, margin
}

// widths returns the width of each pane, 0 for the ones that aren't shown. On
// narrower terminals the panes around the focused one are shown.
func (m *Model) widths() (w [3]int) {
	side := max(24, min(34, m.width/5))
	notes := max(34, min(50, m.width*3/10))
	switch {
	case m.noteOnly():
		w[paneNote] = m.width
	case m.width >= threePaneWidth:
		w = [3]int{side, notes, m.width - side - notes}
	case m.width >= twoPaneWidth && m.focus == paneSide:
		w = [3]int{side, m.width - side, 0}
	case m.width >= twoPaneWidth:
		w = [3]int{0, notes, m.width - notes}
	default:
		w[m.focus] = m.width
	}
	return w
}

// hit finds the pane at a screen position, and the line inside its border.
func (m *Model) hit(x, y int) (p paneID, line int, ok bool) {
	if y < 1 || y >= m.height-2 {
		return 0, 0, false
	}
	for i, w := range m.widths() {
		if x < w {
			return paneID(i), y - 1, true
		}
		x -= w
	}
	return 0, 0, false
}

// pageRows is how far page up and down move.
func (m *Model) pageRows() int {
	if m.focus == paneList {
		return max(1, (m.height-4)/2)
	}
	return max(1, m.height-6)
}

func (m *Model) viewPanes(h int) string {
	w := m.widths()
	var panes []string
	if w[paneSide] > 0 {
		panes = append(panes, m.viewSide(w[paneSide], h))
	}
	if w[paneList] > 0 {
		panes = append(panes, m.viewList(w[paneList], h))
	}
	if w[paneNote] > 0 {
		panes = append(panes, m.viewNote(w[paneNote], h))
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, panes...)
}

// box draws a rounded frame with the title (and optional info) set into the
// top border: ╭─ Title ───────── info ─╮
func box(width, height int, title, info, content string, accent lipgloss.Color, focused bool) string {
	border, titleColor := cSurface1, cSubtext0
	if focused {
		border, titleColor = accent, accent
	}
	bs := fg(border)
	inner := width - 2

	infoPart := ""
	if info != "" {
		infoPart = " " + sDim.Render(truncate(info, max(0, inner/2))) + " "
	}
	titleW := width - 4 - lipgloss.Width(infoPart) - 2
	titlePart := " " + fg(titleColor).Bold(true).Render(truncate(title, max(0, titleW))) + " "
	fill := max(0, width-4-lipgloss.Width(titlePart)-lipgloss.Width(infoPart))

	var b strings.Builder
	b.WriteString(bs.Render("╭─") + titlePart + bs.Render(strings.Repeat("─", fill)) + infoPart + bs.Render("─╮"))
	for _, l := range strings.Split(clampLines(content, max(0, height-2)), "\n") {
		b.WriteString("\n" + bs.Render("│") + fit(l, inner) + bs.Render("│"))
	}
	b.WriteString("\n" + bs.Render("╰"+strings.Repeat("─", inner)+"╯"))
	return b.String()
}

// --- sidebar and note list ---

func (m *Model) viewSide(w, h int) string {
	focused := m.focus == paneSide
	content := m.side.render(w-2, h-2, sideAccent, focused)
	return m.panel(box(w, h, "✎ noteapp", "", content, sideAccent, focused), cMantle, w)
}

func (m *Model) viewList(w, h int) string {
	focused := m.focus == paneList
	inner, rows := w-2, h-2
	at := m.place()
	title, accent := at.title, listAccent
	if at.kind == kindTag {
		title = "#" + title
	}
	var b strings.Builder
	if m.searching {
		title, accent = "Search", cPeach
		m.search.Width = inner - 5
		b.WriteString(" " + m.search.View() + "\n")
		rows--
	}
	n := 0
	for _, it := range m.notes.items {
		if it.kind != kindHeader {
			n++
		}
	}
	info := ""
	if n > 0 {
		info = commas(n)
		b.WriteString(m.notes.render(inner, rows, accent, focused && !m.typing))
	} else {
		b.WriteString(m.emptyList(at, inner))
	}
	return box(w, h, title, info, b.String(), accent, focused)
}

func (m *Model) emptyList(at item, width int) string {
	if m.opts.Store.State().LastSync.IsZero() {
		if m.syncErr != nil {
			return "\n " + sError.Render("✗") + sSub.Render(" couldn't download your notes") + "\n\n " +
				keyBadge("s") + sDim.Render(" try again")
		}
		out := "\n " + fg(cPeach).Render(m.spinner()) + sSub.Render(" downloading your notes…")
		if done, total := m.progress.done.Load(), m.progress.total.Load(); total > 0 {
			out += "\n\n " + progressBar(width-2, float64(done)/float64(total)) +
				"\n " + sDim.Render(commas(int(done))+" of "+commas(int(total)))
		}
		return out
	}
	hint := func(text, key, action string) string {
		return "\n " + sSub.Render(text) + "\n\n " + keyBadge(key) + sDim.Render(" "+action)
	}
	switch {
	case m.searching && strings.TrimSpace(m.search.Value()) == "":
		return "\n " + sDim.Render(`words, "a phrase", -not`) + "\n " + sDim.Render("tag:name  notebook:name  type:todo")
	case m.searching:
		return "\n " + sSub.Render("no results")
	case at.kind == kindTrash:
		return "\n " + sSub.Render("the trash is empty")
	case len(m.opts.Store.Tree("")) == 0:
		return hint("no notebooks yet", "N", "create one")
	case at.kind == kindTodos:
		return hint("nothing to do", "n", "add a to-do")
	}
	return hint("no notes in here", "n", "write one")
}

// progressBar draws a gradient bar filled up to frac.
func progressBar(w int, frac float64) string {
	filled := max(0, min(w, int(frac*float64(w))))
	var b strings.Builder
	for _, c := range gradient(progressStops, max(1, w))[:filled] {
		b.WriteString(fg(c).Render("━"))
	}
	return b.String() + fg(cSurface1).Render(strings.Repeat("─", max(0, w-filled)))
}

// --- note ---

// renderNote formats the selected note if it isn't already.
func (m *Model) renderNote(n *joplin.Item, width int) {
	key := fmt.Sprint(n.ID(), n.Updated(), len(n.Body), width)
	if key == m.noteKey {
		return
	}
	if n.ID() != m.noteID {
		m.noteTop = 0
	}
	m.noteKey, m.noteID = key, n.ID()
	switch {
	case n.Encrypted():
		m.noteLines = []string{sSub.Render("This note is end-to-end encrypted, which noteapp can't read.")}
	case n.Locked():
		m.noteLines = []string{sSub.Render("This note is locked. Open it in Joplin to read it.")}
	case strings.TrimSpace(n.Body) == "":
		m.noteLines = []string{sSub.Render("this note is empty"), "", keyBadge("e") + sDim.Render(" write something")}
	default:
		m.noteLines = renderBody(n, width)
	}
}

func (m *Model) viewNote(w, h int) string {
	if m.ed != nil {
		return m.viewEditor(w, h)
	}
	focused := m.focus == paneNote
	n := m.current()
	if n == nil {
		return box(w, h, "Note", "", "\n  "+sFaint.Render("no note selected"), noteAccent, focused)
	}
	textW, margin := m.noteLayout(w)
	indent := strings.Repeat(" ", margin)

	head := m.noteHead(n, textW)
	rows := max(1, h-2-len(head))
	m.renderNote(n, textW)
	last := max(0, len(m.noteLines)-rows)
	m.noteTop = max(0, min(m.noteTop, last))
	lines := append(head, m.noteLines[m.noteTop:min(len(m.noteLines), m.noteTop+rows)]...)
	for i, l := range lines {
		lines[i] = indent + l
	}
	position := ""
	if last > 0 {
		position = fmt.Sprintf("%d%%", m.noteTop*100/last)
	}
	title, info := m.noteBorder(n, w, position)
	return box(w, h, title, info, strings.Join(lines, "\n"), noteAccent, focused)
}

// noteBorder returns what goes into the top border of a note: "Notebook -
// Note" on the left, when it was edited and the position in it on the right.
// Where that doesn't fit, the edit time goes first, then the notebook.
func (m *Model) noteBorder(n *joplin.Item, w int, position string) (title, info string) {
	title = titleOf(n)
	full := title
	if path := m.opts.Store.Path(n.ParentID()); len(path) > 0 {
		if notebook := cleanLine(path[len(path)-1]); notebook != "" {
			full = notebook + " - " + title
		}
	}
	info = "edited " + ago(n.UserUpdated())
	if position != "" {
		info += " · " + position
	}
	fits := func(title, info string) bool {
		return lipgloss.Width(info) <= (w-2)/2 && lipgloss.Width(title)+lipgloss.Width(info)+8 <= w
	}
	switch {
	case fits(full, info):
		return full, info
	case fits(full, position):
		return full, position
	}
	return title, position
}

// noteHead is the fixed part above the text: the state of a to-do and the
// tags. Other notes have none.
func (m *Model) noteHead(n *joplin.Item, w int) []string {
	var parts []string
	if n.IsTodo() {
		due := n.Time("todo_due")
		when := time.UnixMilli(due).Format("2 Jan 15:04")
		b := badge("to-do", cPeach)
		switch {
		case n.Done():
			b = badge("✓ done", cGreen)
		case due > 0 && due < time.Now().UnixMilli():
			b = badge("overdue "+when, cRed)
		case due > 0:
			b = badge("due "+when, cPeach)
		}
		parts = append(parts, b)
	}
	for _, t := range m.opts.Store.TagsOf(n.ID()) {
		parts = append(parts, fg(cTeal).Render("#"+cleanLine(t)))
	}
	if len(parts) == 0 {
		return nil
	}
	return []string{
		truncate(strings.Join(parts, "  "), w),
		fg(cSurface1).Render(strings.Repeat("─", w)),
	}
}

// --- status line ---

func badge(text string, c lipgloss.Color) string {
	return lipgloss.NewStyle().Background(cSurface0).Foreground(c).Render(" " + text + " ")
}

func keyBadge(k string) string { return badge(k, cLavender) }

func (m *Model) statePill() string {
	pending := m.opts.Store.Pending()
	st := m.opts.Store.State()
	switch {
	case m.syncVisible() || (m.syncing && st.LastSync.IsZero()):
		return pill(m.spinner()+" SYNCING", cPeach, cCrust)
	case m.syncErr != nil:
		return pill("○ OFFLINE", cRed, cCrust)
	case st.ReadOnly != "":
		return pill("◌ READ-ONLY", cLavender, cCrust)
	case pending > 0:
		return pill(fmt.Sprintf("• %d TO SEND", pending), cYellow, cCrust)
	}
	return pill("✓ SYNCED", cGreen, cCrust)
}

func (m *Model) hints() []helpEntry {
	at := m.place()
	switch {
	case m.dialog != nil && m.dialog.confirm != nil:
		return []helpEntry{{"y", "yes"}, {"n", "no"}}
	case m.dialog != nil && m.dialog.pick != nil:
		return []helpEntry{{"↑/↓", "move"}, {"enter", "choose"}, {"esc", "cancel"}}
	case m.dialog != nil && len(m.dialog.list.items) > 0:
		return []helpEntry{{"tab", "notebook"}, {"enter", "create"}, {"esc", "cancel"}}
	case m.dialog != nil:
		return []helpEntry{{"enter", "save"}, {"esc", "cancel"}}
	case m.ed != nil:
		return []helpEntry{{"ctrl+s", "save"}, {"ctrl+z", "undo"}, {"shift+arrows", "select"}, {"ctrl+q", "discard"}, {"esc", "save & close"}}
	case m.showHelp:
		return []helpEntry{{"esc", "close"}}
	case m.typing:
		return []helpEntry{{"↑/↓", "move"}, {"enter", "done"}, {"esc", "clear"}}
	case m.focus == paneSide && at.kind == kindFolder:
		h := []helpEntry{{"enter", "open"}, {"n", "new note"}, {"N", "new notebook"}, {"r", "rename"}, {"d", "trash"}, {"/", "search"}, {"?", "keys"}}
		if at.parent {
			h = append([]helpEntry{h[0], {"space", "fold"}}, h[1:]...)
		}
		return h
	case m.focus == paneSide:
		return []helpEntry{{"enter", "open"}, {"n", "new note"}, {"N", "new notebook"}, {"/", "search"}, {"q", "quit"}, {"?", "keys"}}
	case at.kind == kindTrash && !m.searching:
		return []helpEntry{{"R", "restore"}, {"d", "delete"}, {"esc", "back"}, {"?", "keys"}}
	case m.focus == paneNote:
		h := []helpEntry{{"esc", "back"}, {"e", "edit"}, {"o", "links"}, {"y", "copy"}}
		switch {
		case m.width < twoPaneWidth: // no room for the lists
		case m.beside:
			h = append(h, helpEntry{"z", "hide lists"})
		default:
			h = append(h, helpEntry{"z", "show lists"})
		}
		return append(h, helpEntry{"?", "keys"})
	}
	h := []helpEntry{{"n", "new"}, {"e", "edit"}, {"/", "search"}, {"t", "tags"}, {"m", "move"}, {"d", "trash"}, {"?", "keys"}}
	if n := m.current(); n != nil && n.IsTodo() {
		h = append([]helpEntry{{"x", "tick"}}, h...)
	}
	return h
}

func (m *Model) viewStatus() string {
	w := m.width
	left := " " + m.statePill() + " "
	if m.flash != "" {
		mark, style := "✓ ", sSuccess
		if m.flashIsErr {
			mark, style = "✗ ", sError
		}
		return m.panel(fit(left+" "+style.Render(mark+m.flash), w), cMantle, w)
	}

	_, host, _ := strings.Cut(m.opts.Label, " @ ")
	synced := "not synced yet"
	if t := m.opts.Store.State().LastSync; !t.IsZero() {
		synced = "synced " + ago(t.UnixMilli())
	}
	rights := []string{sDim.Render(host+" · "+synced) + " ", sDim.Render(synced) + " "}

	// Keys first, dropping those before the last ("?") that don't fit; what
	// is left of the line says where the notes come from.
	hints := m.hints()
	segs := make([]string, len(hints))
	for i, h := range hints {
		segs[i] = " " + keyBadge(h.keys) + " " + sDim.Render(h.desc) + " "
	}
	last := segs[len(segs)-1]
	room := w - lipgloss.Width(left) - lipgloss.Width(last)
	for _, seg := range segs[:len(segs)-1] {
		if room -= lipgloss.Width(seg); room < 0 {
			break
		}
		left += seg
	}
	left += last
	return m.panel(spreadFirstFit(left, rights, w), cMantle, w)
}

// --- dialogs and help ---

func (m *Model) viewDialog(h int) string {
	d := m.dialog
	w := max(38, min(m.width-4, 72))
	inner := w - 2
	lines := []string{""}
	if d.hint != "" {
		for _, l := range strings.Split(ansi.Wrap(d.hint, inner-4, ""), "\n") {
			lines = append(lines, "  "+sSub.Render(l))
		}
		lines = append(lines, "")
	}
	switch {
	case d.confirm != nil:
		lines = append(lines, "  "+keyBadge("y")+sDim.Render(" yes   ")+keyBadge("n")+sDim.Render(" no"))
	case d.pick != nil:
		rows := max(1, min(len(d.list.items), min(h, 24)-len(lines)-3))
		lines = append(lines, strings.Split(d.list.render(inner, rows, cTeal, true), "\n")...)
	default:
		d.input.Width = inner - 7
		lines = append(lines, "  "+d.input.View())
		if n := len(d.list.items); n > 0 {
			lines = append(lines, "", "  "+sSub.Render("in notebook"))
			rows := max(1, min(n, 8, h-len(lines)-3))
			lines = append(lines, strings.Split(d.list.render(inner, rows, cTeal, true), "\n")...)
		}
	}
	return m.panel(box(w, min(h, len(lines)+3), d.title, "", strings.Join(lines, "\n"), cTeal, true), cMantle, w)
}

func (m *Model) viewHelp(h int) string {
	colors := []lipgloss.Color{noteAccent, sideAccent, listAccent, cPeach}
	var blocks []string
	for i, sec := range helpSections {
		c := colors[i%len(colors)]
		var b strings.Builder
		b.WriteString(fg(c).Bold(true).Render(sec.title) + "\n")
		for _, e := range sec.entries {
			b.WriteString(fg(c).Render(fit("  "+e.keys, 15)) + sText.Render(e.desc) + "\n")
		}
		blocks = append(blocks, b.String())
	}
	card := func(content string) string {
		lines := strings.Split(strings.TrimRight(content, "\n "), "\n")
		for i, l := range lines {
			lines[i] = "  " + l
		}
		body := "\n" + strings.Join(lines, "\n") + "\n"
		w := lipgloss.Width(body) + 4
		return m.panel(box(w, len(lines)+4, "Keys", "", body, cMauve, true), cMantle, w)
	}
	left := lipgloss.JoinVertical(lipgloss.Left, blocks[0], blocks[1])
	right := lipgloss.JoinVertical(lipgloss.Left, blocks[2], blocks[3])
	out := card(lipgloss.JoinVertical(lipgloss.Left, blocks...))
	if two := card(lipgloss.JoinHorizontal(lipgloss.Top, left, "   ", right)); lipgloss.Width(two) <= m.width {
		out = two
	}
	// Small terminal: show what fits.
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		lines[i] = truncate(l, m.width)
	}
	return strings.Join(lines[:min(len(lines), h)], "\n")
}
