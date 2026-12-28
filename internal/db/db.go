package db

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/jmoiron/sqlx"
	_ "modernc.org/sqlite"
)

// ErrDBLocked reports that another Pharos process holds the conflicting
// database lock — a shared holder (server or CLI verb) blocks destructive
// file operations, and an exclusive holder (init --force mid-recreate)
// blocks Open. Callers match on it to print the "stop the running server"
// fix instead of a raw syscall error.
var ErrDBLocked = errors.New("database is locked by another Pharos process")

// maxOpenConns caps the connection pool size.
//
// Do NOT set this to 1. With a single connection, any code path that checks
// out a connection and fails to return it (a leaked *sql.Rows whose Close is
// skipped, an uncommitted tx, a goroutine that died mid-query) permanently
// deadlocks the entire database: every subsequent query blocks forever on
// pool acquisition, and busy_timeout cannot help because it governs the
// SQLite file lock, not Go's pool checkout. The result is the dashboard
// booting, the listener accepting connections, and every DB-touching route
// hanging with zero bytes returned.
//
// A small pool (4) gives enough headroom that a single leak degrades
// performance instead of wedging the server, while staying low enough that
// SQLite writer contention is rare (WAL + busy_timeout=5000 serializes
// writers at the file level anyway). This is a mitigation; a leaked
// connection is still a bug to find and fix.
const maxOpenConns = 4

// Store wraps the SQLite database. The *sqlx.DB handle is private so that
// callers cannot bypass the typed query methods with raw SQL — the workspace
// scoping from WorkspaceStore stays enforced (LEARN-12).
//
// lock is the kernel-held shared advisory lock on <db>.lock (LEARN-235).
// It marks this process as a live owner of the database file: destructive
// operations (init --force) refuse to run while it is held, so a daemon's
// WAL can no longer be deleted out from under a live connection. Released
// in Close; the OS releases it on process death even on a crash.
type Store struct {
	db   *sqlx.DB
	lock *flock.Flock
}

// lockPath returns the advisory lock file for a database path. A separate
// lock FILE (not the db itself) avoids interfering with SQLite's own
// POSIX/byte-range locks and needs no sqlite cooperation: plain BSD flock
// on unix, LockFileEx on Windows, both via gofrs/flock.
func lockPath(dbPath string) string { return dbPath + ".lock" }

// acquireDBLock takes the shared (or exclusive, for destructive ops)
// non-blocking lock guarding the database file. ErrDBLocked means another
// Pharos process holds the conflicting mode.
func acquireDBLock(dbPath string, exclusive bool) (*flock.Flock, error) {
	l := flock.New(lockPath(dbPath))
	var locked bool
	var err error
	if exclusive {
		locked, err = l.TryLock()
	} else {
		locked, err = l.TryRLock()
	}
	if err != nil {
		return nil, fmt.Errorf("acquire db lock %s: %w", lockPath(dbPath), err)
	}
	if !locked {
		return nil, ErrDBLocked
	}
	return l, nil
}

func lockExclusive(dbPath, consequence string) (*flock.Flock, error) {
	l, err := acquireDBLock(dbPath, true)
	if errors.Is(err, ErrDBLocked) {
		return nil, fmt.Errorf("%w — %s\n\n  Fix: run 'pharos stop' to stop the dashboard, then retry", ErrDBLocked, consequence)
	}
	return l, err
}

type lockMode int

const (
	modeShared lockMode = iota
	modeExclusive
)

type dbHandle struct {
	path string
	db   *sql.DB
	lock *flock.Flock
}

func acquireMode(path string, mode lockMode) (*flock.Flock, error) {
	if mode == modeExclusive {
		return lockExclusive(path, "migrations need exclusive database access")
	}
	return acquireDBLock(path, false)
}

func openHandle(path string, mode lockMode) (*dbHandle, error) {
	dir := filepath.Dir(path)
	if dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	lock, err := acquireMode(path, mode)
	if err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		_ = lock.Unlock()
		return nil, fmt.Errorf("open db: %w", err)
	}

	db.SetMaxOpenConns(maxOpenConns)

	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		_ = lock.Unlock()
		return nil, fmt.Errorf("enable WAL: %w", err)
	}

	return &dbHandle{path: path, db: db, lock: lock}, nil
}

func (h *dbHandle) close() error {
	if h.lock != nil {
		_ = h.lock.Unlock()
		h.lock = nil
	}
	return h.db.Close()
}

func (h *dbHandle) lockAs(mode lockMode) error {
	if h.lock != nil {
		_ = h.lock.Unlock()
		h.lock = nil
	}
	lock, err := acquireMode(h.path, mode)
	if err != nil {
		return err
	}
	h.lock = lock
	return nil
}

// dsn adds the per-connection pragmas to the SQLite connection string; a
// PRAGMA run via Exec only applies to the one pooled connection that ran it.
//
// _txlock=immediate makes Begin acquire the write lock up front, so
// busy_timeout applies while waiting for another writer. A deferred
// transaction that reads first and writes later fails immediately with
// SQLITE_BUSY instead of waiting.
func dsn(path string) string {
	q := url.Values{}
	q.Add("_txlock", "immediate")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	return path + "?" + q.Encode()
}

