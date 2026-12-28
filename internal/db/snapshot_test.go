package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestPoolConnectionsCarryPragmas(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	db := store.SQL()

	var conns []*sql.Conn
	for i := 0; i < 2; i++ {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatalf("checkout conn %d: %v", i, err)
		}
		conns = append(conns, c)
	}
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()

	for i, c := range conns {
		var bt, fk, sync int
		if err := c.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&bt); err != nil {
			t.Fatalf("conn %d busy_timeout: %v", i, err)
		}
		if err := c.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatalf("conn %d foreign_keys: %v", i, err)
		}
		if err := c.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&sync); err != nil {
			t.Fatalf("conn %d synchronous: %v", i, err)
		}
		if bt != 5000 || fk != 1 || sync != 1 {
			t.Errorf("conn %d pragmas = busy_timeout %d, foreign_keys %d, synchronous %d; want 5000, 1, 1", i, bt, fk, sync)
		}
	}
}

func TestSnapshotIncludesWALData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pharos.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()

	if _, err := store.AddWorkspace(Workspace{Name: "wal-ws", Path: "/tmp/wal-ws"}); err != nil {
		t.Fatalf("add workspace: %v", err)
	}

	backup := path + ".pre-migrate"
	if err := snapshotDB(store.SQL(), backup); err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	bdb, err := sql.Open("sqlite", backup)
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer bdb.Close()

	var n int
	if err := bdb.QueryRow("SELECT COUNT(*) FROM workspaces WHERE name = ?", "wal-ws").Scan(&n); err != nil {
		t.Fatalf("query snapshot: %v", err)
	}
	if n != 1 {
		t.Fatalf("snapshot workspaces = %d, want 1 (row must survive from WAL)", n)
	}
}

func TestOpenSnapshotsOnlyWhenMigrationPending(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pharos.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	snapshotPath := path + ".pre-migrate"
	if err := os.WriteFile(snapshotPath, []byte("sentinel"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	store2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := store2.Close(); err != nil {
		t.Fatalf("close reopen: %v", err)
	}

	data, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatalf("read sentinel: %v", err)
	}
	if string(data) != "sentinel" {
		t.Fatalf("reopen touched pre-migrate snapshot: %q", data)
	}
}

func TestRestoreReplacesDatabaseAndDropsWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pharos.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := store.AddWorkspace(Workspace{Name: "keep", Path: "/tmp/keep"}); err != nil {
		t.Fatalf("add workspace: %v", err)
	}
	backup := path + ".pre-migrate"
	if err := snapshotDB(store.SQL(), backup); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := store.AddWorkspace(Workspace{Name: "drop", Path: "/tmp/drop"}); err != nil {
		t.Fatalf("add workspace: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.WriteFile(path+suffix, []byte("stale"), 0o600); err != nil {
			t.Fatalf("write stale %s: %v", suffix, err)
		}
	}

	if err := restoreDB(path, backup); err != nil {
		t.Fatalf("restore: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
			t.Fatalf("stale %s survived restore: %v", suffix, err)
		}
	}

	restored, err := Open(path)
	if err != nil {
		t.Fatalf("open restored: %v", err)
	}
	defer restored.Close()
	workspaces, err := restored.GetWorkspaces()
	if err != nil {
		t.Fatalf("list workspaces: %v", err)
	}
	if len(workspaces) != 1 || workspaces[0].Name != "keep" {
		t.Fatalf("restored workspaces = %+v, want only keep", workspaces)
	}
}
