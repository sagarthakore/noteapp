package ui

import (
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

// fakeClipboard keeps tests away from the real one.
func fakeClipboard(t *testing.T) *string {
	clip := new(string)
	r, w := readClipboard, writeClipboard
	readClipboard = func() (string, error) { return *clip, nil }
	writeClipboard = func(s string) error { *clip = s; return nil }
	t.Cleanup(func() { readClipboard, writeClipboard = r, w })
	return clip
}

// editing opens the built-in editor on a note with the given text.
func editing(t *testing.T, body string) *Model {
	t.Helper()
	fakeClipboard(t)
	m := sampleModel(t)
	m.opts.BuiltinEditor = true
	size(m, 130, 40)
	n, err := m.opts.Store.CreateNote(m.opts.Store.Tree("")[0].ID(), "Draft", body, false)
	must(t, err)
	m.show(n.ID())
	press(m, "e")
	if m.ed == nil {
		t.Fatal("the editor didn't open")
	}
	m.View()
	return m
}

var editorKeys = map[string]tea.KeyType{
	"shift+left": tea.KeyShiftLeft, "shift+right": tea.KeyShiftRight, "shift+up": tea.KeyShiftUp, "shift+down": tea.KeyShiftDown,
	"shift+home": tea.KeyShiftHome, "shift+end": tea.KeyShiftEnd, "ctrl+left": tea.KeyCtrlLeft, "ctrl+right": tea.KeyCtrlRight,
	"ctrl+shift+left": tea.KeyCtrlShiftLeft, "ctrl+home": tea.KeyCtrlHome, "ctrl+end": tea.KeyCtrlEnd, "ctrl+a": tea.KeyCtrlA,
	"home": tea.KeyHome, "end": tea.KeyEnd, "delete": tea.KeyDelete, "pgdown": tea.KeyPgDown, "pgup": tea.KeyPgUp,
	"ctrl+w": tea.KeyCtrlW, "ctrl+z": tea.KeyCtrlZ, "ctrl+y": tea.KeyCtrlY, "ctrl+c": tea.KeyCtrlC, "ctrl+x": tea.KeyCtrlX,
	"ctrl+v": tea.KeyCtrlV, "ctrl+s": tea.KeyCtrlS, "ctrl+q": tea.KeyCtrlQ,
}

// typeKeys sends keys at the pace of a person, and redraws.
func typeKeys(m *Model, keys ...string) {
	for _, k := range keys {
		if typ, ok := editorKeys[k]; ok {
			m.Update(tea.KeyMsg{Type: typ})
		} else if _, named := map[string]bool{"enter": true, "esc": true, "tab": true, "up": true, "down": true, "left": true, "right": true, "bksp": true}[k]; named {
			press(m, k)
		} else {
			for _, r := range k {
				press(m, string(r))
				if m.ed != nil {
					m.ed.lastKey = time.Time{}
				}
			}
		}
		if m.ed != nil {
			m.ed.lastKey = time.Time{}
		}
		m.Update(redrawMsg{})
		m.View()
	}
}

func TestEditorKeys(t *testing.T) {
	const text = "one two, three\nshort\n\nlast line"
	for _, c := range []struct {
		keys string // separated by spaces; _ is a space
		want string // | is the cursor
	}{
		{"x", "x|one two, three\nshort\n\nlast line"},
		{"end x", "one two, threex|\nshort\n\nlast line"},
		{"end home delete", "|ne two, three\nshort\n\nlast line"},
		{"end right right delete", "one two, three\ns|ort\n\nlast line"},
		{"end delete", "one two, three|short\n\nlast line"},
		{"down home bksp", "one two, three|short\n\nlast line"},
		{"left bksp", "|one two, three\nshort\n\nlast line"},
		{"end down down down x", "one two, three\nshort\n\nlast linex|"}, // keeps to the column
		{"right right down down down x", "one two, three\nshort\n\nlax|st line"},
		{"ctrl+end up up up up", "|one two, three\nshort\n\nlast line"},
		{"ctrl+right ctrl+right x", "one twox|, three\nshort\n\nlast line"},
		{"ctrl+end ctrl+left ctrl+left ctrl+left x", "one two, three\nshort\nx|\nlast line"},
		{"end ctrl+w ctrl+w", "one two|\nshort\n\nlast line"},
		{"shift+right shift+right x", "x|e two, three\nshort\n\nlast line"},
		{"shift+down bksp", "|short\n\nlast line"},
		{"shift+end delete", "|\nshort\n\nlast line"},
		{"end ctrl+shift+left ctrl+x ctrl+home ctrl+v", "three|one two, \nshort\n\nlast line"},
		{"shift+right shift+right left x", "x|one two, three\nshort\n\nlast line"},
		{"shift+right shift+right right x", "onx|e two, three\nshort\n\nlast line"},
		{"ctrl+a ctrl+c ctrl+end enter ctrl+v", text + "\n" + text + "|"},
		{"ctrl+a delete tab", "\t|"},
		{"new _ words ctrl+z", "new |one two, three\nshort\n\nlast line"},
		{"new _ words ctrl+z ctrl+z", "|one two, three\nshort\n\nlast line"},
		{"new _ words ctrl+z ctrl+z ctrl+y", "new |one two, three\nshort\n\nlast line"},
		{"delete delete delete ctrl+z", "|one two, three\nshort\n\nlast line"},
		{"end bksp bksp bksp ctrl+z", "one two, three|\nshort\n\nlast line"},
		{"end enter x ctrl+z ctrl+z ctrl+y", "one two, three\n|\nshort\n\nlast line"},
		{"pgdown", text + "|"},
	} {
		m := editing(t, text)
		for _, k := range strings.Fields(c.keys) {
			typeKeys(m, strings.ReplaceAll(k, "_", " "))
		}
		e := m.ed
		got := e.slice(spot{}, e.cur) + "|" + e.slice(e.cur, e.end())
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.keys, got, c.want)
		}
	}
}

