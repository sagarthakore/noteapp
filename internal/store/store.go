// Package store keeps the local copy of the notes. Everything the UI shows
// comes from here, so the app starts instantly and works offline; the syncer
// exchanges changes with the server in the background.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

var (
	bucketItems = []byte("items")
	bucketState = []byte("state")
	keyState    = []byte("sync")
)

// record is the stored form of an entry.
type record struct {
	Type int    `json:"type"`
	Raw  string `json:"raw,omitempty"`
	// Base is the server version local edits started from.
	Base string `json:"base,omitempty"`
	// Remote is the updated_time of the last version seen on the server.
	Remote int64 `json:"remote,omitempty"`
	Dirty  bool  `json:"dirty,omitempty"`
	// Gone marks an item deleted here for good but not yet on the server.
	Gone bool `json:"gone,omitempty"`
}

// entry is a record in memory. Items are never modified in place: an edit
// swaps in a new one, so callers can hold on to what they were given.
type entry struct {
	typ         int
	item, base  *joplin.Item // item is nil for types the app only skips over
	remote      int64
	dirty, gone bool
	search      string // lower-case title and text, filled on first search
}

// State is what the syncer remembers between runs.
type State struct {
	Cursor string `json:"cursor"`
	// ReadOnly explains why the account can't be written to ("" when it can).
	ReadOnly string    `json:"read_only"`
	LastSync time.Time `json:"last_sync"`
}

// Store is safe for concurrent use.
type Store struct {
	db *bolt.DB

	mu      sync.RWMutex
	entries map[string]*entry
	state   State
	version uint64
	idx     *index
}

// ErrInUse means another instance has the store open.
var ErrInUse = errors.New("noteapp is already running")

// Open opens or creates the store at path.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		if errors.Is(err, bolt.ErrTimeout) {
			return nil, ErrInUse
		}
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	s := &Store{db: db, entries: map[string]*entry{}, version: 1}
	s.state.ReadOnly = notSynced
	if err := s.load(); err != nil {
		db.Close()
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return s, nil
}

const notSynced = "the first sync hasn't finished yet"

// Close releases the store.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) load() error {
	return s.db.Update(func(tx *bolt.Tx) error {
		st, err := tx.CreateBucketIfNotExists(bucketState)
		if err != nil {
			return err
		}
		if v := st.Get(keyState); v != nil {
			if err := json.Unmarshal(v, &s.state); err != nil {
				return err
			}
		}
		items, err := tx.CreateBucketIfNotExists(bucketItems)
		if err != nil {
			return err
		}
		return items.ForEach(func(k, v []byte) error {
			var r record
			if err := json.Unmarshal(v, &r); err != nil {
				return err
			}
			e := &entry{typ: r.Type, remote: r.Remote, dirty: r.Dirty, gone: r.Gone}
			if r.Raw != "" {
				if e.item, err = joplin.Parse(r.Raw); err != nil {
					return err
				}
			}
			if r.Base != "" {
				if e.base, err = joplin.Parse(r.Base); err != nil {
					return err
				}
			}
			s.entries[string(k)] = e
			return nil
		})
	})
}

// commit saves changed entries (nil deletes one) and the state in a single
// transaction, and only then updates the copy in memory.
func (s *Store) commit(changes map[string]*entry, st *State) error {
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketItems)
		for id, e := range changes {
			if e == nil {
				if err := b.Delete([]byte(id)); err != nil {
					return err
				}
				continue
			}
			r := record{Type: e.typ, Remote: e.remote, Dirty: e.dirty, Gone: e.gone}
			if e.item != nil {
				r.Raw = e.item.Serialize()
			}
			if e.base != nil {
				r.Base = e.base.Serialize()
			}
			v, err := json.Marshal(r)
			if err != nil {
				return err
			}
			if err := b.Put([]byte(id), v); err != nil {
				return err
			}
		}
		if st != nil {
			v, err := json.Marshal(st)
			if err != nil {
				return err
			}
			return tx.Bucket(bucketState).Put(keyState, v)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("saving: %w", err)
	}
	for id, e := range changes {
		if e == nil {
			delete(s.entries, id)
		} else {
			s.entries[id] = e
		}
	}
	if st != nil {
		s.state = *st
	}
	if len(changes) > 0 {
		s.version++
		s.idx = nil
	}
	return nil
}

