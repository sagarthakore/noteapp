package ui

import (
	"errors"
	"sort"
	"strings"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

type helpEntry struct{ keys, desc string }

type helpSection struct {
	title   string
	entries []helpEntry
}

var helpSections = []helpSection{
	{"Notes", []helpEntry{
		{"n", "new note (to-do under To-dos)"},
		{"e", "edit"},
		{"r", "rename"},
		{"x / space", "tick to-do"},
		{"c", "turn into to-do / note"},
		{"t", "edit tags"},
		{"m", "move to another notebook"},
		{"d", "trash (in the trash: delete)"},
		{"R", "restore from trash"},
		{"o", "open links and attachments"},
		{"y", "copy text"},
	}},
	{"Notebooks (in the sidebar)", []helpEntry{
		{"N", "new notebook"},
		{"r / d", "rename / move to trash"},
		{"space", "fold / unfold"},
	}},
	{"Moving around", []helpEntry{
		{"← / →", "previous / next pane (or h / l)"},
		{"1 2 3", "sidebar / list / note"},
		{"↑ / ↓", "move, scroll (or k / j)"},
		{"g / G", "top / bottom"},
		{"pgup / pgdn", "page up / down"},
		{"enter", "open"},
		{"esc", "back"},
		{"/", "search"},
		{"z", "show only the note"},
	}},
	{"General", []helpEntry{
		{"s", "sync now"},
		{"S", "change order"},
		{"E", "built-in editor / your own"},
		{"A", "server and account"},
		{"?", "toggle this help"},
		{"q / ctrl+c", "quit"},
	}},
}

func (m *Model) onKey(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	if key == "ctrl+c" && m.ed == nil {
		return tea.Quit
	}
	if m.dialog != nil {
		return m.onDialogKey(msg)
	}
	if m.ed != nil {
		return m.onEditorKey(msg)
	}
	if m.typing {
		return m.onSearchKey(msg)
	}
	if m.showHelp {
		switch key {
		case "?", "esc", "q":
			m.showHelp = false
		}
		return nil
	}

	switch key {
	case "q":
		return tea.Quit
	case "?":
		m.showHelp = true
	case "/":
		m.reading, m.searching, m.typing, m.focus = false, true, true, paneList
		m.search.CursorEnd()
		m.fillNotes()
		return m.search.Focus()
	case "1", "2", "3":
		m.setFocus(paneID(key[0] - '1'))
	case "left", "h", "shift+tab":
		m.setFocus(m.focus - 1)
	case "right", "l", "tab":
		if key == "tab" && m.focus == paneNote {
			m.setFocus(paneSide)
		} else {
			m.setFocus(m.focus + 1)
		}
	case "enter":
		if sel := m.notes.selected(); m.focus == paneList && sel != nil && sel.kind == kindFolder {
			m.flashInfo("press R to restore this notebook, d to delete it permanently")
			return nil
		}
		m.setFocus(m.focus + 1)
	case "esc", "backspace":
		switch {
		case m.reading:
			m.reading = false
		case m.focus == paneNote:
			m.setFocus(paneList)
		case m.searching:
			m.stopSearch()
			m.fillNotes()
		default:
			m.setFocus(paneSide)
		}
	case "z":
		if m.reading {
			m.reading = false
		} else if m.current() != nil {
			m.reading, m.focus = true, paneNote
		}
	case "s":
		m.syncLoud = true
		return m.startSync()
	case "S":
		m.sort = (m.sort + 1) % numSorts
		m.fillNotes()
		m.flashInfo("sorted by " + sortNames[m.sort])
	case "up", "k":
		m.moveBy(m.focus, -1)
	case "down", "j":
		m.moveBy(m.focus, 1)
	case "pgup", "ctrl+u":
		m.moveBy(m.focus, -m.pageRows())
	case "pgdown", "ctrl+d":
		m.moveBy(m.focus, m.pageRows())
	case "home", "g":
		m.jump(false)
	case "end", "G":
		m.jump(true)
	case "n":
		return m.promptNewNote()
	case "N":
		return m.promptNewFolder()
	case "E":
		m.switchEditor()
	case "A":
		return func() tea.Msg { return openAccountMsg{} }
	default:
		if m.focus == paneSide {
			return m.onSideKey(key)
		}
		return m.onNoteKey(key)
	}
	return nil
}

// setFocus moves to a pane, if there is something to do there.
func (m *Model) setFocus(p paneID) {
	p = max(paneSide, min(paneNote, p))
	if p == paneNote && m.current() == nil {
		p = min(m.focus, paneList)
	}
	if p != paneNote {
		m.reading = false
	}
	m.focus = p
}

func (m *Model) onSearchKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		m.stopSearch()
		m.fillNotes()
		return nil
	case "enter", "tab":
		m.typing = false
		m.search.Blur()
		if strings.TrimSpace(m.search.Value()) == "" {
			m.stopSearch()
			m.fillNotes()
		}
		return nil
	case "up":
		m.notes.move(-1)
		return nil
	case "down":
		m.notes.move(1)
		return nil
	}
	var cmd tea.Cmd
	m.search, cmd = m.search.Update(msg)
	m.fillNotes()
	return cmd
}

func (m *Model) moveBy(p paneID, delta int) {
	switch p {
	case paneSide:
		m.side.move(delta)
		m.stopSearch()
		m.fillNotes()
	case paneList:
		m.notes.move(delta)
	case paneNote:
		m.noteTop = max(0, m.noteTop+delta)
	}
}

