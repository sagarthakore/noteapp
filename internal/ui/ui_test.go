package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
)

func withTrueColor(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const sampleBody = `# Joplin backup

Nightly **pg_dump** of the notes database, kept for *30 days*. See [the docs](https://joplinapp.org/help/) and
[Restore steps](:/%s).

- [x] dump postgres
- [x] copy to the NAS
- [ ] test a restore

` + "```sh\npg_dump joplin | gzip > /backup/joplin.sql.gz\n```" + `

| What | Where |
| --- | --- |
| Database | nas:/backup |

> Backups you never restored are not backups.
`

// sampleModel is a UI over a store with a few notebooks, as if just synced.
func sampleModel(t *testing.T) *Model {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "notes.db"))
	must(t, err)
	t.Cleanup(func() { st.Close() })

	var batch []store.Fetched
	add := func(it *joplin.Item, ageDays int) *joplin.Item {
		ts := time.Now().Add(-time.Duration(ageDays)*24*time.Hour - 2*time.Hour).UnixMilli()
		it.Set("updated_time", joplin.FormatTime(ts))
		it.Set("user_updated_time", joplin.FormatTime(ts))
		batch = append(batch, store.Fetched{ID: it.ID(), Item: it, Updated: ts})
		return it
	}
	home := add(joplin.NewFolder("", "", "Homelab"), 90)
	add(joplin.NewFolder(home.ID(), "", "Network"), 90)
	work := add(joplin.NewFolder("", "", "Work"), 90)
	add(joplin.NewFolder("", "", "Recipes 日本"), 90)
	restore := add(joplin.NewNote(home.ID(), "", "Restore steps", "1. stop the server\n2. load the dump", false), 3)
	backup := add(joplin.NewNote(home.ID(), "", "Joplin backup", fmt.Sprintf(sampleBody, restore.ID()), false), 0)
	for i, n := range [][2]string{
		{"Navidrome setup", "Music lives in /srv/music, mounted read-only."},
		{"Reverse proxy notes", "## Caddy\n\nOne block per service, certificates are automatic."},
		{"UPS battery sizes", "- 2x 12V 9Ah for the rack\n- 1x 12V 7Ah for the router"},
		{"Wireguard peers", "Phone, laptop and the cabin router."},
	} {
		add(joplin.NewNote(home.ID(), "", n[0], n[1], false), 2+i*2)
	}
	add(joplin.NewNote(home.ID(), "", "Renew certs", "", true), 5)
	done := add(joplin.NewNote(work.ID(), "", "File expenses", "", true), 6)
	done.Set("todo_completed", "1797908231981")
	for i := range 40 {
		add(joplin.NewNote(work.ID(), "", fmt.Sprintf("Meeting %d with a title that goes on for quite a while", i), "agenda", false), 1+i/3)
	}
	tag := add(joplin.NewTag("docker"), 1)
	add(joplin.NewNoteTag(backup.ID(), tag.ID()), 1)
	must(t, st.Apply(batch, "c1"))
	must(t, st.SetReadOnly(""))
	must(t, st.Finished())

	return New(Options{
		Store: st, Label: "alice @ notes.home.lan", Editor: []string{"true"},
		DraftDir: filepath.Join(dir, "drafts"), FilesDir: filepath.Join(dir, "files"),
		Download: func(_ context.Context, id string, w io.Writer) error {
			_, err := io.WriteString(w, "file "+id)
			return err
		},
	})
}

func size(m *Model, w, h int) { m.Update(tea.WindowSizeMsg{Width: w, Height: h}) }

