package store

import (
	"sort"
	"strings"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

// index groups items for the views. It is rebuilt after changes.
type index struct {
	folders  map[string][]*joplin.Item // parent id -> notebooks by title
	notes    map[string][]*joplin.Item // notebook id -> notes
	noteTags map[string][]*joplin.Item // note id -> tags by title
	tagged   map[string][]*joplin.Item // tag id -> notes
}

func byTitle(items []*joplin.Item) {
	sort.Slice(items, func(i, j int) bool {
		a, b := strings.ToLower(items[i].Title), strings.ToLower(items[j].Title)
		if a != b {
			return a < b
		}
		return items[i].ID() < items[j].ID()
	})
}

func byUpdated(items []*joplin.Item) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i].UserUpdated(), items[j].UserUpdated()
		if a != b {
			return a > b
		}
		return items[i].ID() < items[j].ID()
	})
}

func live(e *entry) bool { return e != nil && e.item != nil && !e.gone }

func visibleNote(e *entry) bool {
	return live(e) && e.typ == joplin.TypeNote && !e.item.Deleted() && !e.item.IsConflict()
}

// indexed returns the index, building it if needed. Callers hold the lock.
func (s *Store) indexed() *index {
	if s.idx != nil {
		return s.idx
	}
	x := &index{
		folders: map[string][]*joplin.Item{}, notes: map[string][]*joplin.Item{},
		noteTags: map[string][]*joplin.Item{}, tagged: map[string][]*joplin.Item{},
	}
	for _, e := range s.entries {
		if !live(e) {
			continue
		}
		switch e.typ {
		case joplin.TypeFolder:
			if e.item.Deleted() {
				continue
			}
			parent := e.item.ParentID()
			if p := s.entries[parent]; !live(p) || p.item.Deleted() || s.loops(e.item) {
				parent = ""
			}
			x.folders[parent] = append(x.folders[parent], e.item)
		case joplin.TypeNote:
			if visibleNote(e) {
				x.notes[e.item.ParentID()] = append(x.notes[e.item.ParentID()], e.item)
			}
		case joplin.TypeNoteTag:
			note, tag := s.entries[e.item.Get("note_id")], s.entries[e.item.Get("tag_id")]
			if !live(note) || !live(tag) {
				continue
			}
			x.noteTags[note.item.ID()] = append(x.noteTags[note.item.ID()], tag.item)
			if visibleNote(note) {
				x.tagged[tag.item.ID()] = append(x.tagged[tag.item.ID()], note.item)
			}
		}
	}
	for _, m := range []map[string][]*joplin.Item{x.folders, x.noteTags} {
		for _, items := range m {
			byTitle(items)
		}
	}
	for _, m := range []map[string][]*joplin.Item{x.notes, x.tagged} {
		for _, items := range m {
			byUpdated(items)
		}
	}
	s.idx = x
	return x
}

// loops reports whether a notebook is, through some sync accident, inside
// itself; it is then shown at the top level instead of nowhere.
func (s *Store) loops(f *joplin.Item) bool {
	id := f.ParentID()
	for n := 0; n < 100; n++ {
		if id == "" {
			return false
		}
		e := s.entries[id]
		if !live(e) {
			return false
		}
		id = e.item.ParentID()
	}
	return true
}

func (s *Store) read(f func(x *index)) {
	s.mu.Lock() // not RLock: the index may need building
	defer s.mu.Unlock()
	f(s.indexed())
}

// Item returns any item by id, or nil.
func (s *Store) Item(id string) *joplin.Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if e := s.entries[id]; live(e) {
		return e.item
	}
	return nil
}

// Unsent reports whether an item has changes the server doesn't have.
func (s *Store) Unsent(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e := s.entries[id]
	return e != nil && e.dirty
}

// Folder is a notebook in the tree.
type Folder struct {
	*joplin.Item
	Depth int
	Notes int
}

// Tree lists the notebooks inside parent ("" for all), parents first.
func (s *Store) Tree(parent string) (out []Folder) {
	s.read(func(x *index) {
		var walk func(id string, depth int)
		walk = func(id string, depth int) {
			for _, f := range x.folders[id] {
				out = append(out, Folder{f, depth, len(x.notes[f.ID()])})
				walk(f.ID(), depth+1)
			}
		}
		walk(parent, 0)
	})
	return out
}

func copied(items []*joplin.Item) []*joplin.Item { return append([]*joplin.Item(nil), items...) }

// NotesIn lists the notes directly in a notebook, last edited first.
func (s *Store) NotesIn(folderID string) (out []*joplin.Item) {
	s.read(func(x *index) { out = copied(x.notes[folderID]) })
	return out
}

