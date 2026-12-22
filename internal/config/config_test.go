package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSaveAndLoad(t *testing.T) {
	for _, v := range []string{serverEnvVar, emailEnvVar, passwordEnvVar} {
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
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("config is %v", fi.Mode())
	}
	other := *got
	other.Email = "you@example.com"
	if got.DataDir(path) == other.DataDir(path) {
		t.Error("two accounts share a data directory")
	}
	t.Setenv(serverEnvVar, "http://other:1")
	t.Setenv(passwordEnvVar, "pw")
	got, _ = Load(path)
	if pw, err := got.ResolvePassword(); got.ServerURL != "http://other:1" || pw != "pw" || err != nil {
		t.Errorf("environment ignored: %+v %q %v", got, pw, err)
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
