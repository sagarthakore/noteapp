package syncer

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
)

// device is one computer syncing with the account.
type device struct {
	*store.Store
	t    *testing.T
	sync *Syncer
}

func (a *account) device() *device {
	a.t.Helper()
	st, err := store.Open(filepath.Join(a.t.TempDir(), "notes.db"))
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(func() { st.Close() })
	d := &device{st, a.t, New(a.client(), st)}
	d.Sync()
	return d
}

func (d *device) Sync() Result {
	d.t.Helper()
	res, err := d.sync.Sync(context.Background(), nil)
	if err != nil {
		d.t.Fatal("sync:", err)
	}
	if len(res.Skipped) > 0 {
		d.t.Fatal("skipped:", res.Skipped)
	}
	return res
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// note creates a notebook with one note on d and syncs it.
func (d *device) note(title, body string) (folder, note *joplin.Item) {
	d.t.Helper()
	folder, err := d.CreateFolder("", "Notebook")
	ok(d.t, err)
	note, err = d.CreateNote(folder.ID(), title, body, true)
	ok(d.t, err)
	d.Sync()
	return folder, note
}

func (d *device) body(id, body string) {
	d.t.Helper()
	conflict, err := d.SaveBody(d.Item(id), body)
	ok(d.t, err)
	if conflict {
		d.t.Fatal("unexpected conflict")
	}
}

func TestEditsReachOtherDevice(t *testing.T) {
	acc := newAccount(t)
	a, b := acc.device(), acc.device()
	folder, note := a.note("First", "hello\n\nid: not a property\n")
	b.Sync()
	got := b.Item(note.ID())
	if got == nil || got.Title != "First" || got.Body != note.Body || b.Pending() != 0 || a.Pending() != 0 {
		t.Fatalf("b has %+v", got)
	}

	b.body(note.ID(), "changed")
	ok(t, b.SetTitle(note.ID(), "Renamed"))
	ok(t, b.ToggleDone(note.ID()))
	ok(t, b.SetTags(note.ID(), []string{"Home", "work"}))
	b.Sync()
	a.Sync()
	got = a.Item(note.ID())
	if got.Title != "Renamed" || got.Body != "changed" || !got.Done() {
		t.Errorf("a has %+v", got)
	}
	if tags := a.TagsOf(note.ID()); !reflect.DeepEqual(tags, []string{"Home", "work"}) {
		t.Errorf("tags on a: %v", tags)
	}

	ok(t, a.SetTags(note.ID(), []string{"home"}))
	a.Sync()
	b.Sync()
	if tags := b.TagsOf(note.ID()); !reflect.DeepEqual(tags, []string{"Home"}) {
		t.Errorf("tags on b: %v", tags)
	}

	ok(t, a.Trash(folder.ID()))
	a.Sync()
	b.Sync()
	if n := len(b.Notes()); n != 0 || len(b.Trashed()) != 1 {
		t.Errorf("after trashing: %d notes, trash %v", n, b.Trashed())
	}
	ok(t, b.Restore(folder.ID(), ""))
	b.Sync()
	a.Sync()
	if n := a.NotesIn(folder.ID()); len(n) != 1 || len(a.Trashed()) != 0 {
		t.Errorf("after restoring: %v", n)
	}
	if r := a.Sync(); r.Downloaded+r.Uploaded != 0 {
		t.Errorf("nothing changed, but the sync did %+v", r)
	}
}

func TestUnknownPropertiesSurvive(t *testing.T) {
	acc := newAccount(t)
	a := acc.device()
	_, note := a.note("N", "text")
	n := note.Clone()
	n.Set("user_data", "{\"plugin\":\"a\nb \\n c\"}")
	n.Set("source_url", "https://example.com/a:b")
	n.Touch(true)
	acc.put(note.ID()+".md", n.Serialize())
	a.Sync()
	a.body(note.ID(), "edited")
	a.Sync()
	got := acc.items()[note.ID()]
	if got.Body != "edited" || got.Get("user_data") != n.Get("user_data") || got.Get("source_url") != n.Get("source_url") ||
		got.Get("created_time") != note.Get("created_time") {
		t.Errorf("server has %+v", got)
	}
}

func TestConflictKeepsBothVersions(t *testing.T) {
	acc := newAccount(t)
	a, b := acc.device(), acc.device()
	_, note := a.note("N", "original")
	b.Sync()
	a.body(note.ID(), "from a")
	b.body(note.ID(), "from b")
	a.Sync()
	if r := b.Sync(); r.Conflicts != 1 {
		t.Errorf("conflicts = %d", r.Conflicts)
	}
	a.Sync()
	for name, d := range map[string]*device{"a": a, "b": b} {
		if got := d.Item(note.ID()).Body; got != "from a" {
			t.Errorf("%s: original is %q", name, got)
		}
		c := d.Conflicts()
		if len(c) != 1 || c[0].Body != "from b" || c[0].Get("conflict_original_id") != note.ID() {
			t.Errorf("%s: conflicts are %+v", name, c)
		}
		if d.Pending() != 0 {
			t.Errorf("%s: %d changes still pending", name, d.Pending())
		}
	}
}

func TestIndependentEditsMerge(t *testing.T) {
	acc := newAccount(t)
	a, b := acc.device(), acc.device()
	_, note := a.note("N", "original")
	b.Sync()
	a.body(note.ID(), "from a")
	ok(t, b.ToggleDone(note.ID()))
	a.Sync()
	if r := b.Sync(); r.Conflicts != 0 {
		t.Errorf("conflicts = %d", r.Conflicts)
	}
	a.Sync()
	for name, d := range map[string]*device{"a": a, "b": b} {
		if got := d.Item(note.ID()); got.Body != "from a" || !got.Done() || len(d.Conflicts()) != 0 {
			t.Errorf("%s has %+v", name, got)
		}
	}
}

func TestDeleteFromTrash(t *testing.T) {
	acc := newAccount(t)
	a, b := acc.device(), acc.device()
	folder, note := a.note("N", "text")
	b.Sync()

	// Trashed and deleted before the server hears of either.
	ok(t, a.Trash(note.ID()))
	ok(t, a.Delete(note.ID()))
	a.Sync()
	b.Sync()
	if _, there := acc.items()[note.ID()]; there || b.Item(note.ID()) != nil || a.Pending() != 0 {
		t.Errorf("note still there: server %v, b %v, pending %d", there, b.Item(note.ID()), a.Pending())
	}

	_, err := a.CreateNote(folder.ID(), "Second", "", false)
	ok(t, err)
	ok(t, a.Trash(folder.ID()))
	a.Sync()
	b.Sync()
	ok(t, b.Delete(folder.ID()))
	b.Sync()
	a.Sync()
	if n := len(acc.items()); n != 0 || len(a.Trashed()) != 0 || len(a.Conflicts()) != 0 {
		t.Errorf("%d items on the server, trash on a: %v", n, a.Trashed())
	}
}

func TestDeletedHereButChangedElsewhere(t *testing.T) {
	acc := newAccount(t)
	a, b := acc.device(), acc.device()
	_, restored := a.note("Restored", "text")
	_, edited := a.note("Edited", "text")
	ok(t, a.Trash(restored.ID()))
	a.Sync()
	b.Sync()
	ok(t, b.Restore(restored.ID(), ""))
	b.body(edited.ID(), "precious edit")
	b.Sync()

	ok(t, a.Delete(restored.ID()))
	ok(t, a.Trash(edited.ID()))
	ok(t, a.Delete(edited.ID()))
	res, err := a.sync.Sync(context.Background(), nil)
	ok(t, err)
	if len(res.Skipped) != 2 || len(a.Notes()) != 2 || a.Item(edited.ID()).Body != "precious edit" || a.Pending() != 0 {
		t.Errorf("skipped %v, notes %v, pending %d", res.Skipped, a.Notes(), a.Pending())
	}
	if n := len(acc.items()); n != 4 {
		t.Errorf("%d items on the server", n)
	}
}

func TestDeletedDuringUpload(t *testing.T) {
	acc := newAccount(t)
	if acc.fake == nil {
		t.Skip("needs the fake server")
	}
	a := acc.device()
	_, note := a.note("N", "one")
	a.body(note.ID(), "two")
	acc.fake.onPut = func() {
		ok(t, a.Trash(note.ID()))
		ok(t, a.Delete(note.ID()))
	}
	a.Sync()
	a.Sync()
	if _, there := acc.items()[note.ID()]; there || a.Item(note.ID()) != nil || a.Pending() != 0 {
		t.Errorf("still there: server %v, pending %d", there, a.Pending())
	}
}

func TestDeleteRefused(t *testing.T) {
	acc := newAccount(t)
	if acc.fake == nil {
		t.Skip("needs the fake server")
	}
	a := acc.device()
	_, note := a.note("N", "text")
	ok(t, a.Trash(note.ID()))
	a.Sync()
	ok(t, a.Delete(note.ID()))
	acc.fake.noDelete = true
	res, err := a.sync.Sync(context.Background(), nil)
	ok(t, err)
	if len(res.Skipped) != 1 || len(a.Trashed()) != 1 || a.Pending() != 0 {
		t.Errorf("skipped %v, trash %v, pending %d", res.Skipped, a.Trashed(), a.Pending())
	}
}

func TestDeletedElsewhereWhileEdited(t *testing.T) {
	acc := newAccount(t)
	a := acc.device()
	_, note := a.note("N", "original")
	ok(t, acc.client().DeleteItem(context.Background(), note.ID()))
	a.body(note.ID(), "precious edit")
	a.Sync()
	c := a.Conflicts()
	if a.Item(note.ID()) != nil || len(c) != 1 || c[0].Body != "precious edit" {
		t.Errorf("note %+v, conflicts %+v", a.Item(note.ID()), c)
	}
}

func TestDeletedElsewhere(t *testing.T) {
	acc := newAccount(t)
	a := acc.device()
	_, note := a.note("N", "original")
	ok(t, acc.client().DeleteItem(context.Background(), note.ID()))
	a.Sync()
	if a.Item(note.ID()) != nil || len(a.Conflicts()) != 0 {
		t.Error("the deleted note is still there")
	}
}

func TestReadOnlyAccounts(t *testing.T) {
	for name, info := range map[string]string{
		"encryption":  `{"version":3,"e2ee":{"value":true},"appMinVersion":"3.7.0"}`,
		"new format":  `{"version":4,"e2ee":{"value":false},"appMinVersion":"3.7.0"}`,
		"new minimum": `{"version":3,"e2ee":{"value":false},"appMinVersion":"3.10.0"}`,
	} {
		t.Run(name, func(t *testing.T) {
			acc := newAccount(t)
			a := acc.device()
			_, note := a.note("N", "plain")
			a.body(note.ID(), "secret")
			acc.put("info.json", info)
			a.Sync()
			if _, err := a.CreateFolder("", "X"); err == nil {
				t.Error("creating a notebook was allowed")
			}
			if got := acc.items()[note.ID()].Body; got != "plain" {
				t.Errorf("uploaded %q to a read-only account", got)
			}
			if a.Pending() != 1 {
				t.Error("the edit made before was lost")
			}
		})
	}
}

func TestNothingWritableBeforeFirstSync(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "notes.db"))
	ok(t, err)
	defer st.Close()
	if _, err := st.CreateFolder("", "X"); err == nil {
		t.Error("creating a notebook was allowed")
	}
}

