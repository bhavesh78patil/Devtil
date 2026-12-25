package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/bhavesh78patil/devtil/internal/codegraph"
)

// The Code Graph tool and the code_* MCP tools share one store, so a graph
// generated in either is there for the other.

func (s *Server) code() *codegraph.Store {
	return codegraph.Open(filepath.Join(filepath.Dir(s.store.Path()), "codegraph"))
}

func (s *Server) codeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/code/quality", func(w http.ResponseWriter, r *http.Request) {
		list, err := s.code().Quality(time.Now().AddDate(0, 0, -90))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, map[string]any{"scores": list})
	})
	mux.HandleFunc("GET /api/code/workspaces", func(w http.ResponseWriter, r *http.Request) {
		list, err := s.code().Workspaces()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if list == nil {
			list = []codegraph.Workspace{}
		}
		writeJSON(w, map[string]any{"workspaces": list})
	})
	mux.HandleFunc("POST /api/code/workspaces", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name  string   `json:"name"`
			Paths []string `json:"paths"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		ws, err := s.code().Add(in.Name, in.Paths)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, ws)
	})
	mux.HandleFunc("GET /api/code/workspaces/{id}", s.codeWorkspace(func(ws codegraph.Workspace, r *http.Request) (any, error) {
		return s.code().Status(ws), nil
	}))
	mux.HandleFunc("DELETE /api/code/workspaces/{id}", s.codeWorkspace(func(ws codegraph.Workspace, r *http.Request) (any, error) {
		return map[string]any{"ok": true}, s.code().Remove(ws.ID)
	}))
	mux.HandleFunc("POST /api/code/workspaces/{id}/generate", s.codeWorkspace(func(ws codegraph.Workspace, r *http.Request) (any, error) {
		g, err := s.code().Graph(ws, r.URL.Query().Get("branch"), r.URL.Query().Get("rebuild") == "1")
		if err != nil {
			return nil, err
		}
		return map[string]any{"repos": g.Repos, "generated": g.Generated()}, nil
	}))

	query := func(name string, fn func(g *codegraph.Graph, r *http.Request) (any, error)) {
		mux.HandleFunc("GET /api/code/workspaces/{id}/"+name, s.codeWorkspace(func(ws codegraph.Workspace, r *http.Request) (any, error) {
			g, err := s.code().Graph(ws, r.URL.Query().Get("branch"), false)
			if err != nil {
				return nil, err
			}
			return fn(g, r)
		}))
	}
	query("overview", func(g *codegraph.Graph, r *http.Request) (any, error) {
		return g.Overview(r.URL.Query().Get("module"))
	})
	query("map", func(g *codegraph.Graph, r *http.Request) (any, error) {
		m, err := g.Map(r.URL.Query().Get("level"), r.URL.Query().Get("within"), 80)
		if err != nil {
			return nil, err
		}
		return map[string]any{"map": m, "mermaid": m.Mermaid()}, nil
	})
	query("search", func(g *codegraph.Graph, r *http.Request) (any, error) {
		hits, total, err := g.Search(r.URL.Query().Get("q"), r.URL.Query().Get("kind"), "", 100)
		if hits == nil {
			hits = []codegraph.Hit{}
		}
		return map[string]any{"results": hits, "total": total}, err
	})
	query("file", func(g *codegraph.Graph, r *http.Request) (any, error) {
		return g.File(r.URL.Query().Get("path"))
	})
	query("impact", func(g *codegraph.Graph, r *http.Request) (any, error) {
		depth, _ := strconv.Atoi(r.URL.Query().Get("depth"))
		return g.Impact(r.URL.Query()["path"], min(depth, 10), 200)
	})
	query("references", func(g *codegraph.Graph, r *http.Request) (any, error) {
		return g.References(r.URL.Query().Get("symbol"), 200)
	})
	query("comments", func(g *codegraph.Graph, r *http.Request) (any, error) {
		list, counts, err := s.code().Comments(g, codegraph.CommentFilter{Status: "all"})
		return map[string]any{"comments": list, "counts": counts}, err
	})
	mux.HandleFunc("POST /api/code/workspaces/{id}/comments", s.codeWorkspace(func(ws codegraph.Workspace, r *http.Request) (any, error) {
		var c codegraph.Comment
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&c); err != nil {
			return nil, err
		}
		g, err := s.code().Graph(ws, r.URL.Query().Get("branch"), false)
		if err != nil {
			return nil, err
		}
		res, err := s.code().AddComments(g, "You", []codegraph.Comment{c})
		if err != nil {
			return nil, err
		}
		if res[0].Rejected != "" {
			return nil, errors.New(res[0].Rejected)
		}
		return res[0], nil
	}))
	mux.HandleFunc("PUT /api/code/workspaces/{id}/comments/{comment}", s.codeWorkspace(func(ws codegraph.Workspace, r *http.Request) (any, error) {
		var in struct{ Status, Note string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, s.code().SetComment(ws, []string{r.PathValue("comment")}, in.Status, in.Note, "You")
	}))
	query("review", func(g *codegraph.Graph, r *http.Request) (any, error) {
		return g.Review(r.URL.Query().Get("base"))
	})
}

func (s *Server) codeWorkspace(fn func(codegraph.Workspace, *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ws, _, err := s.code().Find(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		out, err := fn(ws, r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, out)
	}
}
