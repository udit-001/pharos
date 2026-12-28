package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"bytes"
	"github.com/udit-001/pharos/internal/config"
	"github.com/udit-001/pharos/internal/db"
	"github.com/udit-001/pharos/internal/docutil"
	"github.com/udit-001/pharos/internal/markdown"
	"github.com/udit-001/pharos/internal/render"
	"github.com/udit-001/pharos/internal/urls"
	"github.com/udit-001/pharos/internal/vendor"
	"github.com/udit-001/pharos/internal/web"
)

// HealthzPath is the liveness probe endpoint.
const HealthzPath = "/healthz"

// NewMux builds the HTTP mux for the Pharos dashboard: CSS serving, JSON API,
// page handlers, and raw file serving. This is the testable internal seam —
// tests construct the mux and drive routes through httptest.NewRecorder
// without booting a real server.
//
// devCSS serves CSS from disk (no embed, no-cache) for `pharos dev`.
func NewMux(store *db.Store, devCSS bool) http.Handler {
	mux, _ := newBrokeredMux(store, devCSS)
	return mux
}

// newBrokeredMux is NewMux with the broker exposed — tests that drive the
// exec channel (LEARN-237) subscribe to the same broker the routes use.
func newBrokeredMux(store *db.Store, devCSS bool) (http.Handler, *Broker) {
	mux := http.NewServeMux()
	broker := NewBroker()
	wbExec := newExecHub()

	// Serve Tailwind CSS. In dev mode (DevCSS) read web/app.css from disk
	// on each request so styling changes are live without a Go rebuild;
	// disable caching so the browser always fetches the freshest file.
	mux.HandleFunc("GET /css/app.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		if devCSS {
			data, err := os.ReadFile("web/app.css")
			if err != nil {
				http.Error(w, "app.css not built — run `pharos dev` from the project root", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
			w.Write(data)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(web.CSS)
	})

	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/x-icon")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(web.FaviconICO)
	})
	mux.HandleFunc("GET /favicon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(web.FaviconPNG)
	})
	mux.HandleFunc("GET /favicon.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(web.FaviconSVG)
	})

	mux.HandleFunc("GET /icon-192.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(web.Icon192)
	})
	mux.HandleFunc("GET /icon-512.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(web.Icon512)
	})

	mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(web.Manifest)
	})

	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Write(web.ServiceWorker)
	})

	mux.HandleFunc("GET /stopped.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		// Serve the stopped page with the same versioned presence.js URL the
		// dashboard frame uses (the SW precache fetch of /stopped.html bakes
		// it in); the SW keeps the unversioned /js/ precache floor for
		// offline loads via an ignoreSearch fallback.
		body := bytes.Replace(web.StoppedPage,
			[]byte(`src="/js/presence.js"`),
			[]byte(`src="`+web.JSBundleURL("presence.js")+`"`), 1)
		w.Write(body)
	})

	// PWA install wizard (LEARN-220): frameless setup card that installs
	// the dashboard as a desktop PWA.  Served as a plain HTML page (no
	// sidebar, no templ render) so the browser can apply standalone-
	// display detection before the card shows.
	mux.HandleFunc("GET /setup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		body := bytes.Replace(web.SetupPage,
			[]byte(`src="/js/pwa-install.bundle.js"`),
			[]byte(`src="`+web.JSBundleURL("pwa-install.bundle.js")+`"`), 1)
		w.Write(body)
	})

	// PWA install record (LEARN-220): the /setup wizard POSTs here on
	// successful PWA installation; the orchestrator reads it to skip
	// re-opening the install page.
	mux.HandleFunc("GET /api/pwa/installed", handlePWAInstalledGet())
	mux.HandleFunc("POST /api/pwa/installed", jsonHandler(handlePWAInstalledPost()))

	// Liveness probe for the client-side presence watcher (presence.js).
	// Deliberately cheap: no DB, no template render. The stopped page and
	// dashboard frame probe this to detect when the server comes back after
	// being down — the only recovery signal that works while the server is
	// off (the SSE broker at /api/events dies with the server, so it can't
	// push a "back" event).
	mux.HandleFunc("GET "+HealthzPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(`{"ok":true}`))
	})

	// JS bundles for iframe injection — served from embedded bytes.
	mux.HandleFunc("GET /js/{file}", handleJSBundle)

	// Vendored third-party libraries — served from the global cache
	// (internal/vendor); versioned URLs, bytes verified at sync time.
	mux.HandleFunc("GET /vendor/{lib}/{file...}", handleVendorFile)

	// JSON API
	mux.HandleFunc("GET /api/workspaces", jsonHandler(handleListWorkspaces(store)))
	mux.HandleFunc("GET /api/workspaces/{id}", jsonHandler(handleGetWorkspace(store)))
	mux.HandleFunc("GET /api/workspaces/{id}/lessons", jsonHandler(handleListLessons(store)))
	mux.HandleFunc("GET /api/workspaces/{id}/records", jsonHandler(handleListRecords(store)))
	mux.HandleFunc("GET /api/workspaces/{id}/refs", jsonHandler(handleListRefs(store)))
	mux.HandleFunc("GET /api/workspaces/{id}/glossary-terms", jsonHandler(handleGetGlossaryTerms(store)))
	mux.HandleFunc("GET /api/workspaces/name/{name}/glossary-terms", jsonHandler(handleGetGlossaryTermsByName(store)))
	mux.HandleFunc("POST /api/workspaces/name/{name}/workbench-events", jsonHandler(handleIngestWorkbenchEvents(store)))
	// Exec channel (LEARN-237): agent → relay commands over the SSE broker.
	mux.HandleFunc("POST /api/workspaces/name/{name}/workbench-exec", jsonHandler(handleWorkbenchExec(store, broker, wbExec)))
	mux.HandleFunc("POST /api/workspaces/name/{name}/workbench-replies", jsonHandler(handleWorkbenchReply(wbExec)))
	mux.HandleFunc("GET /api/workspaces/name/{name}/datasets/{id}", jsonHandler(handleGetDataset(store)))
	mux.HandleFunc("GET /api/workspaces/name/{name}/highlights", jsonHandler(handleListHighlights(store)))
	mux.HandleFunc("POST /api/workspaces/name/{name}/highlights", jsonHandler(handleCreateHighlight(store)))
	mux.HandleFunc("DELETE /api/workspaces/name/{name}/highlights/{id}", jsonHandler(handleDeleteHighlight(store)))
	mux.HandleFunc("PATCH /api/workspaces/name/{name}/highlights/{id}", jsonHandler(handleUpdateHighlight(store)))
	mux.HandleFunc("GET /api/stats", jsonHandler(handleStats(store)))
	mux.HandleFunc("GET /api/search", jsonHandler(handleSearch(store)))

	// App pages (rendered with sidebar)
	mux.HandleFunc("GET /", handleAppShell(store))
	mux.HandleFunc("GET /workspace/{name}", handleWorkspacePage(store))
	mux.HandleFunc("GET /workspace/{name}/mission", handleDocPage(store, "mission"))
	mux.HandleFunc("GET /workspace/{name}/resources", handleDocPage(store, "resources"))
	mux.HandleFunc("GET /workspace/{name}/glossary", handleGlossaryPage(store))
	mux.HandleFunc("GET /workspace/{name}/notes", handleDocPage(store, "notes"))
	mux.HandleFunc("GET /workspace/{name}/lesson/{id}", handleLessonPage(store))
	mux.HandleFunc("GET /workspace/{name}/record/{seq}", handleRecordPage(store))
	mux.HandleFunc("GET /workspace/{name}/ref/{slug}", handleRefPage(store))
	mux.HandleFunc("GET /workspace/{name}/quizzes", handleQuizLibraryPage(store))
	mux.HandleFunc("GET /workspace/{name}/quiz/{slug}", handleQuizPage(store))
	mux.HandleFunc("POST /workspace/{name}/quiz/{slug}/start", handleQuizStart(store))
	mux.HandleFunc("GET /workspace/{name}/quiz/{slug}/attempt/{attemptID}", handleQuizAttemptPage(store))
	mux.HandleFunc("GET /workspace/{name}/quiz/{slug}/review/{attemptID}", handleQuizReviewPage(store))
	mux.HandleFunc("GET /about", handleAboutPage(store))
	mux.HandleFunc("GET /api/lesson-html/{name}/{id}", handleLessonHTML(store))
	mux.HandleFunc("GET /api/ref-html/{name}/{file}", handleRefHTML(store))
	mux.HandleFunc("GET /api/question-html/{name}/{file}", handleQuestionHTML(store))
	mux.HandleFunc("GET /api/lesson-html/{name}/assets/{file...}", handleAssetFile(store))
	mux.HandleFunc("GET /api/ref-html/{name}/assets/{file...}", handleAssetFile(store))
	mux.HandleFunc("GET /api/question-html/{name}/assets/{file...}", handleAssetFile(store))
	mux.HandleFunc("POST /workspace/{name}/quiz/{slug}/attempt/{attemptID}/answer", jsonHandler(handleSubmitAttempt(store)))
	mux.HandleFunc("POST /workspace/{name}/quiz/{slug}/attempt/{attemptID}/complete", jsonHandler(handleCompleteQuizAttempt(store)))
	mux.HandleFunc("POST /workspace/{name}/quiz/{slug}/attempt/{attemptID}/abandon", jsonHandler(handleAbandonQuizAttempt(store)))

	// Live-sync: CLI mutations broadcast through the broker; the
	// dashboard subscribes via SSE. See events.go.
	mux.HandleFunc("GET /api/events", handleSSE(broker))
	mux.HandleFunc("POST /api/notify", handleNotify(broker))

	return guardLocal(mux), broker
}

