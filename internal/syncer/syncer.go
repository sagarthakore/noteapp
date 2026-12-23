// Package syncer exchanges changes between the local store and Joplin Server.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
)

const (
	// The sync format this app writes. If a future Joplin changes it, the
	// account is treated as read-only rather than risking damage.
	formatVersion = 3
	formatApp     = "3.7.0"

	downloads = 8 // parallel requests
)

// Server is the sync API; *joplin.Client in production.
type Server interface {
	Info(ctx context.Context) (*joplin.SyncInfo, error)
	Delta(ctx context.Context, cursor string) (*joplin.Delta, error)
	GetItem(ctx context.Context, id string) (*joplin.Item, error)
	PutItem(ctx context.Context, it *joplin.Item) error
	DeleteItem(ctx context.Context, id string) error
}

// Result summarizes a sync.
type Result struct {
	Downloaded, Uploaded, Conflicts int
	// Skipped lists items that couldn't be read or uploaded. They don't stop
	// the rest from syncing.
	Skipped []error
}

// Progress reports how far a sync is; total is 0 while still unknown.
type Progress func(done, total int)

// Syncer runs one sync at a time.
type Syncer struct {
	server Server
	store  *store.Store
	mu     sync.Mutex
}

// New returns a Syncer.
func New(server Server, st *store.Store) *Syncer { return &Syncer{server: server, store: st} }

// Sync downloads the server's changes, then uploads the local ones.
func (s *Syncer) Sync(ctx context.Context, progress Progress) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var res Result
	if progress == nil {
		progress = func(int, int) {}
	}
	info, err := s.server.Info(ctx)
	if err != nil {
		return res, err
	}
	if err := s.pull(ctx, &res, progress); err != nil {
		return res, err
	}
	// Only now, so that nothing is created before the first download is done.
	reason := readOnlyReason(info)
	if err := s.store.SetReadOnly(reason); err != nil {
		return res, err
	}
	if reason == "" {
		if err := s.push(ctx, &res, progress); err != nil {
			return res, err
		}
	}
	return res, s.store.Finished()
}

func readOnlyReason(info *joplin.SyncInfo) string {
	switch {
	case info == nil || info.Version == 0:
		return "sync this account once with a Joplin app first"
	case info.E2EE.Value:
		return "end-to-end encryption is on, which noteapp doesn't support"
	case info.Version != formatVersion || newer(info.AppMinVersion, formatApp):
		return "Joplin's sync format changed; noteapp needs an update"
	}
	return ""
}

// newer reports whether version a is higher than b.
func newer(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range bs {
		x := 0
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		y, _ := strconv.Atoi(bs[i])
		if x != y {
			return x > y
		}
	}
	return false
}

var itemName = regexp.MustCompile(`^([0-9a-fA-F]{32})\.md$`)

func (s *Syncer) pull(ctx context.Context, res *Result, progress Progress) error {
	cursor := s.store.State().Cursor
	// seen is only kept when listing everything, to notice items deleted
	// while the server no longer remembers since when we've been away.
	var seen map[string]bool
	if cursor == "" {
		seen = map[string]bool{}
	}
	done, total := 0, 0
	for {
		d, err := s.server.Delta(ctx, cursor)
		if errors.Is(err, joplin.ErrResync) && cursor != "" {
			cursor, seen = "", map[string]bool{}
			continue
		}
		if err != nil {
			return err
		}
		var batch []store.Fetched
		var fetch []joplin.Change
		for _, c := range d.Items {
			m := itemName.FindStringSubmatch(c.Name)
			if m == nil {
				continue // attachments' content, info.json, ...
			}
			c.Name = m[1]
			if c.Type == joplin.ChangeDelete {
				delete(seen, c.Name)
				batch = append(batch, store.Fetched{ID: c.Name})
				continue
			}
			if seen != nil {
				seen[c.Name] = true
			}
			if !s.store.Has(c.Name, c.Updated) {
				fetch = append(fetch, c)
			}
		}
		total += len(fetch)
		if total > 0 {
			progress(done, total)
		}
		got, err := s.download(ctx, fetch, res, func() {
			done++
			progress(done, total)
		})
		if err != nil {
			return err
		}
		if !d.HasMore && seen != nil && len(seen) == 0 && s.store.Synced() > 0 {
			return errors.New("the server has no notes at all; keeping the local copy. If that's intended, delete it (see noteapp --help)")
		}
		if err := s.store.Apply(append(batch, got...), d.Cursor); err != nil {
			return err
		}
		res.Downloaded += len(got)
		cursor = d.Cursor
		if !d.HasMore {
			break
		}
	}
	if seen != nil {
		return s.store.Prune(seen)
	}
	return nil
}

