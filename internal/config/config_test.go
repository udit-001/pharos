package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/udit-001/pharos/internal/testenv"
)

func TestSaveLoadRoundtrip(t *testing.T) {
	testenv.Sandbox(t)

	cfg := &Config{DataDir: "/custom/data/path", Port: 8080}
	if err := Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.DataDir != "/custom/data/path" {
		t.Fatalf("expected /custom/data/path, got %s", got.DataDir)
	}
	if got.Port != 8080 {
		t.Fatalf("expected port 8080, got %d", got.Port)
	}
}

func TestLoadMissing(t *testing.T) {
	testenv.Sandbox(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load for missing file: %v", err)
	}
	if cfg != nil {
		t.Fatalf("expected nil, got %+v", cfg)
	}
}

func TestLoadCorrupt(t *testing.T) {
	testenv.Sandbox(t)

	// Write where Load reads. Rebuilding the path from the sandbox by hand is
	// what made this test pass on Linux and fail on macOS, where the config dir
	// is $HOME/Library/Application Support rather than $XDG_CONFIG_HOME.
	if err := os.MkdirAll(ConfigDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(), []byte("not valid toml {{{"), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for corrupt config")
	}
}

// The regression this guards: `go test` on Windows or macOS rewrote the
// developer's own pharos.toml, because the tests sandboxed only the Unix config
// variable and those platforms resolve the config dir elsewhere.
func TestConfigDirIsInsideTheSandbox(t *testing.T) {
	sandbox := testenv.Sandbox(t)
	if got := Path(); !strings.HasPrefix(got, sandbox) {
		t.Fatalf("Path() = %q, outside the sandbox %q", got, sandbox)
	}
}

func TestDefaultDataDir(t *testing.T) {
	dd := DefaultDataDir()
	if dd == "" {
		t.Fatal("DefaultDataDir() returned empty")
	}
	if !filepath.IsAbs(dd) {
		t.Fatalf("DefaultDataDir() should be absolute: %s", dd)
	}
}

func TestSaveExpandsTilde(t *testing.T) {
	home := testenv.Sandbox(t)

	cfg := &Config{DataDir: "~/my-pharos"}
	if err := Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if cfg.DataDir != filepath.Join(home, "my-pharos") {
		t.Fatalf("expected %s, got %s", filepath.Join(home, "my-pharos"), cfg.DataDir)
	}
}

func TestPaths(t *testing.T) {
	testenv.Sandbox(t)

	p := Path()
	if !filepath.IsAbs(p) {
		t.Fatalf("Path() should be absolute: %s", p)
	}
	if filepath.Base(p) != "pharos.toml" {
		t.Fatalf("Path() should end with pharos.toml: %s", p)
	}

	pp := PidPath()
	if filepath.Base(pp) != "server.pid" {
		t.Fatalf("PidPath() should end with server.pid: %s", pp)
	}

	cd := ConfigDir()
	if filepath.Base(cd) != "pharos" {
		t.Fatalf("ConfigDir() should end with pharos: %s", cd)
	}
}
