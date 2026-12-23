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
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"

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
	setup := flag.Bool("setup", false, "(re)configure the Joplin Server connection and exit")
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
	if *setup || !cfg.Configured() {
		if err := runSetup(cfg, path); err != nil {
			return err
		}
		if *setup {
			return nil
		}
	}

	dir := cfg.DataDir(path)
	db := filepath.Join(dir, "notes.db")
	st, err := store.Open(db)
	if err != nil {
		return err
	}
	defer st.Close()
	if *reset {
		return runReset(st, db)
	}

	password, err := cfg.ResolvePassword()
	if err != nil {
		return err
	}
	client := newClient(cfg, password)
	sync := syncer.New(client, st)
	if *syncOnly {
		return syncOnce(sync, st)
	}

	opts := ui.Options{
		Store: st, Sync: sync.Sync, Download: client.Download,
		Label:    cfg.Email + " @ " + hostOf(cfg.ServerURL),
		DraftDir: filepath.Join(dir, "drafts"), FilesDir: filepath.Join(dir, "files"),
		Interval: cfg.Interval(), OpaqueBackground: cfg.OpaqueBackground,
	}
	opts.BuiltinEditor = cfg.BuiltinEditor
	opts.SaveBuiltinEditor = func(on bool) error { return config.SaveBuiltinEditor(path, on) }
	if opts.Editor, err = cfg.EditorCommand(); err != nil {
		opts.BuiltinEditor = true
	}
	if left, _ := filepath.Glob(filepath.Join(opts.DraftDir, "*.md")); len(left) > 0 {
		opts.Notice = "an edit was cut short; its text is in " + left[0] + " (delete the file to hide this)"
	}

	model := ui.New(opts)
	_, err = tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	model.Close()
	if err != nil {
		return err
	}
	if n := st.Pending(); n > 0 && st.State().ReadOnly == "" {
		fmt.Printf("Sending %d change(s) to the server… ", n)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := sync.Sync(ctx, nil); err != nil {
			fmt.Printf("not now (%v).\nThey are saved on this computer and will be sent next time.\n", err)
		} else {
			fmt.Println("done.")
		}
	}
	return nil
}

func newClient(cfg *config.Config, password string) *joplin.Client {
	return joplin.NewClient(cfg.ServerURL, cfg.Email, password, joplin.Options{InsecureSkipVerify: cfg.InsecureSkipVerify})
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

// runSetup asks for the connection details, tests them and saves them.
func runSetup(cfg *config.Config, path string) error {
	in := bufio.NewReader(os.Stdin)
	fmt.Println("noteapp setup: connect to your Joplin Server")
	fmt.Println()
	for {
		serverURL := prompt(in, "Server URL (e.g. https://notes.example.com)", cfg.ServerURL)
		if serverURL == "" {
			return errors.New("setup canceled")
		}
		if !strings.Contains(serverURL, "://") {
			serverURL = "https://" + serverURL
			fmt.Println("  no scheme given, using", serverURL)
		}
		cfg.ServerURL = strings.TrimRight(serverURL, "/")
		cfg.Email = prompt(in, "Email", cfg.Email)
		password, err := promptPassword(in, "Password")
		if err != nil {
			return err
		}

		fmt.Print("Testing connection… ")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err = newClient(cfg, password).Login(ctx)
		cancel()
		if err != nil {
			fmt.Println("failed")
			fmt.Println("  ", err)
			if !confirm(in, "Try again?", true) {
				return errors.New("setup canceled")
			}
			fmt.Println()
			continue
		}
		fmt.Println("ok")

		cfg.Password = ""
		if err := cfg.StorePassword(password); err != nil {
			fmt.Printf("Could not save the password to the OS keyring: %v\n", err)
			if confirm(in, "Store it in the config file in plain text instead?", false) {
				cfg.Password = password
			} else {
				fmt.Println("  OK. Set the NOTEAPP_PASSWORD environment variable before starting noteapp.")
			}
		} else {
			fmt.Println("Password saved to the OS keyring.")
		}
		if err := cfg.Save(path); err != nil {
			return fmt.Errorf("saving config: %w", err)
		}
		fmt.Println("Config saved to", path)
		return nil
	}
}

func prompt(in *bufio.Reader, label, def string) string {
	if def != "" {
		label += " [" + def + "]"
	}
	fmt.Print(label + ": ")
	line, _ := in.ReadString('\n')
	if line = strings.TrimSpace(line); line == "" {
		return def
	}
	return line
}

func promptPassword(in *bufio.Reader, label string) (string, error) {
	fmt.Printf("%s: ", label)
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	pw, err := term.ReadPassword(fd)
	fmt.Println()
	return string(pw), err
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