// Tag is a tag and how many notes have it.
type Tag struct {
	*joplin.Item
	Notes int
}

// Tags lists the tags in use.
func (s *Store) Tags() (out []Tag) {
	s.read(func(x *index) {
		for id, notes := range x.tagged {
			out = append(out, Tag{s.entries[id].item, len(notes)})
		}
	})
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	return out
}

// NotesTagged lists the notes with a tag.
func (s *Store) NotesTagged(tagID string) (out []*joplin.Item) {
	s.read(func(x *index) { out = copied(x.tagged[tagID]) })
	return out
}

// TagsOf lists the tag titles of a note.
func (s *Store) TagsOf(noteID string) (out []string) {
	s.read(func(x *index) {
		for _, t := range x.noteTags[noteID] {
			out = append(out, t.Title)
		}
	})
	return out
}

func (s *Store) filter(keep func(*entry) bool) (out []*joplin.Item) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		if keep(e) {
			out = append(out, e.item)
		}
	}
	byUpdated(out)
	return out
}

// Notes lists every note, last edited first.
func (s *Store) Notes() []*joplin.Item { return s.filter(visibleNote) }

// Conflicts lists the copies kept after sync conflicts.
func (s *Store) Conflicts() []*joplin.Item {
	return s.filter(func(e *entry) bool {
		return live(e) && e.typ == joplin.TypeNote && e.item.IsConflict() && !e.item.Deleted()
	})
}

// Trashed lists what is in the trash. Items inside a trashed notebook are
// left out, since they come back together with it.
func (s *Store) Trashed() []*joplin.Item {
	return s.filter(func(e *entry) bool {
		if !live(e) || !e.item.Deleted() || (e.typ != joplin.TypeNote && e.typ != joplin.TypeFolder) {
			return false
		}
		p := s.entries[e.item.ParentID()]
		return !live(p) || !p.item.Deleted()
	})
}

// Path returns the titles from the top level down to a notebook.
func (s *Store) Path(folderID string) (out []string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for n := 0; folderID != "" && n < 100; n++ {
		e := s.entries[folderID]
		if !live(e) {
			break
		}
		out = append([]string{e.item.Title}, out...)
		folderID = e.item.ParentID()
	}
	return out
}

// --- search ---

type term struct {
	field, text string
	not         bool
}

// parseQuery splits a query into words, "quoted phrases", -exclusions and
// tag:, notebook: and type: filters.
func parseQuery(q string) (terms []term) {
	r := []rune(strings.ToLower(q))
	for i := 0; i < len(r); {
		if r[i] == ' ' {
			i++
			continue
		}
		var t term
		if r[i] == '-' {
			t.not = true
			i++
		}
		var b strings.Builder
		quoted := false
		for ; i < len(r) && (quoted || r[i] != ' '); i++ {
			switch {
			case r[i] == '"':
				quoted = !quoted
			case r[i] == ':' && !quoted && t.field == "":
				switch f := b.String(); f {
				case "tag", "notebook", "type":
					t.field = f
					b.Reset()
				default:
					b.WriteRune(':')
				}
			default:
				b.WriteRune(r[i])
			}
		}
		if t.text = b.String(); t.text != "" {
			terms = append(terms, t)
		}
	}
	return terms
}

// Search finds the notes matching every term, title matches first.
func (s *Store) Search(q string) []*joplin.Item {
	terms := parseQuery(q)
	if len(terms) == 0 {
		return nil
	}
	var inTitle, rest []*joplin.Item
	s.read(func(x *index) {
		for _, e := range s.entries {
			if !visibleNote(e) {
				continue
			}
			if e.search == "" {
				e.search = strings.ToLower(e.item.Title + "\n" + e.item.Body)
			}
			title := strings.ToLower(e.item.Title)
			ok, titleHit := true, true
			for _, t := range terms {
				hit := false
				switch t.field {
				case "tag":
					for _, tag := range x.noteTags[e.item.ID()] {
						hit = hit || strings.HasPrefix(strings.ToLower(tag.Title), t.text)
					}
				case "notebook":
					if f := s.entries[e.item.ParentID()]; live(f) {
						hit = strings.Contains(strings.ToLower(f.item.Title), t.text)
					}
				case "type":
					hit = e.item.IsTodo() == (t.text == "todo")
				default:
					hit = strings.Contains(e.search, t.text)
					titleHit = titleHit && (t.not || strings.Contains(title, t.text))
				}
				if hit == t.not {
					ok = false
					break
				}
			}
			switch {
			case ok && titleHit:
				inTitle = append(inTitle, e.item)
			case ok:
				rest = append(rest, e.item)
			}
		}
	})
	byUpdated(inTitle)
	byUpdated(rest)
	return append(inTitle, rest...)
}
