// Package config loads and saves noteapp's settings and resolves the server
// password from the environment, the config file or the OS keyring.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/zalando/go-keyring"
)

// Environment variables that override the config file.
const (
	ServerEnvVar   = "NOTEAPP_SERVER"
	EmailEnvVar    = "NOTEAPP_EMAIL"
	PasswordEnvVar = "NOTEAPP_PASSWORD"
)

// ErrNoPassword means no password is saved for the account.
var ErrNoPassword = errors.New("no password saved")

const (
	appName         = "noteapp"
	defaultInterval = 60
	minInterval     = 10
	fileHeader      = "# noteapp configuration - see config.example.toml for all options.\n\n"
)

// Config is the on-disk configuration.
type Config struct {
	ServerURL string `toml:"server_url"`
	Email     string `toml:"email"`
	// Password is optional; the OS keyring or NOTEAPP_PASSWORD is preferred.
	Password string `toml:"password,omitempty"`
	// Editor opens notes for editing; empty uses $VISUAL or $EDITOR.
	Editor string `toml:"editor"`
	// BuiltinEditor edits notes inside the app instead of with Editor.
	BuiltinEditor bool `toml:"builtin_editor"`
	// SyncInterval is the number of seconds between background syncs.
	SyncInterval int `toml:"sync_interval"`
	// InsecureSkipVerify disables TLS verification (self-signed certs).
	InsecureSkipVerify bool `toml:"insecure_skip_verify"`
	// OpaqueBackground paints the Catppuccin Mocha background colors instead
	// of letting the terminal's own (possibly translucent) background show.
	OpaqueBackground bool `toml:"opaque_background"`
}

// DefaultPath returns the platform config location.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, appName, "config.toml"), nil
}

// Load reads the config at path. A missing file yields defaults and
// os.ErrNotExist. Environment variables override file values.
func Load(path string) (*Config, error) {
	cfg := &Config{SyncInterval: defaultInterval}
	_, err := toml.DecodeFile(path, cfg)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if v := os.Getenv(ServerEnvVar); v != "" {
		cfg.ServerURL = v
	}
	if v := os.Getenv(EmailEnvVar); v != "" {
		cfg.Email = v
	}
	cfg.normalize()
	return cfg, err
}

func (c *Config) normalize() {
	c.ServerURL = strings.TrimRight(strings.TrimSpace(c.ServerURL), "/")
	c.Email = strings.TrimSpace(c.Email)
	if c.SyncInterval <= 0 {
		c.SyncInterval = defaultInterval
	}
	c.SyncInterval = max(minInterval, c.SyncInterval)
}

// Configured reports whether a server has been set up.
func (c *Config) Configured() bool { return c.ServerURL != "" && c.Email != "" }

// Interval is the time between background syncs.
func (c *Config) Interval() time.Duration { return time.Duration(c.SyncInterval) * time.Second }

// Save writes the config to path, creating the directory if needed.
func (c *Config) Save(path string) error {
	c.normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString(fileHeader)
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o600)
}

// SaveBuiltinEditor changes only that setting in the file at path.
func SaveBuiltinEditor(path string, on bool) error {
	return change(path, []setting{{"builtin_editor", on, "editor"}},
		func(c *Config) bool { return c.BuiltinEditor == on })
}

// SaveAccount writes the server and login to the file at path, creating it if
// needed and otherwise leaving everything else in it alone. Values that come
// from the environment are not written.
func (c *Config) SaveAccount(path string) error {
	c.normalize()
	env := EnvOverrides()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		file := *c
		if env.ServerURL {
			file.ServerURL = ""
		}
		if env.Email {
			file.Email = ""
		}
		return file.Save(path)
	}
	set := []setting{{"insecure_skip_verify", c.InsecureSkipVerify, ""}}
	if c.Password != "" {
		set = append(set, setting{"password", c.Password, "email"})
	} else {
		set = append(set, setting{"password", nil, ""})
	}
	if !env.Email {
		set = append(set, setting{"email", c.Email, "server_url"})
	}
	if !env.ServerURL {
		set = append(set, setting{"server_url", c.ServerURL, ""})
	}
	return change(path, set, func(f *Config) bool {
		return f.InsecureSkipVerify == c.InsecureSkipVerify && f.Password == c.Password &&
			(env.Email || f.Email == c.Email) && (env.ServerURL || f.ServerURL == c.ServerURL)
	})
}

// setting is a value to write to the config file, nil to remove it. A new one
// goes below the line of the setting named by after, or else to the top.
type setting struct {
	key   string
	value any
	after string
}