// press sends keys; anything that isn't a named key is typed.
func press(m *Model, keys ...string) tea.Cmd {
	named := map[string]tea.KeyType{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "tab": tea.KeyTab, "shift+tab": tea.KeyShiftTab, "up": tea.KeyUp, "left": tea.KeyLeft, "right": tea.KeyRight, "bksp": tea.KeyBackspace, "down": tea.KeyDown, "ctrl+u": tea.KeyCtrlU}
	var cmd tea.Cmd
	for _, k := range keys {
		if t, ok := named[k]; ok {
			_, cmd = m.Update(tea.KeyMsg{Type: t})
			continue
		}
		for _, r := range k {
			_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
	}
	return cmd
}

// open selects a sidebar entry with the keyboard and moves to its notes.
func open(m *Model, title string) {
	press(m, "esc", "esc", "1", "g")
	for range m.side.items {
		if m.place().title == title {
			press(m, "2")
			return
		}
		press(m, "j")
	}
	panic("not in the sidebar: " + title)
}

func checkFrame(t *testing.T, m *Model, what string, w, h int) {
	t.Helper()
	size(m, w, h)
	lines := strings.Split(m.View(), "\n")
	if w >= minWidth && h >= minHeight && len(lines) != h {
		t.Errorf("%s at %dx%d: %d lines", what, w, h, len(lines))
	}
	for i, l := range lines {
		if lw := ansi.StringWidth(l); lw > w {
			t.Errorf("%s at %dx%d: line %d is %d cells: %q", what, w, h, i, lw, ansi.Strip(l))
		}
	}
}

func TestViewFitsTerminal(t *testing.T) {
	withTrueColor(t)
	screens := map[string]struct {
		at   string
		keys []string
	}{
		"list": {"Homelab", nil}, "sidebar": {"Homelab", []string{"1"}}, "note": {"Homelab", []string{"enter"}},
		"note end": {"Homelab", []string{"enter", "G"}}, "note and lists": {"Homelab", []string{"enter", "z"}},
		"all": {"All notes", []string{"G"}}, "to-dos": {"To-dos", nil}, "tag": {"docker", nil}, "empty": {"Network", nil},
		"search": {"All notes", []string{"/", "backup"}}, "search hints": {"All notes", []string{"/"}},
		"no results": {"All notes", []string{"/", "zzzz", "enter"}}, "help": {"All notes", []string{"?"}},
		"new note": {"All notes", []string{"n", "some long title that goes on and on and on, further than the box is wide, really"}},
		"move":     {"All notes", []string{"m"}}, "links": {"Homelab", []string{"o"}}, "trash notebook": {"Homelab", []string{"1", "d"}},
		"trash": {"Trash", nil}, "delete": {"Trash", []string{"d"}}, "tags dialog": {"Homelab", []string{"t"}},
	}
	for name, sc := range screens {
		m := sampleModel(t)
		size(m, 120, 40)
		open(m, "Homelab")
		press(m, "G", "d")
		open(m, sc.at)
		press(m, sc.keys...)
		for _, sz := range [][2]int{{120, 40}, {110, 30}, {109, 30}, {90, 24}, {80, 24}, {72, 24}, {71, 24}, {60, 20}, {40, 10}, {30, 8}, {220, 60}} {
			checkFrame(t, m, name, sz[0], sz[1])
		}
		m.syncErr = errors.New("dial tcp: a long explanation of what went wrong that doesn't fit in the space there is for it")
		m.flashError(m.syncErr)
		checkFrame(t, m, name+" offline", 80, 24)
		m.opts.OpaqueBackground = true
		checkFrame(t, m, name+" opaque", 120, 30)
	}
}

func view(m *Model) string { return ansi.Strip(m.View()) }

// Whatever a note contains, its lines are as wide on screen as they were
// measured to be, and nothing in it but colors reaches the terminal.
func TestControlCharacters(t *testing.T) {
	withTrueColor(t)
	const code = "example.com {\n\treverse_proxy localhost:8080\n}"
	for name, c := range map[string]struct {
		body, want string
		html       bool
	}{
		"tab in code":      {body: "```\n" + code + "\n```", want: "      reverse_proxy localhost:8080"},
		"tab in text":      {body: "a\tb", want: "a   b"},
		"tab stops":        {body: "```\nabc\tx\n日本\ty\n```", want: "  日本    y"},
		"tab after a dash": {body: "-\titem", want: "• item"},
		"entities":         {body: "a&#9;b&Tab;c &#27;[2J d&#13;e &#x202e;f", want: "a b c [2J de f"},
		"link":             {body: "[a&#27;[2Jb](http://x) ![i&#27;c](http://z)", want: "http://x"},
		"html":             {body: "<p>a&#9;b &#27;[2J c</p>", want: "a b [2J c", html: true},
		"long":             {body: strings.Repeat("word\tword\n", maxMarkdown/9), want: "word    word"},
	} {
		n := joplin.NewNote("", "", "x", c.body, false)
		if c.html {
			n.Set("markup_language", joplin.MarkupHTML)
		}
		lines := renderBody(n, 60)
		for _, l := range lines {
			if s := sgrCode.ReplaceAllString(l, ""); strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\u202e' }) {
				t.Errorf("%s: %q", name, s)
				break
			}
		}
		if !strings.Contains(ansi.Strip(strings.Join(lines, "\n")), c.want) {
			t.Errorf("%s: %q isn't in %q", name, c.want, ansi.Strip(strings.Join(lines[:min(3, len(lines))], "\n")))
		}
	}
}

