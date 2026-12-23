// Package ui implements the Bubble Tea terminal interface.
package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
	"github.com/sagarthakore/noteapp/internal/syncer"
)

const (
	fastTick = 100 * time.Millisecond // while something is animated
	slowTick = time.Second
	// syncDelay groups edits made in quick succession into one sync.
	syncDelay = 1500 * time.Millisecond
	// Routine syncs are only shown when they take longer than this, so the
	// status doesn't flicker every minute.
	quietSync = 600 * time.Millisecond
)

// pane is one of the three columns: what to list, the list, and the note.
type paneID int

const (
	paneSide paneID = iota
	paneList
	paneNote
)

type sortOrder int

const (
	sortUpdated sortOrder = iota
	sortTitle
	sortCreated
	numSorts
)

var sortNames = [numSorts]string{"last edited", "title", "created"}

// Options connects the UI to the rest of the app.
type Options struct {
	Store *store.Store
	// Sync exchanges changes with the server.
	Sync func(context.Context, syncer.Progress) (syncer.Result, error)
	// Download fetches an attachment.
	Download func(ctx context.Context, id string, w io.Writer) error
	// Label is shown in the header, e.g. "alice @ notes.example.com".
	Label string
	// Editor is the command that edits a file.
	Editor []string
	// BuiltinEditor edits notes in the app itself instead.
	BuiltinEditor bool
	// SaveBuiltinEditor remembers BuiltinEditor for the next start.
	SaveBuiltinEditor func(bool) error
	// DraftDir holds notes while they are open in the editor, FilesDir
	// opened attachments.
	DraftDir, FilesDir string
	Interval           time.Duration
	OpaqueBackground   bool
	// Notice is flashed once at startup.
	Notice string
}

// Model is the root Bubble Tea model.
type Model struct {
	opts   Options
	ctx    context.Context
	cancel context.CancelFunc

	width, height int

	version uint64 // store version the lists show
	sort    sortOrder
	focus   paneID
	beside  bool // keep the lists next to an open note

	side   list
	folded map[string]bool   // notebooks folded in the sidebar
	notes  list              // what the sidebar's selection, or the search, contains
	source string            // key of what notes shows
	last   map[string]string // note last selected in each source

	search    textinput.Model
	searching bool // the note list shows search results
	typing    bool // the search box has the keyboard
	showHelp  bool
	dialog    *dialog

	ed     *editor // the built-in editor, while it is open
	edFrom paneID  // where to go back to
	// hold keeps showing screen, the last one drawn, while a paste comes in.
	hold   bool
	screen string

	// Rendered note, cached by what it depends on.
	noteKey   string
	noteID    string
	noteLines []string
	noteTop   int

	syncing   bool
	syncAgain bool
	syncLoud  bool // asked for with s
	syncStart time.Time
	nextSync  time.Time
	syncErr   error
	progress  *progress

	flash      string
	flashIsErr bool
	flashUntil time.Time

	frame int
}

// progress is written by the sync goroutine and read by the view.
type progress struct{ done, total atomic.Int64 }

// New builds the root model.
func New(opts Options) *Model {
	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = `words, "a phrase", -not, tag:, notebook:`
	ti.CharLimit = 200
	styleInput(&ti)

	ctx, cancel := context.WithCancel(context.Background())
	m := &Model{
		opts: opts, ctx: ctx, cancel: cancel, search: ti, progress: &progress{}, focus: paneList,
		folded: map[string]bool{}, last: map[string]string{},
	}
	if m.opts.Interval <= 0 {
		m.opts.Interval = time.Minute
	}
	m.refresh()
	return m
}

func styleInput(ti *textinput.Model) {
	ti.PromptStyle = fg(cPeach).Bold(true)
	ti.TextStyle = sText
	ti.PlaceholderStyle = sFaint
	ti.Cursor.Style = fg(cRosewater)
}

type (
	// tickMsg and syncDoneMsg say who they are for: after switching to
	// another account, those of the last one still come in.
	tickMsg     struct{ m *Model }
	syncDoneMsg struct {
		run *progress
		res syncer.Result
		err error
	}
	flashMsg struct {
		text string
		err  error
	}
)

func (m *Model) tick() tea.Cmd {
	d := slowTick
	if m.syncing || m.flash != "" {
		d = fastTick
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return tickMsg{m} })
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	if m.opts.Notice != "" {
		m.flashError(errors.New(m.opts.Notice))
	}
	return tea.Batch(m.startSync(), m.tick())
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	m.refresh()
	return m, cmd
}