// Version changes whenever an item does.
func (s *Store) Version() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.version
}

// State returns the sync state.
func (s *Store) State() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state
}

// Pending counts the changes not uploaded yet.
func (s *Store) Pending() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, e := range s.entries {
		if e.dirty || e.gone {
			n++
		}
	}
	return n
}

// --- editing ---

// ReadOnlyError explains why something can't be changed.
type ReadOnlyError struct{ Reason string }

func (e *ReadOnlyError) Error() string { return "read-only: " + e.Reason }

// editable returns the entry for id if it may be changed.
func (s *Store) editable(id string) (*entry, error) {
	if s.state.ReadOnly != "" {
		return nil, &ReadOnlyError{s.state.ReadOnly}
	}
	e := s.entries[id]
	if e == nil || e.item == nil || e.gone {
		return nil, errors.New("this item no longer exists")
	}
	if e.item.Encrypted() {
		return nil, &ReadOnlyError{"this item is encrypted"}
	}
	if e.item.Locked() {
		return nil, &ReadOnlyError{"this note is locked; unlock it in Joplin first"}
	}
	return e, nil
}

// CanEdit explains why an item can't be changed, or returns nil if it can.
func (s *Store) CanEdit(id string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, err := s.editable(id)
	return err
}

// edited returns e with a new version of its item, waiting to be uploaded.
func (e *entry) edited(it *joplin.Item) *entry {
	n := &entry{typ: e.typ, item: it, base: e.base, remote: e.remote, dirty: true}
	if !e.dirty {
		n.base = e.item
	}
	return n
}

func created(it *joplin.Item) *entry { return &entry{typ: it.Type, item: it, dirty: true} }

func (s *Store) change(id string, byUser bool, f func(*joplin.Item)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.editable(id)
	if err != nil {
		return err
	}
	it := e.item.Clone()
	f(it)
	if joplin.SameContent(it, e.item) {
		return nil
	}
	it.Touch(byUser)
	return s.commit(map[string]*entry{id: e.edited(it)}, nil)
}

// oneLine makes s usable as a title: titles are a single line in the format.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// SetTitle renames a note or notebook.
func (s *Store) SetTitle(id, title string) error {
	return s.change(id, true, func(it *joplin.Item) { it.Title = oneLine(title) })
}

// ToggleDone completes a to-do or opens it again.
func (s *Store) ToggleDone(id string) error {
	return s.change(id, true, func(it *joplin.Item) {
		v := "0"
		if !it.Done() {
			v = fmt.Sprint(time.Now().UnixMilli())
		}
		it.Set("todo_completed", v)
	})
}

// ToggleTodo turns a note into a to-do or back.
func (s *Store) ToggleTodo(id string) error {
	return s.change(id, true, func(it *joplin.Item) {
		v := "1"
		if it.IsTodo() {
			v = "0"
		}
		it.Set("is_todo", v)
	})
}

// SaveBody stores the text of a note edited from the version opened. If the
// note changed in the meantime and both changed the text, the edit is kept as
// a conflict copy and conflict is true.
func (s *Store) SaveBody(opened *joplin.Item, body string) (conflict bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mine := opened.Clone()
	mine.Body = body
	mine.Touch(true)
	id := opened.ID()
	if s.state.ReadOnly != "" {
		return false, &ReadOnlyError{s.state.ReadOnly}
	}
	e := s.entries[id]
	if e == nil || e.item == nil {
		c := mine.ConflictCopy("")
		return true, s.commit(map[string]*entry{c.ID(): created(c)}, nil)
	}
	if _, err := s.editable(id); err != nil {
		return false, err
	}
	merged, conflict := joplin.Merge(opened, mine, e.item)
	if conflict {
		c := mine.ConflictCopy(id)
		return true, s.commit(map[string]*entry{c.ID(): created(c)}, nil)
	}
	merged.Touch(true)
	return false, s.commit(map[string]*entry{id: e.edited(merged)}, nil)
}