func TestNewNoteNotebook(t *testing.T) {
	m := sampleModel(t)
	m.opts.BuiltinEditor = true
	size(m, 120, 40)
	where := func(keys ...string) string {
		t.Helper()
		open(m, "All notes")
		if n := m.current(); n == nil || m.opts.Store.Item(n.ParentID()).Title != "Homelab" {
			t.Fatalf("selected %+v", n)
		}
		press(m, "n", "New one")
		if v := view(m); !strings.Contains(v, "New one") || !strings.Contains(v, "notebook") {
			t.Errorf("prompt:\n%s", v)
		}
		press(m, keys...)
		n := m.current()
		if n.Title != "New one" {
			t.Fatalf("selected %q", n.Title)
		}
		folder := m.opts.Store.Item(n.ParentID()).Title
		press(m, "esc")
		must(t, m.opts.Store.Trash(n.ID()))
		m.refresh()
		return folder
	}
	// In order: Homelab, Network inside it, Recipes 日本, Work.
	for _, c := range []struct {
		keys []string
		want string
	}{
		{[]string{"enter"}, "Homelab"}, {[]string{"tab", "enter"}, "Network"}, {[]string{"shift+tab", "enter"}, "Work"},
		{[]string{"down", "down", "down", "up", "enter"}, "Recipes 日本"}, {[]string{"tab", "tab", "tab", "tab", "enter"}, "Homelab"},
	} {
		if got := where(c.keys...); got != c.want {
			t.Errorf("%v: went to %q, want %q", c.keys, got, c.want)
		}
	}
}

func TestBrowseAndRead(t *testing.T) {
	m := sampleModel(t)
	size(m, 130, 40)
	open(m, "Homelab")
	if n := m.current(); n == nil || n.Title != "Joplin backup" {
		t.Fatalf("selected %+v", n)
	}
	v := view(m)
	for _, want := range []string{
		"▾ Homelab", "# docker", "Trash", // sidebar
		"Nightly pg_dump of the notes", "stop the server load the dump", // previews
		"✓ dump postgres", "○ test a restore", "→ Restore", "#docker", "✓ SYNCED",
	} {
		if !strings.Contains(v, want) {
			t.Errorf("%q isn't shown", want)
		}
	}
	if !strings.Contains(v, " Homelab - Joplin backup ") || strings.Count(v, "Homelab") != 3 { // and in the sidebar and list
		t.Error("the notebook isn't in the note's title, or somewhere else too")
	}
	size(m, 40, 24)
	press(m, "enter")
	long, err := m.opts.Store.CreateNote(m.current().ParentID(), "A title that needs all the room", "", false)
	must(t, err)
	m.show(long.ID())
	if v := view(m); !strings.Contains(v, " A title that needs all the room ") || strings.Contains(v, "Homelab - ") {
		t.Errorf("the note's title has no priority over the notebook:\n%s", v)
	}
	m.show(m.opts.Store.Search("nightly pg_dump")[0].ID())
	press(m, "2")
	size(m, 130, 40)
	if id := m.opts.Store.Search("restore steps")[0].ID(); strings.Contains(v, id) {
		t.Error("an internal link target is shown")
	}
	press(m, "j", "j")
	was := m.current().ID()
	open(m, "Work")
	open(m, "Homelab")
	if m.current().ID() != was {
		t.Error("the notebook's selected note was forgotten")
	}
	press(m, "/", "restore steps", "enter")
	if n := m.current(); n == nil || n.Title != "Restore steps" {
		t.Errorf("search selected %+v", n)
	}
	press(m, "esc")
	if m.searching || m.place().title != "Homelab" {
		t.Error("esc didn't leave the search")
	}
}