// nowTimestamp returns the current UTC time as a fixed-width RFC3339 string.
// This is the single source of truth for timestamp formatting across
// all write paths, ensuring ORDER BY works correctly on TEXT columns.
func nowTimestamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
}

// SQL exposes the underlying *sql.DB for migration tooling (goose). It is
// intentionally narrow: only the migrate package needs the raw handle.
func (s *Store) SQL() *sql.DB { return s.db.DB }

// Open opens (or creates) the SQLite database and runs migrations.
//
// The caller must eventually Close the returned store — that releases the
// shared single-owner lock that marks this process as a live database
// owner (LEARN-235). Lock acquisition is non-blocking: if a destructive
// operation holds the exclusive lock, Open fails immediately with
// ErrDBLocked instead of racing it.
func Open(path string) (*Store, error) {
	h, err := openHandle(path, modeShared)
	if err != nil {
		return nil, err
	}

	if err := migrateIfPending(h); err != nil {
		_ = h.close()
		return nil, err
	}

	// Backfill slugs for lessons and learning records.
	// All operations are idempotent — safe to re-run on restart.
	if err := backfillSlugs(h.db); err != nil {
		_ = h.close()
		return nil, fmt.Errorf("backfill slugs: %w", err)
	}

	return &Store{db: sqlx.NewDb(h.db, "sqlite"), lock: h.lock}, nil
}

// RawDB is a raw database handle together with the advisory lock it holds.
// Close releases both the connection pool and the lock.
type RawDB struct {
	DB   *sql.DB
	lock *flock.Flock
}

func (r *RawDB) Close() error {
	err := r.DB.Close()
	if r.lock != nil {
		_ = r.lock.Unlock()
		r.lock = nil
	}
	return err
}

// OpenRaw opens a RawDB without migrations or sqlx wrapping while holding
// the shared lock. Used by read-only migrate commands.
func OpenRaw(path string) (*RawDB, error) {
	return openRaw(path, modeShared)
}

// OpenForMigration opens a RawDB while holding the exclusive lock, so
// schema-changing migrate commands refuse while the dashboard is running.
func OpenForMigration(path string) (*RawDB, error) {
	return openRaw(path, modeExclusive)
}

func openRaw(path string, mode lockMode) (*RawDB, error) {
	h, err := openHandle(path, mode)
	if err != nil {
		return nil, err
	}
	return &RawDB{DB: h.db, lock: h.lock}, nil
}

func (s *Store) Close() error {
	defer func() {
		if s.lock != nil {
			_ = s.lock.Unlock()
		}
	}()
	return s.db.Close()
}

// Recreate deletes the database files and creates a fresh migrated database.
// It takes the exclusive lock so it refuses while any process — server or CLI
// verb — has the database open (LEARN-235).
func Recreate(path string) error {
	lock, err := lockExclusive(path, "recreating it now would corrupt the data")
	if err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			_ = lock.Unlock()
			return fmt.Errorf("remove existing database: %w", err)
		}
	}
	if err := lock.Unlock(); err != nil {
		return fmt.Errorf("release db lock: %w", err)
	}
	s, err := Open(path)
	if err != nil {
		return err
	}
	return s.Close()
}

// IndexSearch rebuilds the search index for all entity types across all
// workspaces by reading on-disk files and extracting plain text. Idempotent:
// already-indexed items are skipped.
func (s *Store) IndexSearch() (int, error) {
	wsList, err := s.GetWorkspaces()
	if err != nil {
		return 0, fmt.Errorf("list workspaces: %w", err)
	}
	var total int
	var errs []error
	for _, w := range wsList {
		wsStore, err := s.Workspace(w.Name)
		if err != nil {
			continue
		}
		if n, err := wsStore.IndexLessons(); err != nil {
			errs = append(errs, fmt.Errorf("workspace %q: %w", w.Name, err))
		} else {
			total += n
		}
		if n, err := wsStore.IndexRefs(); err != nil {
			errs = append(errs, fmt.Errorf("workspace %q: %w", w.Name, err))
		} else {
			total += n
		}
		if n, err := wsStore.IndexRecords(); err != nil {
			errs = append(errs, fmt.Errorf("workspace %q: %w", w.Name, err))
		} else {
			total += n
		}
	}
	return total, errors.Join(errs...)
}

// Search performs full-text search across all workspaces and all entity types
// (lessons, learning records, references). Returns flat results ordered by
// workspace (most recently studied first), then by type, then by sequence.
func (s *Store) Search(query string) ([]SearchResult, error) {
	wsList, err := s.GetWorkspaces()
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	var results []SearchResult
	for _, w := range wsList {
		wsStore, err := s.Workspace(w.Name)
		if err != nil {
			continue
		}
		scoped, err := wsStore.Search(query)
		if err != nil {
			continue
		}
		results = append(results, scoped...)
	}
	if results == nil {
		return []SearchResult{}, nil
	}
	return results, nil
}

var _ sql.DB
