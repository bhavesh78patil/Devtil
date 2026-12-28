package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/mcp"
)

// The Agents space edits agents stored in the knowledge bundle, and every
// agent is served over MCP at /mcp/agents/<id> — so a coding tool can connect
// to one agent, with that agent's instructions, toolset and memory, instead of
// the whole toolbox.

// agentEndpoints holds one MCP server per agent. They are cheap, but each
// keeps its own session table, so they are reused rather than rebuilt per
// request.
type agentEndpoints struct {
	mu sync.Mutex
	m  map[string]*mcp.Server
}

func (s *Server) agentMCP(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/mcp/agents/")
	slug := strings.Trim(rest, "/")
	if !agents.ValidSlug(slug) {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	b, err := s.bundle()
	if err == nil {
		_, err = agents.Get(b, slug)
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": nil,
			"error": map[string]any{"code": -32600, "message": fmt.Sprintf("no agent %q is defined in Devtil — create it in the Agents space", slug)},
		})
		return
	}
	s.agentEPs.mu.Lock()
	if s.agentEPs.m == nil {
		s.agentEPs.m = map[string]*mcp.Server{}
	}
	srv, ok := s.agentEPs.m[slug]
	if !ok {
		srv = mcp.NewHTTPServer(mcp.Options{Store: s.store, OKFDir: s.okfDir, Agent: slug, Secrets: s.secrets, Ports: s.ports, Activity: s.activity})
		s.agentEPs.m[slug] = srv
	}
	s.agentEPs.mu.Unlock()
	srv.Handler().ServeHTTP(w, r)
}

func (s *Server) agentsList(w http.ResponseWriter, r *http.Request) {
	b, err := s.bundle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	list, err := agents.List(b)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		mems, _ := agents.Recall(b, a.Slug, agents.Query{})
		out = append(out, map[string]any{"agent": a, "memories": len(mems)})
	}
	writeJSON(w, map[string]any{"agents": out})
}

func (s *Server) agentGet(w http.ResponseWriter, r *http.Request) {
	b, err := s.bundle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	a, err := agents.Get(b, r.PathValue("slug"))
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, map[string]any{"agent": a, "brief": agents.Brief(b, a, 15, "")})
}

// agentSave creates (POST /api/agents) or updates (PUT /api/agents/{slug}).
func (s *Server) agentSave(w http.ResponseWriter, r *http.Request) {
	var a agents.Agent
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&a); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	a.Slug = r.PathValue("slug") // empty on create: one is derived from the name
	b, err := s.bundle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if a.Slug != "" {
		if _, err := agents.Get(b, a.Slug); err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
	}
	saved, err := agents.Save(b, a, "human:devtil")
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, map[string]any{"agent": saved})
}

func (s *Server) agentDelete(w http.ResponseWriter, r *http.Request) {
	b, err := s.bundle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	slug := r.PathValue("slug")
	keep := r.URL.Query().Get("keepMemory") == "1"
	if err := agents.Delete(b, slug, keep); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.agentEPs.mu.Lock()
	delete(s.agentEPs.m, slug)
	s.agentEPs.mu.Unlock()
	writeJSON(w, map[string]any{"deleted": slug})
}

func (s *Server) agentMemoryList(w http.ResponseWriter, r *http.Request) {
	b, err := s.bundle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	mems, err := agents.Recall(b, r.PathValue("slug"), agents.Query{Text: r.URL.Query().Get("q"), Limit: limit})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, map[string]any{"memories": mems})
}

func (s *Server) agentMemoryWrite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title       string   `json:"title"`
		Body        string   `json:"body"`
		Type        string   `json:"type"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
		Path        string   `json:"path"`
		Project     string   `json:"project"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	b, err := s.bundle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	a, err := agents.Get(b, r.PathValue("slug"))
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	doc, err := agents.Remember(b, a, agents.RememberOptions{
		Title: s.mcp.Mask(req.Title), Body: s.mcp.Mask(req.Body), Project: s.code().Project(req.Project), Type: req.Type, Description: req.Description, Tags: req.Tags, Path: req.Path,
	}, "human:devtil")
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, map[string]any{"memory": doc})
}

func (s *Server) agentMemoryDelete(w http.ResponseWriter, r *http.Request) {
	b, err := s.bundle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	p := r.URL.Query().Get("path")
	if p == "" {
		writeError(w, http.StatusBadRequest, errors.New("path is required"))
		return
	}
	if err := agents.Forget(b, r.PathValue("slug"), p); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, map[string]any{"forgotten": p})
}