// change edits single lines of the config file, keeping everything else in
// it, comments included. ok checks the result before it is written.
func change(path string, set []setting, ok func(*Config) bool) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	text := string(data)
	find := func(key string) []int {
		return regexp.MustCompile(`(?m)^[ \t]*` + key + `[ \t]*=[^\r\n]*(\r?\n|$)`).FindStringIndex(text)
	}
	for _, s := range set {
		at := find(s.key)
		if s.value == nil {
			if at != nil {
				text = text[:at[0]] + text[at[1]:]
			}
			continue
		}
		var line bytes.Buffer
		if err := toml.NewEncoder(&line).Encode(map[string]any{s.key: s.value}); err != nil {
			return err
		}
		if at == nil {
			at = []int{0, 0}
			if s.after != "" {
				if a := find(s.after); a != nil && strings.HasSuffix(text[:a[1]], "\n") {
					at = []int{a[1], a[1]}
				}
			}
			text = text[:at[0]] + line.String() + text[at[0]:]
			continue
		}
		end := text[at[0]:at[1]]
		end = end[len(strings.TrimRight(end, "\r\n")):]
		text = text[:at[0]] + strings.TrimRight(line.String(), "\n") + end + text[at[1]:]
	}
	var check Config
	if _, err := toml.Decode(text, &check); err != nil || !ok(&check) {
		return fmt.Errorf("couldn't change the settings in %s; edit it there", path)
	}
	return os.WriteFile(path, []byte(text), 0o600)
}

// Overrides tells which settings come from environment variables; those can't
// be changed in the app.
type Overrides struct{ ServerURL, Email, Password bool }

// EnvOverrides reports the environment variables that are set.
func EnvOverrides() Overrides {
	return Overrides{
		ServerURL: os.Getenv(ServerEnvVar) != "", Email: os.Getenv(EmailEnvVar) != "",
		Password: os.Getenv(PasswordEnvVar) != "",
	}
}

func (c *Config) account() string { return c.Email + "@" + c.ServerURL }

// DataDir is where the local copy of this account's notes lives, next to the
// config file. Each account has its own, so switching never mixes notes.
func (c *Config) DataDir(configPath string) string {
	sum := sha256.Sum256([]byte(c.account()))
	return filepath.Join(filepath.Dir(configPath), "accounts", hex.EncodeToString(sum[:8]))
}

// ResolvePassword returns the password from, in order: NOTEAPP_PASSWORD, the
// config file, the OS keyring.
func (c *Config) ResolvePassword() (string, error) {
	if v := os.Getenv(PasswordEnvVar); v != "" {
		return v, nil
	}
	if c.Password != "" {
		return c.Password, nil
	}
	pw, err := keyring.Get(appName, c.account())
	if errors.Is(err, keyring.ErrNotFound) {
		return "", fmt.Errorf("%w for %s; run `noteapp --setup` or set %s", ErrNoPassword, c.account(), PasswordEnvVar)
	}
	if err != nil {
		return "", fmt.Errorf("reading password from OS keyring: %w (set %s instead)", err, PasswordEnvVar)
	}
	return pw, nil
}

// StorePassword saves the password in the OS keyring.
func (c *Config) StorePassword(pw string) error { return keyring.Set(appName, c.account(), pw) }

// Session returns the server session kept from an earlier command, or "".
func (c *Config) Session() string {
	s, _ := keyring.Get(appName, "session:"+c.account())
	return s
}

// StoreSession keeps a session in the OS keyring for the next command: the
// server only allows a few logins a minute.
func (c *Config) StoreSession(session string) error {
	return keyring.Set(appName, "session:"+c.account(), session)
}

// EditorCommand returns the command that edits a file passed as its last
// argument.
func (c *Config) EditorCommand() ([]string, error) {
	for _, v := range []string{c.Editor, os.Getenv("VISUAL"), os.Getenv("EDITOR")} {
		if args := strings.Fields(v); len(args) > 0 {
			return waiting(args), nil
		}
	}
	candidates := []string{"nvim", "vim", "nano", "vi"}
	if runtime.GOOS == "windows" {
		candidates = []string{"nvim", "vim", "notepad"}
	}
	for _, name := range candidates {
		if _, err := exec.LookPath(name); err == nil {
			return []string{name}, nil
		}
	}
	return nil, errors.New("no editor found; set `editor` in the config file or $EDITOR")
}

// waiting adds the flag that makes graphical editors return only once the
// file is closed. Without it the note would be read back before it's edited.
func waiting(args []string) []string {
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(args[0])), ".exe")
	switch name {
	case "code", "code-insiders", "cursor", "zed", "subl":
		for _, a := range args[1:] {
			if a == "--wait" || a == "-w" {
				return args
			}
		}
		return append(args, "--wait")
	}
	return args
}
