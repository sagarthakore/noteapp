package ui

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

const (
	tabWidth = 4
	maxUndo  = 1000
	// Keys closer together than this are a paste, not typing. Held keys
	// repeat about every 33 ms at most.
	burstGap = 25 * time.Millisecond
	// lostKeys is how many keys without a character in a paste stand for one
	// that got lost. A single one is just Alt or Ctrl being pressed.
	lostKeys = 3
)

// spot is a place in the text: a line and a byte offset in it.
type spot struct{ line, off int }

func (a spot) before(b spot) bool { return a.line < b.line || a.line == b.line && a.off < b.off }

// after is where text ends when it is put at a.
func (a spot) after(text string) spot {
	if n := strings.Count(text, "\n"); n > 0 {
		return spot{a.line + n, len(text) - strings.LastIndexByte(text, '\n') - 1}
	}
	return spot{a.line, a.off + len(text)}
}

type changeKind int

const (
	changeOther changeKind = iota
	changeTyped
	changeErased
)

// change replaced del with ins at a place. Undo runs it backwards.
type change struct {
	at       spot
	del, ins string
	cursor   spot // before the change
	kind     changeKind
}

// editor is the built-in text editor: arrow keys, Home, End, selections and
// undo, as in any text box. It works on the text as it is, so what isn't
// edited is saved back byte for byte.
type editor struct {
	note  *joplin.Item // the version being edited
	lines []string
	crlf  bool // the note has Windows line breaks; lines don't

	cur       spot
	anchor    spot // the other end of the selection
	selecting bool
	goal      int // column that moving up and down aims for, or -1

	undo, redo []change
	rev        int // counts changes
	savedRev   int
	draftRev   int
	draft      string // file that keeps unsaved text if the app dies

	// The current run of quick keys, which is a paste.
	lastKey           time.Time
	pasteAt, pasteEnd spot
	lost              int // keys in it that came without their character

	// Layout. rows is what is on screen, for finding what was clicked.
	width, height   int
	topLine, topRow int
	follow          bool // scroll to the cursor
	rows            []screenRow
	x, y            int // of the text on screen
	dragging        bool
	wrapped         map[string][]textRow
}

func newEditor(n *joplin.Item) *editor {
	e := &editor{note: n, goal: -1, follow: true, width: 80, height: 20}
	e.crlf = strings.Contains(n.Body, "\r\n")
	e.lines = strings.Split(strings.ReplaceAll(n.Body, "\r\n", "\n"), "\n")
	return e
}

func (e *editor) text() string {
	if e.crlf {
		return strings.Join(e.lines, "\r\n")
	}
	return strings.Join(e.lines, "\n")
}

func (e *editor) modified() bool { return e.rev != e.savedRev && e.text() != e.note.Body }

func (e *editor) end() spot { return spot{len(e.lines) - 1, len(e.lines[len(e.lines)-1])} }

// --- changing the text ---

func (e *editor) slice(from, to spot) string {
	if from.line == to.line {
		return e.lines[from.line][from.off:to.off]
	}
	parts := []string{e.lines[from.line][from.off:]}
	parts = append(parts, e.lines[from.line+1:to.line]...)
	return strings.Join(append(parts, e.lines[to.line][:to.off]), "\n")
}

// put replaces what is between two places without recording it.
func (e *editor) put(from, to spot, text string) {
	parts := strings.Split(text, "\n")
	parts[0] = e.lines[from.line][:from.off] + parts[0]
	parts[len(parts)-1] += e.lines[to.line][to.off:]
	e.lines = slices.Replace(e.lines, from.line, to.line+1, parts...)
	e.rev++
	e.selecting, e.goal, e.follow = false, -1, true
}