func TestPanes(t *testing.T) {
	m := sampleModel(t)
	size(m, 130, 40)
	open(m, "Homelab")
	size(m, 60, 24)
	if v := view(m); !strings.Contains(v, "?  keys") {
		t.Error("the help key isn't shown on a narrow terminal")
	}
	size(m, 130, 40)
	for _, c := range []struct {
		key   string
		focus paneID
		alone bool // the note has the window to itself
	}{
		{"left", paneSide, false}, {"left", paneSide, false}, {"enter", paneList, false}, {"enter", paneNote, true},
		{"right", paneNote, true}, {"tab", paneSide, false}, {"tab", paneList, false}, {"3", paneNote, true},
		{"z", paneNote, false}, {"esc", paneList, false}, {"enter", paneNote, false}, {"z", paneNote, true},
		{"esc", paneList, false}, {"z", paneNote, true}, {"left", paneList, false},
	} {
		press(m, c.key)
		if w := m.widths(); m.focus != c.focus || (w == [3]int{0, 0, 130}) != c.alone {
			t.Errorf("after %s: pane %d, widths %v", c.key, m.focus, w)
		}
	}
	open(m, "Network") // empty
	if press(m, "right"); m.focus != paneList {
		t.Error("moved to a note that isn't there")
	}

	has := func(title string) bool {
		for _, it := range m.side.items {
			if it.title == title {
				return true
			}
		}
		return false
	}
	open(m, "Homelab")
	if press(m, "1", " "); has("Network") {
		t.Error("not folded")
	}
	m.goTo(kindFolder, m.opts.Store.Tree("")[1].ID())
	if !has("Network") || m.place().title != "Network" {
		t.Error("going to a folded notebook doesn't show it")
	}
}

