package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/udit-001/pharos/internal/db"
)

// newTestStore opens a fresh temp SQLite database with migrations applied.
// Returned cleanup closes the store and removes the temp file.
func newTestStore(t *testing.T) (*db.Store, func()) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	store, err := db.Open(path)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	return store, func() { _ = store.Close() }
}

// captureStdout runs fn while capturing everything written to os.Stdout,
// returning it as a string. Shared by runWithStore (store-backed commands)
// and captureCLI (config-only commands).
func captureStdout(t *testing.T, fn func() error) string {
	t.Helper()
	orig := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	err := fn()
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	return buf.String()
}

// runWithStore executes the named cobra subcommand with the given store
// injected via context (the seam created in LEARN-9). Captures stdout.
func runWithStore(t *testing.T, args []string, store *db.Store) string {
	t.Helper()
	root := newRootForTest()
	ctx := context.WithValue(context.Background(), ctxStore{}, store)
	root.SetArgs(args)
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		cmd.SetContext(context.WithValue(cmd.Context(), ctxStore{}, store))
		return nil
	}
	root.PersistentPostRunE = nil
	return captureStdout(t, func() error { return root.ExecuteContext(ctx) })
}

var (
	defaultRootPreRunE  = rootCmd.PersistentPreRunE
	defaultRootPostRunE = rootCmd.PersistentPostRunE
)

// newRootForTest returns a fresh rootCmd instance. Because the package uses
// init()-registered globals, we reuse the package-level rootCmd but reset its
// args/output per call.
func newRootForTest() *cobra.Command {
	// Reset persistent args / output on the shared rootCmd.
	rootCmd.SetArgs(nil)
	rootCmd.SetOut(nil)
	rootCmd.SetErr(nil)
	rootCmd.SetContext(context.Background())
	rootCmd.PersistentPreRunE = defaultRootPreRunE
	rootCmd.PersistentPostRunE = defaultRootPostRunE
	// Resettle the persistent --json flag to its default so an earlier test
	// passing --json doesn't leak into this one (flags persist across Executes
	// on the shared rootCmd).
	_ = rootCmd.PersistentFlags().Set("json", "false")
	// Resettle scratchpad command flags the same way (flag values + Changed
	// persist across Executes on the shared, package-global commands). pflag's
	// StringArray has no Set-to-empty, so we clear the Changed bit directly so
	// value-based/Changed gating behaves like a fresh invocation.
	resetScratchFlag := func(cmd *cobra.Command, name string, def string) {
		_ = cmd.Flags().Set(name, def)
		if f := cmd.Flags().Lookup(name); f != nil && name == "tag" {
			f.Changed = false
			f.Value.Set("")
		}
	}
	resetScratchFlag(scrapListCmd, "status", "active")
	resetScratchFlag(scrapListCmd, "search", "")
	resetScratchFlag(scrapAddCmd, "body-file", "")
	resetScratchFlag(scrapAddCmd, "tag", "")
	resetScratchFlag(scrapUpdateCmd, "title", "")
	resetScratchFlag(scrapUpdateCmd, "body-file", "")
	resetScratchFlag(scrapUpdateCmd, "status", "")
	if f := scrapUpdateCmd.Flags().Lookup("tag"); f != nil {
		f.Changed = false
		f.Value.Set("")
	}
	// lesson/reference revise flags leak the same way (metadata-only revise
	// tests set --title/--summary without --body-file).
	resetScratchFlag(lessonReviseCmd, "body-file", "")
	resetScratchFlag(lessonReviseCmd, "title", "")
	resetScratchFlag(lessonReviseCmd, "summary", "")
	resetScratchFlag(refReviseCmd, "body-file", "")
	resetScratchFlag(refReviseCmd, "title", "")
	resetScratchFlag(refReviseCmd, "summary", "")
	// Lint --force leaks the same way: a test passing --force would silence
	// every later test's lint warnings (bool flags keep their value across
	// Executes on the shared command tree).
	for _, cmd := range []*cobra.Command{lessonCreateCmd, lessonReviseCmd, refCreateCmd, refReviseCmd} {
		_ = cmd.Flags().Set("force", "false")
	}
	// start flags leak the same way (a foreground test start would make the
	// next test's start boot a real blocking server).
	for _, f := range []string{"foreground", "no-open", "daemon", "dev-css"} {
		_ = startCmd.Flags().Set(f, "false")
		if fl := startCmd.Flags().Lookup(f); fl != nil {
			fl.Changed = false
		}
	}
	_ = startCmd.Flags().Set("background", "true")
	if fl := startCmd.Flags().Lookup("background"); fl != nil {
		fl.Changed = false
	}
	if fl := startCmd.Flags().Lookup("port"); fl != nil {
		_ = fl.Value.Set(strconv.Itoa(defaultPort))
		fl.Changed = false
	}
	// workbench log filters leak the same way: a test filtering by --type
	// would hide events from the next test's unfiltered log.
	for _, f := range []string{"type", "namespace", "actor"} {
		_ = workbenchLogCmd.Flags().Set(f, "")
		if fl := workbenchLogCmd.Flags().Lookup(f); fl != nil {
			fl.Changed = false
		}
	}
	_ = workbenchLogCmd.Flags().Set("limit", "200")
	if fl := workbenchLogCmd.Flags().Lookup("limit"); fl != nil {
		fl.Changed = false
	}
	_ = workbenchExecCmd.Flags().Set("check", "false")
	if fl := workbenchExecCmd.Flags().Lookup("check"); fl != nil {
		fl.Changed = false
	}
	return rootCmd
}

