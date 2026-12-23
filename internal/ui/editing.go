package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

// This file connects the built-in editor to the rest of the UI.

const (
	// While a paste comes in key by key, the screen is drawn this often.
	pasteFrame = 30 * time.Millisecond
)

var (
	readClipboard  = clipboard.ReadAll
	writeClipboard = clipboard.WriteAll
)

type (
	redrawMsg    struct{}
	pasteDoneMsg struct{}
)

// openEditor starts editing a note in the note pane.
func (m *Model) openEditor(n *joplin.Item) {
	m.ed, m.edFrom = newEditor(n), m.focus
	m.focus = paneNote
	m.flash = "" // it would cover the editor's keys
}

// closeEditor stops editing, dropping what wasn't saved.
func (m *Model) closeEditor() {
	m.dropDraft()
	m.ed, m.hold = nil, false
	m.setFocus(m.edFrom)
}

// saveEditor stores the text and reports whether the editor can be closed.
func (m *Model) saveEditor() bool {
	e := m.ed
	if !e.modified() {
		m.dropDraft()
		return true
	}
	conflict, err := m.opts.Store.SaveBody(e.note, e.text())
	if err != nil {
		m.flashError(fmt.Errorf("not saved: %w. ctrl+q closes without saving", err))
		return false
	}
	m.changed()
	if conflict {
		m.closeEditor()
		m.flashError(errors.New("the note changed while you were editing; your version is under Conflicts"))
		return false
	}
	m.dropDraft()
	e.note, e.savedRev = m.opts.Store.Item(e.note.ID()), e.rev
	m.flashInfo("saved " + e.note.Title)
	return true
}

// keepDraft writes unsaved text to a file, so that it survives the terminal
// being closed. The next start points to it.
func (m *Model) keepDraft() {
	e := m.ed
	if e == nil || e.rev == e.savedRev || e.rev == e.draftRev {
		return
	}
	e.draftRev = e.rev
	err := os.MkdirAll(m.opts.DraftDir, 0o700)
	if err == nil && e.draft == "" {
		var f *os.File
		if f, err = os.CreateTemp(m.opts.DraftDir, "*-"+fileName(e.note.Title, "md")); err == nil {
			e.draft = f.Name()
			f.Close()
		}
	}
	if err == nil {
		err = os.WriteFile(e.draft, []byte(e.text()), 0o600)
	}
	if err != nil {
		m.flashError(fmt.Errorf("no backup of unsaved text: %w", err))
	}
}

func (m *Model) dropDraft() {
	if m.ed.draft != "" {
		os.Remove(m.ed.draft)
		m.ed.draft = ""
	}
	m.ed.draftRev = m.ed.rev
}

// switchEditor changes between the built-in editor and the user's own.
func (m *Model) switchEditor() {
	if m.opts.BuiltinEditor && len(m.opts.Editor) == 0 {
		m.flashError(errors.New("no other editor found; set `editor` in the config file"))
		return
	}
	m.opts.BuiltinEditor = !m.opts.BuiltinEditor
	name := "the built-in editor"
	if !m.opts.BuiltinEditor {
		name = strings.TrimSuffix(filepath.Base(m.opts.Editor[0]), ".exe")
	}
	if m.opts.SaveBuiltinEditor != nil {
		if err := m.opts.SaveBuiltinEditor(m.opts.BuiltinEditor); err != nil {
			m.flashError(fmt.Errorf("editing with %s until you quit; saving the setting failed: %w", name, err))
			return
		}
	}
	m.flashInfo("notes now open in " + name)
}

func (m *Model) onEditorKey(msg tea.KeyMsg) tea.Cmd {
	e, now := m.ed, time.Now()
	quick := now.Sub(e.lastKey) < burstGap
	cmd := m.editorKey(msg, now)
	if m.ed == nil || !quick || m.hold {
		return cmd
	}
	m.hold = true
	return tea.Batch(cmd, tea.Tick(pasteFrame, func(time.Time) tea.Msg { return redrawMsg{} }))
}