func TestEditorSaves(t *testing.T) {
	const body = "tab\there\r\nWindows breaks  \r\n\r\nemoji 👩‍👩‍👧 e\u0301 \x1b[2J end\n\n"
	m := editing(t, body)
	st, id := m.opts.Store, m.ed.note.ID()
	before := st.Pending()
	mixed := joplin.NewNote("", "", "t", "a\nb\n", false)
	if newEditor(mixed).text() != mixed.Body {
		t.Error("opening changes the text")
	}
	if strings.Contains(m.View(), "\x1b[2J") {
		t.Error("an escape sequence reaches the terminal")
	}
	typeKeys(m, "down", "esc")
	if m.ed != nil || st.Item(id).Body != body || st.Pending() != before || m.focus != paneList {
		t.Errorf("looking at a note changed it: %q", st.Item(id).Body)
	}

	typeKeys(m, "e", "q", "ctrl+s", "d", "esc") // q and d are just text here
	if got := st.Item(id); got.Deleted() || !strings.HasPrefix(got.Body, "qdtab\there") {
		t.Errorf("saved %q", got.Body)
	}
	if m.ed != nil || len(st.Conflicts()) != 0 {
		t.Error("not closed, or a conflict with itself")
	}

	typeKeys(m, "e", "x", "ctrl+q", "n")
	if m.ed == nil {
		t.Fatal("closed although the answer was no")
	}
	typeKeys(m, "ctrl+q", "y")
	if m.ed != nil || strings.HasPrefix(st.Item(id).Body, "x") {
		t.Error("the discarded text was kept")
	}

	typeKeys(m, "e", "y")
	_, err := st.SaveBody(st.Item(id), "from elsewhere")
	must(t, err)
	typeKeys(m, "esc")
	if c := st.Conflicts(); m.ed != nil || len(c) != 1 || !strings.HasPrefix(c[0].Body, "y") || st.Item(id).Body != "from elsewhere" {
		t.Errorf("conflicts %v", c)
	}

	m.show(id)
	typeKeys(m, "e", "z")
	must(t, st.SetReadOnly("because"))
	typeKeys(m, "esc")
	if m.ed == nil || !strings.Contains(m.flash, "because") {
		t.Errorf("text that couldn't be saved was dropped; flash %q", m.flash)
	}
}

