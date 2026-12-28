package db

// SidebarData is the lightweight workspace tree for sidebar and workspace
// page rendering. It carries only the fields render needs — not full model
// structs — so callers behind the seam get exactly what they need.
type SidebarData struct {
	Workspace Workspace
	Lessons   []SidebarLesson
	Records   []SidebarRecord
	Refs      []SidebarRef
	Quizzes   []SidebarQuiz
}

// SidebarLesson is the sidebar projection of a lesson.
type SidebarLesson struct {
	Seq   int
	Slug  string
	Title string
}

// SidebarRecord is the sidebar projection of a learning record.
type SidebarRecord struct {
	Seq     int
	Slug    string
	Title   string
	Status  string
	Summary string
}

// SidebarRef is the sidebar projection of a reference.
type SidebarRef struct {
	Slug  string
	Title string
}

// SidebarQuiz is the sidebar projection of a quiz.
type SidebarQuiz struct {
	Slug  string
	Title string
}

// GetSidebarData loads the workspace tree (lessons, records, refs, quizzes) in
// their lightweight sidebar projections. It never reads body_text or quiz items.
func (w *WorkspaceStore) GetSidebarData() (SidebarData, error) {
	lessons, err := w.sidebarLessons()
	if err != nil {
		return SidebarData{}, err
	}
	records, err := w.sidebarRecords()
	if err != nil {
		return SidebarData{}, err
	}
	refs, err := w.sidebarRefs()
	if err != nil {
		return SidebarData{}, err
	}
	quizzes, err := w.sidebarQuizzes()
	if err != nil {
		return SidebarData{}, err
	}
	return SidebarData{Workspace: w.ws, Lessons: lessons, Records: records, Refs: refs, Quizzes: quizzes}, nil
}

func (w *WorkspaceStore) sidebarLessons() ([]SidebarLesson, error) {
	return sidebarQuery(w, "sidebar lesson",
		"SELECT sequence_number, slug, title FROM lessons WHERE workspace_id = ? ORDER BY sequence_number ASC",
		func(row interface{ Scan(...any) error }) (SidebarLesson, error) {
			var l SidebarLesson
			err := row.Scan(&l.Seq, &l.Slug, &l.Title)
			return l, err
		})
}

func (w *WorkspaceStore) sidebarRecords() ([]SidebarRecord, error) {
	return sidebarQuery(w, "sidebar record",
		"SELECT sequence_number, slug, title, status, summary FROM learning_records WHERE workspace_id = ? ORDER BY sequence_number ASC",
		func(row interface{ Scan(...any) error }) (SidebarRecord, error) {
			var r SidebarRecord
			err := row.Scan(&r.Seq, &r.Slug, &r.Title, &r.Status, &r.Summary)
			return r, err
		})
}

func (w *WorkspaceStore) sidebarRefs() ([]SidebarRef, error) {
	return sidebarQuery(w, "sidebar ref",
		"SELECT slug, title FROM references_t WHERE workspace_id = ? ORDER BY title ASC",
		func(row interface{ Scan(...any) error }) (SidebarRef, error) {
			var ref SidebarRef
			err := row.Scan(&ref.Slug, &ref.Title)
			return ref, err
		})
}

func (w *WorkspaceStore) sidebarQuizzes() ([]SidebarQuiz, error) {
	return sidebarQuery(w, "sidebar quiz",
		"SELECT slug, title FROM quizzes WHERE workspace_id = ? ORDER BY title ASC",
		func(row interface{ Scan(...any) error }) (SidebarQuiz, error) {
			var q SidebarQuiz
			err := row.Scan(&q.Slug, &q.Title)
			return q, err
		})
}

// sidebarQuery runs a workspace-scoped sidebar query and scans its rows.
func sidebarQuery[T any](w *WorkspaceStore, label, query string, scan func(row interface{ Scan(...any) error }) (T, error)) ([]T, error) {
	rows, err := w.db().Query(query, w.ws.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRows(rows, label, scan)
}