func (m *Model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return nil
	case tickMsg:
		if msg.m != m {
			return nil
		}
		return tea.Batch(m.onTick(), m.tick())
	case syncDoneMsg:
		return m.onSyncDone(msg)
	case redrawMsg:
		m.hold = false
		return nil
	case pasteDoneMsg:
		return m.onPasteDone()
	case editorDoneMsg:
		return m.onEditorDone(msg)
	case flashMsg:
		if msg.err != nil {
			m.flashError(msg.err)
		} else {
			m.flashInfo(msg.text)
		}
		return nil
	case tea.MouseMsg:
		if m.ed != nil {
			if m.dialog == nil {
				m.onEditorMouse(msg)
			}
			return nil
		}
		if msg.Action == tea.MouseActionPress && m.dialog == nil && !m.showHelp {
			m.onMouse(msg)
		}
		return nil
	case tea.KeyMsg:
		return m.onKey(msg)
	}
	// Cursor blinking and pastes.
	var cmd tea.Cmd
	switch {
	case m.dialog != nil:
		m.dialog.input, cmd = m.dialog.input.Update(msg)
	case m.typing:
		m.search, cmd = m.search.Update(msg)
	}
	return cmd
}

func (m *Model) onTick() tea.Cmd {
	m.frame++
	m.keepDraft()
	now := time.Now()
	if m.flash != "" && now.After(m.flashUntil) {
		m.flash = ""
	}
	if !m.syncing && !now.Before(m.nextSync) {
		return m.startSync()
	}
	return nil
}

// --- syncing ---

func (m *Model) startSync() tea.Cmd {
	if m.opts.Sync == nil {
		return nil
	}
	if m.syncing {
		m.syncAgain = true
		return nil
	}
	m.syncing, m.syncAgain, m.syncStart = true, false, time.Now()
	p := &progress{}
	m.progress = p
	return func() tea.Msg {
		res, err := m.opts.Sync(m.ctx, func(done, total int) {
			p.done.Store(int64(done))
			p.total.Store(int64(total))
		})
		return syncDoneMsg{p, res, err}
	}
}

// changed schedules an upload shortly after an edit.
func (m *Model) changed() {
	if m.syncing {
		m.syncAgain = true
	}
	m.nextSync = time.Now().Add(syncDelay)
}

func (m *Model) onSyncDone(msg syncDoneMsg) tea.Cmd {
	if msg.run != m.progress {
		return nil
	}
	loud := m.syncLoud
	m.syncing, m.syncLoud = false, false
	m.nextSync = time.Now().Add(m.opts.Interval)
	first := m.syncErr == nil
	m.syncErr = msg.err
	if msg.err != nil {
		if first || loud {
			err := fmt.Errorf("sync: %w", msg.err)
			if joplin.Diagnose(msg.err) == joplin.ProblemLogin || errors.Is(msg.err, ErrPasswordNeeded) {
				err = fmt.Errorf("%w. Press A to log in again", err)
			}
			m.flashError(err)
		}
		return nil
	}
	switch {
	case msg.res.Conflicts > 0:
		m.flashError(fmt.Errorf("%s: changed here and elsewhere. Your version is under Conflicts",
			plural(msg.res.Conflicts, "conflict", "conflicts")))
	case len(msg.res.Skipped) > 0 && (loud || first):
		m.flashError(fmt.Errorf("%s couldn't be synced: %w", plural(len(msg.res.Skipped), "item", "items"), msg.res.Skipped[0]))
	case loud:
		m.flashInfo(fmt.Sprintf("synced: %d down, %d up", msg.res.Downloaded, msg.res.Uploaded))
	}
	if m.syncAgain {
		m.nextSync = time.Now().Add(syncDelay)
	}
	return nil
}

// syncVisible reports whether to show that a sync is running.
func (m *Model) syncVisible() bool {
	return m.syncing && (m.syncLoud || time.Since(m.syncStart) > quietSync)
}

// Close stops background work.
func (m *Model) Close() {
	m.keepDraft()
	m.cancel()
}

// --- what is listed ---

// refresh updates the lists after the store changed.
func (m *Model) refresh() {
	if v := m.opts.Store.Version(); v != m.version {
		m.version = v
		m.fillSide()
		m.fillNotes()
	}
}

func (m *Model) fillSide() {
	st := m.opts.Store
	all := st.Notes()
	open := 0
	for _, n := range all {
		if n.IsTodo() && !n.Done() {
			open++
		}
	}
	count := func(n int) string {
		if n == 0 {
			return ""
		}
		return commas(n)
	}
	items := []item{
		{kind: kindAll, title: "All notes", right: count(len(all))},
		{kind: kindTodos, title: "To-dos", right: count(open)},
	}

	items = append(items, headerItem("Notebooks", cBlue))
	tree := st.Tree("")
	hideBelow := -1 // depth of the folded notebook being skipped
	for i, f := range tree {
		if hideBelow >= 0 && f.Depth > hideBelow {
			continue
		}
		hideBelow = -1
		it := m.folderItem(f)
		it.parent = i+1 < len(tree) && tree[i+1].Depth > f.Depth
		if it.folded = it.parent && m.folded[it.id]; it.folded {
			hideBelow = f.Depth
		}
		items = append(items, it)
	}
	if tags := st.Tags(); len(tags) > 0 {
		items = append(items, headerItem("Tags", cTeal))
		for _, t := range tags {
			items = append(items, item{kind: kindTag, id: t.ID(), title: titleOf(t.Item), right: commas(t.Notes)})
		}
	}
	items = append(items, headerItem("Other", cOverlay1))
	if n := len(st.Conflicts()); n > 0 {
		items = append(items, item{kind: kindConflicts, title: "Conflicts", right: commas(n)})
	}
	items = append(items, item{kind: kindTrash, title: "Trash", right: count(len(st.Trashed()))})
	m.side.setItems(items)
}