func TestEditorDraft(t *testing.T) {
	m := editing(t, "text")
	drafts := func() []string {
		l, _ := filepath.Glob(filepath.Join(m.opts.DraftDir, "*.md"))
		return l
	}
	m.Update(tickMsg{m})
	if len(drafts()) != 0 {
		t.Error("a draft without a change")
	}
	typeKeys(m, "a")
	m.Update(tickMsg{m})
	typeKeys(m, "b")
	m.Close()
	if d := drafts(); len(d) != 1 {
		t.Fatalf("drafts %v", d)
	} else if data, _ := os.ReadFile(d[0]); string(data) != "abtext" {
		t.Errorf("draft has %q", data)
	}
	if typeKeys(m, "esc"); len(drafts()) != 0 {
		t.Error("the draft is left after saving")
	}
}

// What the Windows console makes of a paste.
func TestEditorPaste(t *testing.T) {
	paste := func(m *Model, s string) (cmd tea.Cmd) {
		for _, r := range s {
			msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
			switch {
			case r == '\n':
				msg = tea.KeyMsg{Type: tea.KeyEnter}
			case r == '\t':
				msg = tea.KeyMsg{Type: tea.KeyTab}
			case strings.ContainsRune("“”–😀", r):
				for range 3 {
					m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{0}, Alt: true})
				}
				continue
			}
			m.Update(msg)
		}
		m.ed.lastKey = time.Now().Add(-time.Second)
		m.Update(pasteDoneMsg{})
		return cmd
	}
	const clip = "“Quoted” – with\n\ttabs, é and 日本 😀"
	m := editing(t, "before after")
	typeKeys(m, "ctrl+right")
	*fakeClipboard(t) = strings.ReplaceAll(clip, "\n", "\r\n")
	paste(m, clip)
	if got := m.ed.text(); got != "before "+clip+"after" || m.flashIsErr {
		t.Errorf("got %q, flash %q", got, m.flash)
	}
	for range 3 {
		typeKeys(m, "ctrl+z")
	}
	if got := m.ed.text(); got != "before after" {
		t.Errorf("after undo: %q", got)
	}

	*fakeClipboard(t) = "something else"
	paste(m, "a “b”")
	if got := m.ed.text(); got != "before a bafter" || !strings.Contains(m.flash, "lost") {
		t.Errorf("got %q, flash %q", got, m.flash)
	}

	// Alt or Ctrl on its own must not paste anything.
	*fakeClipboard(t) = "😀"
	was := m.ed.text()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{0}, Alt: true})
	m.ed.lastKey = time.Now().Add(-time.Second)
	m.Update(pasteDoneMsg{})
	if m.ed.text() != was {
		t.Errorf("Alt inserted %q", m.ed.text())
	}

	// Other terminals send it in one go, and it can spell a key's name.
	m = editing(t, "")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("end\r\nleft"), Paste: true})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("home")})
	if got := m.ed.text(); got != "end\nlefthome" {
		t.Errorf("got %q", got)
	}
}

