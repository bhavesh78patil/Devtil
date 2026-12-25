package server

import (
	"net/http"
	"strconv"

	"github.com/bhavesh78patil/devtil/internal/activity"
)

func (s *Server) listActivity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n, _ := strconv.Atoi(q.Get("limit"))
	if n <= 0 || n > 1000 {
		n = 200
	}
	writeJSON(w, map[string]any{"entries": s.activity.List(activity.Filter{Text: q.Get("q"), Outcome: q.Get("outcome"), Limit: n})})
}

func (s *Server) exportActivity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="devtil-activity.jsonl"`)
	w.Write(s.activity.All())
}
