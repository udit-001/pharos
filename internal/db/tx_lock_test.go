package db

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestWriteTransactionsWaitForConcurrentWriter(t *testing.T) {
	t.Run("scrap update", func(t *testing.T) {
		store := newTestStore(t)
		sc, err := store.CreateScrap("Draft", "body", nil)
		if err != nil {
			t.Fatalf("create scrap: %v", err)
		}
		title := "Revised"
		assertWriteWaitsForConcurrentWriter(t, store, func() error {
			_, err := store.UpdateScrap(sc.Slug, &title, nil, nil, nil)
			return err
		})
		got, err := store.ScrapBySlug(sc.Slug)
		if err != nil {
			t.Fatalf("read scrap: %v", err)
		}
		if got.Title != title {
			t.Errorf("title = %q, want %q", got.Title, title)
		}
	})

	t.Run("quiz submit attempt", func(t *testing.T) {
		store := newTestStore(t)
		ws := seedWorkspace(t, store, "alpha")
		q, err := ws.AddQuestion(Question{
			Title:  "Capital of France",
			Mode:   "choice",
			Config: `{"options":["London","Paris"],"key":1}`,
		}, "")
		if err != nil {
			t.Fatalf("add question: %v", err)
		}
		quiz, err := ws.AddQuiz(Quiz{
			Title: "Geography",
			Items: fmt.Sprintf(`["%s"]`, q.Slug),
		})
		if err != nil {
			t.Fatalf("add quiz: %v", err)
		}
		attempt, err := ws.CreateQuizAttempt(quiz.ID)
		if err != nil {
			t.Fatalf("create attempt: %v", err)
		}
		assertWriteWaitsForConcurrentWriter(t, store, func() error {
			_, err := ws.SubmitAttempt(attempt.ID, q.ID, "1", 100, nil)
			return err
		})
		got, err := ws.GetAttempts(attempt.ID)
		if err != nil {
			t.Fatalf("read attempts: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("attempts = %d, want 1", len(got))
		}
	})
}

func assertWriteWaitsForConcurrentWriter(t *testing.T, store *Store, op func() error) {
	t.Helper()
	ctx := context.Background()
	conn, err := store.SQL().Conn(ctx)
	if err != nil {
		t.Fatalf("checkout conn: %v", err)
	}
	defer conn.Close()

	blocker, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin blocker tx: %v", err)
	}
	if _, err := blocker.ExecContext(ctx, "UPDATE workspaces SET topic = topic"); err != nil {
		_ = blocker.Rollback()
		t.Fatalf("take write lock: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- op() }()

	select {
	case err := <-done:
		_ = blocker.Rollback()
		t.Fatalf("write returned while another writer held the lock (err=%v); it failed instead of waiting", err)
	case <-time.After(200 * time.Millisecond):
	}

	if err := blocker.Commit(); err != nil {
		t.Fatalf("commit blocker: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write after concurrent commit: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("write did not finish after lock was released")
	}
}