func TestEditorWrapsAndScrolls(t *testing.T) {
	texts := []string{"", "word", strings.Repeat("some words of text ", 20), strings.Repeat("x", 300), "\t\ta\tb " + strings.Repeat("\t", 40),
		strings.Repeat("日本語 ", 50), strings.Repeat("👩‍👩‍👧é ", 40), strings.Repeat(" ", 100), "\u200b\x07\xff"}
	for _, s := range texts {
		for _, w := range []int{10, 33, 80} {
			at := 0
			for _, r := range wrapText(s, w) {
				if r.start != at {
					t.Fatalf("%q at %d: row starts at %d, not %d", s, w, r.start, at)
				}
				at = r.end
				if n := len(r.glyphs); n > 0 && r.glyphs[n-1].col+r.glyphs[n-1].width > w-1 {
					t.Errorf("%q at %d: too wide", s, w)
				}
			}
			if at != len(s) {
				t.Errorf("%q at %d: ends at %d", s, w, at)
			}
		}
	}

	withTrueColor(t)
	m := editing(t, strings.Repeat(strings.Join(texts, "\n")+"\n", 20))
	keys := []string{"up", "down", "left", "right", "home", "end", "pgdown", "pgup", "ctrl+left", "ctrl+right", "ctrl+end", "ctrl+home",
		"shift+up", "shift+down", "shift+left", "delete", "bksp", "enter", "a", " ", "ctrl+z", "ctrl+y", "ctrl+w", "ctrl+a", "tab"}
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 1500 {
		k := keys[rng.IntN(len(keys))]
		if k == "ctrl+a" && i%5 > 0 {
			continue
		}
		typeKeys(m, k)
		e := m.ed
		at := screenRow{e.cur.line, rowOf(e.wrap(e.cur.line), e.cur.off)}
		shown := false
		for _, r := range e.rows {
			shown = shown || r == at
		}
		if !shown {
			t.Fatalf("after %d keys (%s) the cursor is off screen", i, k)
		}
		if i%100 == 0 {
			for _, sz := range [][2]int{{130, 40}, {80, 24}, {60, 12}, {40, 10}} {
				checkFrame(t, m, "editor", sz[0], sz[1])
			}
		}
	}
	for m.ed.undoChange() {
	}
	if m.ed.modified() {
		t.Error("undoing everything doesn't give the original text")
	}
}

// An open note fills the window with its text in the middle, also when edited
// straight from the list, and closing it brings the lists back.
func TestNoteIsCentered(t *testing.T) {
	m := editing(t, strings.Repeat("0123456789", 30))
	for _, sz := range []struct{ width, margin, text int }{{200, 49, 100}, {130, 14, 100}, {90, 2, 84}, {60, 2, 54}} {
		size(m, sz.width, 30)
		m.View()
		if textW, margin := m.noteLayout(sz.width); m.widths() != [3]int{0, 0, sz.width} || textW != sz.text || margin != sz.margin || m.ed.x != margin+1 {
			t.Errorf("at %d: widths %v, text %d, margin %d, editor at %d", sz.width, m.widths(), textW, margin, m.ed.x)
		}
	}
	size(m, 130, 40)
	if typeKeys(m, "esc"); m.focus != paneList || !strings.Contains(view(m), "Notebooks") {
		t.Error("the lists aren't back")
	}
	if press(m, "enter"); strings.Contains(view(m), "Notebooks") {
		t.Error("the lists are still there when reading")
	}
	typeKeys(m, "e")
	if typeKeys(m, "esc"); !m.noteOnly() {
		t.Error("editing while reading didn't return to the note")
	}
}

// The top border says where a note is and when it was edited; only tags and
// to-dos take a line from the text.
func TestNoteBorder(t *testing.T) {
	m := editing(t, "first line")
	lines := strings.Split(view(m), "\n")
	if top := lines[0]; !strings.Contains(top, "Homelab - Draft") || !strings.Contains(top, "edited just now · line 1 of 1") {
		t.Errorf("border %q", top)
	}
	if !strings.Contains(lines[1], "first line") {
		t.Errorf("the text doesn't start at the top: %q", lines[1])
	}
	typeKeys(m, "esc")
	press(m, "enter")
	if lines := strings.Split(view(m), "\n"); !strings.Contains(lines[0], "edited just now") || strings.Count(view(m), "edited") != 1 {
		t.Errorf("reading: %q", lines[0])
	}

	n := m.current()
	for _, c := range []struct {
		width       int
		title, info string
	}{
		{60, "Homelab - Draft", "edited just now · 50%"}, {40, "Homelab - Draft", "50%"}, {20, "Draft", "50%"},
	} {
		if title, info := m.noteBorder(n, c.width, "50%"); title != c.title || info != c.info {
			t.Errorf("at %d: %q, %q", c.width, title, info)
		}
	}

	must(t, m.opts.Store.ToggleTodo(n.ID()))
	if lines := strings.Split(view(m), "\n"); !strings.Contains(lines[1], "to-do") {
		t.Errorf("to-do: %q", lines[1])
	}
}

