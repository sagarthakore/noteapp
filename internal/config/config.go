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

const (
	appName         = "noteapp"
	serverEnvVar    = "NOTEAPP_SERVER"
	emailEnvVar     = "NOTEAPP_EMAIL"
	passwordEnvVar  = "NOTEAPP_PASSWORD"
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
	if v := os.Getenv(serverEnvVar); v != "" {
		cfg.ServerURL = v
	}
	if v := os.Getenv(emailEnvVar); v != "" {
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

var (
	builtinEditorLine = regexp.MustCompile(`(?m)^[ \t]*builtin_editor[ \t]*=[^\r\n]*`)
	editorLine        = regexp.MustCompile(`(?m)^[ \t]*editor[ \t]*=[^\r\n]*(\r?\n|$)`)
)

// SaveBuiltinEditor changes only that setting in the file at path, keeping
// everything else in it, comments included.
func SaveBuiltinEditor(path string, on bool) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	text, line := string(data), fmt.Sprintf("builtin_editor = %t", on)
	if at := builtinEditorLine.FindStringIndex(text); at != nil {
		text = text[:at[0]] + line + text[at[1]:]
	} else if at := editorLine.FindStringIndex(text); at != nil && strings.HasSuffix(text[:at[1]], "\n") {
		text = text[:at[1]] + line + "\n" + text[at[1]:]
	} else {
		text = line + "\n" + text
	}
	var check Config
	if _, err := toml.Decode(text, &check); err != nil || check.BuiltinEditor != on {
		return fmt.Errorf("couldn't change builtin_editor in %s; edit it there", path)
	}
	return os.WriteFile(path, []byte(text), 0o600)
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
	if v := os.Getenv(passwordEnvVar); v != "" {
		return v, nil
	}
	if c.Password != "" {
		return c.Password, nil
	}
	pw, err := keyring.Get(appName, c.account())
	if errors.Is(err, keyring.ErrNotFound) {
		return "", fmt.Errorf("no password stored for %s; run `noteapp --setup` or set %s", c.account(), passwordEnvVar)
	}
	if err != nil {
		return "", fmt.Errorf("reading password from OS keyring: %w (set %s instead)", err, passwordEnvVar)
	}
	return pw, nil
}

// StorePassword saves the password in the OS keyring.
func (c *Config) StorePassword(pw string) error { return keyring.Set(appName, c.account(), pw) }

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
