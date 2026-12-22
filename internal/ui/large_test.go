package ui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
)

// BenchmarkLarge measures what a key press costs with 5,000 notes of 4 kB.
func BenchmarkLarge(b *testing.B) {
	path := filepath.Join(b.TempDir(), "notes.db")
	st, err := store.Open(path)
	if err != nil {
		b.Fatal(err)
	}
	f := joplin.NewFolder("", "", "F")
	batch := []store.Fetched{{ID: f.ID(), Item: f, Updated: 1}}
	text := strings.Repeat("Some *text* with a [link](https://example.com) in it.\n\n", 75)
	for i := range 5000 {
		n := joplin.NewNote(f.ID(), "", fmt.Sprint("Note ", i), text, false)
		batch = append(batch, store.Fetched{ID: n.ID(), Item: n, Updated: 1})
	}
	if err := st.Apply(batch, "c"); err != nil {
		b.Fatal(err)
	}
	_ = st.SetReadOnly("")
	st.Close()
	start := time.Now()
	if st, err = store.Open(path); err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	m := New(Options{Store: st, Label: "a @ b"})
	size(m, 140, 45)
	m.View()
	b.Logf("startup: %v", time.Since(start))
	b.Run("move", func(b *testing.B) {
		for b.Loop() {
			press(m, "j")
			m.View()
		}
	})
	b.Run("search", func(b *testing.B) {
		press(m, "/")
		for b.Loop() {
			press(m, "n")
			m.View()
		}
		press(m, "esc")
	})
	b.Run("edit", func(b *testing.B) {
		id := st.Notes()[0].ID()
		for i := 0; b.Loop(); i++ {
			_ = st.SetTitle(id, fmt.Sprint("t", i))
			m.refresh()
			m.View()
		}
	})
}