// dateShort returns the YYYY-MM-DD prefix of a timestamp.
func dateShort(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

// ── helpers ──

func jsonHandler(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fn(w, r)
	}
}

func jsonResponse(w http.ResponseWriter, v any) {
	json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, msg string, code int) {
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// workspaceByID resolves a workspace ID from the URL path and returns a
// WorkspaceStore. Used by the JSON API handlers that key on {id}.
func workspaceByID(store *db.Store, r *http.Request) (*db.WorkspaceStore, error) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	ws, err := store.GetWorkspace(id)
	if err != nil {
		return nil, fmt.Errorf("workspace %d not found", id)
	}
	return store.WorkspaceByID(ws.ID)
}

// toRenderSidebar converts db sidebar data to render's view-model types.
// nil input returns an empty sidebar (dashboard, search pages).
func toRenderSidebar(sd *db.SidebarData) render.Sidebar {
	if sd == nil {
		return render.Sidebar{}
	}
	ws := toRenderWorkspace(sd.Workspace, len(sd.Lessons), len(sd.Records), len(sd.Refs))
	return render.Sidebar{
		Workspace: &ws,
		Lessons:   toRenderLessons(sd.Lessons),
		Records:   toRenderRecords(sd.Records),
		Refs:      toRenderRefs(sd.Refs),
		Quizzes:   toRenderQuizzes(sd.Quizzes),
	}
}

func toRenderWorkspace(ws db.Workspace, lessonCount, recordCount, refCount int) render.Workspace {
	return render.Workspace{
		Name:        ws.Name,
		Topic:       ws.Topic,
		LessonCount: lessonCount,
		RecordCount: recordCount,
		RefCount:    refCount,
		QuizCount:   ws.QuizCount,
	}
}

func toRenderLessons(ls []db.SidebarLesson) []render.LessonEntry {
	out := make([]render.LessonEntry, len(ls))
	for i, l := range ls {
		out[i] = render.LessonEntry{Seq: l.Seq, Slug: l.Slug, Title: l.Title}
	}
	return out
}

func toRenderRecords(rs []db.SidebarRecord) []render.RecordEntry {
	out := make([]render.RecordEntry, len(rs))
	for i, r := range rs {
		out[i] = render.RecordEntry{Seq: r.Seq, Slug: r.Slug, Title: r.Title, Status: r.Status, Summary: r.Summary}
	}
	return out
}

func toRenderRefs(refs []db.SidebarRef) []render.RefEntry {
	out := make([]render.RefEntry, len(refs))
	for i, ref := range refs {
		out[i] = render.RefEntry{Slug: ref.Slug, Title: ref.Title}
	}
	return out
}

func toRenderQuizzes(qs []db.SidebarQuiz) []render.QuizEntry {
	out := make([]render.QuizEntry, len(qs))
	for i, q := range qs {
		out[i] = render.QuizEntry{Slug: q.Slug, Title: q.Title}
	}
	return out
}

func interFontCSSURL() string {
	if vendor.URL("inter", "inter-latin.woff2") == "" {
		return ""
	}
	return vendor.URL("inter", "inter.css")
}

// writePage renders a full page and writes it to the response. If sd is
// non-nil, it's used for the sidebar; nil gives an empty sidebar (dashboard).
func writePage(w http.ResponseWriter, sd *db.SidebarData, title, activeWS, activeType string, activeSeq int, activeSlug string, content string) {
	f := render.Frame{
		Title:       title,
		ActiveWS:    activeWS,
		ActiveType:  activeType,
		ActiveSeq:   activeSeq,
		ActiveSlug:  activeSlug,
		InterCSSURL: interFontCSSURL(),
		Sidebar:     toRenderSidebar(sd),
	}
	fmt.Fprint(w, render.Page(f, content))
}

// writeNotFound renders a styled 404 page inside the app frame. Pass a
// non-nil sd to show the sidebar (item-not-found in a valid workspace);
// nil gives a standalone page (workspace-not-found, unknown route).
func writeNotFound(w http.ResponseWriter, sd *db.SidebarData, title, message string) {
	w.WriteHeader(http.StatusNotFound)
	writePage(w, sd, title, "", "", 0, "", render.NotFound(title, message))
}

// ── API Handlers ──

func handleListWorkspaces(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ws, _ := store.GetWorkspaces()
		if ws == nil {
			ws = []db.Workspace{}
		}
		jsonResponse(w, ws)
	}
}

func handleGetWorkspace(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		ws, err := store.GetWorkspace(id)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		jsonResponse(w, ws)
	}
}

func handleListLessons(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsStore, err := workspaceByID(store, r)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		ls, _ := wsStore.GetLessons()
		if ls == nil {
			ls = []db.Lesson{}
		}
		jsonResponse(w, ls)
	}
}

func handleListRecords(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsStore, err := workspaceByID(store, r)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		recs, _ := wsStore.GetRecords()
		if recs == nil {
			recs = []db.LearningRecord{}
		}
		jsonResponse(w, recs)
	}
}

func handleListRefs(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsStore, err := workspaceByID(store, r)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		refs, _ := wsStore.GetRefs()
		if refs == nil {
			refs = []db.Reference{}
		}
		jsonResponse(w, refs)
	}
}

func handleGetGlossaryTerms(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsStore, err := workspaceByID(store, r)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		terms, _ := wsStore.GetGlossaryTerms()
		if terms == nil {
			terms = []db.GlossaryTerm{}
		}
		jsonResponse(w, terms)
	}
}

func handleGetGlossaryTermsByName(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		terms, _ := wsStore.GetGlossaryTerms()
		if terms == nil {
			terms = []db.GlossaryTerm{}
		}
		jsonResponse(w, terms)
	}
}

// ── Highlights API ──

func handleListHighlights(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		docType := r.URL.Query().Get("docType")
		if docType == "" {
			docType = "lesson"
		}
		docID, _ := strconv.ParseInt(r.URL.Query().Get("docId"), 10, 64)
		highlights, err := wsStore.GetHighlights(docType, docID)
		if err != nil {
			jsonError(w, "query failed", 500)
			return
		}
		if highlights == nil {
			highlights = []db.Highlight{}
		}
		jsonResponse(w, highlights)
	}
}

