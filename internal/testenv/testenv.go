// Package testenv keeps a test away from the real user directories.
//
// Go resolves the home, config, and cache directories from environment
// variables whose names depend on the platform (see GOROOT/src/os/file.go):
//
//	os.UserHomeDir   $HOME on unix and darwin, %USERPROFILE% on windows
//	os.UserConfigDir $XDG_CONFIG_HOME or $HOME/.config on unix, $HOME on darwin,
//	                 %AppData% on windows
//	os.UserCacheDir  $XDG_CACHE_HOME or $HOME/.cache on unix, $HOME on darwin,
//	                 %LocalAppData% on windows
//
// A test that sets only the Unix names still resolves the developer's real
// %AppData%\pharos on Windows and their real ~/Library/Application Support
// /pharos on macOS, so `go test` there rewrites their own pharos config.
// Setting the whole set is the only isolation that holds on every platform.
package testenv

import (
	"fmt"
	"os"
	"testing"
)

// dirEnvVars is every variable in the table above, one set on purpose. A
// sandbox that covers only some platforms is the bug this package exists to
// stop, so the list lives here once rather than in each test package.
var dirEnvVars = []string{
	"HOME",            // unix, darwin
	"XDG_CONFIG_HOME", // unix
	"XDG_CACHE_HOME",  // unix
	"USERPROFILE",     // windows
	"APPDATA",         // windows config, read as %AppData%
	"LOCALAPPDATA",    // windows cache, read as %LocalAppData%
}

// Sandbox points every user directory at a fresh temp dir and returns that dir.
func Sandbox(tb testing.TB) string {
	tb.Helper()
	dir := tb.TempDir()
	for _, name := range dirEnvVars {
		tb.Setenv(name, dir)
	}
	return dir
}

// Run isolates a whole package: every test in it resolves user directories
// inside one temp dir, including a test that forgets to call Sandbox. Call it
// from TestMain. Returns m's exit code.
func Run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "pharos-testenv-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "testenv: %v\n", err)
		return 1
	}
	defer os.RemoveAll(dir)
	for _, name := range dirEnvVars {
		if err := os.Setenv(name, dir); err != nil {
			fmt.Fprintf(os.Stderr, "testenv: set %s: %v\n", name, err)
			return 1
		}
	}
	return m.Run()
}
