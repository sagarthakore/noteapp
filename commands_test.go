package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/sagarthakore/noteapp/internal/cli"
	"github.com/sagarthakore/noteapp/internal/config"
	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
)

// TestCommands runs commands against a server with one notebook, with the app
// closed and open.
func TestCommands(t *testing.T) {
	for _, v := range []string{config.ServerEnvVar, config.EmailEnvVar, config.PasswordEnvVar} {
		t.Setenv(v, "")
	}
	keyring.MockInit()

	home := joplin.NewFolder("", "", "Home")
	var mu sync.Mutex
	logins := 0
	files := map[string]string{"info.json": `{"version":3}`, joplin.ItemName(home.ID()): home.Serialize()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		name, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/items/root:/"), ":")
		switch {
		case r.URL.Path == "/api/sessions":
			logins++
			_, _ = io.WriteString(w, `{"id":"session"}`)
		case r.Header.Get("X-API-AUTH") != "session":
			w.WriteHeader(403)
		case strings.HasSuffix(r.URL.Path, "/delta"):
			d := joplin.Delta{Cursor: "1", Items: []joplin.Change{}}
			if r.URL.Query().Get("cursor") == "" {
				d.Items = append(d.Items, joplin.Change{Name: joplin.ItemName(home.ID()), Type: 1, Updated: home.Updated()})
			}
			_ = json.NewEncoder(w).Encode(d)
		case r.Method == http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			files[name] = string(body)
			_, _ = io.WriteString(w, "{}")
		case files[name] == "":
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"error":"Not found"}`)
		default:
			_, _ = io.WriteString(w, files[name])
		}
	}))
	defer srv.Close()
	onServer := func(text string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, f := range files {
			if strings.Contains(f, text) {
				return true
			}
		}
		return false
	}

	dir, err := os.MkdirTemp("", "na") // socket paths have to be short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	cfg := &config.Config{ServerURL: srv.URL, Email: "a@x"}
	if err := cfg.StorePassword("pw"); err != nil {
		t.Fatal(err)
	}
	a := &app{cfg: cfg, path: filepath.Join(dir, "config.toml")}
	run := func(args ...string) string {
		t.Helper()
		var out, warnings bytes.Buffer
		if err := a.command(cli.Request{Args: args}, &out, &warnings); err != nil || warnings.Len() > 0 {
			t.Fatalf("%q: %v %s", args, err, &warnings)
		}
		return out.String()
	}

	run("create", "-title", "Closed", "-notebook", "Home", "-body", "made while closed")
	run("edit", "Closed", "-append", "added while closed")
	if !onServer("made while closed\nadded while closed") {
		t.Error("the note isn't on the server")
	}
	if logins != 1 {
		t.Errorf("%d logins for 2 commands", logins)
	}

	st, err := store.Open(a.db(cfg))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	main := a.session(newClient(cfg, "pw"), st)
	if _, err := main.Sync(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	a.serve(cfg, main)
	defer func() { a.commands.Close() }()
	run("edit", "Closed", "-title", "Open")
	if notes := st.Notes(); len(notes) != 1 || notes[0].Title != "Open" {
		t.Error("the open app doesn't have the change")
	}
	if !onServer("Open\n\nmade while closed") {
		t.Error("the change isn't on the server")
	}
	if out := run("search", "added"); !strings.Contains(out, "Open  in Home") {
		t.Errorf("search: %q", out)
	}
}
