// Package joplin reads and writes Joplin's sync format and talks to Joplin
// Server's sync API.
package joplin

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Item types, as stored in the type_ property.
const (
	TypeNote      = 1
	TypeFolder    = 2
	TypeResource  = 4
	TypeTag       = 5
	TypeNoteTag   = 6
	TypeMasterKey = 9
	TypeRevision  = 13
)

// MarkupHTML is the markup_language of notes stored as HTML.
const MarkupHTML = "2"

const timeLayout = "2006-01-02T15:04:05.000Z"

// Prop is one "key: value" line of a serialized item.
type Prop struct{ Key, Value string }

// Item is a note, notebook, tag, attachment or note-tag link. Properties are
// kept verbatim and in order, including ones this app knows nothing about,
// so that editing an item never drops data another client stored in it.
type Item struct {
	Type  int
	Title string
	Body  string
	Props []Prop
}

var idPattern = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// ValidID reports whether id has the form Joplin gives item ids. Ids end up in
// URLs and file names, so anything else is rejected.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// NewID returns a random item id.
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40 // UUID v4, as Joplin generates
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b)
}

// Parse reads a serialized item. The format is the title, a blank line, the
// body, a blank line and the properties; since bodies can contain anything,
// it has to be read from the bottom up.
func Parse(raw string) (*Item, error) {
	lines := strings.Split(raw, "\n")
	it := &Item{}
	var head []string
	first := 0 // first property line
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			head, first = lines[:i], i+1
			break
		}
	}
	for _, l := range lines[first:] {
		key, value, ok := strings.Cut(strings.TrimSpace(l), ":")
		if !ok {
			return nil, fmt.Errorf("invalid property line %q", l)
		}
		it.Props = append(it.Props, Prop{strings.TrimSpace(key), unescape(strings.TrimSpace(value))})
	}
	t, err := strconv.Atoi(it.Get("type_"))
	if err != nil {
		return nil, errors.New("item has no type_")
	}
	it.Type = t
	if !ValidID(it.ID()) {
		return nil, fmt.Errorf("invalid item id %q", it.ID())
	}
	if len(head) > 0 {
		it.Title = head[0]
	}
	if len(head) > 2 && t == TypeNote {
		it.Body = strings.Join(head[2:], "\n")
	}
	return it, nil
}

// Serialize is the inverse of Parse.
func (it *Item) Serialize() string {
	var b strings.Builder
	if it.Type != TypeNoteTag {
		b.WriteString(it.Title)
		b.WriteString("\n\n")
	}
	if it.Body != "" {
		b.WriteString(it.Body)
		b.WriteString("\n\n")
	}
	for i, p := range it.Props {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(p.Key + ": " + escape(p.Value))
	}
	return b.String()
}

