package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/udit-001/pharos/internal/config"
	"github.com/udit-001/pharos/internal/db"
	"github.com/udit-001/pharos/internal/testenv"
)

func TestMigrateUpRefusesWhileDatabaseOpen(t *testing.T) {
	testenv.Sandbox(t)
	dataDir := t.TempDir()
	if err := config.Save(&config.Config{DataDir: dataDir}); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dataDir, "pharos.db")
	s, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	root := newRootForTest()
	root.SetArgs([]string{"migrate", "up"})
	err = root.Execute()
	if err == nil {
		t.Fatal("migrate up must refuse while the database is open")
	}
	if !strings.Contains(err.Error(), "pharos stop") {
		t.Fatalf("refusal must name the fix (pharos stop), got: %v", err)
	}
}

func TestMigrateStatusWorksWhileDatabaseOpen(t *testing.T) {
	testenv.Sandbox(t)
	dataDir := t.TempDir()
	if err := config.Save(&config.Config{DataDir: dataDir}); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dataDir, "pharos.db")
	s, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	root := newRootForTest()
	root.SetArgs([]string{"migrate", "status"})
	if err := root.Execute(); err != nil {
		t.Fatalf("migrate status while database open: %v", err)
	}
}
