package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
	"github.com/sagarthakore/noteapp/internal/syncer"
)

// desk is a set of notes and the syncs the commands asked for.
type desk struct {
	t       *testing.T
	st      *store.Store
	live    bool
	syncs   int
	syncErr error
}

func newDesk(t *testing.T) *desk {
	st, err := store.Open(filepath.Join(t.TempDir(), "notes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	d := &desk{t: t, st: st}
	d.must(st.SetReadOnly(""))
	d.must(st.Finished())
	for _, path := range [][]string{{"Home"}, {"Work"}, {"Work", "Ideas"}, {"Home", "Ideas"}} {
		parent := ""
		if len(path) > 1 {
			for _, f := range st.Tree("") {
				if f.Title == path[0] {
					parent = f.ID()
				}
			}
		}
		_, err := st.CreateFolder(parent, path[len(path)-1])
		d.must(err)
	}
	return d
}

func (d *desk) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

func (d *desk) backend() Backend {
	return Backend{Store: d.st, Live: d.live, Sync: func(context.Context, syncer.Progress) (syncer.Result, error) {
		d.syncs++
		return syncer.Result{}, d.syncErr
	}}
}

// run carries out a command the way main does.
func (d *desk) run(stdin string, args ...string) Response {
	d.t.Helper()
	req, help, err := Prepare(args, strings.NewReader(stdin))
	if err != nil {
		return Response{Err: err.Error()}
	}
	if help != "" {
		return Response{Out: help}
	}
	return Run(context.Background(), d.backend(), req)
}

func (d *desk) ok(stdin string, args ...string) string {
	d.t.Helper()
	r := d.run(stdin, args...)
	if r.Err != "" || len(r.Warnings) > 0 {
		d.t.Fatalf("%q: %s %q", args, r.Err, r.Warnings)
	}
	return r.Out
}

func (d *desk) fails(want string, args ...string) {
	d.t.Helper()
	before := d.st.Version()
	if r := d.run("", args...); !strings.Contains(r.Err, want) || r.Err == "" {
		d.t.Errorf("%q: got error %q, want %q", args, r.Err, want)
	}
	if d.st.Version() != before {
		d.t.Errorf("%q failed but changed something", args)
	}
}

func (d *desk) read(ref string) (i noteInfo) {
	d.t.Helper()
	d.must(json.Unmarshal([]byte(d.ok("", "read", ref, "-json")), &i))
	return i
}

func TestCreateFindAndRead(t *testing.T) {
	d := newDesk(t)
	d.ok("# Router\r\n\n<b> & \"quotes\"\n", "create", "-title", "Router", "-notebook", "home", "-tag", "Net", "-tag", "#gear", "-body", "-")
	if d.syncs != 1 {
		t.Errorf("%d syncs after a change", d.syncs)
	}
	n := d.read("router")
	if n.Title != "Router" || n.Notebook != "Home" || strings.Join(n.Tags, ",") != "gear,Net" || *n.Body != "# Router\n\n<b> & \"quotes\"" {
		t.Errorf("got %+v, body %q", n, *n.Body)
	}
	if d.syncs != 1 {
		t.Error("reading synced although the notes are fresh")
	}
	text := d.ok("", "read", ":/"+strings.ToUpper(n.ID))
	if !strings.Contains(text, "version: "+n.Version+"\n\n# Router\n") {
		t.Errorf("read printed %q", text)
	}

	d.ok("", "create", "-notebook", "Work/Ideas", "-title", "Buy a boat", "-todo")
	for query, want := range map[string]string{"": "Buy a boat,Router", "tag:net": "Router", "type:todo": "Buy a boat", "nothing": ""} {
		var got struct {
			Total int
			Notes []noteInfo
		}
		d.must(json.Unmarshal([]byte(d.ok("", "search", "-json", query)), &got))
		var titles []string
		for _, n := range got.Notes {
			titles = append(titles, n.Title)
		}
		if query == "" && len(titles) == 2 && titles[0] == "Router" {
			titles[0], titles[1] = titles[1], titles[0] // made in the same millisecond
		}
		if strings.Join(titles, ",") != want || got.Total != len(titles) || got.Notes == nil {
			t.Errorf("search %q: %v of %d", query, titles, got.Total)
		}
	}
	if out := d.ok("", "search", "-limit", "1"); !strings.Contains(out, "(1 of 2 notes") {
		t.Errorf("limited: %q", out)
	}
	if out := d.ok("", "search", "--", "-tag:net"); !strings.Contains(out, "[ ] Buy a boat  in Work/Ideas") || strings.Contains(out, "Router") {
		t.Errorf("excluding: %q", out)
	}
	if out := d.ok("", "notebooks"); !strings.Contains(out, "Work/Ideas (1)") {
		t.Errorf("notebooks: %q", out)
	}
	if out := d.ok("", "tags"); out != "gear (1)\nNet (1)\n" {
		t.Errorf("tags: %q", out)
	}

	d.fails("2 notebooks are called", "create", "-title", "x", "-notebook", "Ideas")
	d.fails("no notebook", "create", "-title", "x", "-notebook", "Nope")
	d.fails("needs -title", "create", "-notebook", "Home")
	d.fails("no note called", "read", "Nope")
	d.fails("no note with the id", "read", joplin.NewID())
	d.fails("put quotes", "read", "Buy", "a", "boat")
	d.fails("no command", "raed", "Router")
	d.fails("not defined", "read", "-nope", "Router")

	d.ok("", "create", "-title", "ROUTER", "-notebook", "Work")
	d.fails(n.ID+"  in / Home", "read", "Router")
}

func TestEdit(t *testing.T) {
	d := newDesk(t)
	d.ok("", "create", "-title", "List", "-notebook", "Home", "-body", "one\ntwo\ntwo", "-tag", "a", "-tag", "b")
	first := d.read("List")
	body := func(want string) {
		t.Helper()
		if n := d.read(first.ID); *n.Body != want {
			t.Errorf("body %q, want %q", *n.Body, want)
		}
	}

	d.ok("", "edit", "List", "-replace", "one\ntwo", "-with", "1\n2")
	body("1\n2\ntwo")
	d.ok("- three\n", "edit", "-append", "-", "List")
	body("1\n2\ntwo\n- three")
	d.fails("isn't in the note", "edit", "List", "-replace", "ONE", "-with", "x")
	d.fails("2 times", "edit", "List", "-replace", "t", "-with", "x")
	d.fails("needs the -version", "edit", "List", "-body", "x")
	d.fails("changed since", "edit", "List", "-body", "x", "-version", first.Version)
	body("1\n2\ntwo\n- three")
	d.ok("", "edit", "List", "-body", "new", "-version", d.read("List").Version)
	body("new")
	d.ok("", "edit", "List", "-replace", "new", "-with", "")
	body("")

	d.ok("", "edit", "List", "-title", "Groceries", "-notebook", "Work", "-tag", "c", "-untag", "A", "-todo", "-done")
	n := d.read(first.ID)
	if n.Title != "Groceries" || n.Notebook != "Work" || strings.Join(n.Tags, ",") != "b,c" || !n.Todo || !n.Done {
		t.Errorf("got %+v", n)
	}
	d.ok("", "edit", "Groceries", "-done=false")
	if n := d.read(first.ID); !n.Todo || n.Done {
		t.Errorf("reopened: %+v", n)
	}
	d.ok("", "edit", "Groceries", "-todo=false")

	// Nothing is changed when part of an edit can't be done.
	d.fails("no notebook", "edit", "Groceries", "-append", "x", "-notebook", "Nope")
	d.fails("isn't a to-do", "edit", "Groceries", "-append", "x", "-done")
	d.fails("only one of", "edit", "Groceries", "-append", "x", "-body", "y", "-version", "z")
	d.fails("go together", "edit", "Groceries", "-replace", "x")
	d.fails("nothing to change", "edit", "Groceries", "-json")
	d.fails("-title is empty", "edit", "Groceries", "-title", " ")

	// Windows line ends survive, and don't get in the way.
	win, err := d.st.CreateNote(d.st.Tree("")[0].ID(), "Windows", "a\r\nb\r\nc", false)
	d.must(err)
	d.ok("", "edit", "Windows", "-replace", "a\nb", "-with", "x\ny")
	if got := d.st.Item(win.ID()).Body; got != "x\r\ny\r\nc" {
		t.Errorf("windows: %q", got)
	}

	d.must(d.st.SetReadOnly("because"))
	d.fails("read-only: because", "edit", "Groceries", "-append", "x")
	d.fails("read-only: because", "create", "-title", "x", "-notebook", "Home")
}

func TestHTMLNote(t *testing.T) {
	d := newDesk(t)
	n := joplin.NewNote(d.st.Tree("")[0].ID(), "", "Clipped", "<p>Hi</p>", false)
	d.ok("", "create", "-title", "Written", "-notebook", "Home")
	n.Set("markup_language", joplin.MarkupHTML)
	d.must(d.st.Apply([]store.Fetched{{ID: n.ID(), Item: n}}, "1"))
	if out := d.ok("", "read", "Clipped"); !strings.Contains(out, "\nformat: html\n") {
		t.Errorf("read printed %q", out)
	}
	if c, w := d.read("Clipped").Format, d.read("Written").Format; c != "html" || w != "markdown" {
		t.Errorf("formats %q and %q", c, w)
	}
	if out := d.ok("", "read", "Written"); strings.Contains(out, "format:") {
		t.Errorf("read printed %q", out)
	}
}

func TestTrashAndRestore(t *testing.T) {
	d := newDesk(t)
	d.ok("", "create", "-title", "Old", "-notebook", "Home")
	id := d.read("Old").ID
	d.ok("", "trash", "Old")
	d.fails("no note called", "read", "Old")
	d.fails("in the trash", "edit", id, "-append", "x")
	d.fails("already", "trash", id)
	if out := d.ok("", "search", "-trash"); !strings.Contains(out, id) {
		t.Errorf("trash: %q", out)
	}
	d.ok("", "restore", "Old")
	if n := d.read("Old"); n.Trashed || n.Notebook != "Home" {
		t.Errorf("restored: %+v", n)
	}
	d.fails("isn't in the trash", "restore", id)
}

func TestSyncing(t *testing.T) {
	d := newDesk(t)
	d.syncErr = errors.New("no route")
	r := d.run("", "create", "-title", "Offline", "-notebook", "Home")
	if r.Err != "" || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "not sent to the server yet: no route") {
		t.Errorf("offline: %+v", r)
	}
	d.ok("", "read", "Offline")

	// A copy that was never downloaded completely is no basis for anything,
	// except in the app, which is downloading it.
	st, err := store.Open(filepath.Join(t.TempDir(), "notes.db"))
	d.must(err)
	defer st.Close()
	d.st = st
	d.fails("downloading the notes: no route", "search")
	d.live = true
	if r := d.run("", "search"); r.Err != "" || len(r.Warnings) != 1 {
		t.Errorf("while downloading: %+v", r)
	}

	// A sync that is stuck doesn't hold up the command.
	b := d.backend()
	b.Sync = func(context.Context, syncer.Progress) (syncer.Result, error) { select {} }
	if _, err := b.sync(context.Background(), 10*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("stuck: %v", err)
	}
}

func TestEscapeSequences(t *testing.T) {
	d := newDesk(t)
	d.ok("", "create", "-title", "Bad \x1b]0;title\a", "-notebook", "Home", "-body", "\x1b[31mred\u009b2J")
	id := d.st.Notes()[0].ID()
	if out := d.ok("", "read", id) + d.ok("", "search"); strings.ContainsAny(out, "\x1b\a\u009b") {
		t.Errorf("printed %q", out)
	}
}

func TestHelp(t *testing.T) {
	d := newDesk(t)
	for _, c := range commands {
		if !strings.Contains(d.ok("", "help"), "  "+c.name) || !strings.Contains(d.ok("", "help", c.name), "-json") {
			t.Errorf("%s isn't explained", c.name)
		}
	}
	if d.ok("", "edit", "-h") != d.ok("", "help", "edit") {
		t.Error("edit -h differs from help edit")
	}
}

func TestSocket(t *testing.T) {
	// Not t.TempDir: socket paths have to be short.
	dir, err := os.MkdirTemp("", "na")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "app.sock")
	d := newDesk(t)
	d.live = true
	if _, err := Send(path, Request{}); !errors.Is(err, ErrNotRunning) || Running(path) {
		t.Errorf("nobody there: %v", err)
	}
	s, err := Serve(path, d.backend())
	d.must(err)
	if !Running(path) {
		t.Error("not running")
	}
	resp, err := Send(path, Request{Args: []string{"create", "-title", "Sent", "-notebook", "Home", "-body", "-"}, Stdin: "héllo"})
	if err != nil || resp.Err != "" || *d.read("Sent").Body != "héllo" {
		t.Errorf("got %+v, %v", resp, err)
	}
	s.Close()
	if Running(path) {
		t.Error("still running")
	}

	// What a crash leaves behind is replaced.
	d.must(os.WriteFile(path, nil, 0o600))
	s, err = Serve(path, d.backend())
	d.must(err)
	defer s.Close()
	if !Running(path) {
		t.Error("not running after a crash")
	}
}