func handleCreateHighlight(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		var body struct {
			DocType    string `json:"docType"`
			DocID      int64  `json:"docId"`
			Color      string `json:"color"`
			NoteText   string `json:"noteText"`
			AnchorData string `json:"anchorData"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if body.DocID == 0 {
			jsonError(w, "docId is required", http.StatusBadRequest)
			return
		}
		if body.DocType == "" {
			body.DocType = "lesson"
		}
		created, err := wsStore.CreateHighlight(db.Highlight{
			DocType:    body.DocType,
			DocID:      body.DocID,
			Color:      body.Color,
			NoteText:   body.NoteText,
			AnchorData: body.AnchorData,
		})
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonResponse(w, created)
	}
}

func handleDeleteHighlight(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err := wsStore.DeleteHighlight(id); err != nil {
			if errors.Is(err, db.ErrHighlightNotFound) {
				jsonError(w, "not found", 404)
				return
			}
			jsonError(w, err.Error(), 500)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func handleUpdateHighlight(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			jsonError(w, "not found", 404)
			return
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		var body struct {
			Color    string `json:"color"`
			NoteText string `json:"noteText"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if err := wsStore.UpdateHighlight(id, body.Color, body.NoteText); err != nil {
			if errors.Is(err, db.ErrHighlightNotFound) {
				jsonError(w, "not found", 404)
				return
			}
			jsonError(w, err.Error(), 500)
			return
		}
		jsonResponse(w, map[string]any{"ok": true})
	}
}

func handleStats(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ws, _ := store.GetWorkspaces()
		t := db.Totals(ws)
		jsonResponse(w, map[string]any{
			"totalWorkspaces": t.Workspaces, "totalLessons": t.Lessons, "totalRecords": t.Records, "totalRefs": t.Refs,
		})
	}
}

func handleSearch(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		if q == "" {
			jsonError(w, "missing q", 400)
			return
		}

		dbResults, _ := store.Search(q)
		type apiResult struct {
			Type      string `json:"type"`
			Title     string `json:"title"`
			URL       string `json:"url"`
			Summary   string `json:"summary"`
			Snippet   string `json:"snippet,omitempty"`
			Workspace string `json:"workspace"`
			Seq       int    `json:"seq,omitempty"` // lesson/record sequence number
		}
		results := make([]apiResult, 0, len(dbResults))
		for _, r := range dbResults {
			results = append(results, apiResult{
				Type: r.Type, Title: r.Title,
				URL: searchResultURL(r), Summary: r.Summary, Snippet: r.Snippet, Workspace: r.WorkspaceName,
				Seq: r.SequenceNumber,
			})
		}
		jsonResponse(w, results)
	}
}

// searchResultURL maps a db.SearchResult to its dashboard URL. The single site
// for the SearchResult to URL mapping — shared by the JSON API (handleSearch)
// and the HTML page (handleSearchPage).
func searchResultURL(r db.SearchResult) string {
	switch r.Type {
	case "lesson":
		return urls.Lesson(r.WorkspaceName, r.Slug)
	case "record":
		return urls.Record(r.WorkspaceName, r.SequenceNumber)
	case "ref":
		return urls.Ref(r.WorkspaceName, r.Slug)
	case "quiz":
		return urls.Quiz(r.WorkspaceName, r.Slug)
	}
	return ""
}

// ── Dashboard ──

func handleAboutPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writePage(w, nil, "About", "", "", 0, "", render.About())
	}
}

func handleAppShell(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			writeNotFound(w, nil, "Page not found", "The page you're looking for doesn't exist.")
			return
		}

		ws, _ := store.GetWorkspaces()
		totals := db.Totals(ws)

		data := render.DashboardData{
			Stats: render.Stats{Workspaces: totals.Workspaces, Lessons: totals.Lessons, Records: totals.Records, Refs: totals.Refs, Quizzes: totals.Quizzes},
		}

		// Continue card
		if ci, _ := store.ContinueItem(); ci != nil {
			data.Continue = &render.ContinueItem{URL: ci.URL, Label: ci.Label}
		}

		// Workspace grid
		for _, w := range ws {
			data.Workspaces = append(data.Workspaces, render.WorkspaceCard{
				Name: w.Name, Topic: w.Topic, LessonCount: w.LessonCount, RecordCount: w.RecordCount,
				RefCount: w.RefCount, QuizCount: w.QuizCount, LastStudied: w.LastStudied,
			})
		}

		// Quiz widget — recent completed + in-progress.
		if qd, _ := store.GetQuizDashboardData(); qd.RecentCompleted != nil || len(qd.InProgress) > 0 {
			widget := &render.QuizWidgetData{}
			if qd.RecentCompleted != nil {
				widget.RecentCompleted = &render.QuizWidgetItem{
					WorkspaceName: qd.RecentCompleted.WorkspaceName,
					QuizTitle:     qd.RecentCompleted.QuizTitle,
					URL:           urls.QuizReview(qd.RecentCompleted.WorkspaceName, qd.RecentCompleted.QuizSlug, qd.RecentCompleted.AttemptID),
					Score:         qd.RecentCompleted.Score,
					Total:         qd.RecentCompleted.Total,
				}
			}
			for _, ip := range qd.InProgress {
				widget.InProgress = append(widget.InProgress, render.QuizWidgetItem{
					WorkspaceName: ip.WorkspaceName,
					QuizTitle:     ip.QuizTitle,
					URL:           urls.QuizAttemptPage(ip.WorkspaceName, ip.QuizSlug, ip.AttemptID),
				})
			}
			data.QuizWidget = widget
		}

		writePage(w, nil, "Dashboard", "", "", 0, "", render.Dashboard(data))
	}
}

// ── Workspace Page ──

func handleWorkspacePage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}
		ws := wsStore.Workspace()

		sd, err := wsStore.GetSidebarData()
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", "This workspace could not be loaded.")
			return
		}

		// Read mission from disk — the file is the source of truth,
		// not the DB column (which can go stale when the CLI writes
		// via --body-file or --edit without syncing back).
		// A mission with unresolved placeholders ({...}) counts as empty
		// — the workspace create command pre-populates the template.
		mission := ""
		if missionData, err := os.ReadFile(wsStore.Layout().MissionPath()); err == nil {
			if trimmed := strings.TrimSpace(string(missionData)); !docutil.IsTemplate(trimmed, "mission") {
				mission = trimmed
			}
		}

		// Render mission markdown → HTML (same pattern as learning records)
		missionHTML := ""
		if mission != "" {
			missionHTML = markdown.Render(mission)
		}

		var continueItem *render.ContinueItem
		if ws.LastLessonSlug != nil && *ws.LastLessonSlug != "" {
			for _, l := range sd.Lessons {
				if l.Slug == *ws.LastLessonSlug {
					continueItem = &render.ContinueItem{
						URL:   urls.Lesson(name, l.Slug),
						Label: "Continue: " + l.Title,
					}
					break
				}
			}
		} else if ws.LastRefSlug != nil && *ws.LastRefSlug != "" {
			if refs, err := wsStore.GetRefs(); err == nil {
				for _, ref := range refs {
					if ref.Slug == *ws.LastRefSlug {
						continueItem = &render.ContinueItem{
							URL:   urls.Ref(name, ref.Slug),
							Label: "Continue: " + ref.Title,
						}
						break
					}
				}
			}
		}

		data := render.WorkspaceData{
			Workspace: toRenderWorkspace(sd.Workspace, len(sd.Lessons), len(sd.Records), len(sd.Refs)),
			Mission:   missionHTML,
			Continue:  continueItem,
			Lessons:   toRenderLessons(sd.Lessons),
			Records:   toRenderRecords(sd.Records),
			Refs:      toRenderRefs(sd.Refs),
		}
		writePage(w, &sd, ws.DisplayName(), ws.Name, "", 0, "", render.WorkspacePage(data))
	}
}