func TestSurvivesRestart(t *testing.T) {
	acc := newAccount(t)
	path := filepath.Join(t.TempDir(), "notes.db")
	st, err := store.Open(path)
	ok(t, err)
	d := &device{st, t, New(acc.client(), st)}
	d.Sync()
	_, note := d.note("N", "text")
	d.body(note.ID(), "offline edit")
	if _, err := store.Open(path); err != store.ErrInUse {
		t.Errorf("second open: %v", err)
	}
	st.Close()

	st, err = store.Open(path)
	ok(t, err)
	defer st.Close()
	if st.Pending() != 1 || st.Item(note.ID()).Body != "offline edit" {
		t.Fatalf("after reopening: %d pending, %+v", st.Pending(), st.Item(note.ID()))
	}
	d = &device{st, t, New(acc.client(), st)}
	if r := d.Sync(); r.Uploaded != 1 || r.Downloaded != 0 {
		t.Errorf("sync did %+v", r)
	}
	if got := acc.items()[note.ID()].Body; got != "offline edit" {
		t.Errorf("server has %q", got)
	}
}

// --- fake server only: things a real one can't be made to do on cue ---

func fakeAccount(t *testing.T) *account {
	t.Helper()
	if os.Getenv("NOTEAPP_TEST_SERVER") != "" {
		t.Skip("needs the fake server")
	}
	return newAccount(t)
}

