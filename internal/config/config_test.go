package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestSaveAndLoad(t *testing.T) {
	for _, v := range []string{ServerEnvVar, EmailEnvVar, PasswordEnvVar} {
		t.Setenv(v, "")
	}
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	cfg, err := Load(path)
	if !errors.Is(err, os.ErrNotExist) || cfg.Configured() || cfg.SyncInterval != defaultInterval {
		t.Fatalf("missing file: %+v, %v", cfg, err)
	}
	cfg.ServerURL, cfg.Email, cfg.SyncInterval = "https://notes.example.com/ ", "me@example.com", 1
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got.ServerURL != "https://notes.example.com" || got.SyncInterval != minInterval || !got.Configured() {
		t.Fatalf("got %+v, %v", got, err)
	}
	// Windows has no such permissions; there the user's folder is private.
	if fi, _ := os.Stat(path); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("config is %v", fi.Mode())
	}
	other := *got
	other.Email = "you@example.com"
	if got.DataDir(path) == other.DataDir(path) {
		t.Error("two accounts share a data directory")
	}
	t.Setenv(ServerEnvVar, "http://other:1")
	t.Setenv(PasswordEnvVar, "pw")
	got, _ = Load(path)
	if pw, err := got.ResolvePassword(); got.ServerURL != "http://other:1" || pw != "pw" || err != nil {
		t.Errorf("environment ignored: %+v %q %v", got, pw, err)
	}
}

func TestSaveBuiltinEditor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, c := range []struct {
		before string
		on     bool
		after  string
	}{
		{"", true, "builtin_editor = true\n"},
		{"# mine\neditor = \"vim\"\n# more\nemail = \"a\"\n", true, "# mine\neditor = \"vim\"\nbuiltin_editor = true\n# more\nemail = \"a\"\n"},
		{"email = \"a\"\r\nbuiltin_editor = true # nice\r\neditor = \"\"\r\n", false, "email = \"a\"\r\nbuiltin_editor = false\r\neditor = \"\"\r\n"},
	} {
		if err := os.WriteFile(path, []byte(c.before), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := SaveBuiltinEditor(path, c.on); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != c.after {
			t.Errorf("%q became %q", c.before, got)
		}
		if cfg, err := Load(path); err != nil || cfg.BuiltinEditor != c.on {
			t.Errorf("loaded %+v, %v", cfg, err)
		}
	}
	broken := "email = \n"
	_ = os.WriteFile(path, []byte(broken), 0o600)
	if err := SaveBuiltinEditor(path, true); err == nil {
		t.Error("no error for a broken file")
	}
	if got, _ := os.ReadFile(path); string(got) != broken {
		t.Errorf("broken file was changed to %q", got)
	}
}

func TestSaveAccount(t *testing.T) {
	for _, v := range []string{ServerEnvVar, EmailEnvVar, PasswordEnvVar} {
		t.Setenv(v, "")
	}
	path := filepath.Join(t.TempDir(), "new", "config.toml")
	c := &Config{ServerURL: "https://a.example/", Email: "a@example.com", Password: `p"w\\`, BuiltinEditor: true}
	read := func() string { data, _ := os.ReadFile(path); return string(data) }
	save := func() {
		t.Helper()
		if err := c.SaveAccount(path); err != nil {
			t.Fatal(err)
		}
	}
	save() // creates it
	if got, err := Load(path); err != nil || got.ServerURL != "https://a.example" || got.Password != c.Password || !got.BuiltinEditor {
		t.Fatalf("%+v, %v", got, err)
	}

	before := "# my notes server\r\nserver_url = \"x\"\r\nemail = \"y\"\r\npassword = \"z\"\r\n# keep\r\nsync_interval = 99\r\ninsecure_skip_verify = true"
	_ = os.WriteFile(path, []byte(before), 0o600)
	c.Password = ""
	save()
	want := "# my notes server\r\nserver_url = \"https://a.example\"\r\nemail = \"a@example.com\"\r\n# keep\r\nsync_interval = 99\r\ninsecure_skip_verify = false"
	if got := read(); got != want {
		t.Errorf("got %q", got)
	}

	_ = os.WriteFile(path, []byte("sync_interval = 99\n"), 0o600)
	t.Setenv(EmailEnvVar, "env@example.com")
	save()
	if got := read(); got != "server_url = \"https://a.example\"\ninsecure_skip_verify = false\nsync_interval = 99\n" {
		t.Errorf("got %q", got)
	}
}

func TestEditorCommand(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "vim -n")
	for editor, want := range map[string][]string{
		"": {"vim", "-n"}, "code": {"code", "--wait"}, "/usr/local/bin/code -w": {"/usr/local/bin/code", "-w"}, "hx": {"hx"},
	} {
		if got, err := (&Config{Editor: editor}).EditorCommand(); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("editor %q: %v, %v", editor, got, err)
		}
	}
}
