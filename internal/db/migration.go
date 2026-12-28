package db

import (
	"database/sql"
	"fmt"
	"os"

	"github.com/udit-001/pharos/internal/migrate"
)

func migrateIfPending(h *dbHandle) error {
	pending, err := migrate.Pending(h.db)
	if err != nil {
		return fmt.Errorf("check pending migrations: %w", err)
	}
	if !pending {
		return nil
	}

	if err := h.lockAs(modeExclusive); err != nil {
		return err
	}

	pending, err = migrate.Pending(h.db)
	if err != nil {
		return fmt.Errorf("check pending migrations: %w", err)
	}
	if pending {
		snapshotPath := h.path + ".pre-migrate"
		if err := snapshotDB(h.db, snapshotPath); err != nil {
			return fmt.Errorf("snapshot db: %w", err)
		}
		if err := migrate.Up(h.db); err != nil {
			_ = h.db.Close()
			if rerr := restoreDB(h.path, snapshotPath); rerr != nil {
				return fmt.Errorf("run migrations: %w (restore failed: %v)", err, rerr)
			}
			return fmt.Errorf("run migrations: %w", err)
		}
		_ = os.Remove(snapshotPath)
	}

	return h.lockAs(modeShared)
}

func snapshotDB(db *sql.DB, backupPath string) error {
	if err := os.Remove(backupPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	_, err := db.Exec(`VACUUM INTO ?`, backupPath)
	return err
}

func restoreDB(path, backupPath string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", p, err)
		}
	}
	if err := os.Rename(backupPath, path); err != nil {
		return fmt.Errorf("restore snapshot: %w", err)
	}
	return nil
}
