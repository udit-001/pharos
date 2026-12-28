package testenv

import (
	"os"
	"strings"
	"testing"
)

func TestSandboxHidesEveryUserDir(t *testing.T) {
	home := Sandbox(t)
	dirs := map[string]func() (string, error){
		"UserHomeDir":   os.UserHomeDir,
		"UserConfigDir": os.UserConfigDir,
		"UserCacheDir":  os.UserCacheDir,
	}
	for name, dir := range dirs {
		got, err := dir()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.HasPrefix(got, home) {
			t.Fatalf("%s = %q, outside the sandbox %q", name, got, home)
		}
	}
}

// Every platform reads a different variable, and only the platform running the
// test notices a missing one. Grouped the way GOROOT/src/os/file.go branches, so
// dropping a variable fails here instead of silently rewriting a developer's
// config on the platform that reads it.
func TestSandboxSetsTheVariableEachPlatformReads(t *testing.T) {
	home := Sandbox(t)
	platform := map[string][]string{
		"windows": {"USERPROFILE", "APPDATA", "LOCALAPPDATA"},
		"darwin":  {"HOME"},
		"unix":    {"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME"},
	}
	for name, vars := range platform {
		for _, variable := range vars {
			if got := os.Getenv(variable); got != home {
				t.Fatalf("%s resolves a user directory from $%s, sandbox left it %q", name, variable, got)
			}
		}
	}
}