// download fetches items in parallel. tick is called after each, never
// concurrently.
func (s *Syncer) download(ctx context.Context, changes []joplin.Change, res *Result, tick func()) ([]store.Fetched, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		out  []store.Fetched
		fail error
		next = make(chan joplin.Change)
	)
	for range min(downloads, len(changes)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range next {
				it, err := s.server.GetItem(ctx, c.Name)
				mu.Lock()
				var bad *joplin.MalformedError
				switch {
				case err == nil:
					out = append(out, store.Fetched{ID: c.Name, Item: it, Updated: it.Updated()})
				case joplin.IsNotFound(err): // deleted since; the change list will say so
				case errors.As(err, &bad):
					res.Skipped = append(res.Skipped, err)
				case fail == nil:
					fail = err
					cancel()
				}
				tick()
				mu.Unlock()
			}
		}()
	}
feed:
	for _, c := range changes {
		select {
		case next <- c:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if fail == nil {
		fail = ctx.Err()
	}
	return out, fail
}

func (s *Syncer) push(ctx context.Context, res *Result, progress Progress) error {
	// Settling a conflict creates a copy that needs uploading too, hence the
	// second round.
	for round := 0; round < 2; round++ {
		before := res.Conflicts
		uploads := s.store.Uploads()
		for i, u := range uploads {
			progress(i, len(uploads))
			err := s.upload(ctx, u, res)
			var api *joplin.APIError
			var bad *joplin.MalformedError
			switch {
			case err == nil:
			case errors.As(err, &bad),
				errors.As(err, &api) && api.Status/100 == 4 && api.Status != 401 && api.Status != 403 && api.Status != 429:
				// This item was refused (too large, for example) or can't be
				// compared. It stays pending; the others can still go.
				if round == 0 {
					res.Skipped = append(res.Skipped, fmt.Errorf("%q: %w", u.Item.Title, err))
				}
			default:
				return err
			}
		}
		if res.Conflicts == before {
			break
		}
	}
	return nil
}

// delete deletes an item on the server, unless it is a note or notebook that
// was restored or edited elsewhere in the meantime.
func (s *Syncer) delete(ctx context.Context, u store.Upload, res *Result) error {
	id := u.Item.ID()
	var remote *joplin.Item
	if u.Item.Type == joplin.TypeNote || u.Item.Type == joplin.TypeFolder {
		var err error
		remote, err = s.server.GetItem(ctx, id)
		if joplin.IsNotFound(err) {
			return s.store.Forget(id)
		}
		if err != nil {
			return err
		}
		if !remote.Deleted() && (u.Base == nil || remote.Updated() != u.Base.Updated()) {
			res.Skipped = append(res.Skipped, fmt.Errorf("%q: not deleted, it was restored or edited elsewhere", u.Item.Title))
			return s.store.Undelete(id, remote)
		}
	}
	err := s.server.DeleteItem(ctx, id)
	var api *joplin.APIError
	if remote != nil && errors.As(err, &api) && api.Status == 403 {
		// Reading it just worked, so this is about the item, not the login: a
		// notebook someone shared without write access.
		res.Skipped = append(res.Skipped, fmt.Errorf("%q: not deleted: %w", u.Item.Title, err))
		return s.store.Undelete(id, remote)
	}
	if err != nil && !joplin.IsNotFound(err) {
		return err
	}
	res.Uploaded++
	return s.store.Forget(id)
}

func (s *Syncer) upload(ctx context.Context, u store.Upload, res *Result) error {
	id := u.Item.ID()
	if u.Delete {
		return s.delete(ctx, u, res)
	}

	send := u.Item
	var remote *joplin.Item
	if u.Base != nil {
		// The server accepts any upload, so an edit made elsewhere since
		// the last download would be overwritten without this check.
		var err error
		remote, err = s.server.GetItem(ctx, id)
		if joplin.IsNotFound(err) {
			res.Conflicts++
			return s.store.Conflict(id, nil)
		}
		if err != nil {
			return err
		}
		if remote.Updated() != u.Base.Updated() {
			merged, conflict := joplin.Merge(u.Base, u.Item, remote)
			if conflict {
				res.Conflicts++
				return s.store.Conflict(id, remote)
			}
			if joplin.SameContent(merged, remote) {
				return s.store.Uploaded(u.Item, remote)
			}
			merged.Touch(false)
			send = merged
		}
	}
	err := s.server.PutItem(ctx, send)
	if joplin.HasCode(err, "isReadOnly") {
		// A notebook someone shared without write access.
		res.Conflicts++
		return s.store.Conflict(id, remote)
	}
	if err != nil {
		return err
	}
	res.Uploaded++
	return s.store.Uploaded(u.Item, send)
}