// ── Workspace Document Page (Mission, Resources, Glossary, Notes) ──

// docKind describes one workspace document readable from disk.
type docKind struct {
	title string
	path  func(db.Layout) string
}

var docKinds = map[string]docKind{
	"mission":   {title: "Mission", path: db.Layout.MissionPath},
	"resources": {title: "Resources", path: db.Layout.ResourcesPath},
	"notes":     {title: "Notes", path: db.Layout.NotesPath},
}

func handleDocPage(store *db.Store, kind string) http.HandlerFunc {
	dk, ok := docKinds[kind]
	if !ok {
		panic("unknown doc kind: " + kind)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}

		data := render.DocumentData{Title: dk.title, Kind: kind}

		raw, err := os.ReadFile(dk.path(wsStore.Layout()))
		if err == nil {
			trimmed := strings.TrimSpace(string(raw))
			// Workspace documents are seeded with placeholder templates on
			// create ({...} markers, or default prose for Notes). Treat an
			// unfilled template as empty so the learner gets guidance.
			if !docutil.IsTemplate(trimmed, kind) {
				// Strip a leading "# ..." H1 that duplicates the navbar title —
				// all document FORMAT templates start with one.
				if body := docutil.StripH1(trimmed); body != "" {
					data.BodyHTML = markdown.Render(body)
				}
			}
		}
		wsStore.Touch()
		if data.BodyHTML == "" {
			data.Empty = true
		}

		sd, _ := wsStore.GetSidebarData()
		writePage(w, &sd, dk.title, name, kind, 0, "", render.Document(data))
	}
}

// ── Glossary Page (rendered from DB, not from file) ──

func handleGlossaryPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}

		data := render.DocumentData{Title: "Glossary", Kind: "glossary"}
		terms, err := wsStore.GetGlossaryTerms()
		if err == nil && len(terms) > 0 {
			gt := make([]render.GlossaryTermRow, len(terms))
			for i, t := range terms {
				gt[i] = render.GlossaryTermRow{Term: t.Term, Definition: t.Definition, Category: t.Category, Avoid: t.Avoid}
			}
			data.GlossaryTerms = gt
		}
		if len(data.GlossaryTerms) == 0 {
			data.Empty = true
		}

		wsStore.Touch()
		sd, _ := wsStore.GetSidebarData()
		writePage(w, &sd, "Glossary", name, "glossary", 0, "", render.Document(data))
	}
}

// ── Lesson Page ──

func handleLessonPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		id := r.PathValue("id")

		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}

		// Auto-detect: if id is all digits, treat as sequence number (backward compat).
		// Otherwise treat as slug (canonical form).
		var current *db.Lesson
		if seq, err := strconv.Atoi(id); err == nil {
			current, err = wsStore.GetLessonBySeq(seq)
			if err != nil {
				sd, _ := wsStore.GetSidebarData()
				writeNotFound(w, &sd, "Lesson not found", fmt.Sprintf("Lesson #%d doesn't exist in this workspace.", seq))
				return
			}
			// Redirect to canonical slug URL.
			http.Redirect(w, r, urls.Lesson(name, current.Slug), http.StatusSeeOther)
			return
		} else {
			current, err = wsStore.GetLessonBySlug(id)
			if err != nil {
				sd, _ := wsStore.GetSidebarData()
				writeNotFound(w, &sd, "Lesson not found", fmt.Sprintf("Lesson %q doesn't exist in this workspace.", id))
				return
			}
		}

		sd, err := wsStore.GetSidebarData()
		if err != nil {
			writeNotFound(w, nil, "Lesson not found", "This lesson could not be loaded.")
			return
		}

		data := render.LessonData{
			Title:  current.Title,
			RawURL: fmt.Sprintf("/api/lesson-html/%s/%s", urls.PathEscape(name), urls.PathEscape(current.Slug)),
			Seq:    current.SequenceNumber,
			Total:  len(sd.Lessons),
		}
		wsStore.SetLastViewed("lesson", current.Slug)
		writePage(w, &sd, current.Title, name, "lesson", 0, current.Slug, render.Lesson(data))
	}
}

// ── Record Page (MD → HTML) ──

func handleRecordPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		seq, _ := strconv.Atoi(r.PathValue("seq"))

		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}
		ws := wsStore.Workspace()

		current, err := wsStore.GetRecordBySeq(seq)
		if err != nil {
			sd, _ := wsStore.GetSidebarData()
			writeNotFound(w, &sd, "Record not found", fmt.Sprintf("Learning record #%d doesn't exist in this workspace.", seq))
			return
		}

		recPath := filepath.Join(ws.Path, "learning-records", current.Filename)
		mdData, err := os.ReadFile(recPath)
		if err != nil {
			sd, _ := wsStore.GetSidebarData()
			writeNotFound(w, &sd, "Record not found", "This learning record's file could not be read.")
			return
		}

		data := render.RecordData{Title: current.Title, Status: current.Status, BodyHTML: markdown.Render(string(mdData))}
		wsStore.SetLastViewed("record", current.Slug)
		sd, _ := wsStore.GetSidebarData()
		writePage(w, &sd, current.Title, name, "record", seq, "", render.Record(data))
	}
}

// ── Reference View Page ──

func handleRefPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		slug := r.PathValue("slug")

		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}

		current, err := wsStore.GetRefBySlug(slug)
		if err != nil {
			sd, _ := wsStore.GetSidebarData()
			writeNotFound(w, &sd, "Reference not found", fmt.Sprintf("Reference %q doesn't exist in this workspace.", slug))
			return
		}

		data := render.RefData{
			Title:  current.Title,
			RawURL: fmt.Sprintf("/api/ref-html/%s/%s", urls.PathEscape(name), urls.PathEscape(current.Filename)),
		}
		wsStore.SetLastViewed("ref", current.Slug)
		sd, _ := wsStore.GetSidebarData()
		writePage(w, &sd, current.Title, name, "ref", 0, slug, render.Ref(data))
	}
}

// ── Quiz Pages ──

func handleQuizLibraryPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}
		ws := wsStore.Workspace()

		sd, err := wsStore.GetSidebarData()
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", "This workspace could not be loaded.")
			return
		}

		quizzes, err := wsStore.GetQuizzes()
		if err != nil {
			writeNotFound(w, nil, "Couldn't load quizzes", "We couldn't load the quizzes for this workspace. Try again.")
			return
		}

		// Best scores come from the store's single scoring source
		// (GetQuizScores); the in-progress resume link is dashboard-only.
		scored, _ := wsStore.GetQuizScores()
		scoreBySlug := make(map[string]db.QuizScore, len(scored))
		for _, s := range scored {
			scoreBySlug[s.Slug] = s
		}

		entries := make([]render.QuizEntry, len(quizzes))
		var inProgress *render.QuizResumeLink
		for i, q := range quizzes {
			items, _ := q.ParseItems()
			total := len(items)
			entry := render.QuizEntry{
				Slug:        q.Slug,
				Title:       q.Title,
				Description: q.Description,
				ItemCount:   total,
				BestScore:   -1,
			}
			if s, ok := scoreBySlug[q.Slug]; ok && s.Attempted {
				entry.BestScore = s.BestScore
				entry.BestTotal = s.BestTotal
			}
			entries[i] = entry
			if attempts, err := wsStore.GetQuizAttempts(q.ID); err == nil {
				for _, a := range attempts {
					if a.Status == "in_progress" && inProgress == nil {
						scoredAns, _ := wsStore.GetAttempts(a.ID)
						inProgress = &render.QuizResumeLink{
							AttemptID: a.ID,
							QuizSlug:  q.Slug,
							QuizTitle: q.Title,
							Scored:    len(scoredAns),
							Total:     total,
						}
					}
				}
			}
		}

		data := render.QuizLibraryData{
			Workspace:  toRenderWorkspace(sd.Workspace, len(sd.Lessons), len(sd.Records), len(sd.Refs)),
			Quizzes:    entries,
			InProgress: inProgress,
		}
		writePage(w, &sd, "Quizzes", ws.Name, "quiz-library", 0, "", render.QuizLibrary(data))
	}
}

func handleQuizPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		slug := r.PathValue("slug")

		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}

		current, err := wsStore.GetQuizBySlug(slug)
		if err != nil {
			sd, _ := wsStore.GetSidebarData()
			writeNotFound(w, &sd, "Quiz not found", fmt.Sprintf("Quiz %q doesn't exist in this workspace.", slug))
			return
		}

		items, _ := current.ParseItems()
		sd, _ := wsStore.GetSidebarData()

		// Find in-progress and past completed attempts for this quiz.
		var inProgress int64
		var allCompleted []render.QuizAttemptSummary
		if attempts, err := wsStore.GetQuizAttempts(current.ID); err == nil {
			for _, a := range attempts {
				if a.Status == "in_progress" && inProgress == 0 {
					inProgress = a.ID
					continue
				}
				if a.Status == "completed" {
					correct, total := wsStore.ScoreAttempt(a.ID)
					allCompleted = append(allCompleted, render.QuizAttemptSummary{
						ID:          a.ID,
						Score:       correct,
						Total:       total,
						CompletedAt: dateShort(a.CompletedAt),
					})
				}
			}
		}

		// Cap at 3 most recent; show "and N more" for the rest.
		var pastAttempts []render.QuizAttemptSummary
		if len(allCompleted) > 3 {
			pastAttempts = allCompleted[:3]
		} else {
			pastAttempts = allCompleted
		}

		data := render.QuizData{
			Workspace:         toRenderWorkspace(sd.Workspace, len(sd.Lessons), len(sd.Records), len(sd.Refs)),
			Slug:              current.Slug,
			Title:             current.Title,
			Description:       current.Description,
			ItemCount:         len(items),
			InProgressAttempt: inProgress,
			PastAttempts:      pastAttempts,
			ExtraAttemptCount: len(allCompleted) - len(pastAttempts),
		}
		writePage(w, &sd, current.Title, name, "quiz", 0, slug, render.Quiz(data))
	}
}

// ── Quiz Attempt Flow ──

func handleQuizStart(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		slug := r.PathValue("slug")

		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}
		quiz, err := wsStore.GetQuizBySlug(slug)
		if err != nil {
			writeNotFound(w, nil, "Quiz not found", fmt.Sprintf("Quiz %q doesn't exist.", slug))
			return
		}

		// Resume an existing in-progress attempt if one exists.
		if attempts, err := wsStore.GetQuizAttempts(quiz.ID); err == nil {
			for _, a := range attempts {
				if a.Status == "in_progress" {
					http.Redirect(w, r, urls.QuizAttemptPage(name, slug, a.ID), http.StatusSeeOther)
					return
				}
			}
		}

		// Otherwise create a new attempt.
		qa, err := wsStore.CreateQuizAttempt(quiz.ID)
		if err != nil {
			writeNotFound(w, nil, "Couldn't start quiz", "We couldn't start this quiz. Try again.")
			return
		}
		http.Redirect(w, r, urls.QuizAttemptPage(name, slug, qa.ID), http.StatusSeeOther)
	}
}

func handleQuizAttemptPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		slug := r.PathValue("slug")
		attemptID, _ := strconv.ParseInt(r.PathValue("attemptID"), 10, 64)

		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}
		quiz, err := wsStore.GetQuizBySlug(slug)
		if err != nil {
			writeNotFound(w, nil, "Quiz not found", fmt.Sprintf("Quiz %q doesn't exist.", slug))
			return
		}
		qa, err := wsStore.GetQuizAttempt(quiz.ID, attemptID)
		if err != nil {
			sd, _ := wsStore.GetSidebarData()
			writeNotFound(w, &sd, "Attempt not found", "This quiz attempt could not be loaded.")
			return
		}
		if qa.Status != "in_progress" {
			http.Redirect(w, r, urls.QuizReview(name, slug, attemptID), http.StatusSeeOther)
			return
		}

		// Resolve question slugs to full questions (without correct answers
		// for choice; with reveal text for recall).
		slugs, _ := quiz.ParseItems()
		attemptByQuestion := map[int64]db.Attempt{}
		if attempts, err := wsStore.GetAttempts(attemptID); err == nil {
			for _, a := range attempts {
				attemptByQuestion[a.QuestionID] = a
			}
		}
		var questions []render.AttemptQuestion
		answered := map[int64]render.AttemptAnswer{}
		for _, qslug := range slugs {
			q, err := wsStore.GetQuestionBySlug(qslug)
			if err != nil {
				continue
			}
			cfg, _ := q.ParseConfig()
			var opts []string
			var reveal string
			if cc, ok := cfg.(db.ChoiceConfig); ok {
				opts = cc.Options
			}
			if rc, ok := cfg.(db.RecallConfig); ok {
				reveal = rc.RevealText
			}
			rawURL := ""
			if q.Filename != "" {
				rawURL = fmt.Sprintf("/api/question-html/%s/%s", urls.PathEscape(name), urls.PathEscape(q.Filename))
			}
			questions = append(questions, render.AttemptQuestion{
				ID:      q.ID,
				Title:   q.Title,
				Mode:    q.Mode,
				Options: opts,
				Reveal:  reveal,
				RawURL:  rawURL,
			})
			if a, ok := attemptByQuestion[q.ID]; ok {
				ans := render.AttemptAnswer{IsCorrect: a.Correct != nil && *a.Correct}
				if cc, ok := cfg.(db.ChoiceConfig); ok {
					ans.CorrectIndex = cc.Key
					ans.Selected, _ = strconv.Atoi(a.Response)
				}
				answered[q.ID] = ans
			}
		}

		sd, _ := wsStore.GetSidebarData()
		settings, _ := store.GetSettings()
		data := render.AttemptData{
			Workspace:        toRenderWorkspace(sd.Workspace, len(sd.Lessons), len(sd.Records), len(sd.Refs)),
			QuizSlug:         slug,
			QuizTitle:        quiz.Title,
			AttemptID:        attemptID,
			Questions:        questions,
			Answered:         answered,
			AutoSubmitChoice: settings.AutoSubmitChoice,
		}
		writePage(w, &sd, quiz.Title, name, "quiz", 0, slug, render.QuizAttempt(data))
	}
}