// CreateNote adds a note to a notebook.
func (s *Store) CreateNote(folderID, title, body string, todo bool) (*joplin.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.editable(folderID)
	if err != nil {
		return nil, err
	}
	if f.typ != joplin.TypeFolder || f.item.Deleted() {
		return nil, errors.New("notes need a notebook to go in")
	}
	it := joplin.NewNote(folderID, f.item.Get("share_id"), oneLine(title), body, todo)
	return it, s.commit(map[string]*entry{it.ID(): created(it)}, nil)
}

// CreateFolder adds a notebook, inside another one unless parentID is "".
func (s *Store) CreateFolder(parentID, title string) (*joplin.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ReadOnly != "" {
		return nil, &ReadOnlyError{s.state.ReadOnly}
	}
	share := ""
	if parentID != "" {
		p, err := s.editable(parentID)
		if err != nil {
			return nil, err
		}
		share = p.item.Get("share_id")
	}
	it := joplin.NewFolder(parentID, share, oneLine(title))
	return it, s.commit(map[string]*entry{it.ID(): created(it)}, nil)
}

// MoveNote puts a note in another notebook. Moving a conflict copy makes it a
// regular note again, as in Joplin.
func (s *Store) MoveNote(id, folderID string) error {
	share := ""
	if f := s.Item(folderID); f == nil || f.Type != joplin.TypeFolder || f.Deleted() {
		return errors.New("that notebook no longer exists")
	} else {
		share = f.Get("share_id")
	}
	return s.change(id, false, func(it *joplin.Item) {
		it.Set("parent_id", folderID)
		it.Set("share_id", share)
		if it.IsConflict() {
			it.Set("is_conflict", "0")
			it.Set("conflict_original_id", "")
		}
	})
}

