package ui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
	"github.com/sagarthakore/noteapp/internal/syncer"
)

// fakeAccounts answers Connect with the errors in turn, then with success.
type fakeAccounts struct {
	t     *testing.T
	errs  []error
	calls []AccountSettings
	conn  Connection
}

func (f *fakeAccounts) connect(_ context.Context, s AccountSettings) (Connection, error) {
	f.calls = append(f.calls, s)
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		return Connection{}, err
	}
	c := f.conn
	c.Account = AccountInfo{URL: "https://" + strings.TrimPrefix(s.URL, "https://"), Email: s.Email}
	if c.Options.Store == nil {
		st, err := store.Open(filepath.Join(f.t.TempDir(), "notes.db"))
		must(f.t, err)
		f.t.Cleanup(func() { st.Close() })
		c.Options = Options{Store: st, Label: s.Email + " @ x"}
	}
	return c, nil
}

// send delivers a message, and what connecting leads to.
func send(a *App, msg tea.Msg) {
	_, cmd := a.Update(msg)
	var run func(tea.Cmd)
	run = func(c tea.Cmd) {
		if c == nil {
			return
		}
		done := make(chan tea.Msg, 1)
		go func() { done <- c() }()
		select {
		case m := <-done:
			switch m := m.(type) {
			case tea.BatchMsg:
				for _, c := range m {
					run(c)
				}
			case connectedMsg, openAccountMsg:
				send(a, m)
			}
		case <-time.After(20 * time.Millisecond): // a timer
		}
	}
	run(cmd)
}

