package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/jmoiron/sqlx"
	"github.com/udit-001/pharos/internal/extract"
)

// WorkspaceStore is a scoped view over the database bound to a single workspace.
// Created via Store.Workspace(name) — the workspace is resolved once at the
// seam, so callers never thread workspaceID through every call.
//
// WorkspaceStore owns the SQL for all workspace-scoped item operations
// (lessons, records, references). The flat Store no longer exposes item
// methods — callers must go through this seam.
type WorkspaceStore struct {
	store *Store
	ws    Workspace
}

// Workspace returns the resolved workspace.
func (w *WorkspaceStore) Workspace() Workspace { return w.ws }

// Layout returns the on-disk layout for this workspace.
func (w *WorkspaceStore) Layout() Layout { return NewLayout(w.ws.Path) }

// db returns the underlying *sqlx.DB for direct query access.
func (w *WorkspaceStore) db() *sqlx.DB { return w.store.db }

// ── Lessons ──

// GetLessons returns all lessons in this workspace, ordered by sequence number.
func (w *WorkspaceStore) GetLessons() ([]Lesson, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM lessons WHERE workspace_id = ? ORDER BY sequence_number ASC", lessonColumns),
		w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLessons(rows)
}

// GetLessonBySeq returns a single lesson by its sequence number, or an error if not found.
func (w *WorkspaceStore) GetLessonBySeq(seq int) (*Lesson, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM lessons WHERE workspace_id = ? AND sequence_number = ?", lessonColumns),
		w.ws.ID, seq,
	)
	lesson, err := scanLesson(row)
	if err != nil {
		return nil, fmt.Errorf("lesson %d not found: %w", seq, err)
	}
	return &lesson, nil
}

// GetLessonBySlug returns a single lesson by its slug, or an error if not found.
// Slug is the stable identity for a lesson — use this for all lookups.
func (w *WorkspaceStore) GetLessonBySlug(slug string) (*Lesson, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM lessons WHERE workspace_id = ? AND slug = ?", lessonColumns),
		w.ws.ID, slug,
	)
	lesson, err := scanLesson(row)
	if err != nil {
		return nil, fmt.Errorf("lesson %q not found: %w", slug, err)
	}
	return &lesson, nil
}

// GetLessonByFilename returns a single lesson by its filename, or an error
// if not found. Used by the iframe HTML handler to resolve a lesson's ID
// from the filename in the URL.
func (w *WorkspaceStore) GetLessonByFilename(filename string) (*Lesson, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM lessons WHERE workspace_id = ? AND filename = ?", lessonColumns),
		w.ws.ID, filename,
	)
	lesson, err := scanLesson(row)
	if err != nil {
		return nil, fmt.Errorf("lesson %q not found: %w", filename, err)
	}
	return &lesson, nil
}

// SearchLessons performs full-text search within this workspace.
func (w *WorkspaceStore) SearchLessons(query string) ([]Lesson, error) {
	q := buildFTSQuery(query)
	if q == "" {
		return []Lesson{}, nil
	}
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM lessons_fts JOIN lessons ON lessons.id = lessons_fts.rowid WHERE lessons_fts MATCH ? AND lessons.workspace_id = ? ORDER BY bm25(lessons_fts, %s), lessons.sequence_number ASC", lessonColumnsQualified, bm25Weights),
		q, w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLessons(rows)
}

// Search returns results from all entity types in this workspace.
func (w *WorkspaceStore) Search(query string) ([]SearchResult, error) {
	var results []SearchResult

	lessons, err := w.SearchLessons(query)
	if err != nil {
		return nil, fmt.Errorf("search lessons: %w", err)
	}
	for _, l := range lessons {
		sr := SearchResult{
			Type: "lesson", Title: l.Title, Summary: l.Summary,
			WorkspaceName: w.ws.Name, WorkspaceID: w.ws.ID,
			SequenceNumber: l.SequenceNumber, Slug: l.Slug,
		}
		if sr.Summary == "" && l.BodyText != "" {
			sr.Snippet = truncateSnippet(stripLeadingTitle(l.BodyText, l.Title), 200)
		}
		results = append(results, sr)
	}

	recs, err := w.SearchRecords(query)
	if err != nil {
		return nil, fmt.Errorf("search records: %w", err)
	}
	for _, rec := range recs {
		sr := SearchResult{
			Type: "record", Title: rec.Title, Summary: rec.Summary,
			WorkspaceName: w.ws.Name, WorkspaceID: w.ws.ID,
			SequenceNumber: rec.SequenceNumber, Slug: rec.Slug,
		}
		if sr.Summary == "" && rec.BodyText != "" {
			sr.Snippet = truncateSnippet(rec.BodyText, 200)
		}
		results = append(results, sr)
	}

	refs, err := w.SearchRefs(query)
	if err != nil {
		return nil, fmt.Errorf("search refs: %w", err)
	}
	for _, ref := range refs {
		slug := ref.Slug
		if slug == "" {
			slug = Slugify(ref.Title)
		}
		sr := SearchResult{
			Type: "ref", Title: ref.Title, Summary: ref.Summary,
			WorkspaceName: w.ws.Name, WorkspaceID: w.ws.ID,
			Slug: slug,
		}
		if sr.Summary == "" && ref.BodyText != "" {
			sr.Snippet = truncateSnippet(stripLeadingTitle(ref.BodyText, ref.Title), 200)
		}
		results = append(results, sr)
	}

	quizzes, err := w.SearchQuizzes(query)
	if err != nil {
		return nil, fmt.Errorf("search quizzes: %w", err)
	}
	for _, q := range quizzes {
		results = append(results, SearchResult{
			Type: "quiz", Title: q.Title, Summary: q.Description,
			WorkspaceName: w.ws.Name, WorkspaceID: w.ws.ID,
			Slug: q.Slug,
		})
	}

	if results == nil {
		return []SearchResult{}, nil
	}
	return results, nil
}

// AddLesson creates a new lesson in this workspace. WorkspaceID is set
// automatically from the scoped workspace.
//
// AddLesson is a low-level insert used by tests and internal wiring. Callers
// that need body_text indexing should use CreateLesson instead.
func (w *WorkspaceStore) AddLesson(l Lesson) (Lesson, error) {
	l.WorkspaceID = w.ws.ID
	now := nowTimestamp()

	// Determine next sequence number
	var maxSeq int
	w.db().Get(&maxSeq, "SELECT COALESCE(MAX(sequence_number), 0) FROM lessons WHERE workspace_id = ?", l.WorkspaceID)
	l.SequenceNumber = maxSeq + 1

	// Derive slug from title if not set.
	if l.Slug == "" {
		l.Slug = Slugify(l.Title)
	}

	result, err := w.db().Exec(
		`INSERT INTO lessons (workspace_id, title, sequence_number, slug, filename, path, summary, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.WorkspaceID, l.Title, l.SequenceNumber, l.Slug, l.Filename, l.Path, l.Summary, now, now,
	)
	if err != nil {
		return Lesson{}, fmt.Errorf("add lesson: %w", err)
	}
	id, _ := result.LastInsertId()
	l.ID = id
	l.CreatedAt = now
	l.UpdatedAt = now
	return l, nil
}

// ── Learning records ──

// GetRecords returns all learning records in this workspace.
func (w *WorkspaceStore) GetRecords() ([]LearningRecord, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM learning_records WHERE workspace_id = ? ORDER BY sequence_number ASC", recordColumns),
		w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRecords(rows)
}

// GetRecordBySeq returns a single learning record by its sequence number, or an error if not found.
func (w *WorkspaceStore) GetRecordBySeq(seq int) (*LearningRecord, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM learning_records WHERE workspace_id = ? AND sequence_number = ?", recordColumns),
		w.ws.ID, seq,
	)
	record, err := scanRecord(row)
	if err != nil {
		return nil, fmt.Errorf("record %d not found: %w", seq, err)
	}
	return &record, nil
}

// SearchRecords performs full-text search within this workspace.
func (w *WorkspaceStore) SearchRecords(query string) ([]LearningRecord, error) {
	q := buildFTSQuery(query)
	if q == "" {
		return []LearningRecord{}, nil
	}
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM records_fts JOIN learning_records ON learning_records.id = records_fts.rowid WHERE records_fts MATCH ? AND learning_records.workspace_id = ? ORDER BY bm25(records_fts, %s), learning_records.sequence_number ASC", recordColumnsQualified, bm25Weights),
		q, w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRecords(rows)
}

// AddRecord creates a new learning record in this workspace. WorkspaceID is
// set automatically from the scoped workspace.
func (w *WorkspaceStore) AddRecord(r LearningRecord) (LearningRecord, error) {
	r.WorkspaceID = w.ws.ID
	now := nowTimestamp()

	var maxSeq int
	w.db().Get(&maxSeq, "SELECT COALESCE(MAX(sequence_number), 0) FROM learning_records WHERE workspace_id = ?", r.WorkspaceID)
	r.SequenceNumber = maxSeq + 1

	if r.Status == "" {
		r.Status = "active"
	}

	// Derive slug from title if not set.
	if r.Slug == "" {
		r.Slug = Slugify(r.Title)
	}

	var supersededBy interface{}
	if r.SupersededBy > 0 {
		supersededBy = r.SupersededBy
	}

	result, err := w.db().Exec(
		`INSERT INTO learning_records (workspace_id, title, sequence_number, slug, filename, path, status, superseded_by, summary, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.WorkspaceID, r.Title, r.SequenceNumber, r.Slug, r.Filename, r.Path, r.Status, supersededBy, r.Summary, now, now,
	)
	if err != nil {
		return LearningRecord{}, fmt.Errorf("add learning record: %w", err)
	}
	id, _ := result.LastInsertId()
	r.ID = id
	r.CreatedAt = now
	r.UpdatedAt = now
	return r, nil
}

// ── Questions ──

// GetQuestions returns all questions in this workspace, ordered by title.
func (w *WorkspaceStore) GetQuestions() ([]Question, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM questions WHERE workspace_id = ? ORDER BY title ASC", questionColumns),
		w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanQuestions(rows)
}

// GetQuestionBySlug returns a single question by its slug, or an error if not found.
func (w *WorkspaceStore) GetQuestionBySlug(slug string) (*Question, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM questions WHERE workspace_id = ? AND slug = ?", questionColumns),
		w.ws.ID, slug,
	)
	question, err := scanQuestion(row)
	if err != nil {
		return nil, fmt.Errorf("question %q not found: %w", slug, err)
	}
	return &question, nil
}