// replace is put with undo. Typing a word, erasing a stretch and a paste are
// each undone in one go.
func (e *editor) replace(from, to spot, text string, kind changeKind) {
	if from == to && text == "" {
		return
	}
	c := change{at: from, del: e.slice(from, to), ins: text, cursor: e.cur, kind: kind}
	e.put(from, to, text)
	e.cur = from.after(text)
	e.redo = nil
	if n := len(e.undo); n > 0 && e.undo[n-1].kind == kind {
		last := &e.undo[n-1]
		switch {
		case kind == changeTyped && c.del == "" && last.at.after(last.ins) == from &&
			(e.pasteAt != e.pasteEnd || !endsWord(last.ins, text)):
			last.ins += text
			return
		case kind == changeErased && to == last.at:
			last.at, last.del = from, c.del+last.del
			return
		case kind == changeErased && from == last.at:
			last.del += c.del
			return
		}
	}
	e.undo = append(e.undo, c)
	if len(e.undo) > maxUndo {
		e.undo = slices.Delete(e.undo, 0, len(e.undo)-maxUndo)
	}
}

// endsWord reports whether typing next after s begins a new word or line.
func endsWord(s, next string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	n, _ := utf8.DecodeRuneInString(next)
	return n == '\n' || r == '\n' || unicode.IsSpace(r) && !unicode.IsSpace(n)
}

func (e *editor) undoChange() bool {
	if len(e.undo) == 0 {
		return false
	}
	c := e.undo[len(e.undo)-1]
	e.undo = e.undo[:len(e.undo)-1]
	e.put(c.at, c.at.after(c.ins), c.del)
	e.cur = c.cursor
	c.kind = changeOther // typing doesn't continue it
	e.redo = append(e.redo, c)
	return true
}

func (e *editor) redoChange() bool {
	if len(e.redo) == 0 {
		return false
	}
	c := e.redo[len(e.redo)-1]
	e.redo = e.redo[:len(e.redo)-1]
	e.put(c.at, c.at.after(c.del), c.ins)
	e.cur = c.at.after(c.ins)
	e.undo = append(e.undo, c)
	return true
}

// selection returns the selected range in order.
func (e *editor) selection() (from, to spot, ok bool) {
	from, to = e.anchor, e.cur
	if to.before(from) {
		from, to = to, from
	}
	return from, to, e.selecting && from != to
}

func (e *editor) selected() string {
	if from, to, ok := e.selection(); ok {
		return e.slice(from, to)
	}
	return ""
}

// insert puts text at the cursor, or in place of the selection.
func (e *editor) insert(text string, kind changeKind) {
	from, to, ok := e.selection()
	if !ok {
		from, to = e.cur, e.cur
	}
	e.replace(from, to, unixBreaks(text), kind)
}

// erase deletes the selection, or else what is between the cursor and to.
func (e *editor) erase(to spot) {
	from := e.cur
	if a, b, ok := e.selection(); ok {
		from, to = a, b
	}
	if to.before(from) {
		from, to = to, from
	}
	e.replace(from, to, "", changeErased)
}

