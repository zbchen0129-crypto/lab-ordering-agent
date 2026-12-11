package service

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/extract"
	"github.com/zbchen0129-crypto/lab-ordering-agent/internal/store"
)

//go:embed reviews.html
var reviewHTML string

var reviewPage = template.Must(template.New("reviews").Funcs(template.FuncMap{
	"pretty": func(raw []byte) string {
		var out bytes.Buffer
		if err := json.Indent(&out, raw, "", "  "); err != nil {
			return string(raw)
		}
		return out.String()
	},
}).Parse(reviewHTML))

func (s *Server) AttachReviews(mux *http.ServeMux) {
	mux.HandleFunc("GET /review", s.reviewList)
	mux.HandleFunc("POST /review/{id}", s.reviewSubmit)
}

func (s *Server) reviewList(w http.ResponseWriter, r *http.Request) {
	reviews, err := s.Workflow.Pending(r.Context())
	if err != nil {
		http.Error(w, "review queue unavailable", http.StatusInternalServerError)
		return
	}
	var page bytes.Buffer
	if err := reviewPage.Execute(&page, reviews); err != nil {
		http.Error(w, "could not render review queue", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = page.WriteTo(w)
}

func (s *Server) reviewSubmit(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" {
		source, err := url.Parse(origin)
		if err != nil || source.Host != r.Host {
			http.Error(w, "invalid form origin", http.StatusForbidden)
			return
		}
	}
	id := r.PathValue("id")
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if !validID(id) || r.ParseForm() != nil {
		http.Error(w, "invalid review", http.StatusBadRequest)
		return
	}
	action := r.PostForm.Get("action")
	var edit *extract.Panel
	if action == "modify" {
		panel, err := extract.Decode([]byte(r.PostForm.Get("extraction")))
		if err != nil {
			http.Error(w, "revised extraction must match the displayed JSON structure", http.StatusBadRequest)
			return
		}
		edit = &panel
	}
	err := s.Workflow.Review(r.Context(), id, action, r.PostForm.Get("reviewer"),
		r.PostForm.Get("note"), edit)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		http.NotFound(w, r)
	case errors.Is(err, store.ErrReviewClosed), errors.Is(err, store.ErrNeedsChanges):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, store.ErrInvalidReview):
		http.Error(w, "reviewer and reason are required", http.StatusBadRequest)
	case err != nil:
		http.Error(w, "review submission failed", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, "/review", http.StatusSeeOther)
	}
}