// place is the sidebar entry whose notes are listed.
func (m *Model) place() item {
	if sel := m.side.selected(); sel != nil {
		return *sel
	}
	return item{kind: kindAll, title: "All notes"}
}

// fillNotes lists the notes of the sidebar's selection, or the search
// results.
func (m *Model) fillNotes() {
	st, at := m.opts.Store, m.place()
	source := at.key()
	if m.searching {
		source = "search " + m.search.Value()
	}
	if source != m.source {
		if sel := m.notes.selected(); sel != nil {
			m.last[m.source] = sel.key()
		}
		m.notes = list{}
	}

	var items []item
	add := func(notes []*joplin.Item, showWhere bool) {
		for _, n := range notes {
			items = append(items, m.noteCard(n, showWhere))
		}
	}
	switch {
	case m.searching:
		add(st.Search(m.search.Value()), true) // best matches first, whatever the order
	case at.kind == kindAll:
		add(m.sorted(st.Notes()), true)
	case at.kind == kindTodos:
		var open, done []*joplin.Item
		for _, n := range st.Notes() {
			switch {
			case !n.IsTodo():
			case n.Done():
				done = append(done, n)
			default:
				open = append(open, n)
			}
		}
		if len(open) > 0 {
			items = append(items, headerItem("Open", cPeach))
			add(m.sorted(open), true)
		}
		if len(done) > 0 {
			items = append(items, headerItem("Done", cGreen))
			add(m.sorted(done), true)
		}
	case at.kind == kindFolder:
		add(m.sorted(st.NotesIn(at.id)), false)
	case at.kind == kindTag:
		add(m.sorted(st.NotesTagged(at.id)), true)
	case at.kind == kindConflicts:
		add(m.sorted(st.Conflicts()), true)
	case at.kind == kindTrash:
		add(st.Trashed(), true)
	}
	m.notes.setItems(items)
	if source != m.source {
		m.source = source
		if key := m.last[source]; key != "" {
			m.notes.selectKey(key)
		}
	}
}

// current returns the selected note, or nil.
func (m *Model) current() *joplin.Item {
	sel := m.notes.selected()
	if sel == nil || sel.kind != kindNote {
		return nil
	}
	return m.opts.Store.Item(sel.id)
}

// currentFolder is the notebook new notes go into: the one selected in the
// sidebar, or else the one the selected note is in.
func (m *Model) currentFolder() string {
	if at := m.place(); at.kind == kindFolder && !m.searching {
		return at.id
	}
	if n := m.current(); n != nil {
		if f := m.opts.Store.Item(n.ParentID()); f != nil && !f.Deleted() {
			return f.ID()
		}
	}
	if tree := m.opts.Store.Tree(""); len(tree) > 0 {
		return tree[0].ID()
	}
	return ""
}

// goTo selects a sidebar entry, unfolding the notebooks around it.
func (m *Model) goTo(kind itemKind, id string) bool {
	if kind == kindFolder {
		f := m.opts.Store.Item(id)
		for n := 0; f != nil && n < 100; n++ {
			f = m.opts.Store.Item(f.ParentID())
			if f != nil {
				delete(m.folded, f.ID())
			}
		}
	}
	m.stopSearch()
	m.fillSide()
	ok := m.side.selectKey(item{kind: kind, id: id}.key())
	m.fillNotes()
	return ok
}

// show selects a note: in the current list if it is there, and in its
// notebook otherwise.
func (m *Model) show(id string) bool {
	key := item{kind: kindNote, id: id}.key()
	m.refresh()
	if m.notes.selectKey(key) {
		return true
	}
	n := m.opts.Store.Item(id)
	switch {
	case n == nil || n.Type != joplin.TypeNote:
		return false
	case n.Deleted():
		m.goTo(kindTrash, "")
	case n.IsConflict():
		m.goTo(kindConflicts, "")
	default:
		if !m.goTo(kindFolder, n.ParentID()) {
			m.goTo(kindAll, "")
		}
	}
	return m.notes.selectKey(key)
}

func (m *Model) stopSearch() {
	m.searching, m.typing = false, false
	m.search.Blur()
	m.search.SetValue("")
}

// --- flash messages ---

func (m *Model) flashInfo(s string) {
	m.flash, m.flashIsErr = cleanLine(s), false
	m.flashUntil = time.Now().Add(4 * time.Second)
}

func (m *Model) flashError(err error) {
	m.flash, m.flashIsErr = cleanLine(err.Error()), true
	m.flashUntil = time.Now().Add(8 * time.Second)
}

// report flashes err, or info when there is none.
func (m *Model) report(err error, info string) {
	if err != nil {
		m.flashError(err)
		return
	}
	m.changed()
	if info = strings.TrimSpace(info); info != "" {
		m.flashInfo(info)
	}
}
