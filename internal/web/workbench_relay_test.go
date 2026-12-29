package web

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestWorkbenchRelay runs the browser-free node harness against the real
// pharos-workbench.js, covering toWire() field passthrough and the exec
// channel's op handling. Skipped when node is not installed.
func TestWorkbenchRelay(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping relay harness")
	}
	script, err := filepath.Abs(filepath.Join("testdata", "workbench_relay_test.js"))
	if err != nil {
		t.Fatal(err)
	}
	relay, err := filepath.Abs("pharos-workbench.js")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, script, relay).CombinedOutput()
	if err != nil {
		t.Fatalf("relay harness failed: %v\n%s", err, out)
	}
}
