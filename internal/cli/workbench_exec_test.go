package cli

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/udit-001/pharos/internal/config"
	"github.com/udit-001/pharos/internal/db"
	"github.com/udit-001/pharos/internal/testenv"
)

// fakeWorkbenchDashboard stands in for the running dashboard: it serves
// /healthz and the workbench-exec route on an ephemeral loopback port, writes
// the pidfile and token the exec CLI reads, and records every command.
func fakeWorkbenchDashboard(t *testing.T, reply func(cmd map[string]interface{}) (int, map[string]interface{})) (commands func() []map[string]interface{}, tokenHeader func() string, shutdown func()) {
	t.Helper()
	const token = "test-token-0123456789abcdef0123456789abcdef"
	tokenPath := config.WorkbenchTokenPath()
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		t.Fatalf("mkdir token dir: %v", err)
	}
	if err := os.WriteFile(tokenPath, []byte(token), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	var mu sync.Mutex
	var cmds []map[string]interface{}
	var tok string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/workbench-exec") {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Namespace string                 `json:"namespace"`
			Command   map[string]interface{} `json:"command"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		cmds = append(cmds, body.Command)
		tok = r.Header.Get("X-Pharos-Workbench-Token")
		mu.Unlock()

		status, payload := reply(body.Command)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if payload != nil {
			_ = json.NewEncoder(w).Encode(payload)
		}
	})}
	go srv.Serve(ln)
	writePidFile(t, port, 424242)

	return func() []map[string]interface{} {
			mu.Lock()
			defer mu.Unlock()
			out := make([]map[string]interface{}, len(cmds))
			copy(out, cmds)
			return out
		}, func() string {
			mu.Lock()
			defer mu.Unlock()
			return tok
		}, func() { srv.Close() }
}

func TestWorkbenchExec_CheckFlag(t *testing.T) {
	testenv.Sandbox(t)
	store, cleanup := newTestStore(t)
	defer cleanup()
	store.AddWorkspace(db.Workspace{Name: "ws1", Path: t.TempDir()})

	commands, tokenHeader, shutdown := fakeWorkbenchDashboard(t, func(cmd map[string]interface{}) (int, map[string]interface{}) {
		return http.StatusOK, map[string]interface{}{
			"id":      cmd["id"],
			"ok":      true,
			"op":      cmd["op"],
			"outcome": map[string]interface{}{"kind": "ok", "rowCount": 1},
			"verdict": map[string]interface{}{"outcome": "pass"},
		}
	})
	defer shutdown()

	out := runWithStore(t, []string{
		"workbench", "exec", "--namespace", "lesson-1",
		"--check", "--sql", "SELECT 1", "--timeout", "5",
	}, store)
	cmds := commands()
	if len(cmds) != 1 || cmds[0]["op"] != "check" {
		t.Fatalf("commands = %v, want one check op", cmds)
	}
	if cmds[0]["actor"] != "agent" {
		t.Errorf("actor = %v, want agent", cmds[0]["actor"])
	}
	if !strings.Contains(out, "PASS") {
		t.Errorf("exec output missing PASS:\n%s", out)
	}
	if tokenHeader() == "" {
		t.Error("exec request carried no token header")
	}

	// Default exec (no --check) still sends the run op.
	runWithStore(t, []string{
		"workbench", "exec", "--namespace", "lesson-1",
		"--sql", "SELECT 2", "--timeout", "5",
	}, store)
	cmds = commands()
	if len(cmds) != 2 || cmds[1]["op"] != "run" {
		t.Fatalf("default exec op = %v, want run", cmds)
	}
}

func verifyFixtures(t *testing.T) (problemPath, refPath string) {
	t.Helper()
	dir := t.TempDir()
	problemPath = filepath.Join(dir, "candidate.json")
	if err := os.WriteFile(problemPath, []byte(`{"label":"Candidate","concept":"left-join","test":{"rows":[["The Pragmatic Programmer"]]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	refPath = filepath.Join(dir, "reference.sql")
	if err := os.WriteFile(refPath, []byte("SELECT title FROM books WHERE reviews = 0;"), 0o644); err != nil {
		t.Fatal(err)
	}
	return problemPath, refPath
}

func TestWorkbenchVerify_RestoresPreviousProblem(t *testing.T) {
	testenv.Sandbox(t)
	store, cleanup := newTestStore(t)
	defer cleanup()
	store.AddWorkspace(db.Workspace{Name: "ws1", Path: t.TempDir()})

	previous := map[string]interface{}{
		"label":   "Learner's drill",
		"concept": "select",
		"prompt":  "Keep me",
		"test":    map[string]interface{}{"rows": []interface{}{[]interface{}{"x"}}},
	}

	commands, _, shutdown := fakeWorkbenchDashboard(t, func(cmd map[string]interface{}) (int, map[string]interface{}) {
		switch cmd["op"] {
		case "setProblem":
			problem, _ := cmd["problem"].(map[string]interface{})
			if problem != nil && problem["label"] == "Candidate" {
				return http.StatusOK, map[string]interface{}{
					"id": cmd["id"], "ok": true, "op": "setProblem", "previous": previous,
				}
			}
			return http.StatusOK, map[string]interface{}{
				"id": cmd["id"], "ok": true, "op": "setProblem", "previous": nil,
			}
		case "check":
			return http.StatusOK, map[string]interface{}{
				"id":      cmd["id"],
				"ok":      true,
				"op":      "check",
				"outcome": map[string]interface{}{"kind": "ok", "rowCount": 1},
				"verdict": map[string]interface{}{"outcome": "pass"},
			}
		}
		return http.StatusBadRequest, map[string]interface{}{"error": "unexpected op"}
	})
	defer shutdown()

	problemPath, refPath := verifyFixtures(t)
	out := runWithStore(t, []string{
		"workbench", "verify", problemPath, "--sql", refPath,
		"--namespace", "lesson-1", "--timeout", "5",
	}, store)
	if !strings.Contains(out, "PASS") {
		t.Errorf("verify output missing PASS:\n%s", out)
	}

	cmds := commands()
	if len(cmds) != 3 {
		t.Fatalf("commands = %d, want 3 (setProblem, check, restore): %v", len(cmds), cmds)
	}
	if cmds[0]["op"] != "setProblem" || cmds[1]["op"] != "check" || cmds[2]["op"] != "setProblem" {
		t.Fatalf("ops = %v, %v, %v; want setProblem, check, setProblem", cmds[0]["op"], cmds[1]["op"], cmds[2]["op"])
	}
	first, _ := cmds[0]["problem"].(map[string]interface{})
	if first["label"] != "Candidate" {
		t.Errorf("first setProblem loaded %v, want Candidate", first)
	}
	if cmds[1]["sql"] != "SELECT title FROM books WHERE reviews = 0;" || cmds[1]["actor"] != "agent" {
		t.Errorf("check command = %v", cmds[1])
	}
	restored, _ := cmds[2]["problem"].(map[string]interface{})
	restoredJSON, _ := json.Marshal(restored)
	wantJSON, _ := json.Marshal(previous)
	if string(restoredJSON) != string(wantJSON) {
		t.Errorf("restored problem = %s, want %s", restoredJSON, wantJSON)
	}
}

func TestWorkbenchVerify_RestoresWhenCheckFails(t *testing.T) {
	testenv.Sandbox(t)
	store, cleanup := newTestStore(t)
	defer cleanup()
	store.AddWorkspace(db.Workspace{Name: "ws1", Path: t.TempDir()})

	previous := map[string]interface{}{
		"label": "Learner's drill",
		"test":  map[string]interface{}{"rows": []interface{}{[]interface{}{"x"}}},
	}

	commands, _, shutdown := fakeWorkbenchDashboard(t, func(cmd map[string]interface{}) (int, map[string]interface{}) {
		switch cmd["op"] {
		case "setProblem":
			problem, _ := cmd["problem"].(map[string]interface{})
			if problem != nil && problem["label"] == "Candidate" {
				return http.StatusOK, map[string]interface{}{
					"id": cmd["id"], "ok": true, "op": "setProblem", "previous": previous,
				}
			}
			return http.StatusOK, map[string]interface{}{
				"id": cmd["id"], "ok": true, "op": "setProblem", "previous": nil,
			}
		case "check":
			return http.StatusInternalServerError, map[string]interface{}{"error": "relay timed out"}
		}
		return http.StatusBadRequest, map[string]interface{}{"error": "unexpected op"}
	})
	defer shutdown()

	problemPath, refPath := verifyFixtures(t)
	err := runWithStoreErr(t, []string{
		"workbench", "verify", problemPath, "--sql", refPath,
		"--namespace", "lesson-1", "--timeout", "5",
	}, store)
	if err == nil || !strings.Contains(err.Error(), "verify:") {
		t.Fatalf("expected verify error, got: %v", err)
	}

	cmds := commands()
	if len(cmds) != 3 {
		t.Fatalf("commands = %d, want 3 (setProblem, check, restore): %v", len(cmds), cmds)
	}
	if cmds[2]["op"] != "setProblem" {
		t.Fatalf("last op = %v, want setProblem (restore)", cmds[2]["op"])
	}
	restored, _ := cmds[2]["problem"].(map[string]interface{})
	if restored["label"] != "Learner's drill" {
		t.Errorf("restored problem = %v, want the learner's drill", restored)
	}
}
