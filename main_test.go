package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/sagarthakore/noteapp/internal/config"
	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/ui"
)

// server accepts any email with the password "pw-" + email, and notes the
// passwords it was sent.
func server(t *testing.T, seen *[]string) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		case "/api/sessions":
			var in struct{ Email, Password string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			*seen = append(*seen, in.Password)
			if in.Password != "pw-"+in.Email {
				w.WriteHeader(403)
				_, _ = io.WriteString(w, `{"error":"Invalid username or password"}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"session"}`)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestConnect(t *testing.T) {
	for _, v := range []string{config.ServerEnvVar, config.EmailEnvVar, config.PasswordEnvVar} {
		t.Setenv(v, "")
	}
	keyring.MockInit()
	var seen, seenElsewhere []string
	here, elsewhere := server(t, &seen), server(t, &seenElsewhere)
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg, _ := config.Load(path)
	a := &app{cfg: cfg, path: path}
	t.Cleanup(func() {
		if a.store != nil {
			a.store.Close()
		}
	})
	connect := func(url, email, password string) (ui.Connection, error) {
		return a.connect(context.Background(), ui.AccountSettings{URL: url, Email: email, Password: password})
	}
	saved := func() *config.Config { c, _ := config.Load(path); return c }

	if _, err := connect(here, "a@x", "wrong"); joplin.Diagnose(err) != joplin.ProblemLogin {
		t.Errorf("wrong password: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || a.store != nil {
		t.Error("a failed login saved something")
	}

	_, bare, _ := strings.Cut(here, "://")
	first, err := connect(bare, "a@x", "pw-a@x")
	if err != nil {
		t.Fatal(err)
	}
	if c := saved(); c.ServerURL != here || c.Email != "a@x" || c.Password != "" || first.Account.URL != here {
		t.Errorf("saved %+v", c)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "pw-a@x") {
		t.Error("the password is in the config file")
	}

	// The saved password works for this account, and is sent nowhere else.
	again, err := connect(here, "a@x", "")
	if err != nil || again.Options.Store != first.Options.Store {
		t.Errorf("logging in again: %v", err)
	}
	if _, err := connect(elsewhere, "a@x", ""); !errors.Is(err, ui.ErrPasswordNeeded) || len(seenElsewhere) != 0 {
		t.Errorf("another server got %v, %v", seenElsewhere, err)
	}

	// Another user has their own notes; the way back needs no password.
	other, err := connect(here, "b@x", "pw-b@x")
	if err != nil || other.Options.Store == first.Options.Store || saved().Email != "b@x" {
		t.Fatalf("switching: %v, saved %+v", err, saved())
	}
	first.Options.Store.Close() // as the UI does
	back, err := connect(here, "a@x", "")
	if err != nil || saved().Email != "a@x" {
		t.Fatalf("switching back: %v", err)
	}
	other.Options.Store.Close()

	// A setting changed in the app survives switching.
	if err := back.Options.SaveBuiltinEditor(true); err != nil {
		t.Fatal(err)
	}
	if c, err := connect(here, "a@x", ""); err != nil || !c.Options.BuiltinEditor || !saved().BuiltinEditor {
		t.Errorf("editor setting lost: %v", err)
	}

	keyring.MockInitWithError(errors.New("no keyring"))
	c, err := connect(here, "a@x", "pw-a@x")
	if err != nil || c.KeyringErr == nil || saved().Password != "" {
		t.Fatalf("without a keyring: %v, %v", err, c.KeyringErr)
	}
	if _, err := connect(here, "a@x", ""); !errors.Is(err, ui.ErrPasswordNeeded) {
		t.Errorf("the password isn't asked for: %v", err)
	}
	if err := c.SavePlaintext(); err != nil || saved().Password != "pw-a@x" {
		t.Errorf("not saved as plain text: %v", err)
	}
	if c, err := connect(here, "a@x", ""); err != nil || c.KeyringErr != nil || saved().Password != "pw-a@x" {
		t.Errorf("with a plain text password: %v, %v", err, c.KeyringErr)
	}
}