func TestEditDuringUpload(t *testing.T) {
	acc := fakeAccount(t)
	a := acc.device()
	_, note := a.note("N", "one")
	a.body(note.ID(), "two")
	acc.fake.onPut = func() { a.body(note.ID(), "three") }
	a.Sync()
	if a.Pending() != 1 || a.Item(note.ID()).Body != "three" {
		t.Fatalf("%d pending, body %q", a.Pending(), a.Item(note.ID()).Body)
	}
	a.Sync()
	if got := acc.items()[note.ID()].Body; got != "three" || len(a.Conflicts()) != 0 {
		t.Errorf("server has %q, conflicts %v", got, a.Conflicts())
	}
}

func TestSessionExpires(t *testing.T) {
	acc := fakeAccount(t)
	a := acc.device()
	acc.fake.expired = true
	a.note("N", "text")
	if a.Pending() != 0 {
		t.Error("not uploaded")
	}
}

func TestLostCursorResyncs(t *testing.T) {
	acc := fakeAccount(t)
	a, b := acc.device(), acc.device()
	_, note := a.note("Goes", "x")
	_, kept := a.note("Stays", "x")
	b.Sync()
	b.body(kept.ID(), "pending edit")
	// Deleted without a trace in the change list.
	acc.fake.mu.Lock()
	delete(acc.fake.files, note.ID()+".md")
	acc.fake.noCursor = true
	acc.fake.mu.Unlock()
	b.Sync()
	if b.Item(note.ID()) != nil {
		t.Error("deleted note is still there")
	}
	if got := acc.items()[kept.ID()]; got == nil || got.Body != "pending edit" {
		t.Errorf("server has %+v", got)
	}
}