// Trash moves a note, or a notebook with everything in it, to Joplin's trash.
func (s *Store) Trash(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.editable(id); err != nil {
		return err
	}
	now := fmt.Sprint(time.Now().UnixMilli())
	changes := map[string]*entry{}
	var visit func(id string) error
	visit = func(id string) error {
		e := s.entries[id]
		if _, seen := changes[id]; seen || e.item.Deleted() {
			return nil
		}
		it := e.item.Clone()
		it.Set("deleted_time", now)
		it.Touch(false)
		changes[id] = e.edited(it)
		if e.typ != joplin.TypeFolder {
			return nil
		}
		for cid, c := range s.entries {
			// Conflict copies stay listed under Conflicts, as in Joplin.
			if c.item == nil || c.item.ParentID() != id || c.item.IsConflict() ||
				(c.typ != joplin.TypeNote && c.typ != joplin.TypeFolder) {
				continue
			}
			if c.item.Encrypted() {
				return &ReadOnlyError{"this notebook contains encrypted items"}
			}
			if err := visit(cid); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(id); err != nil {
		return err
	}
	return s.commit(changes, nil)
}

// Restore takes a note, or a notebook with everything in it, out of the
// trash. An item whose notebook is gone goes to fallback (notes) or to the
// top level (notebooks).
func (s *Store) Restore(id, fallback string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.editable(id)
	if err != nil {
		return err
	}
	parent := e.item.ParentID()
	if p := s.entries[parent]; p == nil || p.item == nil || p.item.Deleted() {
		parent = ""
		if e.typ == joplin.TypeNote {
			if f := s.entries[fallback]; f == nil || f.item == nil || f.item.Deleted() {
				return errors.New("its notebook is gone; restore the notebook instead")
			}
			parent = fallback
		}
	}
	changes := map[string]*entry{}
	var visit func(id, parent string)
	visit = func(id, parent string) {
		e := s.entries[id]
		if _, seen := changes[id]; seen || !e.item.Deleted() {
			return
		}
		it := e.item.Clone()
		it.Set("deleted_time", "0")
		it.Set("parent_id", parent)
		it.Touch(false)
		changes[id] = e.edited(it)
		if e.typ != joplin.TypeFolder {
			return
		}
		for cid, c := range s.entries {
			if live(c) && c.item.ParentID() == id && !c.item.Encrypted() &&
				(c.typ == joplin.TypeNote || c.typ == joplin.TypeFolder) {
				visit(cid, id)
			}
		}
	}
	visit(id, parent)
	return s.commit(changes, nil)
}

// Delete permanently deletes a note in the trash, or a notebook in the trash
// with everything trashed in it.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.editable(id)
	if err != nil {
		return err
	}
	if !e.item.Deleted() {
		return errors.New("only what is in the trash can be deleted permanently")
	}
	changes := map[string]*entry{}
	var visit func(id string) error
	visit = func(id string) error {
		e := s.entries[id]
		if _, seen := changes[id]; seen {
			return nil
		}
		// Even an item that was never uploaded is deleted on the server: a
		// sync in progress may be uploading it right now.
		n := &entry{typ: e.typ, item: e.item, base: e.base, remote: e.remote, gone: true}
		if !e.dirty {
			n.base = e.item
		}
		changes[id] = n
		if e.typ != joplin.TypeFolder {
			return nil
		}
		for cid, c := range s.entries {
			if !live(c) || c.item.ParentID() != id || !c.item.Deleted() ||
				(c.typ != joplin.TypeNote && c.typ != joplin.TypeFolder) {
				continue
			}
			if c.item.Encrypted() {
				return &ReadOnlyError{"this notebook contains encrypted items"}
			}
			if err := visit(cid); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(id); err != nil {
		return err
	}
	return s.commit(changes, nil)
}

// SetTags makes titles the tags of a note, creating the ones that don't exist.
func (s *Store) SetTags(noteID string, titles []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.editable(noteID); err != nil {
		return err
	}
	want := map[string]string{} // lower-case title -> title
	for _, t := range titles {
		if t = oneLine(t); t != "" {
			want[strings.ToLower(t)] = t
		}
	}
	changes := map[string]*entry{}
	for id, e := range s.entries {
		if e.typ != joplin.TypeNoteTag || e.gone || e.item == nil || e.item.Get("note_id") != noteID {
			continue
		}
		tag := s.entries[e.item.Get("tag_id")]
		if tag == nil || tag.item == nil {
			continue // not something the user saw, so not theirs to remove
		}
		key := strings.ToLower(tag.item.Title)
		if _, ok := want[key]; ok {
			delete(want, key)
			continue
		}
		// Even a link that was never uploaded is deleted on the server: a sync
		// in progress may be uploading it right now.
		changes[id] = &entry{typ: e.typ, item: e.item, remote: e.remote, gone: true}
	}
	for id, e := range s.entries {
		if e.typ != joplin.TypeTag || e.item == nil {
			continue
		}
		key := strings.ToLower(e.item.Title)
		if _, ok := want[key]; ok {
			l := joplin.NewNoteTag(noteID, id)
			changes[l.ID()] = created(l)
			delete(want, key)
		}
	}
	for _, title := range want {
		t := joplin.NewTag(title)
		l := joplin.NewNoteTag(noteID, t.ID())
		changes[t.ID()], changes[l.ID()] = created(t), created(l)
	}
	if len(changes) == 0 {
		return nil
	}
	return s.commit(changes, nil)
}
