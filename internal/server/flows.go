package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/flows"
	"github.com/bhavesh78patil/devtil/internal/mcp"
)

// Every step of a workflow gets an MCP address of its own while it runs, bound
// to its agent and branch. The address is a random one and stops working when
// the step ends.
type runEndpoints struct {
	mu sync.Mutex
	m  map[string]*mcp.Server
}

func (s *Server) openRunEndpoint(sc flows.Scope) (string, func()) {
	if s.port == 0 || !s.mcp.Enabled() {
		return "", func() {}
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", func() {}
	}
	key := hex.EncodeToString(b)
	srv := mcp.NewHTTPServer(mcp.Options{Store: s.store, OKFDir: s.okfDir, Agent: sc.Agent, Secrets: s.secrets, Ports: s.ports, Activity: s.activity, Run: &mcp.RunScope{
		ID: sc.Run, Name: sc.Name, Workspace: sc.Workspace, Branch: sc.Branch, Base: sc.Base, AllTools: sc.AllTools, NoMemory: sc.NoMemory, Note: sc.Note,
	}})
	s.runEPs.mu.Lock()
	defer s.runEPs.mu.Unlock()
	if s.runEPs.m == nil {
		s.runEPs.m = map[string]*mcp.Server{}
	}
	s.runEPs.m[key] = srv
	return fmt.Sprintf("http://127.0.0.1:%d/mcp/runs/%s", s.port, key), func() {
		s.runEPs.mu.Lock()
		defer s.runEPs.mu.Unlock()
		delete(s.runEPs.m, key)
	}
}

func (s *Server) runMCP(w http.ResponseWriter, r *http.Request) {
	s.runEPs.mu.Lock()
	srv := s.runEPs.m[strings.Trim(strings.TrimPrefix(r.URL.Path, "/mcp/runs/"), "/")]
	s.runEPs.mu.Unlock()
	if srv == nil {
		http.Error(w, "this workflow step has ended", http.StatusNotFound)
		return
	}
	srv.Handler().ServeHTTP(w, r)
}

// flowRunner is the engine as the MCP tools see it.
type flowRunner struct{ e *flows.Engine }

func (f flowRunner) ListFlows() any {
	when, _ := f.e.Timings()
	out := []map[string]any{}
	for _, x := range f.e.Flows() {
		steps := []map[string]any{}
		for _, s := range x.Steps {
			steps = append(steps, map[string]any{"name": s.Name, "agent": s.Agent, "access": s.Access, "after": s.After, "waitsForApproval": s.Approve})
		}
		out = append(out, map[string]any{"id": x.ID, "name": x.Name, "description": x.Description, "workspace": x.Workspace,
			"trigger": x.Trigger.Kind, "scheduled": x.Enabled, "next": when[x.ID].Next, "steps": steps})
	}
	return out
}

func (f flowRunner) RunFlow(id, branch, input string, pr int) (any, error) {
	run, err := startFlow(context.Background(), f.e, "agent", id, branch, input, pr)
	if err != nil {
		return nil, err
	}
	return map[string]any{"run": run.ID, "status": run.Status}, nil
}

func (f flowRunner) FlowStatus(id string) (any, error) {
	run, _, err := f.e.Run(id)
	return run, err
}

func startFlow(ctx context.Context, e *flows.Engine, trigger, id, branch, input string, number int) (flows.Run, error) {
	var pr *flows.PR
	if number > 0 {
		list, err := e.OpenPRs(ctx, id)
		if err != nil {
			return flows.Run{}, err
		}
		for i := range list {
			if list[i].Number == number {
				pr = &list[i]
			}
		}
		if pr == nil {
			return flows.Run{}, fmt.Errorf("there is no open pull request #%d", number)
		}
	}
	return e.Start(id, trigger, branch, input, pr)
}