func typeIn(a *App, keys ...string) {
	named := map[string]tea.KeyType{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "tab": tea.KeyTab, "up": tea.KeyUp, "down": tea.KeyDown, "ctrl+u": tea.KeyCtrlU}
	for _, k := range keys {
		if t, ok := named[k]; ok {
			send(a, tea.KeyMsg{Type: t})
			continue
		}
		send(a, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
	}
}

func appView(a *App) string { return ansi.Strip(a.View()) }

func TestFirstRun(t *testing.T) {
	f := &fakeAccounts{t: t, errs: []error{&joplin.APIError{Status: 403, Message: "Invalid username or password"}}}
	a := NewApp(AppOptions{Connect: f.connect})
	a.Init()
	send(a, tea.WindowSizeMsg{Width: 100, Height: 30})
	if v := appView(a); !strings.Contains(v, "Welcome to noteapp") || !strings.Contains(v, "Address") {
		t.Fatalf("no form:\n%s", v)
	}
	typeIn(a, "enter")
	if a.form.problem != "Enter your server's address." {
		t.Errorf("problem %q", a.form.problem)
	}
	typeIn(a, "notes.example.com", "enter", "me@example.com", "enter", "hunter2")
	if v := appView(a); strings.Contains(v, "hunter2") || !strings.Contains(v, "•••••••") {
		t.Errorf("the password is readable:\n%s", v)
	}
	typeIn(a, "enter")
	fm := a.form
	if fm == nil || !strings.Contains(fm.problem, "refused the login") || fm.focus != fieldPassword ||
		fm.settings() != (AccountSettings{URL: "notes.example.com", Email: "me@example.com"}) {
		t.Fatalf("after a wrong password: %+v", fm)
	}
	typeIn(a, "correct", "enter")
	if a.form != nil || a.main == nil || f.calls[1].Password != "correct" || !strings.Contains(appView(a), "connected to notes.example.com") {
		t.Fatalf("not connected; calls %+v", f.calls)
	}
}

func TestSwitchAccount(t *testing.T) {
	first := sampleModel(t)
	opts := first.opts
	info := AccountInfo{URL: "https://home.example", Email: "alice@example.com"}
	f := &fakeAccounts{t: t}
	a := NewApp(AppOptions{Main: &opts, Account: info, Connect: f.connect})
	send(a, tea.WindowSizeMsg{Width: 120, Height: 40})
	if a.form != nil {
		t.Fatal("the form is open")
	}
	old := a.main
	press(old, "n", "Unsent", "enter")
	old.dialog, old.flash = nil, ""

	typeIn(a, "A")
	if v := appView(a); a.form == nil || !strings.Contains(v, "Server and account") || !strings.Contains(v, "alice@example.com") ||
		!strings.Contains(v, "leave blank to keep it") {
		t.Fatalf("no form:\n%s", v)
	}
	typeIn(a, "esc")
	if a.form != nil || a.main != old {
		t.Fatal("esc changed something")
	}

	// Logging in to the same account again keeps everything in place.
	f.conn.Options = Options{Store: opts.Store, Label: "alice"}
	typeIn(a, "A", "enter")
	if a.form != nil || a.main != old || old.opts.Label != "alice" || f.calls[0].Password != "" {
		t.Fatalf("form %v, calls %+v", a.form, f.calls)
	}

	f.conn = Connection{KeyringErr: errors.New("locked"), SavePlaintext: func() error { return errors.New("saved plain") }}
	typeIn(a, "A", "tab", "ctrl+u", "bob@example.com")
	if v := appView(a); !strings.Contains(v, "1 change hasn't reached home.example") || !strings.Contains(v, "stay on this computer") {
		t.Errorf("no word about the unsent change:\n%s", v)
	}
	typeIn(a, "enter")
	if a.main == old || a.form != nil || len(a.main.opts.Store.Notes()) != 0 || a.opts.Account.Email != "bob@example.com" {
		t.Fatal("not switched")
	}
	if old.ctx.Err() == nil || opts.Store.SetReadOnly("x") == nil {
		t.Error("the old account is still in use")
	}
	if a.main.width != 120 || !strings.Contains(appView(a), "plain text?") {
		t.Errorf("no question about the password:\n%s", appView(a))
	}
	typeIn(a, "y")
	if !strings.Contains(a.main.flash, "saved plain") {
		t.Errorf("flash %q", a.main.flash)
	}

	// What the old account still had going must not disturb the new one.
	if _, cmd := a.main.Update(tickMsg{old}); cmd != nil {
		t.Error("a second clock is ticking")
	}
	a.main.Update(syncDoneMsg{run: old.progress, err: errors.New("database not open")})
	if a.main.syncErr != nil {
		t.Error("the old account's sync error is shown")
	}
}

func TestExpiredLoginPointsToTheForm(t *testing.T) {
	m := sampleModel(t)
	m.opts.Sync = func(context.Context, syncer.Progress) (syncer.Result, error) {
		return syncer.Result{}, fmt.Errorf("login refused: %w", &joplin.APIError{Status: 403, Message: "no"})
	}
	m.Update(m.startSync()())
	if !strings.Contains(m.flash, "Press A") {
		t.Errorf("flash %q", m.flash)
	}
}

func TestCancelAndLockedFields(t *testing.T) {
	started := make(chan struct{})
	a := NewApp(AppOptions{
		Account: AccountInfo{URL: "https://env.example", URLEnv: "NOTEAPP_SERVER"},
		Connect: func(ctx context.Context, _ AccountSettings) (Connection, error) {
			close(started)
			<-ctx.Done()
			return Connection{}, ctx.Err()
		},
	})
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if a.form.focus != fieldEmail || !strings.Contains(appView(a), "set by NOTEAPP_SERVER") {
		t.Errorf("focus %d", a.form.focus)
	}
	typeIn(a, "up")
	if a.form.focus != fieldInsecure {
		t.Errorf("a locked field got the focus: %d", a.form.focus)
	}
	typeIn(a, "down", "me@x", "enter", "pw")
	_, cmd := a.Update(tea.KeyMsg{Type: tea.KeyEnter})
	result := make(chan tea.Msg, 1)
	go func() { result <- cmd().(tea.BatchMsg)[1]() }()
	<-started
	if !strings.Contains(appView(a), "Connecting") {
		t.Error("nothing shows that it is connecting")
	}
	a.Update(tea.KeyMsg{Type: tea.KeyEsc})
	a.Update(<-result)
	if a.form.testing || a.form.problem != "Canceled." || a.form.settings().Password != "pw" {
		t.Errorf("after canceling: %+v", a.form)
	}
}

func TestAccountFormFits(t *testing.T) {
	withTrueColor(t)
	opts := sampleModel(t).opts
	for _, main := range []*Options{nil, &opts} {
		for _, opaque := range []bool{false, true} {
			a := NewApp(AppOptions{Main: main, OpenForm: true, OpaqueBackground: opaque,
				Account: AccountInfo{URL: "https://a-very-long-host-name.somewhere.example.com:22300/joplin", Email: "somebody.with.a.long.address@example.com"}})
			for _, problem := range []string{"", "problem"} {
				if problem != "" {
					a.form.failed(strings.Repeat("a long explanation ", 8), errors.New(strings.Repeat("detail ", 30)), fieldURL)
				}
				for _, sz := range [][2]int{{130, 40}, {80, 24}, {60, 20}, {40, 24}, {40, 10}, {20, 5}} {
					a.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
					lines := strings.Split(a.View(), "\n")
					if len(lines) > sz[1] {
						t.Errorf("%v: %d lines", sz, len(lines))
					}
					for _, l := range lines {
						if w := ansi.StringWidth(l); w > max(sz[0], 30) {
							t.Errorf("%v: %d cells: %q", sz, w, ansi.Strip(l))
						}
					}
				}
			}
		}
	}
}