// TestWorkspaceListWithInjectedStore proves the seam: a CLI command can be
// driven end-to-end against an injected store, with no global state and no
// reliance on the user's ~/.pharos database.
func TestWorkspaceListWithInjectedStore(t *testing.T) {
	store, cleanup := newTestStore(t)
	defer cleanup()

	// Seed two workspaces
	for _, name := range []string{"alpha", "beta"} {
		if _, err := store.AddWorkspace(db.Workspace{Name: name, Path: "/tmp/" + name}); err != nil {
			t.Fatalf("seed workspace %s: %v", name, err)
		}
	}

	out := runWithStore(t, []string{"workspace", "list"}, store)

	if !strings.Contains(out, "alpha") {
		t.Errorf("expected output to contain 'alpha', got:\n%s", out)
	}
	if !strings.Contains(out, "beta") {
		t.Errorf("expected output to contain 'beta', got:\n%s", out)
	}
	if !strings.Contains(out, "2 workspace(s)") {
		t.Errorf("expected '2 workspace(s)' in output, got:\n%s", out)
	}
}

// TestLessonListWithInjectedStore exercises a workspace-scoped command and
// verifies the injected store flows through resolveWorkspace too.
func TestLessonListWithInjectedStore(t *testing.T) {
	store, cleanup := newTestStore(t)
	defer cleanup()

	ws, err := store.AddWorkspace(db.Workspace{Name: "golang", Path: "/tmp/golang"})
	if err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	wsStore, err := store.WorkspaceByID(ws.ID)
	if err != nil {
		t.Fatalf("get workspace store: %v", err)
	}
	if _, err := wsStore.AddLesson(db.Lesson{Title: "Goroutines", Filename: "0001.html"}); err != nil {
		t.Fatalf("seed lesson: %v", err)
	}

	out := runWithStore(t, []string{"lesson", "list", "-w", "golang"}, store)

	if !strings.Contains(out, "Goroutines") {
		t.Errorf("expected output to contain 'Goroutines', got:\n%s", out)
	}
}

// captureCLIResult runs real cobra commands like captureCLI but tolerates a
// returned error — needed for commands whose contract is a planned non-zero
// exit (e.g. the already-running refusal of `pharos start`, LEARN-235).
func captureCLIResult(t *testing.T, args []string) (string, error) {
	t.Helper()
	root := newRootForTest()
	root.SetArgs(args)
	orig := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	cmd, err := root.ExecuteC()
	// Cobra skips PersistentPostRunE on error; close the store the default
	// hook opened so Windows can clean the temp DB after an exitError test.
	if s, ok := cmd.Context().Value(ctxStore{}).(*db.Store); ok && s != nil {
		_ = s.Close()
	}
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	return buf.String(), err
}

// isExitCode reports whether err is a planned exitError with the given code.
func isExitCode(t *testing.T, err error, code int) bool {
	t.Helper()
	var ee exitError
	return errors.As(err, &ee) && ee.code == code
}
