package server

import (
	"context"
	"database/sql"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/makew0rld/search/database"
)

type server struct {
	db    *database.DB
	tmpls *template.Template
}

type searchForm struct {
	Query   string
	Source  string
	Sources []string
}

type searchResult struct {
	*database.Page
	Host string
}

func newSearchResult(p *database.Page) *searchResult {
	r := &searchResult{Page: p}
	if u, err := url.Parse(p.URL); err == nil {
		r.Host = u.Host
	}
	return r
}

// sanitizeQuery prepares user input for the database
// It assumes you just want to search for a group of unordered words
func sanitizeQuery(query string) string {
	// https://www.sqlite.org/fts5.html#full_text_query_syntax
	// https://stackoverflow.com/a/79510332/7361270
	query = strings.ReplaceAll(query, `"`, `""`) // Escape quotes
	words := strings.Fields(query)
	// Quote each word
	return `"` + strings.Join(words, `" "`) + `"`
}

func (s *server) render(w http.ResponseWriter, name string, data any) {
	if err := s.tmpls.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("render", "template", name, "err", err)
	}
}

func serverError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "url", r.URL, "err", err)
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	sources, err := s.db.Sources()
	if err != nil {
		serverError(w, r, err)
		return
	}
	s.render(w, "index.tmpl", searchForm{Sources: sources})
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	form := searchForm{Query: r.FormValue("q"), Source: r.FormValue("source")}
	if strings.TrimSpace(form.Query) == "" {
		http.Error(w, "no query provided", http.StatusBadRequest)
		return
	}
	var err error
	if form.Sources, err = s.db.Sources(); err != nil {
		serverError(w, r, err)
		return
	}
	pages, err := s.db.Search(sanitizeQuery(form.Query), form.Source)
	if err != nil {
		serverError(w, r, err)
		return
	}

	data := struct {
		searchForm
		Results []*searchResult
	}{searchForm: form}
	for _, page := range pages {
		data.Results = append(data.Results, newSearchResult(page))
	}
	s.render(w, "search.tmpl", data)
}

// handleSaved shows the stored text, for when the original is gone.
func (s *server) handleSaved(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	page, err := s.db.Page(id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	s.render(w, "saved.tmpl", page)
}

func newHandler(title string, assetFS fs.FS, db *database.DB) http.Handler {
	tmpls := template.New("").Funcs(template.FuncMap{
		"siteTitle": func() string { return title },
	})
	s := &server{
		db:    db,
		tmpls: template.Must(tmpls.ParseFS(assetFS, "templates/*.tmpl")),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /search", s.handleSearch)
	mux.HandleFunc("GET /saved/{id}", s.handleSaved)
	return mux
}

// Serve runs the web server until the context is cancelled.
func Serve(ctx context.Context, addr, title string, assetFS fs.FS, db *database.DB) error {
	srv := &http.Server{Addr: addr, Handler: newHandler(title, assetFS, db)}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()

	slog.Info("starting server", "addr", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
