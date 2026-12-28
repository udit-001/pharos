package config

import (
	"os"
	"testing"

	"github.com/udit-001/pharos/internal/testenv"
)

// TestMain sandboxes the user directories for the whole package, so a test that
// forgets to call testenv.Sandbox still cannot rewrite the real pharos config.
func TestMain(m *testing.M) {
	os.Exit(testenv.Run(m))
}