func (m *Model) editorKey(msg tea.KeyMsg, now time.Time) tea.Cmd {
	e := m.ed
	// Before looking at names: pasted text can spell "end" or "left".
	if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
		text := string(msg.Runes)
		switch r := msg.Runes; {
		case msg.Paste:
			e.insert(text, changeOther)
			e.endPaste()
		case len(r) == 1 && r[0] == 0:
			e.key(now)
			if e.lost++; e.lost == lostKeys {
				return pasteDone()
			}
		case len(r) == 0, unicode.IsControl(r[0]):
		case msg.Alt && r[0] < unicode.MaxASCII && (unicode.IsLetter(r[0]) || unicode.IsDigit(r[0])):
			// A shortcut. Other characters are typed with AltGr.
		default:
			e.typed(text, now)
		}
		return nil
	}

	key := msg.String()
	switch key {
	case "enter", "ctrl+j":
		e.typed("\n", now)
		return nil
	case "tab":
		e.typed("\t", now)
		return nil
	}
	e.endPaste()

	selecting := strings.Contains(key, "shift+")
	from, to, selected := e.selection()
	switch strings.Replace(key, "shift+", "", 1) {
	case "left":
		if selected && !selecting {
			e.moveTo(from, false)
		} else {
			e.moveTo(e.prev(e.cur), selecting)
		}
	case "right":
		if selected && !selecting {
			e.moveTo(to, false)
		} else {
			e.moveTo(e.next(e.cur), selecting)
		}
	case "ctrl+left", "alt+left":
		e.moveTo(e.prevWord(e.cur), selecting)
	case "ctrl+right", "alt+right":
		e.moveTo(e.nextWord(e.cur), selecting)
	case "up":
		e.vertical(-1, selecting)
	case "down":
		e.vertical(1, selecting)
	case "pgup":
		e.vertical(-max(1, e.height-1), selecting)
	case "pgdown":
		e.vertical(max(1, e.height-1), selecting)
	case "home":
		e.moveTo(e.home(), selecting)
	case "end":
		e.moveTo(e.endOfRow(), selecting)
	case "ctrl+home":
		e.moveTo(spot{}, selecting)
	case "ctrl+end":
		e.moveTo(e.end(), selecting)
	case "ctrl+a":
		e.anchor, e.cur, e.selecting = spot{}, e.end(), true

	case "backspace", "ctrl+h":
		e.erase(e.prev(e.cur))
	case "delete":
		e.erase(e.next(e.cur))
	case "ctrl+w", "alt+backspace":
		e.erase(e.prevWord(e.cur))

	case "ctrl+z":
		if !e.undoChange() {
			m.flashInfo("nothing to undo")
		}
	case "ctrl+y":
		if !e.redoChange() {
			m.flashInfo("nothing to redo")
		}
	case "ctrl+c", "ctrl+x":
		if !selected {
			m.flashInfo("nothing selected: hold shift and move, or drag the mouse")
			return nil
		}
		if err := writeClipboard(e.selected()); err != nil {
			m.flashError(err)
		} else if key == "ctrl+x" {
			e.replace(from, to, "", changeOther)
		}
	case "ctrl+v":
		text, err := readClipboard()
		if err != nil {
			m.flashError(err)
			return nil
		}
		e.insert(text, changeOther)

	case "ctrl+s":
		m.saveEditor()
	case "esc":
		if m.saveEditor() {
			m.closeEditor()
		}
	case "ctrl+q":
		if !e.modified() {
			m.closeEditor()
			return nil
		}
		m.dialog = &dialog{
			title: "Discard your changes?",
			hint:  "What you wrote since the last save is lost.",
			confirm: func() tea.Cmd {
				m.closeEditor()
				return nil
			},
		}
	}
	return nil
}

func pasteDone() tea.Cmd {
	return tea.Tick(4*burstGap, func(time.Time) tea.Msg { return pasteDoneMsg{} })
}

// onPasteDone runs after a paste with lost characters.
func (m *Model) onPasteDone() tea.Cmd {
	e := m.ed
	if e == nil || e.lost < lostKeys {
		return nil
	}
	if time.Since(e.lastKey) < e.pasteGap() {
		return pasteDone() // still coming in
	}
	clip, err := readClipboard()
	ok := err == nil && e.recover(clip)
	e.endPaste()
	if !ok {
		m.flashError(errors.New("some characters of that paste got lost on the way (such as “ ” or emoji)"))
	}
	return nil
}

func (m *Model) onEditorMouse(msg tea.MouseMsg) {
	e := m.ed
	switch {
	case msg.Button == tea.MouseButtonWheelUp:
		e.scroll(-3)
	case msg.Button == tea.MouseButtonWheelDown:
		e.scroll(3)
	case msg.Button != tea.MouseButtonLeft || msg.Action == tea.MouseActionRelease:
	case msg.Action == tea.MouseActionPress:
		p, _, ok := m.hit(msg.X, msg.Y)
		if e.dragging = ok && p == paneNote && msg.Y >= e.y; e.dragging {
			e.moveTo(e.spotAt(msg.X, msg.Y), msg.Shift)
			e.endPaste()
		}
	case !e.dragging:
	case msg.Y < e.y:
		e.vertical(-1, true)
	case msg.Y >= e.y+e.height:
		e.vertical(1, true)
	default:
		e.moveTo(e.spotAt(msg.X, msg.Y), true)
	}
}

// viewEditor is the note pane while editing.
func (m *Model) viewEditor(w, h int) string {
	e := m.ed
	n := m.opts.Store.Item(e.note.ID())
	if n == nil {
		n = e.note // deleted elsewhere in the meantime
	}
	inner := w - 2
	textW := min(maxTextWidth, inner-2*noteMargin)
	margin := noteMargin
	if m.reading {
		margin = max(noteMargin, (inner-textW)/2)
	}
	lines := m.noteHead(n, textW)
	e.x, e.y = m.width-w+1+margin, 1+len(lines)
	lines = append(lines, e.render(textW, max(1, h-2-len(lines)))...)
	for i, l := range lines {
		lines[i] = strings.Repeat(" ", margin) + l
	}
	title := "✎ " + titleOf(n)
	if e.rev != e.savedRev {
		title += " •"
	}
	info := fmt.Sprintf("line %d of %d", e.cur.line+1, len(e.lines))
	return box(w, h, title, info, strings.Join(lines, "\n"), noteAccent, true)
}