func TestEditorMouse(t *testing.T) {
	for _, beside := range []bool{false, true} {
		testEditorMouse(t, beside)
	}
}

func testEditorMouse(t *testing.T, beside bool) {
	m := editing(t, strings.Repeat("filler\n", 100)+"click here please")
	m.beside = beside
	typeKeys(m, "ctrl+end")
	x, y := -1, -1
	for i, l := range strings.Split(view(m), "\n") {
		if j := strings.Index(l, "here please"); j >= 0 {
			x, y = ansi.StringWidth(l[:j]), i
		}
	}
	if x < 0 {
		t.Fatal("the end isn't on screen")
	}
	mouse := func(x, y int, a tea.MouseAction, b tea.MouseButton) {
		m.Update(tea.MouseMsg{X: x, Y: y, Action: a, Button: b})
		m.View()
	}
	mouse(x, y, tea.MouseActionPress, tea.MouseButtonLeft)
	mouse(x+4, y, tea.MouseActionMotion, tea.MouseButtonLeft)
	mouse(x+4, y, tea.MouseActionRelease, tea.MouseButtonLeft)
	if got := m.ed.selected(); got != "here" {
		t.Errorf("dragging selected %q", got)
	}
	if beside {
		mouse(2, 5, tea.MouseActionPress, tea.MouseButtonLeft)
		if m.ed.selected() != "here" || m.focus != paneNote {
			t.Error("a click outside did something")
		}
	}
	was := m.ed.topLine
	mouse(x, y, tea.MouseActionPress, tea.MouseButtonWheelUp)
	if m.ed.topLine != was-3 || m.ed.selected() != "here" {
		t.Errorf("scrolled from %d to %d", was, m.ed.topLine)
	}
	for range 5 {
		mouse(x, y, tea.MouseActionPress, tea.MouseButtonWheelDown)
	}
	if m.ed.topLine != was {
		t.Errorf("scrolled past the end, to %d", m.ed.topLine)
	}
}

func TestSwitchEditor(t *testing.T) {
	m := sampleModel(t)
	size(m, 130, 40)
	var saved []bool
	m.opts.SaveBuiltinEditor = func(on bool) error { saved = append(saved, on); return nil }
	open(m, "Homelab")
	press(m, "E", "e")
	if m.ed == nil || !strings.Contains(view(m), "save & close") {
		t.Fatal("e didn't open the built-in editor")
	}
	press(m, "esc", "E")
	if cmd := press(m, "e"); m.ed != nil || cmd == nil {
		t.Error("e didn't open the other editor")
	}
	if !reflect.DeepEqual(saved, []bool{true, false}) {
		t.Errorf("saved %v", saved)
	}
	m.opts.SaveBuiltinEditor = func(bool) error { return errors.New("disk full") }
	if press(m, "E"); !m.opts.BuiltinEditor || !strings.Contains(m.flash, "disk full") {
		t.Errorf("flash %q", m.flash)
	}
	press(m, "n", "Fresh", "enter")
	if m.ed == nil || m.ed.note.Title != "Fresh" {
		t.Error("a new note doesn't open in the built-in editor")
	}
}

// BenchmarkPaste measures a paste of 50 kB arriving key by key.
func BenchmarkPaste(b *testing.B) {
	text := strings.Repeat("some pasted words that go on\n", 1700)
	for b.Loop() {
		e, now := newEditor(joplin.NewNote("", "", "t", "", false)), time.Now()
		for _, r := range text {
			e.typed(string(r), now)
		}
	}
}
