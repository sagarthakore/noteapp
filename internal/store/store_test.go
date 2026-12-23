package store

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "notes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	must(t, s.SetReadOnly(""))
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func titles(items []*joplin.Item) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.Title)
	}
	return out
}

func TestParseQuery(t *testing.T) {
	got := parseQuery(`Foo "two words" -bar tag:home -tag:"at work" http://x type:todo`)
	want := []term{{"", "foo", false}, {"", "two words", false}, {"", "bar", true}, {"tag", "home", false},
		{"tag", "at work", true}, {"", "http://x", false}, {"type", "todo", false}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

func TestSearchTreeAndTrash(t *testing.T) {
	s := open(t)
	home, err := s.CreateFolder("", "Home")
	must(t, err)
	sub, err := s.CreateFolder(home.ID(), "Garden")
	must(t, err)
	_, err = s.CreateNote(home.ID(), "Paint", "the garden fence", false)
	must(t, err)
	roses, err := s.CreateNote(sub.ID(), "Garden roses", "prune", true)
	must(t, err)
	must(t, s.SetTags(roses.ID(), []string{"Plants", "plants", " "}))

	for q, want := range map[string][]string{
		"garden": {"Garden roses", "Paint"}, "garden -fence": {"Garden roses"}, "tag:pla": {"Garden roses"},
		"notebook:home": {"Paint"}, "type:todo": {"Garden roses"}, `"garden fence"`: {"Paint"}, "nothing": {}, " ": {},
	} {
		if got := titles(s.Search(q)); !reflect.DeepEqual(got, want) {
			t.Errorf("search %q = %v, want %v", q, got, want)
		}
	}
	tree := s.Tree("")
	if len(tree) != 2 || tree[1].Title != "Garden" || tree[1].Depth != 1 || tree[1].Notes != 1 {
		t.Errorf("tree %+v", tree)
	}
	if p := s.Path(sub.ID()); !reflect.DeepEqual(p, []string{"Home", "Garden"}) {
		t.Errorf("path %v", p)
	}
	if tags := s.Tags(); len(tags) != 1 || tags[0].Notes != 1 {
		t.Errorf("tags %+v", tags)
	}

	must(t, s.Trash(home.ID()))
	if len(s.Notes()) != 0 || len(s.Tree("")) != 0 || !reflect.DeepEqual(titles(s.Trashed()), []string{"Home"}) {
		t.Errorf("after trashing: %v %v", s.Notes(), titles(s.Trashed()))
	}
	must(t, s.Restore(home.ID(), ""))
	if len(s.Notes()) != 2 || len(s.Tree("")) != 2 || len(s.Trashed()) != 0 {
		t.Error("not everything was restored")
	}
}

func TestDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.db")
	s, err := Open(path)
	must(t, err)
	must(t, s.SetReadOnly(""))
	home, err := s.CreateFolder("", "Home")
	must(t, err)
	sub, err := s.CreateFolder(home.ID(), "Garden")
	must(t, err)
	_, err = s.CreateNote(sub.ID(), "Roses", "", false)
	must(t, err)
	paint, err := s.CreateNote(home.ID(), "Paint", "", false)
	must(t, err)
	if s.Delete(paint.ID()) == nil || s.Item(paint.ID()) == nil {
		t.Error("deleted a note that isn't in the trash")
	}

	// A deleted note must not come back with its notebook.
	must(t, s.Trash(paint.ID()))
	must(t, s.Delete(paint.ID()))
	must(t, s.Trash(home.ID()))
	must(t, s.Restore(home.ID(), ""))
	if got := titles(s.Notes()); !reflect.DeepEqual(got, []string{"Roses"}) {
		t.Errorf("after restoring: %v", got)
	}

	must(t, s.Trash(home.ID()))
	must(t, s.Delete(home.ID()))
	must(t, s.Close())
	s, err = Open(path)
	must(t, err)
	defer s.Close()
	if n := len(s.Trashed()) + len(s.Notes()) + len(s.Tree("")); n != 0 || s.Pending() != 4 {
		t.Errorf("%d items left, %d pending", n, s.Pending())
	}
}

func TestSaveBodyAfterChangeUnderneath(t *testing.T) {
	s := open(t)
	f, err := s.CreateFolder("", "F")
	must(t, err)
	n, err := s.CreateNote(f.ID(), "N", "one", false)
	must(t, err)
	opened := s.Item(n.ID())
	must(t, s.SetTitle(n.ID(), "Renamed"))
	conflict, err := s.SaveBody(opened, "two")
	must(t, err)
	if got := s.Item(n.ID()); conflict || got.Title != "Renamed" || got.Body != "two" {
		t.Errorf("conflict=%v %+v", conflict, got)
	}
	conflict, err = s.SaveBody(opened, "three")
	must(t, err)
	if c := s.Conflicts(); !conflict || len(c) != 1 || c[0].Body != "three" || s.Item(n.ID()).Body != "two" {
		t.Errorf("conflict=%v copies=%v", conflict, c)
	}
}

func TestLockedAndLooping(t *testing.T) {
	s := open(t)
	f, err := s.CreateFolder("", "F")
	must(t, err)
	n := joplin.NewNote(f.ID(), "", "Locked", "cipher", false)
	n.Set("is_locked", "1")
	a, b := joplin.NewFolder("", "", "A"), joplin.NewFolder("", "", "B")
	a.Set("parent_id", b.ID())
	b.Set("parent_id", a.ID())
	must(t, s.Apply([]Fetched{{n.ID(), n, 1}, {a.ID(), a, 1}, {b.ID(), b, 1}}, "c"))
	if err := s.SetTitle(n.ID(), "x"); err == nil {
		t.Error("a locked note could be edited")
	}
	if tree := s.Tree(""); len(tree) != 3 {
		t.Errorf("tree %+v", tree)
	}
	s.Path(a.ID()) // must end
}