func handleQuizReviewPage(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		slug := r.PathValue("slug")
		attemptID, _ := strconv.ParseInt(r.PathValue("attemptID"), 10, 64)

		wsStore, err := store.Workspace(name)
		if err != nil {
			writeNotFound(w, nil, "Workspace not found", fmt.Sprintf("Workspace %q doesn't exist.", name))
			return
		}
		quiz, err := wsStore.GetQuizBySlug(slug)
		if err != nil {
			writeNotFound(w, nil, "Quiz not found", fmt.Sprintf("Quiz %q doesn't exist.", slug))
			return
		}
		qa, err := wsStore.GetQuizAttempt(quiz.ID, attemptID)
		if err != nil {
			sd, _ := wsStore.GetSidebarData()
			writeNotFound(w, &sd, "Attempt not found", "This quiz attempt could not be loaded.")
			return
		}
		// An in-progress attempt has no review yet — send the user back to it.
		if qa.Status == "in_progress" {
			http.Redirect(w, r, urls.QuizAttemptPage(name, slug, attemptID), http.StatusSeeOther)
			return
		}

		// Build review items from quiz items + submitted answers.
		quizSlugs, _ := quiz.ParseItems()
		attempts, _ := wsStore.GetAttempts(attemptID)
		attemptMap := map[int64]db.Attempt{}
		for _, a := range attempts {
			attemptMap[a.QuestionID] = a
		}

		var items []render.ReviewItem
		for _, qslug := range quizSlugs {
			q, err := wsStore.GetQuestionBySlug(qslug)
			if err != nil {
				continue
			}
			cfg, _ := q.ParseConfig()
			att, hasAtt := attemptMap[q.ID]

			ri := render.ReviewItem{
				QuestionID:    q.ID,
				QuestionTitle: q.Title,
				Mode:          q.Mode,
			}
			if q.Filename != "" {
				ri.RawURL = fmt.Sprintf("/api/question-html/%s/%s", urls.PathEscape(name), urls.PathEscape(q.Filename))
			}
			if hasAtt {
				ri.UserResponse = att.Response
				if att.Correct != nil {
					ri.IsCorrect = *att.Correct
				}
			}
			if cc, ok := cfg.(db.ChoiceConfig); ok {
				ri.Options = cc.Options
				ri.CorrectIndex = cc.Key
			}
			if rc, ok := cfg.(db.RecallConfig); ok {
				ri.RevealText = rc.RevealText
			}
			items = append(items, ri)
		}

		correct, total := wsStore.ScoreAttempt(attemptID)
		sd, _ := wsStore.GetSidebarData()
		data := render.QuizReviewData{
			Workspace: toRenderWorkspace(sd.Workspace, len(sd.Lessons), len(sd.Records), len(sd.Refs)),
			QuizSlug:  slug,
			QuizTitle: quiz.Title,
			AttemptID: attemptID,
			Score:     correct,
			Total:     total,
			Items:     items,
		}
		writePage(w, &sd, "Review — "+quiz.Title, name, "quiz", 0, slug, render.QuizReview(data))
	}
}

func resolveQuizAttempt(store *db.Store, w http.ResponseWriter, r *http.Request) (*db.WorkspaceStore, *db.QuizAttempt, bool) {
	ws, err := store.Workspace(r.PathValue("name"))
	if err != nil {
		jsonError(w, "quiz attempt not found", http.StatusNotFound)
		return nil, nil, false
	}
	quiz, err := ws.GetQuizBySlug(r.PathValue("slug"))
	if err != nil {
		jsonError(w, "quiz attempt not found", http.StatusNotFound)
		return nil, nil, false
	}
	attemptID, _ := strconv.ParseInt(r.PathValue("attemptID"), 10, 64)
	qa, err := ws.GetQuizAttempt(quiz.ID, attemptID)
	if err != nil {
		jsonError(w, "quiz attempt not found", http.StatusNotFound)
		return nil, nil, false
	}
	return ws, qa, true
}