func unixBreaks(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// --- pastes ---

// The Windows console delivers a paste as separate key presses, and those for
// characters it can't type, such as “ or an emoji, arrive empty. They are
// recovered from the clipboard.

// typed inserts text from the keyboard at the given time.
func (e *editor) typed(text string, now time.Time) {
	e.key(now)
	if e.selected() != "" { // it goes away, so a paste starts where it did
		e.pasteAt, _, _ = e.selection()
	}
	e.insert(text, changeTyped)
	e.pasteEnd = e.cur
}

// key notes a key press, and whether it continues a paste.
func (e *editor) key(now time.Time) {
	if now.Sub(e.lastKey) > e.pasteGap() || e.pasteEnd != e.cur {
		e.endPaste()
	}
	e.lastKey = now
}

// pasteGap is the pause that ends a paste. One that lost characters gets more
// time, so that the loss is noticed even if it comes in parts.
func (e *editor) pasteGap() time.Duration {
	if e.lost >= lostKeys {
		return 4 * burstGap
	}
	return burstGap
}

func (e *editor) endPaste() { e.pasteAt, e.pasteEnd, e.lost, e.lastKey = e.cur, e.cur, 0, time.Time{} }

// recover completes a paste that lost characters, given the clipboard. It
// only does so if the clipboard is certain to be what was pasted.
func (e *editor) recover(clip string) bool {
	clip = unixBreaks(clip)
	got := e.slice(e.pasteAt, e.pasteEnd)
	if e.cur != e.pasteEnd || !completes([]rune(clip), []rune(got)) {
		return false
	}
	if clip != got {
		e.replace(e.pasteAt, e.cur, clip, changeOther)
	}
	return true
}

// completes reports whether got is full without some non-ASCII characters.
func completes(full, got []rune) bool {
	for _, r := range full {
		switch {
		case len(got) > 0 && r == got[0]:
			got = got[1:]
		case r < utf8.RuneSelf:
			return false
		}
	}
	return len(got) == 0 && len(full) > 0
}

// --- moving ---

// moveTo puts the cursor somewhere, selecting what is in between if asked.
func (e *editor) moveTo(p spot, selecting bool) {
	if selecting && !e.selecting {
		e.anchor = e.cur
	}
	e.selecting, e.cur, e.goal, e.follow = selecting, p, -1, true
}

// next is the place after the character at p.
func (e *editor) next(p spot) spot {
	l := e.lines[p.line]
	switch {
	case p.off < len(l):
		c, _ := cluster(l[p.off:])
		return spot{p.line, p.off + len(c)}
	case p.line+1 < len(e.lines):
		return spot{p.line + 1, 0}
	}
	return p
}

// prev is the place before the character that ends at p.
func (e *editor) prev(p spot) spot {
	if p.off == 0 {
		if p.line == 0 {
			return p
		}
		return spot{p.line - 1, len(e.lines[p.line-1])}
	}
	l := e.lines[p.line]
	for off := 0; ; {
		c, _ := cluster(l[off:])
		if off+len(c) >= p.off {
			return spot{p.line, off}
		}
		off += len(c)
	}
}

func charClass(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case unicode.IsLetter(r), unicode.IsDigit(r), unicode.IsMark(r), r == '_':
		return 1
	}
	return 2
}

// nextWord is where the next word starts.
func (e *editor) nextWord(p spot) spot {
	l := e.lines[p.line]
	if p.off >= len(l) {
		return e.next(p)
	}
	r, _ := utf8.DecodeRuneInString(l[p.off:])
	for class := charClass(r); p.off < len(l); {
		r, n := utf8.DecodeRuneInString(l[p.off:])
		if c := charClass(r); c != class {
			if c != 0 {
				break
			}
			class = 0
		}
		p.off += n
	}
	return p
}

// prevWord is where the word before p starts.
func (e *editor) prevWord(p spot) spot {
	if p.off == 0 {
		return e.prev(p)
	}
	l, class := e.lines[p.line], 0
	for p.off > 0 {
		r, n := utf8.DecodeLastRuneInString(l[:p.off])
		if c := charClass(r); c != class {
			if class != 0 {
				break
			}
			class = c
		}
		p.off -= n
	}
	return p
}

// vertical moves by rows as they are on screen.
func (e *editor) vertical(rows int, selecting bool) {
	p := e.cur
	r := rowOf(e.wrap(p.line), p.off)
	goal := e.goal
	if goal < 0 {
		goal = e.wrap(p.line)[r].column(p.off)
	}
	for ; rows < 0; rows++ {
		if r > 0 {
			r--
		} else if p.line > 0 {
			p.line--
			r = len(e.wrap(p.line)) - 1
		} else {
			e.moveTo(spot{}, selecting)
			return
		}
	}
	for ; rows > 0; rows-- {
		if r+1 < len(e.wrap(p.line)) {
			r++
		} else if p.line+1 < len(e.lines) {
			p.line, r = p.line+1, 0
		} else {
			e.moveTo(e.end(), selecting)
			return
		}
	}
	e.moveTo(spot{p.line, offsetAt(e.wrap(p.line), r, goal)}, selecting)
	e.goal = goal
}

