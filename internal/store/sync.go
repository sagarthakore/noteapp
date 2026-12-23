package store

import (
	"sort"
	"time"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

// This file is the syncer's side of the store.

// Fetched is a change downloaded from the server. Item is nil when the item
// was deleted there.
type Fetched struct {
	ID      string
	Item    *joplin.Item
	Updated int64
}

// Has reports whether the given server version is already stored.
func (s *Store) Has(id string, updated int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e := s.entries[id]
	return e != nil && updated > 0 && e.remote == updated
}

// Apply stores downloaded changes together with the cursor that follows them.
// Items with local edits are left alone: uploading them compares with the
// server and settles the difference.
func (s *Store) Apply(batch []Fetched, cursor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changes := map[string]*entry{}
	for _, f := range batch {
		e := s.entries[f.ID]
		if e != nil && (e.dirty || e.gone) {
			continue
		}
		if f.Item == nil {
			if e != nil {
				changes[f.ID] = nil
			}
			continue
		}
		n := &entry{typ: f.Item.Type, remote: f.Updated}
		switch f.Item.Type {
		case joplin.TypeNote, joplin.TypeFolder, joplin.TypeTag, joplin.TypeNoteTag, joplin.TypeResource:
			n.item = f.Item
		}
		changes[f.ID] = n
	}
	st := s.state
	st.Cursor = cursor
	return s.commit(changes, &st)
}

// Synced counts the items that came from the server.
func (s *Store) Synced() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, e := range s.entries {
		if e.remote > 0 {
			n++
		}
	}
	return n
}

// Prune drops items a complete listing of the server didn't contain.
func (s *Store) Prune(seen map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changes := map[string]*entry{}
	for id, e := range s.entries {
		if !seen[id] && !e.dirty && !e.gone {
			changes[id] = nil
		}
	}
	return s.commit(changes, nil)
}

// SetReadOnly records whether the account may be written to.
func (s *Store) SetReadOnly(reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ReadOnly == reason {
		return nil
	}
	st := s.state
	st.ReadOnly = reason
	return s.commit(nil, &st)
}

// Finished records a completed sync.
func (s *Store) Finished() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	st.LastSync = time.Now()
	return s.commit(nil, &st)
}

// Upload is a local change waiting to be sent.
type Upload struct {
	Item *joplin.Item
	// Base is the server version the edit or deletion started from; nil for
	// new items.
	Base   *joplin.Item
	Delete bool
}

// Uploads lists the local changes, containers before what goes in them.
func (s *Store) Uploads() []Upload {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Upload
	for _, e := range s.entries {
		if e.dirty || e.gone {
			out = append(out, Upload{Item: e.item, Base: e.base, Delete: e.gone})
		}
	}
	rank := map[int]int{joplin.TypeFolder: 0, joplin.TypeNote: 1, joplin.TypeTag: 2, joplin.TypeNoteTag: 3}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank[a.Item.Type] != rank[b.Item.Type] {
			return rank[a.Item.Type] < rank[b.Item.Type]
		}
		if a.Item.Updated() != b.Item.Updated() {
			return a.Item.Updated() < b.Item.Updated()
		}
		return a.Item.ID() < b.Item.ID()
	})
	return out
}

// Uploaded records that the server now has version remote of an item, the
// result of sending the local version sent.
func (s *Store) Uploaded(sent, remote *joplin.Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := remote.ID()
	e := s.entries[id]
	if e == nil {
		return nil
	}
	if e.gone {
		// Deleted while the upload was running. What was sent is now the
		// version to delete, unless it was combined with an edit made
		// elsewhere, which the user hasn't seen.
		if sent != remote {
			return nil
		}
		n := *e
		n.base, n.remote = remote, remote.Updated()
		return s.commit(map[string]*entry{id: &n}, nil)
	}
	n := &entry{typ: remote.Type, item: remote, remote: remote.Updated()}
	if e.item == sent {
		return s.commit(map[string]*entry{id: n}, nil)
	}
	// Edited again while the upload was running: carry the new edit over to
	// what is on the server now.
	merged, conflict := joplin.Merge(sent, e.item, remote)
	if conflict {
		c := e.item.ConflictCopy(id)
		return s.commit(map[string]*entry{id: n, c.ID(): created(c)}, nil)
	}
	merged.Touch(false)
	return s.commit(map[string]*entry{id: n.edited(merged)}, nil)
}

// Conflict settles a conflict in favor of the server, whose version is remote
// (nil if deleted there). The local version of a note is kept as a conflict
// copy; for other items, like Joplin, only the server's version is.
func (s *Store) Conflict(id string, remote *joplin.Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[id]
	if e == nil || e.gone {
		return nil
	}
	changes := map[string]*entry{id: nil}
	original := ""
	if remote != nil {
		changes[id] = &entry{typ: remote.Type, item: remote, remote: remote.Updated()}
		original = id
	}
	if e.typ == joplin.TypeNote && !e.item.IsConflict() {
		c := e.item.ConflictCopy(original)
		changes[c.ID()] = created(c)
	}
	return s.commit(changes, nil)
}

// Undelete brings back an item whose deletion the server's version, remote,
// rules out.
func (s *Store) Undelete(id string, remote *joplin.Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[id]; e == nil || !e.gone {
		return nil
	}
	return s.commit(map[string]*entry{id: {typ: remote.Type, item: remote, remote: remote.Updated()}}, nil)
}

// Forget removes an item whose deletion reached the server.
func (s *Store) Forget(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[id]; e == nil || !e.gone {
		return nil
	}
	return s.commit(map[string]*entry{id: nil}, nil)
}