// Clicking what is drawn on a line must select exactly that.
func TestMouse(t *testing.T) {
	for _, w := range []int{130, 90, 60} {
		m := sampleModel(t)
		size(m, w, 24)
		open(m, "Work")
		press(m, "G")
		click := func(text string) {
			t.Helper()
			for y, l := range strings.Split(view(m), "\n") {
				if i := strings.Index(l, text); i >= 0 {
					m.Update(tea.MouseMsg{X: ansi.StringWidth(l[:i]), Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
					return
				}
			}
			t.Fatalf("%q isn't on screen at width %d", text, w)
		}
		for _, title := range []string{"Meeting 37 ", "Meeting 33 "} {
			click(title)
			if n := m.current(); n == nil || !strings.HasPrefix(n.Title, title) {
				t.Errorf("width %d: clicked %q, selected %+v", w, title, n)
			}
		}
		press(m, "1")
		click("docker")
		if m.place().title != "docker" || m.current() == nil || m.current().Title != "Joplin backup" {
			t.Errorf("width %d: clicked docker, at %q", w, m.place().title)
		}
		press(m, "/", "me")
		click("Meeting 1 ")
		if n := m.current(); n == nil || !strings.HasPrefix(n.Title, "Meeting 1 ") {
			t.Errorf("width %d: clicked a search result, selected %+v", w, n)
		}
	}
}

func TestSnippet(t *testing.T) {
	for in, want := range map[string]string{
		"# Title\n\nFirst **bold** [link](https://x.example).\n": "First bold link.",
		"- [ ] milk\n- [x] eggs\n1. one":                         "milk eggs one",
		"```sh\nls -l\n```\n\n| a | b |\n| --- | --- |":          "ls -l | a | b |",
		"![pic](:/" + strings.Repeat("a", 32) + ")\n\n---\ntext": "pic text",
		"":                          "",
		"* * *\n":                   "",
		"kept *30 days*, 2 * 3 * 4": "kept 30 days, 2 * 3 * 4",
	} {
		if got := snippet(joplin.NewNote("", "", "Title", in, false), 60); got != want {
			t.Errorf("snippet(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFollowNoteLink(t *testing.T) {
	m := sampleModel(t)
	size(m, 120, 40)
	open(m, "docker") // the linked note isn't in this list
	press(m, "o", "down", "enter")
	if n := m.current(); n == nil || n.Title != "Restore steps" || m.focus != paneNote || m.place().title != "Homelab" {
		t.Errorf("at %+v in %q", n, m.place().title)
	}
}

func TestChangesFromKeys(t *testing.T) {
	m := sampleModel(t)
	st := m.opts.Store
	size(m, 120, 40)

	open(m, "To-dos")
	press(m, "x") // tick the only open to-do
	if n := st.Search("renew"); !n[0].Done() {
		t.Error("to-do not ticked")
	}
	press(m, "n", "Buy cable", "enter")
	if n := st.Search("buy cable"); len(n) != 1 || !n[0].IsTodo() {
		t.Error("n under To-dos didn't make a to-do")
	}
	open(m, "docker")
	press(m, "r", "ctrl+u", "Renamed", "enter")
	if len(st.Search("renamed")) != 1 {
		t.Error("not renamed")
	}
	press(m, "t", ", backups", "enter")
	if tags := st.TagsOf(m.current().ID()); !reflect.DeepEqual(tags, []string{"backups", "docker"}) {
		t.Errorf("tags %v", tags)
	}
	press(m, "N", "Garden", "enter")
	if m.place().title != "Garden" {
		t.Errorf("new notebook not opened, at %q", m.place().title)
	}
	open(m, "docker")
	press(m, "m")
	for i, it := range m.dialog.list.items {
		if it.title == "Garden" {
			m.dialog.list.cursor = i
		}
	}
	press(m, "enter")
	if p := st.Path(st.Search("renamed")[0].ParentID()); !reflect.DeepEqual(p, []string{"Garden"}) {
		t.Errorf("moved to %v", p)
	}

	open(m, "Garden")
	press(m, "1", "d", "n")
	if len(st.Trashed()) != 0 {
		t.Error("trashed although the answer was no")
	}
	press(m, "d", "y")
	if len(st.Trashed()) != 1 || len(st.Search("renamed")) != 0 {
		t.Error("notebook not trashed")
	}
	open(m, "Trash")
	press(m, "R")
	if len(st.Trashed()) != 0 || len(st.Search("renamed")) != 1 {
		t.Error("notebook not restored")
	}
	if m.nextSync.After(time.Now().Add(syncDelay)) || st.Pending() == 0 {
		t.Error("no upload scheduled")
	}
}

func TestDeleteFromTrash(t *testing.T) {
	m := sampleModel(t)
	st := m.opts.Store
	size(m, 120, 40)
	open(m, "docker")
	id := m.current().ID()
	press(m, "d")
	open(m, "Trash")
	press(m, "3", "d") // from the note pane
	if m.dialog == nil || !strings.Contains(view(m), "can't be undone") {
		t.Fatal("deleting didn't ask first")
	}
	if press(m, "n"); len(st.Trashed()) != 1 {
		t.Error("deleted although the answer was no")
	}
	press(m, "d", "y")
	if len(st.Trashed()) != 0 || st.Item(id) != nil || m.focus != paneList || m.flashIsErr {
		t.Errorf("not deleted: focus %d, flash %q", m.focus, m.flash)
	}

	open(m, "Homelab")
	press(m, "1", "d", "y")
	open(m, "Trash")
	press(m, "d")
	if !strings.Contains(view(m), "Delete notebook permanently?") {
		t.Error("the dialog doesn't say it is a notebook")
	}
	press(m, "y")
	if len(st.Trashed()) != 0 || len(st.Search("notebook:homelab")) != 0 || len(st.Search("meeting")) != 40 {
		t.Error("notebook not deleted, or too much was")
	}
}

func TestReadOnlyIsRefusedUpFront(t *testing.T) {
	m := sampleModel(t)
	must(t, m.opts.Store.SetReadOnly("because"))
	size(m, 120, 40)
	open(m, "Homelab")
	for _, k := range []string{"e", "r", "x", "t", "m", "d", "n", "N", "1d", "1r"} {
		m.flash = ""
		press(m, "2", k)
		if !strings.Contains(m.flash, "because") || m.dialog != nil {
			t.Errorf("%s: flash %q, dialog %v", k, m.flash, m.dialog != nil)
		}
	}
	if m.opts.Store.Pending() != 0 {
		t.Error("something changed")
	}
}

func TestEditor(t *testing.T) {
	m := sampleModel(t)
	size(m, 120, 40)
	open(m, "Homelab")
	n := m.current()
	draft := func(text string) string {
		must(t, os.MkdirAll(m.opts.DraftDir, 0o700))
		p := filepath.Join(m.opts.DraftDir, "x.md")
		must(t, os.WriteFile(p, []byte(text), 0o600))
		return p
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	restore := m.opts.Store.Search("restore steps")[0]
	p := draft(restore.Body + "\n") // what vim leaves after :wq
	m.Update(editorDoneMsg{opened: restore, path: p})
	if m.opts.Store.Pending() != 0 || exists(p) {
		t.Error("saving without a change changed the note")
	}
	p = draft("new text\n")
	m.Update(editorDoneMsg{opened: n, path: p})
	if got := m.opts.Store.Item(n.ID()); got.Body != "new text\n" || exists(p) {
		t.Errorf("body %q", got.Body)
	}
	p = draft("rejected")
	m.Update(editorDoneMsg{opened: m.current(), path: p, err: errors.New("exit status 1")})
	if m.current().Body == "rejected" || !exists(p) || !strings.Contains(m.flash, p) {
		t.Errorf("after a failed edit: flash %q", m.flash)
	}
	p = draft("other text")
	m.Update(editorDoneMsg{opened: n, path: p}) // n is outdated by now
	if c := m.opts.Store.Conflicts(); len(c) != 1 || c[0].Body != "other text" {
		t.Errorf("conflicts %v", c)
	}
}

func TestHostileContent(t *testing.T) {
	withTrueColor(t)
	m := sampleModel(t)
	st := m.opts.Store
	n, err := st.CreateNote(st.Tree("")[0].ID(), "evil\x1b]0;pwned\x07 title", "a\x1b[2Jb\n\x1b]52;c;aGk=\x07\u202e\n```\n\x1b[31mred\n```\n", false)
	must(t, err)
	size(m, 120, 40)
	m.show(n.ID())
	v := m.View()
	for _, bad := range []string{"\x1b]", "\x07", "\x1b[2J", "\u202e"} {
		if strings.Contains(v, bad) {
			t.Errorf("%q reaches the terminal", bad)
		}
	}
	for in, want := range map[string]string{
		"../../.zshrc": "_.._.zshrc", "": "attachment.txt", "a/b\\c:d": "a_b_c_d.txt", "report.TXT": "report.TXT",
	} {
		ext := "txt"
		if in == "../../.zshrc" {
			ext = ""
		}
		if got := fileName(in, ext); got != want {
			t.Errorf("fileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLinks(t *testing.T) {
	id := strings.Repeat("ab", 16)
	got := linksIn("[a](https://a.example/x_(y)) ![pic](:/" + id + ") <img src=\":/" + id + "\"> see https://b.example/p. [x](javascript:alert(1)) [f](file:///etc/passwd)")
	want := []link{{text: "a", url: "https://a.example/x_(y"}, {text: "pic", id: id}, {url: "https://b.example/p"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	in := "[n](:/" + id + ")\n```\n[n](:/" + id + ")\n```"
	if out := tidyLinks(in); out != "*→ n*\n```\n[n](:/"+id+")\n```" {
		t.Errorf("tidyLinks: %q", out)
	}
	if got := htmlText("<style>x{}</style><h1>Hi</h1><p>one <b>two</b> three</p><ul><li>a<li>b</ul>"); got != "Hi\n\none two three\n\n• a\n• b" {
		t.Errorf("htmlText: %q", got)
	}
}

func TestAttachmentIsDownloadedOnce(t *testing.T) {
	m := sampleModel(t)
	calls := 0
	m.opts.Download = func(_ context.Context, id string, w io.Writer) error {
		if calls++; calls == 1 {
			_, _ = io.WriteString(w, "half")
			return errors.New("connection lost")
		}
		_, err := io.WriteString(w, "whole")
		return err
	}
	r := &joplin.Item{Type: joplin.TypeResource, Title: "log.txt", Props: []joplin.Prop{{Key: "id", Value: joplin.NewID()}, {Key: "file_extension", Value: "txt"}}}
	if _, err := m.fetchFile(r); err == nil {
		t.Fatal("no error")
	}
	for range 2 {
		p, err := m.fetchFile(r)
		must(t, err)
		if data, _ := os.ReadFile(p); string(data) != "whole" || filepath.Base(p) != "log.txt" {
			t.Errorf("%s has %q", p, data)
		}
	}
	if calls != 2 {
		t.Errorf("%d downloads", calls)
	}
}

func TestLineBreaksAreKept(t *testing.T) {
	n := joplin.NewNote("", "", "t", "first line\nsecond line\n\n- item\n  more of it\n- next\n\n> quote\n> goes on\n\nend", false)
	got := strings.Split(ansi.Strip(strings.Join(renderBody(n, 60), "\n")), "\n")
	for i := range got {
		got[i] = strings.TrimSpace(got[i])
	}
	want := []string{"first line", "second line", "", "• item", "more of it", "• next", "", "▎ quote", "▎ goes on", "", "end"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}