// home is the start of the row on screen, or of the line if already there.
func (e *editor) home() spot {
	rows := e.wrap(e.cur.line)
	if start := rows[rowOf(rows, e.cur.off)].start; start != e.cur.off {
		return spot{e.cur.line, start}
	}
	return spot{e.cur.line, 0}
}

// endOfRow is the end of the row on screen, or of the line if already there.
func (e *editor) endOfRow() spot {
	rows := e.wrap(e.cur.line)
	if off := offsetAt(rows, rowOf(rows, e.cur.off), 1<<30); off != e.cur.off {
		return spot{e.cur.line, off}
	}
	return spot{e.cur.line, len(e.lines[e.cur.line])}
}

// --- layout ---

// glyph is a character as it is shown.
type glyph struct {
	off, col, width int
	text            string
}

// textRow is the part of a line that fits on one row.
type textRow struct {
	start, end int
	glyphs     []glyph
}

type screenRow struct{ line, row int }

// cluster cuts the first character off s, with everything combined into it.
func cluster(s string) (string, int) {
	c, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
	if c == "" {
		return s[:1], 0
	}
	return c, w
}

// wrapText breaks a line into rows, between words where possible. The last
// cell of a row is kept free for the cursor, the one before for a space.
func wrapText(s string, width int) []textRow {
	rows := []textRow{{}}
	col, brk := 0, 0 // brk: glyphs of the row up to the last space
	for off := 0; off < len(s); {
		c, w := cluster(s[off:])
		text, limit := c, width-2
		switch {
		case c == "\t":
			w = tabWidth - col%tabWidth
			text, limit = strings.Repeat(" ", w), width-1
		case c == " ":
			limit = width - 1
		case w == 0 || clean(c) != c:
			text, w = "·", 1 // invisible, or not safe to print
		}
		row := &rows[len(rows)-1]
		if col+w > limit && len(row.glyphs) > 0 {
			next := textRow{start: off}
			col = 0
			if brk > 0 && brk < len(row.glyphs) {
				next.start = row.glyphs[brk].off
				for _, g := range row.glyphs[brk:] {
					g.col = col
					col += g.width
					next.glyphs = append(next.glyphs, g)
				}
				row.glyphs = row.glyphs[:brk:brk]
			}
			row.end, brk = next.start, 0
			rows = append(rows, next)
			continue // and try this character again
		}
		row.glyphs = append(row.glyphs, glyph{off, col, w, text})
		col += w
		off += len(c)
		if c == " " || c == "\t" {
			brk = len(row.glyphs)
		}
	}
	rows[len(rows)-1].end = len(s)
	return rows
}

// wrap returns the rows of a line, never none.
func (e *editor) wrap(line int) []textRow {
	s := e.lines[line]
	if rows, ok := e.wrapped[s]; ok {
		return rows
	}
	if e.wrapped == nil || len(e.wrapped) > 500 {
		e.wrapped = map[string][]textRow{}
	}
	rows := wrapText(s, e.width)
	e.wrapped[s] = rows
	return rows
}

func rowOf(rows []textRow, off int) int {
	for i := len(rows) - 1; i > 0; i-- {
		if rows[i].start <= off {
			return i
		}
	}
	return 0
}

// column is where the character at off is shown.
func (r textRow) column(off int) int {
	col := 0
	for _, g := range r.glyphs {
		if g.off > off {
			break
		}
		if col = g.col; g.off < off {
			col += g.width
		}
	}
	return col
}

// offsetAt finds the character at a column. Past the end that is the end of
// the line, or the last character if the line goes on in the next row.
func offsetAt(rows []textRow, r, col int) int {
	row := rows[r]
	for _, g := range row.glyphs {
		if col < g.col+g.width {
			return g.off
		}
	}
	if n := len(row.glyphs); r+1 < len(rows) && n > 0 {
		return row.glyphs[n-1].off
	}
	return row.end
}

// back is the row n rows above another.
func (e *editor) back(at screenRow, n int) screenRow {
	for ; n > 0; n-- {
		if at.row > 0 {
			at.row--
		} else if at.line > 0 {
			at.line--
			at.row = len(e.wrap(at.line)) - 1
		}
	}
	return at
}

