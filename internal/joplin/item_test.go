package joplin

import (
	"strings"
	"testing"
)

// As written by Joplin 3.7, plus a property from the future.
const sampleNote = `Joplin backup

# Joplin backup

- [x] dump postgres

key: value line that looks like a property

last line: also like a property

id: a893fe04f05c4ee0bc9fa44e5f04d479
parent_id: 003a4e9627ff4695b22b4fdda84831bd
created_time: 2026-12-22T02:57:11.981Z
updated_time: 2026-12-22T02:57:12.951Z
is_conflict: 0
latitude: 0.00000000
author: 
source_url: https://example.com/?a=b:c
is_todo: 1
todo_completed: 1797908231981
user_data: {"a":"line\nbreak and \\n literal"}
from_the_future: keep me
deleted_time: 0
type_: 1`

func TestRoundTrip(t *testing.T) {
	bodies := []string{
		"", "x", "\n", "\n\n", "a\n", "a\n\n", "\nleading", "crlf\r\nline\r\n",
		"id: 123\ntype_: 2", "a\n\nid: fake\ntype_: 5\n\n", "日本語 🎉", "trailing spaces  \n  ",
	}
	for _, title := range []string{"Title", "", "key: value", "  padded "} {
		for _, body := range bodies {
			n := NewNote(NewID(), "", title, body, false)
			got, err := Parse(n.Serialize())
			if err != nil {
				t.Fatalf("title %q body %q: %v", title, body, err)
			}
			if got.Title != title || got.Body != body {
				t.Errorf("title %q body %q came back as %q, %q", title, body, got.Title, got.Body)
			}
			if got.Serialize() != n.Serialize() {
				t.Errorf("title %q body %q doesn't serialize the same twice", title, body)
			}
		}
	}
	for _, it := range []*Item{NewFolder("", "", "F"), NewTag("t"), NewNoteTag(NewID(), NewID())} {
		got, err := Parse(it.Serialize())
		if err != nil || got.Type != it.Type || got.Title != it.Title || got.Serialize() != it.Serialize() {
			t.Errorf("type %d: got %+v, %v", it.Type, got, err)
		}
	}
}

func TestParseJoplinNote(t *testing.T) {
	it, err := Parse(sampleNote)
	if err != nil {
		t.Fatal(err)
	}
	if it.Title != "Joplin backup" || !strings.HasPrefix(it.Body, "# Joplin") || !strings.HasSuffix(it.Body, "like a property") {
		t.Errorf("title %q, body %q", it.Title, it.Body)
	}
	if !it.IsTodo() || !it.Done() || it.Deleted() || it.Get("source_url") != "https://example.com/?a=b:c" {
		t.Errorf("wrong properties: %+v", it.Props)
	}
	if want := "{\"a\":\"line\nbreak and \\n literal\"}"; it.Get("user_data") != want {
		t.Errorf("user_data = %q, want %q", it.Get("user_data"), want)
	}
	if got := it.Serialize(); got != sampleNote {
		t.Errorf("not preserved:\n%s", got)
	}
	if got := FormatTime(it.Updated()); got != "2026-12-22T02:57:12.951Z" {
		t.Errorf("time became %s", got)
	}
}

func TestParseRejects(t *testing.T) {
	for _, raw := range []string{
		"", "just text", "T\n\nid: a893fe04f05c4ee0bc9fa44e5f04d479",
		"T\n\nid: ../../etc/passwd\ntype_: 1", "T\n\nid: a893fe04f05c4ee0bc9fa44e5f04d479\nbroken\ntype_: 1",
	} {
		if it, err := Parse(raw); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", raw, it)
		}
	}
}

func TestTouchMovesForward(t *testing.T) {
	n := NewNote(NewID(), "", "t", "", false)
	future := n.Updated() + 3600_000
	n.Set("updated_time", FormatTime(future))
	n.Touch(true)
	if n.Updated() != future+1 {
		t.Errorf("updated_time went from %d to %d", future, n.Updated())
	}
}

func TestMerge(t *testing.T) {
	base := NewNote(NewID(), "", "title", "body", true)
	edit := func(f func(*Item)) *Item { c := base.Clone(); f(c); c.Touch(true); return c }

	m, conflict := Merge(base,
		edit(func(i *Item) { i.Set("todo_completed", "5") }),
		edit(func(i *Item) { i.Body = "new"; i.Set("from_the_future", "x") }))
	if conflict || m.Body != "new" || m.Get("todo_completed") != "5" || m.Get("from_the_future") != "x" {
		t.Errorf("independent edits: conflict=%v %+v", conflict, m)
	}
	m, conflict = Merge(base, edit(func(i *Item) { i.Title = "mine" }), edit(func(i *Item) { i.Body = "theirs" }))
	if conflict || m.Title != "mine" || m.Body != "theirs" {
		t.Errorf("title and body edits: conflict=%v %+v", conflict, m)
	}
	if _, conflict = Merge(base, edit(func(i *Item) { i.Body = "mine" }), edit(func(i *Item) { i.Body = "theirs" })); !conflict {
		t.Error("different body edits didn't conflict")
	}
	if _, conflict = Merge(base, edit(func(i *Item) { i.Body = "same" }), edit(func(i *Item) { i.Body = "same" })); conflict {
		t.Error("identical edits conflicted")
	}
}