// Joplin escapes line breaks in property values, and backslash-n sequences
// that were already there. These mirror BaseItem.(un)serialize_format.
func escape(s string) string {
	s = strings.ReplaceAll(s, `\n`, `\\n`)
	s = strings.ReplaceAll(s, `\r`, `\\r`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return strings.ReplaceAll(s, "\r", `\r`)
}

func unescape(s string) string {
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\r`, "\r")
	s = strings.ReplaceAll(s, "\\\n", `\n`)
	return strings.ReplaceAll(s, "\\\r", `\r`)
}

// Get returns a property, or "" when it is missing.
func (it *Item) Get(key string) string {
	for _, p := range it.Props {
		if p.Key == key {
			return p.Value
		}
	}
	return ""
}

// Set changes a property, adding it if needed.
func (it *Item) Set(key, value string) {
	for i, p := range it.Props {
		if p.Key == key {
			it.Props[i].Value = value
			return
		}
	}
	it.Props = append(it.Props, Prop{key, value})
}

// Clone returns an independent copy.
func (it *Item) Clone() *Item {
	c := *it
	c.Props = append([]Prop(nil), it.Props...)
	return &c
}

// Time returns a timestamp property in Unix milliseconds. Joplin writes most
// of them as ISO dates, but todo_due, todo_completed and deleted_time as
// plain milliseconds.
func (it *Item) Time(key string) int64 {
	v := it.Get(key)
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// FormatTime formats Unix milliseconds the way Joplin does.
func FormatTime(ms int64) string { return time.UnixMilli(ms).UTC().Format(timeLayout) }

// ID returns the item id.
func (it *Item) ID() string { return it.Get("id") }

// ParentID returns the notebook containing a note or notebook.
func (it *Item) ParentID() string { return it.Get("parent_id") }

// Updated returns the sync timestamp.
func (it *Item) Updated() int64 { return it.Time("updated_time") }

// UserUpdated returns when the user last edited the item.
func (it *Item) UserUpdated() int64 {
	if t := it.Time("user_updated_time"); t > 0 {
		return t
	}
	return it.Updated()
}

// Deleted reports whether the item is in the trash.
func (it *Item) Deleted() bool { return it.Time("deleted_time") > 0 }

// IsTodo reports whether a note is a to-do.
func (it *Item) IsTodo() bool { return it.Get("is_todo") == "1" }

// Done reports whether a to-do is completed.
func (it *Item) Done() bool { return it.Time("todo_completed") > 0 }

// IsConflict reports whether a note is the copy kept after a sync conflict.
func (it *Item) IsConflict() bool { return it.Get("is_conflict") == "1" }

// Encrypted reports whether the content is end-to-end encrypted.
func (it *Item) Encrypted() bool { return it.Get("encryption_applied") == "1" }

// Locked reports whether a note is protected with Joplin's note lock.
func (it *Item) Locked() bool { return it.Get("is_locked") == "1" }

// Touch marks the item as edited now. The sync timestamp always moves
// forward, even when this computer's clock is behind the one that wrote the
// previous version: other clients ignore changes that look older.
func (it *Item) Touch(byUser bool) {
	now := max(time.Now().UnixMilli(), it.Updated()+1)
	it.Set("updated_time", FormatTime(now))
	if byUser {
		it.Set("user_updated_time", FormatTime(now))
	}
}

func newItem(typ int, title string, props ...Prop) *Item {
	return &Item{Type: typ, Title: title, Props: append(props, Prop{"type_", strconv.Itoa(typ)})}
}

const appSource = "noteapp"

// NewNote returns a note with the properties Joplin gives new notes.
func NewNote(parentID, shareID, title, body string, todo bool) *Item {
	ms := time.Now().UnixMilli()
	now := FormatTime(ms)
	isTodo := "0"
	if todo {
		isTodo = "1"
	}
	it := newItem(TypeNote, title,
		Prop{"id", NewID()}, Prop{"parent_id", parentID},
		Prop{"created_time", now}, Prop{"updated_time", now},
		Prop{"is_conflict", "0"},
		Prop{"latitude", "0.00000000"}, Prop{"longitude", "0.00000000"}, Prop{"altitude", "0.0000"},
		Prop{"author", ""}, Prop{"source_url", ""},
		Prop{"is_todo", isTodo}, Prop{"todo_due", "0"}, Prop{"todo_completed", "0"},
		Prop{"source", appSource}, Prop{"source_application", appSource},
		Prop{"application_data", ""}, Prop{"order", strconv.FormatInt(ms, 10)},
		Prop{"user_created_time", now}, Prop{"user_updated_time", now},
		Prop{"encryption_cipher_text", ""}, Prop{"encryption_applied", "0"},
		Prop{"markup_language", "1"}, Prop{"is_shared", "0"}, Prop{"share_id", shareID},
		Prop{"conflict_original_id", ""}, Prop{"master_key_id", ""}, Prop{"user_data", ""},
		Prop{"deleted_time", "0"},
	)
	it.Body = body
	return it
}

// NewFolder returns a notebook.
func NewFolder(parentID, shareID, title string) *Item {
	now := FormatTime(time.Now().UnixMilli())
	return newItem(TypeFolder, title,
		Prop{"id", NewID()},
		Prop{"created_time", now}, Prop{"updated_time", now},
		Prop{"user_created_time", now}, Prop{"user_updated_time", now},
		Prop{"encryption_cipher_text", ""}, Prop{"encryption_applied", "0"},
		Prop{"parent_id", parentID}, Prop{"is_shared", "0"}, Prop{"share_id", shareID},
		Prop{"master_key_id", ""}, Prop{"icon", ""}, Prop{"user_data", ""}, Prop{"deleted_time", "0"},
	)
}

// NewTag returns a tag.
func NewTag(title string) *Item {
	now := FormatTime(time.Now().UnixMilli())
	return newItem(TypeTag, title,
		Prop{"id", NewID()},
		Prop{"created_time", now}, Prop{"updated_time", now},
		Prop{"user_created_time", now}, Prop{"user_updated_time", now},
		Prop{"encryption_cipher_text", ""}, Prop{"encryption_applied", "0"},
		Prop{"is_shared", "0"}, Prop{"parent_id", ""}, Prop{"user_data", ""},
	)
}

// NewNoteTag links a note to a tag.
func NewNoteTag(noteID, tagID string) *Item {
	now := FormatTime(time.Now().UnixMilli())
	return newItem(TypeNoteTag, "",
		Prop{"id", NewID()}, Prop{"note_id", noteID}, Prop{"tag_id", tagID},
		Prop{"created_time", now}, Prop{"updated_time", now},
		Prop{"user_created_time", now}, Prop{"user_updated_time", now},
		Prop{"encryption_cipher_text", ""}, Prop{"encryption_applied", "0"}, Prop{"is_shared", "0"},
	)
}

// ConflictCopy turns a local version that lost a sync conflict into the copy
// Joplin lists under Conflicts. originalID is empty when the original is gone.
func (it *Item) ConflictCopy(originalID string) *Item {
	c := it.Clone()
	c.Set("id", NewID())
	c.Set("is_conflict", "1")
	c.Set("conflict_original_id", originalID)
	c.Set("is_shared", "0")
	c.Set("share_id", "")
	return c
}
