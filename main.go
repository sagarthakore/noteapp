// Command noteapp is a terminal client for notes kept on a Joplin Server.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/sagarthakore/noteapp/internal/config"
	"github.com/sagarthakore/noteapp/internal/joplin"
	"github.com/sagarthakore/noteapp/internal/store"
	"github.com/sagarthakore/noteapp/internal/syncer"
	"github.com/sagarthakore/noteapp/internal/ui"
)

// version is set by release builds (-ldflags "-X main.version=...").
var version = "dev"

func appVersion() string {
	if bi, ok := debug.ReadBuildInfo(); version == "dev" && ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "noteapp:", err)
		os.Exit(1)
	}
}

func run() error {
	setup := flag.Bool("setup", false, "start with the server and account form")
	syncOnly := flag.Bool("sync", false, "sync once, print what changed and exit")
	reset := flag.Bool("reset", false, "delete the local copy of the notes, to download everything again")
	cfgPath := flag.String("config", "", "path to config file (default: OS config dir)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("noteapp", appVersion())
		return nil
	}
	path := *cfgPath
	if path == "" {
		p, err := config.DefaultPath()
		if err != nil {
			return err
		}
		path = p
	}
	cfg, err := config.Load(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	a := &app{cfg: cfg, path: path}
	opts := ui.AppOptions{Connect: a.connect, OpenForm: *setup, OpaqueBackground: cfg.OpaqueBackground}
	if cfg.Configured() {
		db := a.db(cfg)
		st, err := store.Open(db)
		if err != nil {
			return err
		}
		a.store = st
		defer func() { a.store.Close() }()
		if *reset {
			return runReset(st, db)
		}
		password, err := cfg.ResolvePassword()
		if *syncOnly {
			if err != nil {
				return err
			}
			return syncOnce(syncer.New(newClient(cfg, password), st), st)
		}
		main := a.session(newClient(cfg, password), st)
		if err != nil {
			opts.Problem = needPassword(err)
			main.Sync = func(context.Context, syncer.Progress) (syncer.Result, error) {
				return syncer.Result{}, ui.ErrPasswordNeeded
			}
		}
		opts.Main = &main
	} else if *syncOnly || *reset {
		return errors.New("no account is set up yet; run noteapp first")
	}
	opts.Account = accountInfo(cfg)

	program := ui.NewApp(opts)
	_, err = tea.NewProgram(program, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	program.Close()
	if err != nil {
		return err
	}
	// Logging in to an account may still be finishing.
	a.mu.Lock()
	defer a.mu.Unlock()
	last := program.Session()
	if last == nil {
		return nil
	}
	if n := last.Store.Pending(); n > 0 && last.Store.State().ReadOnly == "" {
		fmt.Printf("Sending %d change(s) to the server… ", n)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := last.Sync(ctx, nil); err != nil {
			fmt.Printf("not now (%v).\nThey are saved on this computer and will be sent next time.\n", err)
		} else {
			fmt.Println("done.")
		}
	}
	return nil
}

// app connects the UI to the config file, the keyring and the notes of the
// account in use.
type app struct {
	path string

	mu    sync.Mutex
	cfg   *config.Config
	store *store.Store
}

func (a *app) db(cfg *config.Config) string { return filepath.Join(cfg.DataDir(a.path), "notes.db") }

func newClient(cfg *config.Config, password string) *joplin.Client {
	return joplin.NewClient(cfg.ServerURL, cfg.Email, password, joplin.Options{InsecureSkipVerify: cfg.InsecureSkipVerify})
}

func accountInfo(cfg *config.Config) ui.AccountInfo {
	env := config.EnvOverrides()
	info := ui.AccountInfo{URL: cfg.ServerURL, Email: cfg.Email, InsecureTLS: cfg.InsecureSkipVerify}
	if env.ServerURL {
		info.URLEnv = config.ServerEnvVar
	}
	if env.Email {
		info.EmailEnv = config.EmailEnvVar
	}
	if env.Password {
		info.PasswordEnv = config.PasswordEnvVar
	}
	return info
}

// session sets up the UI for the account in a.cfg.
func (a *app) session(client *joplin.Client, st *store.Store) ui.Options {
	cfg := a.cfg
	dir := cfg.DataDir(a.path)
	opts := ui.Options{
		Store: st, Sync: syncer.New(client, st).Sync, Download: client.Download,
		Label:    cfg.Email + " @ " + hostOf(cfg.ServerURL),
		DraftDir: filepath.Join(dir, "drafts"), FilesDir: filepath.Join(dir, "files"),
		Interval: cfg.Interval(), OpaqueBackground: cfg.OpaqueBackground,
		BuiltinEditor: cfg.BuiltinEditor,
		SaveBuiltinEditor: func(on bool) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.cfg.BuiltinEditor = on
			return config.SaveBuiltinEditor(a.path, on)
		},
	}
	var err error
	if opts.Editor, err = cfg.EditorCommand(); err != nil {
		opts.BuiltinEditor = true
	}
	if left, _ := filepath.Glob(filepath.Join(opts.DraftDir, "*.md")); len(left) > 0 {
		opts.Notice = "an edit was cut short; its text is in " + left[0] + " (delete the file to hide this)"
	}
	return opts
}

// needPassword makes the UI ask for a password that couldn't be looked up, and
// say why unless there simply is none.
func needPassword(err error) error {
	if errors.Is(err, config.ErrNoPassword) {
		return ui.ErrPasswordNeeded
	}
	return fmt.Errorf("%w: %w", ui.ErrPasswordNeeded, err)
}

// connect logs in to the account from the form. Only once that works is
// anything saved: the address and email in the config file, the password in
// the OS keyring.
func (a *app) connect(ctx context.Context, s ui.AccountSettings) (ui.Connection, error) {
	fail := func(err error) (ui.Connection, error) { return ui.Connection{}, err }
	url, err := joplin.Find(ctx, s.URL, joplin.Options{InsecureSkipVerify: s.InsecureTLS})
	if err != nil {
		return fail(err)
	}
	a.mu.Lock()
	old := a.cfg
	next := *old
	a.mu.Unlock()
	next.ServerURL, next.Email, next.InsecureSkipVerify = url, s.Email, s.InsecureTLS
	same := next.DataDir(a.path) == old.DataDir(a.path)
	plain := same && old.Password != "" // kept in the config file by choice
	if !same {
		next.Password = "" // never send one account's password to another server
	}
	password := s.Password
	if password == "" {
		if password, err = next.ResolvePassword(); err != nil {
			return fail(needPassword(err))
		}
	}
	client := newClient(&next, password)
	if err := client.Login(ctx); err != nil {
		return fail(err)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	next.BuiltinEditor = a.cfg.BuiltinEditor
	st := a.store
	if st == nil || !same {
		if st, err = store.Open(a.db(&next)); err != nil {
			return fail(err)
		}
	}
	conn := ui.Connection{}
	if !config.EnvOverrides().Password {
		next.Password = ""
		if err := next.StorePassword(password); err != nil && plain {
			next.Password = password
		} else if err != nil {
			conn.KeyringErr = err
			conn.SavePlaintext = func() error {
				a.mu.Lock()
				defer a.mu.Unlock()
				a.cfg.Password = password
				return a.cfg.SaveAccount(a.path)
			}
		}
	}
	if err := next.SaveAccount(a.path); err != nil {
		if st != a.store {
			st.Close()
		}
		return fail(err)
	}
	a.cfg, a.store = &next, st
	conn.Options, conn.Account = a.session(client, st), accountInfo(&next)
	return conn, nil
}

func syncOnce(s *syncer.Syncer, st *store.Store) error {
	res, err := s.Sync(context.Background(), nil)
	if err != nil {
		return err
	}
	fmt.Printf("%d downloaded, %d uploaded, %d conflicts\n", res.Downloaded, res.Uploaded, res.Conflicts)
	for _, e := range res.Skipped {
		fmt.Fprintln(os.Stderr, "skipped:", e)
	}
	if r := st.State().ReadOnly; r != "" {
		fmt.Println("read-only:", r)
	}
	return nil
}

func runReset(st *store.Store, db string) error {
	if n := st.Pending(); n > 0 {
		in := bufio.NewReader(os.Stdin)
		if !confirm(in, fmt.Sprintf("%d change(s) haven't reached the server and will be lost. Delete anyway?", n), false) {
			return errors.New("canceled")
		}
	}
	st.Close()
	if err := os.Remove(db); err != nil {
		return err
	}
	fmt.Println("Local copy deleted. The notes on the server are untouched.")
	return nil
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host
}

func confirm(in *bufio.Reader, question string, def bool) bool {
	hint := "y/N"
	if def {
		hint = "Y/n"
	}
	fmt.Printf("%s [%s]: ", question, hint)
	line, err := in.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	case "n", "no":
		return false
	}
	return def && err == nil
}