func (s *Server) flowRoutes(mux *http.ServeMux) {
	handle := func(pattern string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if s.flows == nil {
				writeError(w, http.StatusServiceUnavailable, fmt.Errorf("workflows are not available: %w", s.flowsErr))
				return
			}
			out, err := fn(r)
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			writeJSON(w, out)
		})
	}
	body := func(r *http.Request, v any) error {
		return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
	}
	ok := map[string]any{"ok": true}

	handle("GET /api/flows", func(r *http.Request) (any, error) {
		when, owner := s.flows.Timings()
		return map[string]any{"flows": s.flows.Flows(), "timing": when, "scheduler": owner, "settings": s.flows.Settings(), "spending": s.flows.Spending(), "runs": s.flows.Runs("", 50)}, nil
	})
	save := func(r *http.Request) (any, error) {
		var f flows.Flow
		if err := body(r, &f); err != nil {
			return nil, err
		}
		f.ID = r.PathValue("id")
		return s.flows.Save(f)
	}
	handle("POST /api/flows", save)
	handle("PUT /api/flows/{id}", save)
	handle("DELETE /api/flows/{id}", func(r *http.Request) (any, error) { return ok, s.flows.Delete(r.PathValue("id")) })
	handle("POST /api/flows/{id}/run", func(r *http.Request) (any, error) {
		var in struct {
			Branch, Input string
			PR            int
		}
		if err := body(r, &in); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return startFlow(r.Context(), s.flows, "manual", r.PathValue("id"), in.Branch, in.Input, in.PR)
	})
	handle("GET /api/checks", func(r *http.Request) (any, error) {
		list, err := s.flows.SuggestChecks(r.URL.Query().Get("workspace"), r.URL.Query().Get("repo"))
		return map[string]any{"checks": list}, err
	})
	handle("GET /api/flows/{id}/prs", func(r *http.Request) (any, error) {
		list, err := s.flows.OpenPRs(r.Context(), r.PathValue("id"))
		return map[string]any{"prs": list}, err
	})

	handle("GET /api/notices", func(r *http.Request) (any, error) {
		after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if err != nil {
			after = -1
		}
		list, last := s.flows.Notices(r.Context(), after, 25*time.Second)
		return map[string]any{"notices": list, "last": last}, nil
	})
	handle("GET /api/runs/{id}", func(r *http.Request) (any, error) {
		run, logs, err := s.flows.Run(r.PathValue("id"))
		return map[string]any{"run": run, "logs": logs}, err
	})
	handle("POST /api/runs/{id}/retry", func(r *http.Request) (any, error) { return s.flows.Retry(r.PathValue("id")) })
	handle("POST /api/runs/{id}/cancel", func(r *http.Request) (any, error) { return ok, s.flows.Cancel(r.PathValue("id")) })
	handle("POST /api/runs/{id}/steps/{step}/{answer}", func(r *http.Request) (any, error) {
		a := r.PathValue("answer")
		if a != "approve" && a != "decline" {
			return nil, errors.New("answer approve or decline")
		}
		return ok, s.flows.Decide(r.PathValue("id"), r.PathValue("step"), a == "approve")
	})

	handle("GET /api/clis", func(r *http.Request) (any, error) { return map[string]any{"clis": s.flows.CLIs()}, nil })
	handle("POST /api/clis/{id}/test", func(r *http.Request) (any, error) {
		text, err := s.flows.Test(r.Context(), r.PathValue("id"))
		return map[string]any{"answer": text}, err
	})
	handle("PUT /api/clis/settings", func(r *http.Request) (any, error) {
		var in flows.Settings
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return ok, s.flows.SaveSettings(in)
	})

	handle("GET /api/jira", func(r *http.Request) (any, error) { return s.flows.Jira(), nil })
	handle("PUT /api/jira", func(r *http.Request) (any, error) {
		var in flows.Jira
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return ok, s.flows.SaveJira(in)
	})
	handle("POST /api/jira/test", func(r *http.Request) (any, error) {
		who, err := s.flows.TestJira(r.Context())
		return map[string]any{"account": who}, err
	})

	handle("GET /api/bitbucket", func(r *http.Request) (any, error) { return s.flows.Bitbucket(), nil })
	handle("PUT /api/bitbucket", func(r *http.Request) (any, error) {
		var in flows.Bitbucket
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return ok, s.flows.SaveBitbucket(in)
	})
	handle("POST /api/bitbucket/test", func(r *http.Request) (any, error) {
		who, err := s.flows.TestBitbucket(r.Context())
		return map[string]any{"account": who}, err
	})

	handle("GET /api/team/memory", func(r *http.Request) (any, error) {
		b, err := s.bundle()
		if err != nil {
			return nil, err
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		list, err := agents.RecallShared(b, agents.Query{Text: r.URL.Query().Get("q"), Limit: n, Body: true})
		return map[string]any{"memories": list}, err
	})
	handle("POST /api/team/memory", func(r *http.Request) (any, error) {
		var in struct{ Title, Body, Project string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		b, err := s.bundle()
		if err != nil {
			return nil, err
		}
		_, err = agents.ShareNote(b, s.mcp.Mask(in.Title), s.mcp.Mask(in.Body), s.code().Project(in.Project), "human:devtil")
		return ok, err
	})
	handle("DELETE /api/team/memory", func(r *http.Request) (any, error) {
		b, err := s.bundle()
		if err != nil {
			return nil, err
		}
		return ok, agents.ForgetShared(b, r.URL.Query().Get("path"), "")
	})
}