// AddQuestion creates a new question in this workspace. WorkspaceID is set
// automatically and the slug is derived from the title if empty. The caller
// is responsible for validating the config (see Question.ParseConfig). When
// stimulusHTML is non-empty, it is written to questions/<slug>.html and the
// filename/path are recorded; an empty stimulusHTML means no stimulus. The
// insert and file write are wrapped in a transaction so a failed write
// leaves no orphan row (mirrors CreateRef).
func (w *WorkspaceStore) AddQuestion(q Question, stimulusHTML string) (Question, error) {
	q.WorkspaceID = w.ws.ID
	now := nowTimestamp()

	if q.Slug == "" {
		q.Slug = Slugify(q.Title)
	}

	if stimulusHTML != "" {
		q.Filename = q.Slug + ".html"
		q.Path = w.Layout().QuestionRelPath(q.Filename)
	}

	tx, err := w.db().Begin()
	if err != nil {
		return Question{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.Exec(
		`INSERT INTO questions (workspace_id, title, slug, mode, config, filename, path, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		q.WorkspaceID, q.Title, q.Slug, q.Mode, q.Config, q.Filename, q.Path, now, now,
	)
	if err != nil {
		return Question{}, fmt.Errorf("add question: %w", err)
	}

	if stimulusHTML != "" {
		if err := writeToFile(w.Layout().QuestionPath(q.Filename), stimulusHTML); err != nil {
			return Question{}, fmt.Errorf("write question stimulus file: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return Question{}, fmt.Errorf("commit tx: %w", err)
	}

	id, _ := result.LastInsertId()
	q.ID = id
	q.CreatedAt = now
	q.UpdatedAt = now
	return q, nil
}

// ErrQuestionInUse signals that a question is referenced by one or more
// quizzes and cannot be deleted until it is removed from their item lists.
var ErrQuestionInUse = errors.New("question is referenced by one or more quizzes")

// ReviseQuestion updates a question's title, mode, config, and/or stimulus in
// place. The slug is NOT regenerated from the title — it stays stable so
// existing quiz item references remain valid. Only non-nil fields are applied.
// For stimulus: nil leaves it unchanged; a pointer to "" clears it (and
// removes the stimulus file after the DB is updated); a pointer to non-empty
// HTML replaces it, overwriting the file in place (the slug is stable, so the
// filename is too).
func (w *WorkspaceStore) ReviseQuestion(slug string, title, mode, config, stimulus *string) (Question, error) {
	current, err := w.GetQuestionBySlug(slug)
	if err != nil {
		return Question{}, err
	}
	if title == nil && mode == nil && config == nil && stimulus == nil {
		return Question{}, fmt.Errorf("nothing to revise: pass a new title, mode, config, or stimulus")
	}

	t := current.Title
	if title != nil {
		t = *title
	}
	m := current.Mode
	if mode != nil {
		m = *mode
	}
	c := current.Config
	if config != nil {
		c = *config
	}

	filename := current.Filename
	path := current.Path
	if stimulus != nil {
		if *stimulus == "" {
			filename = ""
			path = ""
		} else {
			filename = current.Slug + ".html"
			path = w.Layout().QuestionRelPath(filename)
			if err := writeToFile(w.Layout().QuestionPath(filename), *stimulus); err != nil {
				return Question{}, fmt.Errorf("write question stimulus file: %w", err)
			}
		}
	}

	now := nowTimestamp()
	result, err := w.db().Exec(
		"UPDATE questions SET title = ?, mode = ?, config = ?, filename = ?, path = ?, updated_at = ? WHERE id = ?",
		t, m, c, filename, path, now, current.ID,
	)
	if err != nil {
		return Question{}, fmt.Errorf("revise question: %w", err)
	}
	_ = result

	// Clear: remove the now-orphaned file after the DB is updated, so a DB
	// failure never leaves a row referencing a deleted file.
	if stimulus != nil && *stimulus == "" && current.Filename != "" {
		_ = os.Remove(w.Layout().QuestionPath(current.Filename))
	}

	current.Title = t
	current.Mode = m
	current.Config = c
	current.Filename = filename
	current.Path = path
	current.UpdatedAt = now
	return *current, nil
}

// DeleteQuestion removes a question by slug. Returns ErrQuestionInUse if any
// quiz references the slug in its items JSON — the caller must remove the
// slug from those quizzes first. Attempt rows cascade-delete via FK.
func (w *WorkspaceStore) DeleteQuestion(slug string) error {
	if _, err := w.GetQuestionBySlug(slug); err != nil {
		return err
	}

	quizzes, err := w.GetQuizzes()
	if err != nil {
		return fmt.Errorf("check quiz references: %w", err)
	}
	for _, qz := range quizzes {
		var items []string
		if err := json.Unmarshal([]byte(qz.Items), &items); err != nil {
			continue // malformed items JSON — skip, don't block deletion
		}
		for _, s := range items {
			if s == slug {
				return fmt.Errorf("delete question %q: %w", slug, ErrQuestionInUse)
			}
		}
	}

	_, err = w.db().Exec(
		"DELETE FROM questions WHERE workspace_id = ? AND slug = ?",
		w.ws.ID, slug,
	)
	if err != nil {
		return fmt.Errorf("delete question %q: %w", slug, err)
	}
	return nil
}

// ── Quizzes ──

// GetQuizzes returns all quizzes in this workspace, ordered by title.
func (w *WorkspaceStore) GetQuizzes() ([]Quiz, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM quizzes WHERE workspace_id = ? ORDER BY title ASC", quizColumns),
		w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanQuizzes(rows)
}

// GetQuizBySlug returns a single quiz by its slug, or an error if not found.
func (w *WorkspaceStore) GetQuizBySlug(slug string) (*Quiz, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM quizzes WHERE workspace_id = ? AND slug = ?", quizColumns),
		w.ws.ID, slug,
	)
	quiz, err := scanQuiz(row)
	if err != nil {
		return nil, fmt.Errorf("quiz %q not found: %w", slug, err)
	}
	return &quiz, nil
}

// GetQuizByID returns a single quiz by its primary key.
func (w *WorkspaceStore) GetQuizByID(id int64) (*Quiz, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM quizzes WHERE workspace_id = ? AND id = ?", quizColumns),
		w.ws.ID, id,
	)
	quiz, err := scanQuiz(row)
	if err != nil {
		return nil, fmt.Errorf("quiz %d not found: %w", id, err)
	}
	return &quiz, nil
}

// AddQuiz creates a new quiz in this workspace. WorkspaceID is set
// automatically and the slug is derived from the title if empty.
func (w *WorkspaceStore) AddQuiz(q Quiz) (Quiz, error) {
	q.WorkspaceID = w.ws.ID
	now := nowTimestamp()

	if q.Slug == "" {
		q.Slug = Slugify(q.Title)
	}

	result, err := w.db().Exec(
		`INSERT INTO quizzes (workspace_id, title, slug, description, items, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		q.WorkspaceID, q.Title, q.Slug, q.Description, q.Items, now, now,
	)
	if err != nil {
		return Quiz{}, fmt.Errorf("add quiz: %w", err)
	}
	id, _ := result.LastInsertId()
	q.ID = id
	q.CreatedAt = now
	q.UpdatedAt = now
	return q, nil
}

// ── Quiz Attempts ──

// GetWeakQuestions returns questions sorted by accuracy ascending, using
// only completed quiz attempts. Questions with zero attempts (null accuracy)
// sort first. The limit caps the result count.
func (w *WorkspaceStore) GetWeakQuestions(limit int) ([]WeakQuestionResult, error) {
	// Fetch all questions for this workspace.
	questions, err := w.GetQuestions()
	if err != nil {
		return nil, err
	}

	// Fetch accuracy per question from completed attempts only.
	type acc struct {
		QuestionID    int64
		Correct       int
		Total         int
		LastAttempted string
	}
	var accs []acc
	rows, err := w.db().Query(
		`SELECT a.question_id,
		   SUM(CASE WHEN a.correct = 1 THEN 1 ELSE 0 END) AS correct,
		   COUNT(*) AS total,
		   MAX(a.created_at) AS last_attempted
		 FROM attempts a
		 JOIN quiz_attempts qa ON a.quiz_attempt_id = qa.id
		 WHERE qa.workspace_id = ? AND qa.status = 'completed'
		 GROUP BY a.question_id`,
		w.ws.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("query question accuracy: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a acc
		if err := rows.Scan(&a.QuestionID, &a.Correct, &a.Total, &a.LastAttempted); err != nil {
			return nil, fmt.Errorf("scan accuracy: %w", err)
		}
		accs = append(accs, a)
	}

	accMap := map[int64]acc{}
	for _, a := range accs {
		accMap[a.QuestionID] = a
	}

	// Build results.
	out := make([]WeakQuestionResult, len(questions))
	for i, q := range questions {
		out[i] = WeakQuestionResult{Question: q}
		if a, ok := accMap[q.ID]; ok {
			out[i].Correct = a.Correct
			out[i].Total = a.Total
			out[i].HasData = true
			out[i].LastAttempted = a.LastAttempted
		}
	}

	// Sort: null accuracy (HasData=false) first, then by accuracy ascending.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			if !out[j-1].HasData && out[j].HasData {
				break
			}
			if out[j-1].HasData && out[j].HasData {
				prevAcc := float64(out[j-1].Correct) / float64(out[j-1].Total)
				curAcc := float64(out[j].Correct) / float64(out[j].Total)
				if prevAcc <= curAcc {
					break
				}
			}
			out[j-1], out[j] = out[j], out[j-1]
		}
	}

	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ErrQuizHasInProgress signals that a quiz has in-progress attempts and
// cannot be revised until they complete or are abandoned.
var ErrQuizHasInProgress = errors.New("quiz has in-progress attempts")

// UpdateQuizItems updates a quiz's items JSON. Rejects if any in-progress
// quiz attempts exist for this quiz.
func (w *WorkspaceStore) UpdateQuizItems(slug string, items string) error {
	quiz, err := w.GetQuizBySlug(slug)
	if err != nil {
		return err
	}

	// Block if in-progress attempts exist.
	attempts, err := w.GetQuizAttempts(quiz.ID)
	if err != nil {
		return fmt.Errorf("check in-progress attempts: %w", err)
	}
	for _, a := range attempts {
		if a.Status == "in_progress" {
			return fmt.Errorf("cannot revise quiz %q: %w", slug, ErrQuizHasInProgress)
		}
	}

	now := nowTimestamp()
	_, err = w.db().Exec(
		"UPDATE quizzes SET items = ?, updated_at = ? WHERE id = ?",
		items, now, quiz.ID,
	)
	if err != nil {
		return fmt.Errorf("update quiz items: %w", err)
	}
	return nil
}

// DeleteQuiz removes a quiz by slug. Blocks if the quiz has in-progress
// attempts (ErrQuizHasInProgress). Completed attempt history cascades
// with the quiz via FK (quiz_attempts.quiz_id, attempts.quiz_attempt_id).
func (w *WorkspaceStore) DeleteQuiz(slug string) error {
	quiz, err := w.GetQuizBySlug(slug)
	if err != nil {
		return err
	}

	attempts, err := w.GetQuizAttempts(quiz.ID)
	if err != nil {
		return fmt.Errorf("check in-progress attempts: %w", err)
	}
	for _, a := range attempts {
		if a.Status == "in_progress" {
			return fmt.Errorf("cannot delete quiz %q: %w", slug, ErrQuizHasInProgress)
		}
	}

	_, err = w.db().Exec(
		"DELETE FROM quizzes WHERE workspace_id = ? AND slug = ?",
		w.ws.ID, slug,
	)
	if err != nil {
		return fmt.Errorf("delete quiz %q: %w", slug, err)
	}
	return nil
}

// ── Quiz Attempt lifecycle ──

// CreateQuizAttempt starts a new attempt for the given quiz. The attempt is
// created with status in_progress.
func (w *WorkspaceStore) CreateQuizAttempt(quizID int64) (QuizAttempt, error) {
	now := nowTimestamp()
	result, err := w.db().Exec(
		`INSERT INTO quiz_attempts (workspace_id, quiz_id, status, started_at)
		 VALUES (?, ?, 'in_progress', ?)`,
		w.ws.ID, quizID, now,
	)
	if err != nil {
		return QuizAttempt{}, fmt.Errorf("create quiz attempt: %w", err)
	}
	id, _ := result.LastInsertId()
	return QuizAttempt{
		ID: id, WorkspaceID: w.ws.ID, QuizID: quizID,
		Status: "in_progress", StartedAt: now,
	}, nil
}

// GetQuizAttempt fetches a quiz attempt only if it belongs to quizID.
func (w *WorkspaceStore) GetQuizAttempt(quizID, attemptID int64) (*QuizAttempt, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM quiz_attempts WHERE id = ? AND quiz_id = ?", quizAttemptColumns),
		attemptID, quizID,
	)
	a, err := scanQuizAttempt(row)
	if err != nil {
		return nil, fmt.Errorf("quiz attempt %d not found for quiz %d: %w", attemptID, quizID, err)
	}
	return &a, nil
}

// GetQuizAttempts returns all attempts for a quiz, newest first.
func (w *WorkspaceStore) GetQuizAttempts(quizID int64) ([]QuizAttempt, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM quiz_attempts WHERE quiz_id = ? ORDER BY started_at DESC, id DESC", quizAttemptColumns),
		quizID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QuizAttempt
	for rows.Next() {
		a, err := scanQuizAttempt(rows)
		if err != nil {
			return nil, fmt.Errorf("scan quiz attempt: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAttempts returns all answers for a quiz attempt, ordered by creation.
func (w *WorkspaceStore) GetAttempts(quizAttemptID int64) ([]Attempt, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM attempts WHERE quiz_attempt_id = ? ORDER BY created_at ASC", attemptColumns),
		quizAttemptID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttempts(rows)
}

// SubmitAttempt records a single answer and returns the resulting Attempt
// row. Returns an error if the parent quiz attempt is not in_progress or if
// the question is not part of the attempt's quiz.
//
// For choice mode: response is the selected option index; the server grades
// it via Config.Grade() and clientCorrect is ignored.
// For recall mode: the client self-grades and passes clientCorrect; the
// server stores it as-is (never overrides the learner's self-assessment).
func (w *WorkspaceStore) SubmitAttempt(quizAttemptID, questionID int64, response string, latencyMs int, clientCorrect *bool) (Attempt, error) {
	tx, err := w.db().Begin()
	if err != nil {
		return Attempt{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	// State machine guard: attempt must be in_progress.
	qa, err := scanQuizAttempt(tx.QueryRow(
		fmt.Sprintf("SELECT %s FROM quiz_attempts WHERE id = ?", quizAttemptColumns),
		quizAttemptID,
	))
	if err != nil {
		return Attempt{}, fmt.Errorf("quiz attempt %d not found: %w", quizAttemptID, err)
	}
	if qa.Status != "in_progress" {
		return Attempt{}, fmt.Errorf("cannot submit to %s attempt", qa.Status)
	}

	quiz, err := w.GetQuizByID(qa.QuizID)
	if err != nil {
		return Attempt{}, fmt.Errorf("load quiz for attempt: %w", err)
	}
	items, err := quiz.ParseItems()
	if err != nil {
		return Attempt{}, err
	}

	// Resolve the question + config to determine grading mode.
	question, err := w.GetQuestionByID(questionID)
	if err != nil {
		return Attempt{}, err
	}
	if !slices.Contains(items, question.Slug) {
		return Attempt{}, fmt.Errorf("question %d is not part of quiz %d", questionID, qa.QuizID)
	}
	cfg, err := question.ParseConfig()
	if err != nil {
		return Attempt{}, err
	}

	var correct bool
	switch cfg.Mode() {
	case "choice":
		// Server grades choice questions.
		correct, err = cfg.Grade(response)
		if err != nil {
			return Attempt{}, err
		}
	case "recall":
		// Client self-grades recall questions; server stores as-is.
		if clientCorrect == nil {
			return Attempt{}, fmt.Errorf("recall questions require a client_correct value")
		}
		correct = *clientCorrect
	default:
		return Attempt{}, fmt.Errorf("unknown question mode %q", cfg.Mode())
	}

	now := nowTimestamp()
	if _, err := tx.Exec(
		`DELETE FROM attempts WHERE quiz_attempt_id = ? AND question_id = ?`,
		quizAttemptID, questionID,
	); err != nil {
		return Attempt{}, fmt.Errorf("delete previous attempt: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO attempts (quiz_attempt_id, question_id, correct, response, latency_ms, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(quiz_attempt_id, question_id) DO UPDATE SET
		     correct = excluded.correct,
		     response = excluded.response,
		     latency_ms = excluded.latency_ms,
		     created_at = excluded.created_at`,
		quizAttemptID, questionID, correct, response, latencyMs, now,
	); err != nil {
		return Attempt{}, fmt.Errorf("insert attempt: %w", err)
	}

	var id int64
	if err := tx.QueryRow(
		`SELECT id FROM attempts WHERE quiz_attempt_id = ? AND question_id = ?`,
		quizAttemptID, questionID,
	).Scan(&id); err != nil {
		return Attempt{}, fmt.Errorf("read attempt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Attempt{}, fmt.Errorf("commit attempt: %w", err)
	}
	return Attempt{
		ID: id, QuizAttemptID: quizAttemptID, QuestionID: questionID,
		Correct: &correct, Response: response, LatencyMs: &latencyMs,
		CreatedAt: now,
	}, nil
}

// CompleteQuizAttempt marks an attempt as completed. Enforces that the
// current status is in_progress.
func (w *WorkspaceStore) CompleteQuizAttempt(id int64) error {
	return w.transitionQuizAttempt(id, "in_progress", "completed")
}

// AbandonQuizAttempt marks an attempt as abandoned. Enforces that the
// current status is in_progress.
func (w *WorkspaceStore) AbandonQuizAttempt(id int64) error {
	return w.transitionQuizAttempt(id, "in_progress", "abandoned")
}

func (w *WorkspaceStore) transitionQuizAttempt(id int64, fromStatus, toStatus string) error {
	now := nowTimestamp()
	var completedAt interface{}
	if toStatus == "completed" {
		completedAt = now
	}
	res, err := w.db().Exec(
		`UPDATE quiz_attempts SET status = ?, completed_at = ? WHERE id = ? AND status = ?`,
		toStatus, completedAt, id, fromStatus,
	)
	if err != nil {
		return fmt.Errorf("transition quiz attempt to %s: %w", toStatus, err)
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return fmt.Errorf("quiz attempt %d not in %s state", id, fromStatus)
	}
	return nil
}

// ScoreAttempt returns (correct, total) for a quiz attempt via SQL aggregation.
func (w *WorkspaceStore) ScoreAttempt(quizAttemptID int64) (correct, total int) {
	// Deduplicate by question_id — take the latest answer per question.
	row := w.db().QueryRow(
		`SELECT COUNT(CASE WHEN correct = 1 THEN 1 END), COUNT(DISTINCT question_id)
		 FROM attempts a
		 WHERE quiz_attempt_id = ?
		   AND id = (SELECT MAX(id) FROM attempts WHERE quiz_attempt_id = a.quiz_attempt_id AND question_id = a.question_id)`,
		quizAttemptID,
	)
	_ = row.Scan(&correct, &total)
	return correct, total
}

// GetQuestionByID fetches a single question by its primary key.
func (w *WorkspaceStore) GetQuestionByID(id int64) (*Question, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM questions WHERE workspace_id = ? AND id = ?", questionColumns),
		w.ws.ID, id,
	)
	q, err := scanQuestion(row)
	if err != nil {
		return nil, fmt.Errorf("question %d not found: %w", id, err)
	}
	return &q, nil
}

// ── References ──

// GetRefs returns all references in this workspace.
func (w *WorkspaceStore) GetRefs() ([]Reference, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM references_t WHERE workspace_id = ? ORDER BY title ASC", refColumns),
		w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRefs(rows)
}

// GetRefBySlug returns a single reference by its slug, or an error if not found.
func (w *WorkspaceStore) GetRefBySlug(slug string) (*Reference, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM references_t WHERE workspace_id = ? AND slug = ?", refColumns),
		w.ws.ID, slug,
	)
	ref, err := scanRef(row)
	if err != nil {
		return nil, fmt.Errorf("reference %q not found: %w", slug, err)
	}
	return &ref, nil
}

// GetRefByFilename returns a single reference by its filename, or an error
// if not found. Used by the iframe HTML handler to resolve a ref's ID.
func (w *WorkspaceStore) GetRefByFilename(filename string) (*Reference, error) {
	row := w.db().QueryRow(
		fmt.Sprintf("SELECT %s FROM references_t WHERE workspace_id = ? AND filename = ?", refColumns),
		w.ws.ID, filename,
	)
	ref, err := scanRef(row)
	if err != nil {
		return nil, fmt.Errorf("reference %q not found: %w", filename, err)
	}
	return &ref, nil
}

// SearchRefs performs full-text search within this workspace.
func (w *WorkspaceStore) SearchRefs(query string) ([]Reference, error) {
	q := buildFTSQuery(query)
	if q == "" {
		return []Reference{}, nil
	}
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM refs_fts JOIN references_t ON references_t.id = refs_fts.rowid WHERE refs_fts MATCH ? AND references_t.workspace_id = ? ORDER BY bm25(refs_fts, %s), references_t.title ASC", refColumnsQualified, bm25Weights),
		q, w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRefs(rows)
}

// SearchQuizzes performs full-text search within this workspace. Quizzes are
// DB-only, so the FTS index is trigger-maintained (no file-extraction step).
func (w *WorkspaceStore) SearchQuizzes(query string) ([]Quiz, error) {
	q := buildFTSQuery(query)
	if q == "" {
		return []Quiz{}, nil
	}
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM quizzes_fts JOIN quizzes ON quizzes.id = quizzes_fts.rowid WHERE quizzes_fts MATCH ? AND quizzes.workspace_id = ? ORDER BY bm25(quizzes_fts, %s), quizzes.title ASC", quizColumnsQualified, quizBm25Weights),
		q, w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanQuizzes(rows)
}

// AddRef creates a new reference in this workspace. WorkspaceID is set
// automatically from the scoped workspace.
func (w *WorkspaceStore) AddRef(r Reference) (Reference, error) {
	r.WorkspaceID = w.ws.ID
	now := nowTimestamp()

	if r.Slug == "" {
		r.Slug = Slugify(r.Title)
	}

	result, err := w.db().Exec(
		`INSERT INTO references_t (workspace_id, title, slug, filename, path, summary, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		r.WorkspaceID, r.Title, r.Slug, r.Filename, r.Path, r.Summary, now, now,
	)
	if err != nil {
		return Reference{}, fmt.Errorf("add reference: %w", err)
	}
	id, _ := result.LastInsertId()
	r.ID = id
	r.CreatedAt = now
	r.UpdatedAt = now
	return r, nil
}

// ── Highlights ──

// GetHighlights returns all highlights for a document in this workspace,
// ordered by creation (oldest first). docType is 'lesson' or 'ref'; docID
// is the lesson or reference primary key.
func (w *WorkspaceStore) GetHighlights(docType string, docID int64) ([]Highlight, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM highlights WHERE workspace_id = ? AND doc_type = ? AND doc_id = ? ORDER BY created_at ASC", highlightColumns),
		w.ws.ID, docType, docID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanHighlights(rows)
}

// CreateHighlight creates a new highlight in this workspace. WorkspaceID is
// set automatically from the scoped workspace. Color defaults to the Nord
// yellow (#EBCB8B) when empty; anchor_data defaults to '{}' when empty.
func (w *WorkspaceStore) CreateHighlight(h Highlight) (Highlight, error) {
	h.WorkspaceID = w.ws.ID
	if h.Color == "" {
		h.Color = "#EBCB8B"
	}
	if h.AnchorData == "" {
		h.AnchorData = "{}"
	}
	now := nowTimestamp()
	result, err := w.db().Exec(
		`INSERT INTO highlights (workspace_id, doc_type, doc_id, color, note_text, anchor_data, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		h.WorkspaceID, h.DocType, h.DocID, h.Color, h.NoteText, h.AnchorData, now, now,
	)
	if err != nil {
		return Highlight{}, fmt.Errorf("create highlight: %w", err)
	}
	id, _ := result.LastInsertId()
	h.ID = id
	h.CreatedAt = now
	h.UpdatedAt = now
	return h, nil
}

// UpdateHighlight updates a highlight's color and note text. The anchor
// data is immutable after creation. Color defaults to Nord yellow when empty
// (same safety net as CreateHighlight). Returns ErrHighlightNotFound if the
// highlight doesn't exist in this workspace.
func (w *WorkspaceStore) UpdateHighlight(id int64, color, noteText string) error {
	if color == "" {
		color = "#EBCB8B"
	}
	now := nowTimestamp()
	res, err := w.db().Exec(
		"UPDATE highlights SET color = ?, note_text = ?, updated_at = ? WHERE id = ? AND workspace_id = ?",
		color, noteText, now, id, w.ws.ID,
	)
	if err != nil {
		return fmt.Errorf("update highlight %d: %w", id, err)
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return ErrHighlightNotFound
	}
	return nil
}

// ErrHighlightNotFound signals that a highlight doesn't exist in this workspace.
var ErrHighlightNotFound = errors.New("highlight not found")

// DeleteHighlight hard-deletes a highlight by ID. Workspace-scoped so a stale
// ID from another workspace can't be deleted. Returns ErrHighlightNotFound
// if the highlight doesn't exist in this workspace.
func (w *WorkspaceStore) DeleteHighlight(id int64) error {
	res, err := w.db().Exec(
		"DELETE FROM highlights WHERE id = ? AND workspace_id = ?",
		id, w.ws.ID,
	)
	if err != nil {
		return fmt.Errorf("delete highlight %d: %w", id, err)
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return ErrHighlightNotFound
	}
	return nil
}

// ── Workspace-scoped mutations ──

// SetLastViewed records which item was last viewed in this workspace.
func (w *WorkspaceStore) SetLastViewed(itemType string, slug string) error {
	return w.store.SetLastViewed(w.ws.ID, itemType, slug)
}

// Touch updates the last_studied timestamp for this workspace.
func (w *WorkspaceStore) Touch() error {
	return w.store.TouchWorkspace(w.ws.ID)
}

// UpdateMission updates the mission_why field for this workspace.
func (w *WorkspaceStore) UpdateMission(missionWhy string) error {
	return w.store.UpdateWorkspaceMission(w.ws.ID, missionWhy)
}

// UpdateTopic updates the topic field for this workspace.
func (w *WorkspaceStore) UpdateTopic(topic string) error {
	return w.store.UpdateWorkspaceTopic(w.ws.ID, topic)
}

// ── Deep create/revise/supersede methods ──

// CreateLesson creates a new lesson: sequencing, slugify, filename, write file,
// DB row — all in one method. The CLI shrinks to parse-and-call.
func (w *WorkspaceStore) CreateLesson(title, bodyHTML string) (Lesson, error) {
	now := nowTimestamp()

	var maxSeq int
	w.db().Get(&maxSeq, "SELECT COALESCE(MAX(sequence_number), 0) FROM lessons WHERE workspace_id = ?", w.ws.ID)
	seqNum := maxSeq + 1

	slug := Slugify(title)
	filename := slug + ".html"
	bodyText := extract.FromHTML(bodyHTML)

	tx, err := w.db().Begin()
	if err != nil {
		return Lesson{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.Exec(
		`INSERT INTO lessons (workspace_id, title, sequence_number, slug, filename, path, summary, body_text, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ws.ID, title, seqNum, slug, filename, w.Layout().LessonRelPath(filename), "", bodyText, now, now,
	)
	if err != nil {
		return Lesson{}, fmt.Errorf("insert lesson: %w", err)
	}

	if err := writeToFile(w.Layout().LessonPath(filename), bodyHTML); err != nil {
		return Lesson{}, fmt.Errorf("write lesson file: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return Lesson{}, fmt.Errorf("commit tx: %w", err)
	}

	id, _ := result.LastInsertId()

	return Lesson{
		ID: id, WorkspaceID: w.ws.ID, Title: title, SequenceNumber: seqNum,
		Slug: slug, Filename: filename, Path: w.Layout().LessonRelPath(filename),
		BodyText: bodyText, CreatedAt: now, UpdatedAt: now,
	}, nil
}

// ReviseLesson overwrites a lesson's content in place. Sequence and filename
// are unchanged. A nil bodyHTML is a metadata-only revise: the body file and
// its indexed body_text are left untouched; only title/summary/updated_at move.
func (w *WorkspaceStore) ReviseLesson(seq int, bodyHTML *string, title *string, summary *string) error {
	current, err := w.GetLessonBySeq(seq)
	if err != nil {
		return fmt.Errorf("find lesson: %w", err)
	}
	if bodyHTML == nil && title == nil && summary == nil {
		return fmt.Errorf("nothing to revise: pass a new body, title, or summary")
	}

	now := nowTimestamp()
	t := current.Title
	if title != nil {
		t = *title
	}
	s := current.Summary
	if summary != nil {
		s = *summary
	}

	if bodyHTML == nil {
		_, err = w.db().Exec("UPDATE lessons SET title = ?, summary = ?, updated_at = ? WHERE id = ?", t, s, now, current.ID)
		return err
	}

	if err := writeToFile(w.Layout().LessonPath(current.Filename), *bodyHTML); err != nil {
		return fmt.Errorf("write lesson file: %w", err)
	}
	bodyText := extract.FromHTML(*bodyHTML)
	_, err = w.db().Exec("UPDATE lessons SET title = ?, summary = ?, body_text = ?, updated_at = ? WHERE id = ?", t, s, bodyText, now, current.ID)
	return err
}

// MoveLesson reorders a lesson within the workspace. fromSlug identifies the
// lesson to move; toSlug and pos identify the target position:
//   - "before" / "after": insert relative to toSlug
//   - "first": move to position 1
//   - "last": move to the end
//
// Returns the old and new sequence numbers (for CLI output and live-sync).
// All cascade effects (quiz links, last_viewed) are updated atomically.
func (w *WorkspaceStore) MoveLesson(fromSlug, toSlug, pos string) (oldSeq, newSeq int, err error) {
	from, err := w.GetLessonBySlug(fromSlug)
	if err != nil {
		return 0, 0, fmt.Errorf("source lesson: %w", err)
	}

	lessons, err := w.GetLessons()
	if err != nil {
		return 0, 0, fmt.Errorf("list lessons: %w", err)
	}

	// Compute target sequence.
	var targetSeq int
	switch pos {
	case "first":
		targetSeq = 1
	case "last":
		targetSeq = len(lessons)
	case "before", "after":
		to, err := w.GetLessonBySlug(toSlug)
		if err != nil {
			return 0, 0, fmt.Errorf("target lesson: %w", err)
		}
		targetSeq = to.SequenceNumber
		if pos == "after" {
			targetSeq++
		}
		// Adjust if moving down (source is before target).
		if from.SequenceNumber < to.SequenceNumber {
			targetSeq--
		}
	default:
		return 0, 0, fmt.Errorf("invalid position: %q (use before, after, first, or last)", pos)
	}

	if targetSeq < 1 {
		targetSeq = 1
	}
	if targetSeq > len(lessons) {
		targetSeq = len(lessons)
	}

	oldSeq = from.SequenceNumber
	newSeq = targetSeq
	if oldSeq == newSeq {
		return oldSeq, newSeq, nil // no-op
	}

	// Shift sequence numbers in a transaction.
	now := nowTimestamp()
	tx, err := w.db().Begin()
	if err != nil {
		return 0, 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	if oldSeq < newSeq {
		// Moving down: shift [oldSeq+1 .. newSeq] down by 1.
		_, err = tx.Exec(`UPDATE lessons SET sequence_number = sequence_number - 1 WHERE workspace_id = ? AND sequence_number > ? AND sequence_number <= ?`, w.ws.ID, oldSeq, newSeq)
	} else {
		// Moving up: shift [newSeq .. oldSeq-1] up by 1.
		_, err = tx.Exec(`UPDATE lessons SET sequence_number = sequence_number + 1 WHERE workspace_id = ? AND sequence_number >= ? AND sequence_number < ?`, w.ws.ID, newSeq, oldSeq)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("shift sequences: %w", err)
	}

	// Set moved lesson to target position.
	_, err = tx.Exec(`UPDATE lessons SET sequence_number = ?, updated_at = ? WHERE id = ?`, newSeq, now, from.ID)
	if err != nil {
		return 0, 0, fmt.Errorf("set target position: %w", err)
	}

	// Note: quiz links use lesson_slug (stable identity), not sequence number.
	// No quiz cascade needed — slug links survive reorder.

	// Note: last_lesson_slug uses stable identity, not sequence number.
	// No cascade needed — slug links survive reorder.

	if err = tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit tx: %w", err)
	}

	return oldSeq, newSeq, nil
}

// insertRecord is the deep core of record creation: it computes the next
// sequence number, slug, filename, and body_text, then runs the INSERT via
// the given executor without beginning or committing a transaction. This
// lets the caller own the transaction boundary — CreateRecord wraps it in its
// own tx (a file-write-failure guard), and SupersedeRecord wraps it together
// with the supersede UPDATE so both commit atomically (LEARN-105). Takes
// sqlx.Ext (satisfied by *sqlx.DB and *sqlx.Tx); migrates to ExtContext when
// LEARN-101 lands.
func (w *WorkspaceStore) insertRecord(ext sqlx.Ext, title, bodyMD, summary string) (LearningRecord, error) {
	now := nowTimestamp()

	var maxSeq int
	if err := ext.QueryRowx(
		"SELECT COALESCE(MAX(sequence_number), 0) FROM learning_records WHERE workspace_id = ?",
		w.ws.ID,
	).Scan(&maxSeq); err != nil {
		return LearningRecord{}, fmt.Errorf("compute record sequence: %w", err)
	}
	seqNum := maxSeq + 1

	slug := Slugify(title)
	filename := slug + ".md"
	bodyText := extract.FromMarkdown(bodyMD)

	var supersededBy interface{}
	result, err := ext.Exec(
		`INSERT INTO learning_records (workspace_id, title, sequence_number, slug, filename, path, status, superseded_by, summary, body_text, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, 'active', ?, ?, ?, ?, ?)`,
		w.ws.ID, title, seqNum, slug, filename, w.Layout().RecordRelPath(filename), supersededBy, summary, bodyText, now, now,
	)
	if err != nil {
		return LearningRecord{}, fmt.Errorf("insert record: %w", err)
	}

	id, _ := result.LastInsertId()
	return LearningRecord{
		ID: id, WorkspaceID: w.ws.ID, Title: title, SequenceNumber: seqNum,
		Slug: slug, Filename: filename, Path: w.Layout().RecordRelPath(filename),
		Status: "active", Summary: summary, BodyText: bodyText, CreatedAt: now, UpdatedAt: now,
	}, nil
}

// CreateRecord creates a new learning record: sequencing, slugify, filename,
// write file, DB row — all in one method. The tx is a file-write-failure
// guard: if writeToFile fails, the deferred Rollback discards the
// uncommitted INSERT so no orphaned DB row is left.
func (w *WorkspaceStore) CreateRecord(title, bodyMD, summary string) (LearningRecord, error) {
	tx, err := w.db().Beginx()
	if err != nil {
		return LearningRecord{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	rec, err := w.insertRecord(tx, title, bodyMD, summary)
	if err != nil {
		return LearningRecord{}, err
	}

	if err := writeToFile(w.Layout().RecordPath(rec.Filename), bodyMD); err != nil {
		return LearningRecord{}, fmt.Errorf("write record file: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return LearningRecord{}, fmt.Errorf("commit tx: %w", err)
	}
	return rec, nil
}

// SupersedeRecord atomically creates a new record and marks the old one as
// superseded: the new record's INSERT and the old record's UPDATE commit
// together in one transaction. writeToFile for the new record runs inside
// the tx (matching CreateRecord's ordering) — if it fails, the deferred
// Rollback discards both DB mutations, so neither a dangling new record nor
// a half-superseded old record is left behind (LEARN-105). Returns the new
// and old records.
func (w *WorkspaceStore) SupersedeRecord(seq int, title, bodyMD, summary string) (LearningRecord, LearningRecord, error) {
	old, err := w.GetRecordBySeq(seq)
	if err != nil {
		return LearningRecord{}, LearningRecord{}, fmt.Errorf("find old record: %w", err)
	}

	tx, err := w.db().Beginx()
	if err != nil {
		return LearningRecord{}, LearningRecord{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	created, err := w.insertRecord(tx, title, bodyMD, summary)
	if err != nil {
		return LearningRecord{}, LearningRecord{}, err
	}

	now := nowTimestamp()
	if _, err := tx.Exec(
		"UPDATE learning_records SET status = 'superseded', superseded_by = ?, updated_at = ? WHERE id = ?",
		created.ID, now, old.ID,
	); err != nil {
		return LearningRecord{}, LearningRecord{}, fmt.Errorf("supersede old record: %w", err)
	}

	if err := writeToFile(w.Layout().RecordPath(created.Filename), bodyMD); err != nil {
		return LearningRecord{}, LearningRecord{}, fmt.Errorf("write record file: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return LearningRecord{}, LearningRecord{}, fmt.Errorf("commit tx: %w", err)
	}

	old.Status = "superseded"
	old.SupersededBy = created.ID
	old.UpdatedAt = now

	return created, *old, nil
}

// ErrRefSlugExists signals that a reference with the given slug already
// exists in the workspace. Callers (e.g. the CLI) wrap it into a user-facing
// message that hints at the revise command.
var ErrRefSlugExists = errors.New("reference slug already exists")

// CreateRef creates a new reference: slug-based filename, write file, DB row.
func (w *WorkspaceStore) CreateRef(title, bodyHTML string) (Reference, error) {
	now := nowTimestamp()

	slug := Slugify(title)
	filename := slug + ".html"

	// Check for duplicate slug
	existing, _ := w.GetRefs()
	for _, r := range existing {
		if r.Slug == slug {
			return Reference{}, fmt.Errorf("reference with slug %q already exists: %w", slug, ErrRefSlugExists)
		}
	}

	bodyText := extract.FromHTML(bodyHTML)

	tx, err := w.db().Begin()
	if err != nil {
		return Reference{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.Exec(
		`INSERT INTO references_t (workspace_id, title, slug, filename, path, summary, body_text, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ws.ID, title, slug, filename, w.Layout().RefRelPath(filename), "", bodyText, now, now,
	)
	if err != nil {
		return Reference{}, fmt.Errorf("insert reference: %w", err)
	}

	if err := writeToFile(w.Layout().RefPath(filename), bodyHTML); err != nil {
		return Reference{}, fmt.Errorf("write reference file: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return Reference{}, fmt.Errorf("commit tx: %w", err)
	}

	id, _ := result.LastInsertId()

	return Reference{
		ID: id, WorkspaceID: w.ws.ID, Title: title, Slug: slug,
		Filename: filename, Path: w.Layout().RefRelPath(filename),
		BodyText: bodyText, CreatedAt: now, UpdatedAt: now,
	}, nil
}

// ReviseRef overwrites a reference's content in place. Slug is unchanged.
// A nil bodyHTML is a metadata-only revise: the body file and its indexed
// body_text are left untouched; only title/summary/updated_at move.
func (w *WorkspaceStore) ReviseRef(slug string, bodyHTML *string, title *string, summary *string) error {
	current, err := w.GetRefBySlug(slug)
	if err != nil {
		return fmt.Errorf("find reference: %w", err)
	}
	if bodyHTML == nil && title == nil && summary == nil {
		return fmt.Errorf("nothing to revise: pass a new body, title, or summary")
	}

	now := nowTimestamp()
	t := current.Title
	if title != nil {
		t = *title
	}
	s := current.Summary
	if summary != nil {
		s = *summary
	}

	if bodyHTML == nil {
		_, err = w.db().Exec("UPDATE references_t SET title = ?, summary = ?, updated_at = ? WHERE id = ?", t, s, now, current.ID)
		return err
	}

	if err := writeToFile(w.Layout().RefPath(current.Filename), *bodyHTML); err != nil {
		return fmt.Errorf("write reference file: %w", err)
	}
	bodyText := extract.FromHTML(*bodyHTML)
	_, err = w.db().Exec("UPDATE references_t SET title = ?, summary = ?, body_text = ?, updated_at = ? WHERE id = ?", t, s, bodyText, now, current.ID)
	return err
}

// ── Glossary Terms ──

// GetGlossaryTerms returns all glossary terms in this workspace, ordered by
// category (uncategorised last) then term alphabetically.
func (w *WorkspaceStore) GetGlossaryTerms() ([]GlossaryTerm, error) {
	rows, err := w.db().Query(
		fmt.Sprintf(`SELECT %s FROM glossary_terms WHERE workspace_id = ?
			ORDER BY CASE WHEN category IS NULL OR category = '' THEN 1 ELSE 0 END,
			category COLLATE NOCASE ASC, term COLLATE NOCASE ASC`, glossaryTermColumns),
		w.ws.ID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanGlossaryTerms(rows)
}

// AddGlossaryTerm inserts or updates a single glossary term for the workspace.
// If a term with the same name (case-insensitive) already exists, it is updated.
// Empty category/avoid strings are treated as "leave unchanged" on update —
// to clear a category or avoid, delete the term and re-add it.
func (w *WorkspaceStore) AddGlossaryTerm(term, definition, category, avoid string) error {
	term = strings.TrimSpace(term)
	definition = strings.TrimSpace(definition)
	category = strings.TrimSpace(category)
	avoid = strings.TrimSpace(avoid)
	if term == "" {
		return fmt.Errorf("term must not be empty")
	}
	if definition == "" {
		return fmt.Errorf("definition must not be empty")
	}
	now := nowTimestamp()
	_, err := w.db().Exec(
		`INSERT INTO glossary_terms (workspace_id, term, definition, category, avoid, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(workspace_id, term) DO UPDATE SET
			definition = excluded.definition,
			category = COALESCE(NULLIF(excluded.category, ''), glossary_terms.category),
			avoid = COALESCE(NULLIF(excluded.avoid, ''), glossary_terms.avoid),
			updated_at = excluded.updated_at`,
		w.ws.ID, term, definition, category, avoid, now, now,
	)
	if err != nil {
		return fmt.Errorf("upsert term %q: %w", term, err)
	}
	return nil
}

// DeleteGlossaryTerm removes a glossary term by name (case-insensitive).
// Returns nil if the term doesn't exist — delete is idempotent.
func (w *WorkspaceStore) DeleteGlossaryTerm(term string) error {
	term = strings.TrimSpace(term)
	if term == "" {
		return fmt.Errorf("term must not be empty")
	}
	_, err := w.db().Exec(
		"DELETE FROM glossary_terms WHERE workspace_id = ? AND term = ? COLLATE NOCASE",
		w.ws.ID, term,
	)
	if err != nil {
		return fmt.Errorf("delete term %q: %w", term, err)
	}
	return nil
}

// ── Construction ──

// Workspace returns a WorkspaceStore scoped to the named workspace. The
// workspace is resolved (name→ID) once here; subsequent calls need not
// pass the ID. Returns an error if the workspace does not exist.
func (s *Store) Workspace(name string) (*WorkspaceStore, error) {
	ws, err := s.GetWorkspaceByName(name)
	if err != nil {
		return nil, fmt.Errorf("workspace %q not found: %w", name, err)
	}
	return &WorkspaceStore{store: s, ws: ws}, nil
}

// WorkspaceByID returns a WorkspaceStore scoped to the workspace with the
// given ID. Used when the ID is already known.
func (s *Store) WorkspaceByID(id int64) (*WorkspaceStore, error) {
	ws, err := s.GetWorkspace(id)
	if err != nil {
		return nil, fmt.Errorf("workspace %d not found: %w", id, err)
	}
	return &WorkspaceStore{store: s, ws: ws}, nil
}

// QuizDashboardData is the cross-workspace quiz summary for the dashboard.
type QuizDashboardData struct {
	RecentCompleted *CompletedQuizSummary
	InProgress      []InProgressSummary
}

type CompletedQuizSummary struct {
	WorkspaceName string
	QuizSlug      string
	QuizTitle     string
	AttemptID     int64
	Score         int
	Total         int
}

type InProgressSummary struct {
	WorkspaceName string
	QuizSlug      string
	QuizTitle     string
	AttemptID     int64
}

// GetQuizDashboardData returns the latest completed quiz across all
// workspaces and any in-progress attempts. This is a cross-workspace
// query on Store (not WorkspaceStore).
func (s *Store) GetQuizDashboardData() (QuizDashboardData, error) {
	var data QuizDashboardData

	// Latest completed quiz attempt across all workspaces.
	var rc struct {
		AttemptID   int64
		WorkspaceID int64
		QuizID      int64
		CompletedAt string
	}
	row := s.db.QueryRow(
		`SELECT qa.id, qa.workspace_id, qa.quiz_id, qa.completed_at
		 FROM quiz_attempts qa
		 WHERE qa.status = 'completed'
		 ORDER BY qa.completed_at DESC
		 LIMIT 1`,
	)
	if err := row.Scan(&rc.AttemptID, &rc.WorkspaceID, &rc.QuizID, &rc.CompletedAt); err == nil {
		wsStore, err := s.WorkspaceByID(rc.WorkspaceID)
		if err == nil {
			ws := wsStore.Workspace()
			quiz, err := wsStore.GetQuizByID(rc.QuizID)
			if err == nil {
				correct, total := wsStore.ScoreAttempt(rc.AttemptID)
				data.RecentCompleted = &CompletedQuizSummary{
					WorkspaceName: ws.Name,
					QuizSlug:      quiz.Slug,
					QuizTitle:     quiz.Title,
					AttemptID:     rc.AttemptID,
					Score:         correct,
					Total:         total,
				}
			}
		}
	}

	// In-progress attempts across all workspaces.
	rows, err := s.db.Query(
		`SELECT qa.id, qa.workspace_id, qa.quiz_id
		 FROM quiz_attempts qa
		 WHERE qa.status = 'in_progress'
		 ORDER BY qa.started_at DESC`,
	)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var ip struct {
				AttemptID   int64
				WorkspaceID int64
				QuizID      int64
			}
			if err := rows.Scan(&ip.AttemptID, &ip.WorkspaceID, &ip.QuizID); err != nil {
				continue
			}
			wsStore, err := s.WorkspaceByID(ip.WorkspaceID)
			if err != nil {
				continue
			}
			ws := wsStore.Workspace()
			quiz, err := wsStore.GetQuizByID(ip.QuizID)
			if err != nil {
				continue
			}
			data.InProgress = append(data.InProgress, InProgressSummary{
				WorkspaceName: ws.Name,
				QuizSlug:      quiz.Slug,
				QuizTitle:     quiz.Title,
				AttemptID:     ip.AttemptID,
			})
		}
	}

	return data, nil
}

// truncateSnippet returns a short preview of text, breaking at a word boundary.
// Used to show body content previews in search results when Summary is empty.
// stripLeadingTitle removes the first line of bodyText if it matches the
// entity's title, avoiding redundant text in search snippets.
func stripLeadingTitle(bodyText, title string) string {
	bodyText = strings.TrimSpace(bodyText)
	if title == "" {
		return bodyText
	}
	if strings.HasPrefix(bodyText, title) {
		rest := strings.TrimSpace(bodyText[len(title):])
		return rest
	}
	return bodyText
}

func truncateSnippet(s string, maxLen int) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) <= maxLen {
		return trimmed
	}
	cut := strings.LastIndex(trimmed[:maxLen], " ")
	if cut < 1 {
		cut = maxLen
	}
	return strings.TrimSpace(trimmed[:cut]) + "..."
}

// indexSpec parameterises indexEntity for a specific entity type T.
type indexSpec[T any] struct {
	table    string
	columns  string
	scan     func(RowScanner) ([]T, error)
	extract  func(string) string
	path     func(Layout, string) string
	ident    func(T) string
	label    string
	filename func(T) string
	id       func(T) int64
}

// indexEntity is a generic indexer replacing IndexLessons, IndexRefs, and
// IndexRecords. It queries rows with empty body_text, scans them, reads
// each file from disk, extracts plain text, and updates the DB row. Errors
// are collected per-item; processing continues with remaining items.
func indexEntity[T any](w *WorkspaceStore, spec indexSpec[T]) (int, error) {
	rows, err := w.db().Query(
		fmt.Sprintf("SELECT %s FROM %s WHERE workspace_id = ? AND body_text = ''", spec.columns, spec.table),
		w.ws.ID,
	)
	if err != nil {
		return 0, fmt.Errorf("query %s: %w", spec.label, err)
	}
	defer rows.Close()

	items, err := spec.scan(rows)
	if err != nil {
		return 0, fmt.Errorf("scan %s: %w", spec.label, err)
	}

	layout := w.Layout()
	return indexItems(items,
		func(item T) error {
			data, err := os.ReadFile(spec.path(layout, spec.filename(item)))
			if err != nil {
				return fmt.Errorf("read file: %w", err)
			}
			bodyText := spec.extract(string(data))
			if _, err := w.db().Exec(
				fmt.Sprintf("UPDATE %s SET body_text = ? WHERE id = ?", spec.table),
				bodyText, spec.id(item),
			); err != nil {
				return fmt.Errorf("update: %w", err)
			}
			return nil
		},
		spec.ident,
		spec.label,
	)
}

// IndexLessons reads all lessons with empty body_text, extracts plain text
// from their HTML files on disk, and updates the DB so the FTS index captures
// lesson body content. Returns the number of lessons updated and any errors.
// If one file fails, processing continues with the remaining lessons.
func (w *WorkspaceStore) IndexLessons() (int, error) {
	return indexEntity(w, indexSpec[Lesson]{
		table:    "lessons",
		columns:  lessonColumns,
		scan:     scanLessons,
		extract:  extract.FromHTML,
		path:     func(l Layout, f string) string { return l.LessonPath(f) },
		ident:    func(l Lesson) string { return fmt.Sprintf("%d (%s)", l.SequenceNumber, l.Filename) },
		label:    "lesson",
		filename: func(l Lesson) string { return l.Filename },
		id:       func(l Lesson) int64 { return l.ID },
	})
}

// IndexRefs reads all references with empty body_text, extracts plain text
// from their HTML files on disk, and updates the DB so the FTS index captures
// reference body content. Returns the number of references updated and any
// errors. If one file fails, processing continues with the remaining refs.
func (w *WorkspaceStore) IndexRefs() (int, error) {
	return indexEntity(w, indexSpec[Reference]{
		table:    "references_t",
		columns:  refColumns,
		scan:     scanRefs,
		extract:  extract.FromHTML,
		path:     func(l Layout, f string) string { return l.RefPath(f) },
		ident:    func(r Reference) string { return fmt.Sprintf("%s (%s)", r.Slug, r.Filename) },
		label:    "ref",
		filename: func(r Reference) string { return r.Filename },
		id:       func(r Reference) int64 { return r.ID },
	})
}

// IndexRecords reads all learning records with empty body_text, extracts plain
// text from their markdown files on disk, and updates the DB so the FTS index
// captures record body content. Returns the number of records updated and any
// errors. If one file fails, processing continues with the remaining records.
func (w *WorkspaceStore) IndexRecords() (int, error) {
	return indexEntity(w, indexSpec[LearningRecord]{
		table:    "learning_records",
		columns:  recordColumns,
		scan:     scanRecords,
		extract:  extract.FromMarkdown,
		path:     func(l Layout, f string) string { return l.RecordPath(f) },
		ident:    func(r LearningRecord) string { return fmt.Sprintf("%d (%s)", r.SequenceNumber, r.Filename) },
		label:    "record",
		filename: func(r LearningRecord) string { return r.Filename },
		id:       func(r LearningRecord) int64 { return r.ID },
	})
}

// ── Workbench Events ──

// WorkbenchEvent is a single row from the workbench_events table.
type WorkbenchEvent struct {
	ID          string `db:"id"`
	WorkspaceID int64  `db:"workspace_id"`
	Namespace   string `db:"namespace"`
	Type        string `db:"type"`
	Ts          string `db:"ts"`
	Payload     string `db:"payload"`
}

// workbenchEventColumns is the column list for SELECT queries.
const workbenchEventColumns = "id, workspace_id, namespace, type, ts, payload"

// AddWorkbenchEvent inserts a workbench event. Uses INSERT OR IGNORE so
// re-POSTed events (same id) are idempotent no-ops (decision 2). Returns
// the count of newly-stored rows (0 = duplicate/ignored, 1 = new).
func (w *WorkspaceStore) AddWorkbenchEvent(id, namespace, eventType, ts, payload string) (int64, error) {
	result, err := w.db().Exec(
		`INSERT OR IGNORE INTO workbench_events (id, workspace_id, namespace, type, ts, payload)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		id, w.ws.ID, namespace, eventType, ts, payload,
	)
	if err != nil {
		return 0, fmt.Errorf("add workbench event: %w", err)
	}
	rows, _ := result.RowsAffected()
	return rows, nil
}

// GetWorkbenchEvents returns workbench events for this workspace, ordered
// by timestamp descending (newest first). Optional filters: namespace
// (empty = all; matches the exact namespace or any box under it, so
// "lesson-3" includes "lesson-3/p1"), eventType (empty = all), actor
// (empty = all; matches the payload's actor field), limit (0 = default 200).
func (w *WorkspaceStore) GetWorkbenchEvents(namespace, eventType, actor string, limit int) ([]WorkbenchEvent, error) {
	if limit <= 0 {
		limit = 200
	}

	query := fmt.Sprintf(
		"SELECT %s FROM workbench_events WHERE workspace_id = ?",
		workbenchEventColumns,
	)
	args := []interface{}{w.ws.ID}

	if namespace != "" {
		query += ` AND (namespace = ? OR namespace LIKE ? ESCAPE '\')`
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(namespace)
		args = append(args, namespace, escaped+"/%")
	}
	if eventType != "" {
		query += " AND type = ?"
		args = append(args, eventType)
	}
	if actor != "" {
		query += " AND json_extract(payload, '$.actor') = ?"
		args = append(args, actor)
	}

	query += " ORDER BY ts DESC LIMIT ?"
	args = append(args, limit)

	rows, err := w.db().Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("get workbench events: %w", err)
	}
	defer rows.Close()

	var events []WorkbenchEvent
	for rows.Next() {
		var ev WorkbenchEvent
		if err := rows.Scan(&ev.ID, &ev.WorkspaceID, &ev.Namespace, &ev.Type, &ev.Ts, &ev.Payload); err != nil {
			return nil, fmt.Errorf("scan workbench event: %w", err)
		}
		events = append(events, ev)
	}
	if events == nil {
		events = []WorkbenchEvent{}
	}
	return events, rows.Err()
}