func TestEmptiedServerKeepsLocalNotes(t *testing.T) {
	acc := fakeAccount(t)
	a := acc.device()
	_, note := a.note("N", "x")
	acc.fake.mu.Lock()
	acc.fake.files = map[string]string{"info.json": testInfo}
	acc.fake.changes, acc.fake.noCursor = nil, true
	acc.fake.mu.Unlock()
	if _, err := a.sync.Sync(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no notes at all") {
		t.Errorf("err = %v", err)
	}
	if a.Item(note.ID()) == nil {
		t.Error("local note was deleted")
	}
}

func TestMalformedItemIsSkipped(t *testing.T) {
	acc := fakeAccount(t)
	id := joplin.NewID()
	acc.fake.files[id+".md"] = "garbage"
	acc.fake.changes = append(acc.fake.changes, joplin.Change{Name: id + ".md", Type: 1, Updated: 1})
	a := acc.device0()
	res, err := a.sync.Sync(context.Background(), nil)
	ok(t, err)
	if len(res.Skipped) != 1 {
		t.Errorf("skipped %v", res.Skipped)
	}
	a.note("N", "still works")
}

// device0 is device without the first sync.
func (a *account) device0() *device {
	st, err := store.Open(filepath.Join(a.t.TempDir(), "notes.db"))
	ok(a.t, err)
	a.t.Cleanup(func() { st.Close() })
	return &device{st, a.t, New(a.client(), st)}
}