// visible lists the rows on screen from the top one on.
func (e *editor) visible() (out []screenRow) {
	row := e.topRow
	for line := e.topLine; line < len(e.lines); line++ {
		for n := len(e.wrap(line)); row < n; row++ {
			if len(out) == e.height {
				return out
			}
			out = append(out, screenRow{line, row})
		}
		row = 0
	}
	return out
}

func (e *editor) setTop(at screenRow) { e.topLine, e.topRow = at.line, at.row }

// scroll moves the text without moving the cursor.
func (e *editor) scroll(rows int) {
	e.follow = false
	if rows < 0 {
		e.setTop(e.back(screenRow{e.topLine, e.topRow}, -rows))
		return
	}
	for ; rows > 0 && !e.atBottom(); rows-- {
		if e.topRow+1 < len(e.wrap(e.topLine)) {
			e.topRow++
		} else {
			e.topLine, e.topRow = e.topLine+1, 0
		}
	}
}

func (e *editor) atBottom() bool {
	v := e.visible()
	last := len(e.lines) - 1
	return len(v) < e.height || v[len(v)-1] == screenRow{last, len(e.wrap(last)) - 1}
}

// spotAt finds the text at a position on screen.
func (e *editor) spotAt(x, y int) spot {
	if len(e.rows) == 0 {
		return e.cur
	}
	at := e.rows[max(0, min(len(e.rows)-1, y-e.y))]
	if at.line >= len(e.lines) {
		return e.end()
	}
	rows := e.wrap(at.line)
	return spot{at.line, offsetAt(rows, min(at.row, len(rows)-1), max(0, x-e.x))}
}

// render draws the text in a w by h area.
func (e *editor) render(w, h int) []string {
	if w != e.width {
		e.wrapped, e.follow = nil, true
	}
	if h != e.height {
		e.follow = true
	}
	e.width, e.height = w, h
	e.topLine = min(e.topLine, len(e.lines)-1)
	e.topRow = min(e.topRow, len(e.wrap(e.topLine))-1)
	e.rows = e.visible()
	if e.follow {
		at := screenRow{e.cur.line, rowOf(e.wrap(e.cur.line), e.cur.off)}
		if !slices.Contains(e.rows, at) {
			top := screenRow{e.topLine, e.topRow}
			if at.line < top.line || at.line == top.line && at.row < top.row {
				e.setTop(at)
			} else {
				e.setTop(e.back(at, h-1))
			}
			e.rows = e.visible()
		}
	}

	cursor := lipgloss.NewStyle().Background(cRosewater).Foreground(cCrust)
	marked := lipgloss.NewStyle().Background(cSurface2).Foreground(cText)
	from, to, selecting := e.selection()
	var out []string
	for _, at := range e.rows {
		rows := e.wrap(at.line)
		row := rows[at.row]
		var b, run strings.Builder
		runMarked := false
		flush := func() {
			if style := sText; run.Len() > 0 {
				if runMarked {
					style = marked
				}
				b.WriteString(style.Render(run.String()))
				run.Reset()
			}
		}
		draw := func(p spot, text string, here bool) {
			in := selecting && !p.before(from) && p.before(to)
			if here || in != runMarked {
				flush()
				runMarked = in
			}
			if here {
				b.WriteString(cursor.Render(text))
			} else {
				run.WriteString(text)
			}
		}
		for i, g := range row.glyphs {
			end := row.end
			if i+1 < len(row.glyphs) {
				end = row.glyphs[i+1].off
			}
			here := e.cur.line == at.line && e.cur.off >= g.off && e.cur.off < end
			draw(spot{at.line, g.off}, g.text, here)
		}
		if at.row == len(rows)-1 { // the line break
			p := spot{at.line, len(e.lines[at.line])}
			if here := e.cur == p; here || selecting && !p.before(from) && p.before(to) {
				draw(p, " ", here)
			}
		}
		flush()
		out = append(out, b.String())
	}
	return out
}