func handleSubmitAttempt(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsStore, qa, ok := resolveQuizAttempt(store, w, r)
		if !ok {
			return
		}

		var body struct {
			QuestionID    int64  `json:"question_id"`
			Response      string `json:"response"`
			LatencyMs     int    `json:"latency_ms"`
			ClientCorrect *bool  `json:"correct"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}

		att, err := wsStore.SubmitAttempt(qa.ID, body.QuestionID, body.Response, body.LatencyMs, body.ClientCorrect)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}

		// Resolve the correct index for client-side feedback display.
		question, err := wsStore.GetQuestionByID(body.QuestionID)
		correctIndex := 0
		if err == nil {
			if cc, ok := mustParseConfig(question); ok {
				correctIndex = cc.Key
			}
		}

		correct := false
		if att.Correct != nil {
			correct = *att.Correct
		}
		jsonResponse(w, map[string]any{
			"correct":       correct,
			"correct_index": correctIndex,
		})
	}
}

func mustParseConfig(q *db.Question) (db.ChoiceConfig, bool) {
	cfg, err := q.ParseConfig()
	if err != nil {
		return db.ChoiceConfig{}, false
	}
	cc, ok := cfg.(db.ChoiceConfig)
	return cc, ok
}

func handleCompleteQuizAttempt(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsStore, qa, ok := resolveQuizAttempt(store, w, r)
		if !ok {
			return
		}
		if err := wsStore.CompleteQuizAttempt(qa.ID); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		correct, total := wsStore.ScoreAttempt(qa.ID)
		jsonResponse(w, map[string]any{"ok": true, "correct": correct, "total": total})
	}
}

func handleAbandonQuizAttempt(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsStore, qa, ok := resolveQuizAttempt(store, w, r)
		if !ok {
			return
		}
		if err := wsStore.AbandonQuizAttempt(qa.ID); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonResponse(w, map[string]any{"ok": true})
	}
}

// ── Live-sync: SSE subscribe + CLI notify broadcast ──

// handleSSE opens a Server-Sent Events stream that delivers broker
// broadcasts to the dashboard client. The topic query param selects
// which event stream to subscribe to ("workspace:<name>" or "home").
// The handler blocks until the client disconnects (r.Context cancelled),
// then unsubscribes to release the broker's channel.
func handleSSE(b *Broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		topic := r.URL.Query().Get("topic")
		if topic == "" {
			jsonError(w, "missing topic", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		// Prevent the response from being buffered by intermediaries.
		// Localhost has none, but the header is cheap insurance.
		w.Header().Set("X-Accel-Buffering", "no")

		// SSE connections are long-lived; the server's global WriteTimeout
		// (30s) would otherwise kill them. Clear the deadline for this
		// connection only — other routes keep the timeout backstop.
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}

		// Write a comment line so the client knows the stream is live
		// before any broadcast arrives.
		fmt.Fprintf(w, ":connected\n\n")
		flusher.Flush()

		ch, unsub := b.Subscribe(topic)
		defer unsub()

		ctx := r.Context()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				data, _ := json.Marshal(ev)
				fmt.Fprintf(w, "data: %s\n\n", data)
				flusher.Flush()
			}
		}
	}
}

// handleNotify accepts a JSON payload from the CLI and broadcasts it to
// dashboard clients. For topic-scoped events ("changed", "page-changed"),
// it broadcasts to the named topic's subscribers. For "navigate" events
// (agent-driven URL navigation), it broadcasts to all subscribers
// regardless of topic. Returns JSON with the delivered subscriber count.
func handleNotify(b *Broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Topic    string `json:"topic"`
			Type     string `json:"type"`
			PageType string `json:"pageType"`
			Seq      int    `json:"seq"`
			Slug     string `json:"slug"`
			URL      string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if body.Type == "" {
			jsonError(w, "type is required", http.StatusBadRequest)
			return
		}
		ev := Event{
			Type:     body.Type,
			PageType: body.PageType,
			Seq:      body.Seq,
			Slug:     body.Slug,
			URL:      body.URL,
		}
		var delivered int
		if body.Type == "navigate" {
			if !isLocalPath(body.URL) {
				jsonError(w, "navigate url must be a local path starting with /", http.StatusBadRequest)
				return
			}
			delivered = b.BroadcastAll(ev)
		} else {
			if body.Topic == "" {
				jsonError(w, "topic is required for non-navigate events", http.StatusBadRequest)
				return
			}
			delivered = b.Broadcast(body.Topic, ev)
		}
		jsonResponse(w, map[string]int{"delivered": delivered})
	}
}

// ── Raw lesson/reference file serving (for iframes) ──

func handleLessonHTML(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		id := r.PathValue("id")
		wsStore, err := store.Workspace(name)
		if err != nil {
			iframeNotFound(w, "workspace", name)
			return
		}
		cfg := iframeConfig{}

		// Resolve: try slug first, then filename.
		var lesson *db.Lesson
		if l, err := wsStore.GetLessonBySlug(id); err == nil {
			lesson = l
		} else if l, err := wsStore.GetLessonByFilename(id); err == nil {
			lesson = l
		}
		layout := wsStore.Layout()
		if lesson != nil {
			cfg = iframeConfig{workspace: name, docType: "lesson", docID: lesson.ID}
			path, err := layout.SafeJoin("lessons", lesson.Filename)
			if err != nil {
				iframeNotFound(w, "lesson", lesson.Filename)
				return
			}
			serveIframeHTML(w, wsStore, path, "lesson", lesson.Filename, cfg, "pharos-theme.js", "pharos-toc.js", "pharos-iframe-bridge.js", "pharos-highlights.js", "pharos-scroll.js")
			return
		}
		// Fallback: try as raw filename.
		path, err := layout.SafeJoin("lessons", id)
		if err != nil {
			iframeNotFound(w, "lesson", id)
			return
		}
		serveIframeHTML(w, wsStore, path, "lesson", id, cfg, "pharos-theme.js", "pharos-toc.js", "pharos-iframe-bridge.js", "pharos-highlights.js", "pharos-scroll.js")
	}
}

func handleRefHTML(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		file := r.PathValue("file")
		wsStore, err := store.Workspace(name)
		if err != nil {
			iframeNotFound(w, "workspace", name)
			return
		}
		cfg := iframeConfig{}
		if ref, err := wsStore.GetRefByFilename(file); err == nil {
			cfg = iframeConfig{workspace: name, docType: "ref", docID: ref.ID}
		}
		path, err := wsStore.Layout().SafeJoin("reference", file)
		if err != nil {
			iframeNotFound(w, "reference", file)
			return
		}
		serveIframeHTML(w, wsStore, path, "reference", file, cfg, "pharos-theme.js", "pharos-toc.js", "pharos-iframe-bridge.js", "pharos-highlights.js")
	}
}

func handleQuestionHTML(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		file := r.PathValue("file")
		wsStore, err := store.Workspace(name)
		if err != nil {
			iframeNotFound(w, "workspace", name)
			return
		}
		path, err := wsStore.Layout().SafeJoin("questions", file)
		if err != nil {
			iframeNotFound(w, "question", file)
			return
		}
		serveIframeHTML(w, wsStore, path, "question", file, iframeConfig{}, "pharos-theme.js", "pharos-iframe-bridge.js")
	}
}

// serveFileOr404 serves a file from disk, or a styled 404 page if the file
// is missing. Renders inside the lesson/reference iframe — styles are inlined
// so it renders correctly regardless of the iframe's document root.
func serveFileOr404(w http.ResponseWriter, r *http.Request, path, kind, file string) {
	if _, err := os.Stat(path); err == nil {
		http.ServeFile(w, r, path)
		return
	}
	iframeNotFound(w, kind, file)
}

// iframeNotFound writes a styled 404 page sized to render inside an iframe.
func iframeNotFound(w http.ResponseWriter, kind, ident string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprint(w, render.IframeNotFound(kind, ident))
}

func handleAssetFile(store *db.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		file := r.PathValue("file")
		wsStore, err := store.Workspace(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		path, err := wsStore.AssetPath(file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, path)
	}
}

// ── Shared JS bundle serving ──

// Bundles are registered in internal/web (jsBundles) — the single source
// of truth for name → bytes → versioned URL. The /js/{file} route serves
// them here; script tags reference them via web.JSBundleURL so the query
// version (sha256 of the bytes) moves with every content change without
// manual counters. Unknown names 404.
func handleJSBundle(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	data, ok := web.JS(file)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(data)
}

// ── Iframe script injection ──

// bundleTag returns the versioned <script src="/js/{name}?v=..."> tag for a
// registered bundle, or "" for unknown names.
func bundleTag(name string) string {
	url := web.JSBundleURL(name)
	if url == "" {
		return ""
	}
	return `<script src="` + url + `"></script>`
}

// injectFrameTags injects raw tags before </head> in an HTML document.
// Callers build the tag list — from registered bundles (bundleTag) and
// workspace-relative asset tags — so serving and referencing can never drift.
func injectFrameTags(html []byte, tags ...string) []byte {
	var buf bytes.Buffer
	for _, tag := range tags {
		if tag == "" {
			continue
		}
		buf.WriteString(tag)
	}
	if buf.Len() == 0 {
		return html
	}
	tag := bytes.TrimRight(buf.Bytes(), "\n")
	return bytes.Replace(html, []byte("</head>"), append(tag, []byte("</head>")...), 1)
}

// ── Iframe HTML serving with script injection ──

// iframeConfig carries the workspace + document identity that the highlights
// JS bundle reads from window.__pharos. docID of 0 means "no config" (e.g.
// question stimuli, or a lesson that hasn't been DB-resolved yet).
type iframeConfig struct {
	workspace string
	docType   string
	docID     int64
}

// injectIframeConfig injects a <script>window.__pharos = {...}</script> before
// </head> so iframe bundles (pharos-highlights.js) can read it synchronously
// on load. Empty docID produces no injection.
func injectIframeConfig(html []byte, cfg iframeConfig) []byte {
	if cfg.docID == 0 || cfg.workspace == "" {
		return html
	}
	// JSON-encode for safety (handles quotes/backslashes in workspace name).
	// workbenchToken (LEARN-237) lets the relay post exec replies; the
	// token is only meaningful same-origin, which is exactly what an
	// injected iframe is.
	jsonCfg := fmt.Sprintf(`{"workspace":%q,"docType":%q,"docId":%d,"workbenchToken":%q}`,
		cfg.workspace, cfg.docType, cfg.docID, workbenchToken())
	tag := []byte("<script>window.__pharos=" + jsonCfg + ";</script>")
	return bytes.Replace(html, []byte("</head>"), append(tag, []byte("</head>")...), 1)
}

// assetScriptTag returns a workspace-relative <script> tag for a user asset
// file, or "" when the file is absent. Relative srcs resolve against the
// iframe URL on all three iframe routes (lesson-html/ref-html/question-html),
// which each serve /assets/* — so one tag shape works everywhere. The
// file-existence check is the missing-file degrade: content referencing a
// user component that was deleted simply renders without it (logged, not
// fatal). Only user components flow through here — vendored libraries are
// served from the global cache via vendorScript/vendorStyle.
func assetScriptTag(wsStore *db.WorkspaceStore, name string) string {
	if !assetFileExists(wsStore, name) {
		log.Printf("[frame] %s: content uses a feature needing assets/%s but the file is absent; skipping injection", wsStore.Workspace().Name, name)
		return ""
	}
	return `<script src="assets/` + name + `"></script>`
}

// assetStyleTag is assetScriptTag for stylesheets.
func assetStyleTag(wsStore *db.WorkspaceStore, name string) string {
	if !assetFileExists(wsStore, name) {
		log.Printf("[frame] %s: assets/%s absent; skipping stylesheet injection", wsStore.Workspace().Name, name)
		return ""
	}
	return `<link rel="stylesheet" href="assets/` + name + `">`
}

// assetFileExists reports whether a user asset file is present in the
// workspace. User components only — vendored libs moved to the global cache
// (LEARN-230) and are looked up through internal/vendor instead.
func assetFileExists(wsStore *db.WorkspaceStore, name string) bool {
	path, err := wsStore.AssetPath(name)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// ── Vendored library serving (global cache) ─────────────────────────

// handleVendorFile serves vendored library bytes from the global cache
// (internal/vendor): downloaded pinned files from the cache dir, companions
// (theme glue, lightbox, render helpers, embedded typefaces) from embedded
// bytes. URLs are versioned with a sha256 query (vendor.URL), so responses
// are safely cacheable. Unknown lib/file pairs, and pinned files the cache
// lacks (offline first run), 404.
func handleVendorFile(w http.ResponseWriter, r *http.Request) {
	lib, file := r.PathValue("lib"), r.PathValue("file")
	data, ok := vendor.Open(lib, file)
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch filepath.Ext(file) {
	case ".js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case ".css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case ".woff2":
		w.Header().Set("Content-Type", "font/woff2")
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(data)
}

// vendorScript returns the versioned <script src="/vendor/..."> tag for a
// vendored file, or "" (logged) when the cache lacks it — the missing-lib
// degrade for offline first runs.
func vendorScript(lib, file string) string {
	url := vendor.URL(lib, file)
	if url == "" {
		log.Printf("[vendor] %s/%s not in cache; skipping injection (run 'pharos vendor sync' while online)", lib, file)
		return ""
	}
	return `<script src="` + url + `"></script>`
}

// vendorStyle is vendorScript for stylesheets.
func vendorStyle(lib, file string) string {
	url := vendor.URL(lib, file)
	if url == "" {
		log.Printf("[vendor] %s/%s not in cache; skipping stylesheet injection (run 'pharos vendor sync' while online)", lib, file)
		return ""
	}
	return `<link rel="stylesheet" href="` + url + `">`
}

// serveIframeHTML reads an HTML file from disk, detects what the content
// uses (detectFrameFeatures), and injects everything it needs before </head>:
// the always-on base bundles, the shared stylesheet, behavior bundles
// (quiz/glossary/copy), and the third-party library stacks for detected
// features. Injection is additive and every bundle is idempotent, so legacy
// lessons that hand-wire their own includes are unharmed.
func serveIframeHTML(w http.ResponseWriter, wsStore *db.WorkspaceStore, path, kind, file string, cfg iframeConfig, baseScripts ...string) {
	data, err := os.ReadFile(path)
	if err != nil {
		iframeNotFound(w, kind, file)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Don't cache HTML files that may change via injection configuration.
	w.Header().Set("Cache-Control", "no-cache")

	feat := detectFrameFeatures(data)
	var tags []string

	// Workbench dataset resolution (LEARN-234): the host composes route
	// shapes — bare slugs on the bench's dataset attribute become workspace
	// datasets URLs before anything is served.
	if feat.Workbench {
		data = resolveDatasetSlugs(data, wsStore)
	}

	for _, name := range baseScripts {
		tags = append(tags, bundleTag(name))
	}

	// Base look for lessons/references: the shared stylesheet (user asset,
	// skipped for legacy pages that link it themselves) plus the Inter font
	// (embedded companion, injected unconditionally — the @font-face loads
	// last in <head>, so it overrides any legacy in-page font wiring).
	// FOUC/theme needs nothing here: the injected pharos-theme.js runs
	// before </head> and sets data-theme before first paint.
	if kind == "lesson" || kind == "reference" {
		if !feat.StyleLinked {
			tags = append(tags, assetStyleTag(wsStore, "style.css"))
		}
		// Inter font: the @font-face stylesheet is an embedded companion; the
		// woff2 is a pinned download. Gate on the font being cached — an
		// offline first run degrades to the system sans-serif instead of
		// emitting a stylesheet whose font 404s.
		if vendor.URL("inter", "inter-latin.woff2") != "" {
			tags = append(tags, vendorStyle("inter", "inter.css"))
		}
	}

	// Behavior bundles — marker-driven, lessons never link them by hand.
	if feat.Glossary {
		tags = append(tags, bundleTag("glossary-tooltip.js"))
	}
	if feat.CopyCode {
		tags = append(tags, bundleTag("copy-code.js"))
	}
	if feat.Quiz {
		tags = append(tags, bundleTag("pharos-quiz.js"))
	}

	// Vendored library stacks — detected features pull their stack from the
	// global vendor cache (internal/vendor); absent libs degrade to skip
	// (logged) instead of dead tags.
	tags = append(tags, vendoredStacks(feat)...)

	data = injectIframeConfig(data, cfg)
	w.Write(injectFrameTags(data, tags...))
}

// vendoredStacks returns the /vendor tags for each detected feature's
// third-party stack, from the global vendor cache. Each stack gates on its
// primary lib: absent from the cache, nothing is injected for that feature
// (partial stacks render worse than none — e.g. mermaid without its theme
// companion). Companions are embedded in the binary, so a stack is complete
// whenever its primary lib is cached.
func vendoredStacks(feat frameFeatures) []string {
	var tags []string

	if feat.Mermaid && vendor.Available("mermaid", "mermaid.min.js") {
		tags = append(tags,
			vendorScript("mermaid", "mermaid.min.js"),
			vendorScript("mermaid", "mermaid-theme.js"),
			vendorStyle("mermaid", "mermaid-lightbox.css"),
			vendorScript("mermaid", "mermaid-lightbox.js"),
			bundleTag("pharos-mermaid.js"))
	}

	if feat.Katex && vendor.Available("katex", "katex.min.js") {
		// auto-render ships under contrib/ (cache layout mirrors the old
		// vendored layout).
		tags = append(tags,
			vendorStyle("katex", "katex.min.css"),
			vendorScript("katex", "katex.min.js"),
			vendorScript("katex", "contrib/auto-render.min.js"),
			vendorScript("katex", "katex-render.js"))
	}

	if feat.Vega && vendor.Available("vega", "vega.min.js") {
		// Order matters: vega -> vega-lite -> vega-embed -> theme.
		tags = append(tags,
			vendorScript("vega", "vega.min.js"),
			vendorScript("vega", "vega-lite.min.js"),
			vendorScript("vega", "vega-embed.min.js"),
			vendorScript("vega", "vega-theme.js"))
	}

	if feat.Mol3D && vendor.Available("3dmol", "3Dmol-min.js") {
		tags = append(tags, vendorScript("3dmol", "3Dmol-min.js"))
	}

	if feat.Highlight && vendor.Available("highlightjs", "highlight.min.js") {
		tags = append(tags,
			vendorStyle("highlightjs", "highlight.css"),
			vendorScript("highlightjs", "highlight.min.js"),
			bundleTag("pharos-hljs.js"))
	}

	if feat.Workbench && vendor.Available("sql-workbench", "sql-workbench.js") {
		// Lib first, bridge second (LEARN-232): the glue relays the bench's
		// workbench-event CustomEvents to the workspace ingest endpoint.
		tags = append(tags,
			vendorScript("sql-workbench", "sql-workbench.js"),
			bundleTag("pharos-workbench.js"))
	}

	return tags
}

// ── PWA install record (LEARN-220) ─────────────────────────────────────

// handlePWAInstalledGet returns the pwa.json record written by the /setup
// wizard.  The orchestrator (pharos setup) uses this to confirm installation.
func handlePWAInstalledGet() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec, err := config.ReadPWAFile()
		if err != nil || rec == nil {
			jsonError(w, "not installed", http.StatusNotFound)
			return
		}
		jsonResponse(w, rec)
	}
}

// handlePWAInstalledPost accepts {"origin":"http://..."} from the /setup
// wizard after a successful PWA install and writes the pwa.json record.
func handlePWAInstalledPost() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Origin string `json:"origin"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		u, err := url.Parse(body.Origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			jsonError(w, "invalid origin", http.StatusBadRequest)
			return
		}
		rec := config.PWAInstalled{
			Installed: true,
			Origin:    body.Origin,
			Browser:   detectBrowser(r.UserAgent()),
			At:        time.Now().UTC().Format(time.RFC3339),
		}
		if err := config.WritePWAFile(rec); err != nil {
			jsonError(w, "write failed", http.StatusInternalServerError)
			return
		}
		jsonResponse(w, rec)
	}
}

// detectBrowser returns a human-readable browser name from a User-Agent
// string.  Order matters: Edge contains "Chrome/" and "Edg/"; Chrome
// on iOS contains "CriOS/" and "Safari/"; Safari on Mac contains
// "Safari/" without "Chrome/" or "Firefox/".
func detectBrowser(ua string) string {
	if strings.Contains(ua, "Edg/") {
		return "Edge"
	}
	if strings.Contains(ua, "CriOS/") || strings.Contains(ua, "Chrome/") || strings.Contains(ua, "Chromium/") {
		return "Chrome"
	}
	if strings.Contains(ua, "Firefox/") {
		return "Firefox"
	}
	if strings.Contains(ua, "Safari/") {
		return "Safari"
	}
	return "browser"
}
