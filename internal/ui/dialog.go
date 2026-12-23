package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

// dialog is a card over the panes that asks for a line of text, a choice
// from a list, or a yes or no.
type dialog struct {
	title string
	hint  string

	input  textinput.Model
	accept func(string) tea.Cmd // text dialogs

	list list                // also below the input of a text dialog
	pick func(i int) tea.Cmd // list dialogs

	confirm func() tea.Cmd // yes/no dialogs
}

func (m *Model) prompt(title, hint, value string, accept func(string) tea.Cmd) tea.Cmd {
	ti := textinput.New()
	ti.Prompt = "› "
	ti.CharLimit = 500
	styleInput(&ti)
	ti.SetValue(value)
	ti.CursorEnd()
	m.dialog = &dialog{title: title, hint: hint, input: ti, accept: accept}
	return m.dialog.input.Focus()
}

func (m *Model) onDialogKey(msg tea.KeyMsg) tea.Cmd {
	d, key := m.dialog, msg.String()
	if key == "esc" {
		m.dialog = nil
		return nil
	}
	switch {
	case d.confirm != nil:
		switch key {
		case "y", "Y", "enter":
			m.dialog = nil
			return d.confirm()
		case "n", "N", "q":
			m.dialog = nil
		}
	case d.pick != nil:
		switch key {
		case "up", "k":
			d.list.move(-1)
		case "down", "j":
			d.list.move(1)
		case "pgup", "ctrl+u":
			d.list.move(-10)
		case "pgdown", "ctrl+d":
			d.list.move(10)
		case "home", "g":
			d.list.top()
		case "end", "G":
			d.list.bottom()
		case "q":
			m.dialog = nil
		case "enter":
			if d.list.selected() != nil {
				m.dialog = nil
				return d.pick(d.list.cursor)
			}
		}
	default:
		if key == "enter" {
			m.dialog = nil
			return d.accept(strings.TrimSpace(d.input.Value()))
		}
		if len(d.list.items) > 0 {
			switch key {
			case "tab", "shift+tab":
				step := 1
				if key == "shift+tab" {
					step = -1
				}
				n := len(d.list.items)
				d.list.cursor = (d.list.cursor + step + n) % n
				return nil
			case "up":
				d.list.move(-1)
				return nil
			case "down":
				d.list.move(1)
				return nil
			}
		}
		var cmd tea.Cmd
		d.input, cmd = d.input.Update(msg)
		return cmd
	}
	return nil
}

// --- creating and changing ---

func (m *Model) promptNewNote() tea.Cmd {
	st := m.opts.Store
	if r := st.State().ReadOnly; r != "" {
		m.flashError(errors.New("read-only: " + r))
		return nil
	}
	folder := m.currentFolder()
	if folder == "" {
		m.flashError(errNoFolder)
		return nil
	}
	todo := m.place().kind == kindTodos && !m.searching
	what := "New note"
	if todo {
		what = "New to-do"
	}
	tree := st.Tree("")
	hint := ""
	if len(tree) < 2 {
		hint = "in " + cleanLine(strings.Join(st.Path(folder), " › "))
	}
	var d *dialog
	cmd := m.prompt(what, hint, "", func(title string) tea.Cmd {
		if title == "" {
			return nil
		}
		if at := d.list.selected(); at != nil {
			folder = at.id
		}
		n, err := st.CreateNote(folder, title, "", todo)
		m.report(err, "created "+title)
		if err != nil {
			return nil
		}
		m.show(n.ID())
		if todo {
			return nil // most to-dos are just a title; e adds text
		}
		return m.edit(n)
	})
	d = m.dialog
	if len(tree) > 1 {
		for _, f := range tree {
			d.list.items = append(d.list.items, m.folderItem(f))
		}
		d.list.selectKey(item{kind: kindFolder, id: folder}.key())
	}
	return cmd
}

func (m *Model) promptNewFolder() tea.Cmd {
	st := m.opts.Store
	if r := st.State().ReadOnly; r != "" {
		m.flashError(errors.New("read-only: " + r))
		return nil
	}
	parent, hint := "", "at the top level"
	if at := m.place(); at.kind == kindFolder && m.focus == paneSide {
		parent = at.id
		hint = "inside " + at.title + ". For one at the top level, press N outside the sidebar."
	}
	return m.prompt("New notebook", hint, "", func(title string) tea.Cmd {
		if title == "" {
			return nil
		}
		f, err := st.CreateFolder(parent, title)
		m.report(err, "created notebook "+title)
		if err == nil {
			m.refresh()
			m.goTo(kindFolder, f.ID())
		}
		return nil
	})
}

