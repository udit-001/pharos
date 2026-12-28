package cli

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/udit-001/pharos/internal/db"
	"github.com/udit-001/pharos/internal/testenv"
)

func TestShowUsesConfiguredPort(t *testing.T) {
	testenv.Sandbox(t)
	writeConfigWithPort(t, 9123)

	store, cleanup := newTestStore(t)
	defer cleanup()
	if _, err := store.AddWorkspace(db.Workspace{Name: "bio", Path: t.TempDir()}); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}

	for _, tc := range []struct {
		name string
		args []string
		path string
	}{
		{"lesson", []string{"lesson", "show", "sql-joins", "-w", "bio", "--json"}, "/workspace/bio/lesson/sql-joins"},
		{"record", []string{"record", "show", "5", "-w", "bio", "--json"}, "/workspace/bio/record/5"},
		{"reference", []string{"reference", "show", "sql-syntax", "-w", "bio", "--json"}, "/workspace/bio/ref/sql-syntax"},
		{"quiz", []string{"quiz", "show", "sql-basics", "-w", "bio", "--json"}, "/workspace/bio/quiz/sql-basics"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := runWithStore(t, tc.args, store)
			want := `"url": "http://127.0.0.1:9123` + tc.path + `"`
			if !strings.Contains(out, want) {
				t.Fatalf("output = %s, want it to contain %s", out, want)
			}
		})
	}
}

func TestShowUsesRunningServerPort(t *testing.T) {
	testenv.Sandbox(t)
	writeConfigWithPort(t, 9123)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	writePidFile(t, port, os.Getpid())

	store, cleanup := newTestStore(t)
	defer cleanup()
	if _, err := store.AddWorkspace(db.Workspace{Name: "bio", Path: t.TempDir()}); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}

	out := runWithStore(t, []string{"quiz", "show", "sql-basics", "-w", "bio", "--json"}, store)
	want := `"url": "http://127.0.0.1:` + strconv.Itoa(port) + `/workspace/bio/quiz/sql-basics"`
	if !strings.Contains(out, want) {
		t.Fatalf("output = %s, want it to contain %s", out, want)
	}
}