func (m *Model) jump(end bool) {
	switch {
	case m.focus == paneNote && end:
		m.noteTop = len(m.noteLines) // the view stops at the last page
	case m.focus == paneNote:
		m.noteTop = 0
	case m.focus == paneSide:
		if end {
			m.side.bottom()
		} else {
			m.side.top()
		}
		m.moveBy(paneSide, 0)
	case end:
		m.notes.bottom()
	default:
		m.notes.top()
	}
}

// onMouse scrolls the pane under the mouse, and selects what is clicked.
func (m *Model) onMouse(msg tea.MouseMsg) {
	p, line, ok := m.hit(msg.X, msg.Y)
	if !ok {
		return
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		delta := 3
		if p == paneList {
			delta = 1
		}
		if msg.Button == tea.MouseButtonWheelUp {
			delta = -delta
		}
		m.moveBy(p, delta)
	case tea.MouseButtonLeft:
		m.setFocus(p)
		switch p {
		case paneSide:
			if i := m.side.at(line); i >= 0 && m.side.items[i].kind != kindHeader {
				again := i == m.side.cursor
				m.side.cursor = i
				if again && !m.searching {
					m.toggleFold()
				}
				m.moveBy(paneSide, 0)
			}
		case paneList:
			if m.searching {
				line-- // the search box
			}
			if i := m.notes.at(line); i >= 0 && m.notes.items[i].kind != kindHeader {
				m.notes.cursor = i
			}
		}
	}
}

func (m *Model) toggleFold() {
	if at := m.place(); at.parent {
		m.folded[at.id] = !at.folded
		m.fillSide()
	}
}

// onSideKey handles the keys that act on the selected notebook.
func (m *Model) onSideKey(key string) tea.Cmd {
	at := m.place()
	switch key {
	case " ":
		m.toggleFold()
		return nil
	case "r", "d":
	default:
		return nil
	}
	if at.kind != kindFolder {
		m.flashInfo("select a notebook, or a note in the list")
		return nil
	}
	if err := m.opts.Store.CanEdit(at.id); err != nil {
		m.flashError(err)
		return nil
	}
	f := m.opts.Store.Item(at.id)
	if key == "r" {
		return m.promptRename(f)
	}
	m.confirmTrash(f)
	return nil
}

// onNoteKey handles the keys that act on the selected note, or on a notebook
// in the trash.
func (m *Model) onNoteKey(key string) tea.Cmd {
	sel := m.notes.selected()
	if sel == nil {
		return nil
	}
	st := m.opts.Store
	it := st.Item(sel.id)
	if it == nil {
		return nil
	}
	isNote := it.Type == joplin.TypeNote

	switch key {
	case "o":
		if isNote {
			return m.openLinks(it)
		}
		return nil
	case "y":
		if isNote {
			if err := clipboard.WriteAll(it.Body); err != nil {
				m.flashError(err)
			} else {
				m.flashInfo("copied the text of " + sel.title)
			}
		}
		return nil
	case "e", "r", "x", " ", "c", "t", "m", "d", "R":
		if err := st.CanEdit(sel.id); err != nil {
			m.flashError(err)
			return nil
		}
	default:
		return nil
	}

	if it.Deleted() {
		if key == "d" {
			m.confirmDelete(it)
			return nil
		}
		if key != "R" {
			m.flashInfo("this is in the trash: press R to restore it first")
			return nil
		}
		fallback := ""
		if tree := st.Tree(""); len(tree) > 0 {
			fallback = tree[0].ID()
		}
		m.report(st.Restore(sel.id, fallback), "restored "+sel.title)
		return nil
	}

	switch key {
	case "e":
		return m.edit(it)
	case "r":
		return m.promptRename(it)
	case "d":
		m.report(st.Trash(sel.id), "moved to trash: "+sel.title)
		m.setFocus(min(m.focus, paneList))
	case "R":
		m.flashInfo("this isn't in the trash")
	case "x", " ":
		if !it.IsTodo() {
			m.flashInfo("not a to-do: press c to turn it into one")
			return nil
		}
		info := "done: "
		if it.Done() {
			info = "open again: "
		}
		m.report(st.ToggleDone(sel.id), info+sel.title)
	case "c":
		info := "now a to-do: "
		if it.IsTodo() {
			info = "now a note: "
		}
		m.report(st.ToggleTodo(sel.id), info+sel.title)
	case "t":
		return m.promptTags(it)
	case "m":
		m.pickFolder(it)
	}
	return nil
}

// sorted applies the chosen order to notes listed by last edit.
func (m *Model) sorted(notes []*joplin.Item) []*joplin.Item {
	switch m.sort {
	case sortTitle:
		sort.SliceStable(notes, func(i, j int) bool {
			return strings.ToLower(notes[i].Title) < strings.ToLower(notes[j].Title)
		})
	case sortCreated:
		created := func(n *joplin.Item) int64 {
			if t := n.Time("user_created_time"); t > 0 {
				return t
			}
			return n.Time("created_time")
		}
		sort.SliceStable(notes, func(i, j int) bool { return created(notes[i]) > created(notes[j]) })
	}
	return notes
}

var errNoFolder = errors.New("create a notebook first (N)")