func (m *Model) promptRename(it *joplin.Item) tea.Cmd {
	return m.prompt("Rename", "", cleanLine(it.Title), func(title string) tea.Cmd {
		if title != "" {
			m.report(m.opts.Store.SetTitle(it.ID(), title), "renamed to "+title)
		}
		return nil
	})
}

func (m *Model) promptTags(it *joplin.Item) tea.Cmd {
	tags := strings.Join(m.opts.Store.TagsOf(it.ID()), ", ")
	return m.prompt("Tags", "separated by commas", clean(tags), func(v string) tea.Cmd {
		m.report(m.opts.Store.SetTags(it.ID(), strings.Split(v, ",")), "tags updated")
		return nil
	})
}

func (m *Model) confirmTrash(f *joplin.Item) {
	m.dialog = &dialog{
		title: "Move notebook to trash?",
		hint:  cleanLine(f.Title) + " and everything in it. You can restore it from the trash.",
		confirm: func() tea.Cmd {
			m.report(m.opts.Store.Trash(f.ID()), "moved to trash: "+f.Title)
			return nil
		},
	}
}

// confirmDelete asks before deleting something in the trash for good.
func (m *Model) confirmDelete(it *joplin.Item) {
	title, what := "Delete note permanently?", cleanLine(it.Title)
	if it.Type == joplin.TypeFolder {
		title, what = "Delete notebook permanently?", what+" and everything in it"
	}
	hint := what + ". This can't be undone."
	if it.Get("share_id") != "" {
		hint += " It is shared, so others lose it too."
	}
	m.dialog = &dialog{
		title: title,
		hint:  hint,
		confirm: func() tea.Cmd {
			m.report(m.opts.Store.Delete(it.ID()), "deleted permanently: "+it.Title)
			m.setFocus(min(m.focus, paneList))
			return nil
		},
	}
}

func (m *Model) pickFolder(n *joplin.Item) {
	d := &dialog{title: "Move to", hint: cleanLine(n.Title)}
	for _, f := range m.opts.Store.Tree("") {
		d.list.items = append(d.list.items, m.folderItem(f))
	}
	d.list.selectKey(item{kind: kindFolder, id: n.ParentID()}.key())
	d.pick = func(i int) tea.Cmd {
		f := d.list.items[i]
		m.report(m.opts.Store.MoveNote(n.ID(), f.id), "moved to "+f.title)
		return nil
	}
	m.dialog = d
}

// --- links and attachments ---

func (m *Model) openLinks(n *joplin.Item) tea.Cmd {
	links := linksIn(n.Body)
	if len(links) == 0 {
		m.flashInfo("no links or attachments in this note")
		return nil
	}
	d := &dialog{title: "Links and attachments", hint: cleanLine(n.Title)}
	for _, l := range links {
		it := item{kind: kindLink, title: l.text, right: "web"}
		switch {
		case l.url != "" && l.text == "":
			it.title = l.url
		case l.url != "":
			it.title += "  " + l.url
		}
		if l.id != "" {
			target := m.opts.Store.Item(l.id)
			switch {
			case target == nil:
				it.right = "missing"
			case target.Type == joplin.TypeResource:
				it.title, it.right = cleanLine(target.Title), "file"
			default:
				it.title, it.right = cleanLine(target.Title), "note"
			}
		}
		d.list.items = append(d.list.items, it)
	}
	d.pick = func(i int) tea.Cmd { return m.follow(links[i]) }
	m.dialog = d
	return nil
}

func (m *Model) follow(l link) tea.Cmd {
	if l.url != "" {
		return func() tea.Msg { return flashMsg{"opened " + l.url, openExternal(l.url)} }
	}
	target := m.opts.Store.Item(l.id)
	if target == nil {
		m.flashError(errors.New("that note or attachment isn't here (deleted, or not synced yet)"))
		return nil
	}
	if target.Type != joplin.TypeResource {
		if m.show(l.id) {
			m.focus = paneNote
		}
		return nil
	}
	if target.Encrypted() || target.Get("encryption_blob_encrypted") == "1" {
		m.flashError(errors.New("this attachment is encrypted"))
		return nil
	}
	m.flashInfo("opening " + target.Title + "…")
	return func() tea.Msg {
		path, err := m.fetchFile(target)
		if err == nil {
			err = openExternal(path)
		}
		return flashMsg{"opened " + target.Title, err}
	}
}

// fetchFile downloads an attachment, or finds the copy downloaded before.
func (m *Model) fetchFile(r *joplin.Item) (string, error) {
	version := r.Get("blob_updated_time")
	if version == "" || version == "0" {
		version = fmt.Sprint(r.Updated())
	}
	dir := filepath.Join(m.opts.FilesDir, r.ID()+"-"+fileName(version, ""))
	path := filepath.Join(dir, fileName(r.Title, r.Get("file_extension")))
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	err = m.opts.Download(m.ctx, r.ID(), io.Writer(tmp))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return "", errors.New("download canceled")
		}
		return "", fmt.Errorf("downloading: %w", err)
	}
	return path, os.Rename(tmp.Name(), path)
}

// fileName turns a title into a safe file name with the given extension.
func fileName(title, ext string) string {
	safe := func(s string) string {
		return strings.Trim(strings.Map(func(r rune) rune {
			if strings.ContainsRune(`/\:*?"<>|`, r) {
				return '_'
			}
			return r
		}, cleanLine(s)), ". ")
	}
	name, ext := []rune(safe(title)), safe(ext)
	if len(name) > 60 {
		name = name[:60]
	}
	out := string(name)
	if out == "" {
		out = "attachment"
	}
	if ext != "" && !strings.EqualFold(filepath.Ext(out), "."+ext) {
		out += "." + ext
	}
	return out
}

// openExternal opens a file or web address in its default app.
var openExternal = func(target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("couldn't open it: %w", err)
	}
	return nil
}

// --- editor ---

type editorDoneMsg struct {
	opened *joplin.Item
	path   string
	err    error
}

// edit opens a note's text in the editor.
func (m *Model) edit(n *joplin.Item) tea.Cmd {
	if m.opts.BuiltinEditor {
		m.openEditor(n)
		return nil
	}
	if len(m.opts.Editor) == 0 {
		m.flashError(errors.New("no editor found; set `editor` in the config file"))
		return nil
	}
	if err := os.MkdirAll(m.opts.DraftDir, 0o700); err != nil {
		m.flashError(err)
		return nil
	}
	// CreateTemp makes the file readable by the user only.
	f, err := os.CreateTemp(m.opts.DraftDir, "*-"+fileName(n.Title, "md"))
	if err == nil {
		_, err = f.WriteString(n.Body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		m.flashError(err)
		return nil
	}
	args := append(append([]string(nil), m.opts.Editor[1:]...), f.Name())
	return tea.ExecProcess(exec.Command(m.opts.Editor[0], args...), func(err error) tea.Msg {
		return editorDoneMsg{opened: n, path: f.Name(), err: err}
	})
}

func (m *Model) onEditorDone(msg editorDoneMsg) tea.Cmd {
	data, err := os.ReadFile(msg.path)
	if err != nil {
		m.flashError(err)
		return nil
	}
	body := string(data)
	// Editors end files with a line break; that alone isn't an edit.
	if !strings.HasSuffix(msg.opened.Body, "\n") {
		body = strings.TrimSuffix(strings.TrimSuffix(body, "\n"), "\r")
	}
	if body == msg.opened.Body {
		os.Remove(msg.path)
		if msg.err != nil {
			m.flashError(fmt.Errorf("%s: %w", m.opts.Editor[0], msg.err))
		}
		return nil
	}
	if msg.err != nil { // e.g. :cq in vim, which means "don't use this"
		m.flashError(fmt.Errorf("not saved: %s reported an error (%w). Your text is in %s", m.opts.Editor[0], msg.err, msg.path))
		return nil
	}
	conflict, err := m.opts.Store.SaveBody(msg.opened, body)
	if err != nil {
		m.flashError(fmt.Errorf("not saved: %w. Your text is in %s", err, msg.path))
		return nil
	}
	os.Remove(msg.path)
	m.changed()
	if conflict {
		m.flashError(errors.New("the note changed while you were editing; your version is under Conflicts"))
	} else {
		m.flashInfo("saved " + msg.opened.Title)
	}
	return nil
}
