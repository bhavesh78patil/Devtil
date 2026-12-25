package mcp

import (
	"errors"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/agents"
)

// RunScope binds a server to one step of a workflow. Nobody watches such a
// step, so it gets less than the same agent does in a coding tool, where the
// developer approves each call: only its own branch and the
// one it merges into, and only tools that read,
// unless the step says otherwise.
type RunScope struct {
	ID        string // the run it belongs to
	Name      string // who its comments are from when it has no agent
	Workspace string
	Branch    string
	Base      string // the branch it merges into; it may look at that one too
	AllTools  bool
	NoMemory  bool // may recall but not remember
	Note      string
}

// FlowRunner is what the workflow tools need from the engine.
type FlowRunner interface {
	ListFlows() any
	RunFlow(id, branch, input string, pr int) (any, error)
	FlowStatus(run string) (any, error)
}

func (s *Server) runScope() *agentScope {
	var sc *agentScope
	if s.agent == "" {
		sc = scopeFor(&agents.Agent{Groups: []string{"code", "code_review"}, Knowledge: agents.KnowledgeNone})
		delete(sc.tools, "agent_load") // it is no agent, and must not become one
	} else {
		a, err := s.loadAgent(s.agent)
		if err != nil {
			return &agentScope{slug: s.agent, tools: map[string]bool{}, conns: map[string]bool{}}
		}
		sc = scopeFor(a)
	}
	for name := range sc.tools {
		t := s.tools[name]
		group := groupOfTool[name]
		switch {
		case t != nil && t.ReadOnly, group == "code", group == "code_review":
		case group == "agents": // its memory
			if s.run.NoMemory {
				delete(sc.tools, name)
			}
		case !s.run.AllTools:
			delete(sc.tools, name)
		}
	}
	return sc
}

func (s *Server) registerFlows() {
	engine := func() (FlowRunner, error) {
		if s.flows == nil {
			return nil, errors.New("workflows run inside the Devtil app: open it and connect to its /mcp address")
		}
		if s.agent != "" || s.run != nil {
			return nil, errors.New("an agent cannot start workflows")
		}
		return s.flows, nil
	}
	s.register(&Tool{
		Name: "flow_list", Title: "List workflows", ReadOnly: true,
		Description: "List the workflows the developer made in Devtil: what each does, its steps and when it runs by itself.",
		Schema:      obj(nil),
		Run: func(a Args) (any, error) {
			e, err := engine()
			if err != nil {
				return nil, err
			}
			return map[string]any{"workflows": e.ListFlows()}, nil
		},
	})
	s.register(&Tool{
		Name: "flow_run", Title: "Start a workflow",
		Description: "Start one of the developer's workflows. It runs coding CLIs on their machine and uses their plan or credits, so only do this when they asked for it. Returns at once with a run id for flow_status. " +
			"Steps that wait for approval are approved by the developer in Devtil.",
		Schema: obj(map[string]any{
			"workflow": str("Its id, from flow_list."),
			"branch":   str("Branch to work on. Default: the workflow's own, or what is checked out."),
			"pr":       num("Number of an open pull request to work on instead of a branch."),
			"input":    str("What the developer wants from this run, for workflows that need telling."),
		}, "workflow"),
		Run: func(a Args) (any, error) {
			e, err := engine()
			if err != nil {
				return nil, err
			}
			id, err := a.Require("workflow")
			if err != nil {
				return nil, err
			}
			return e.RunFlow(id, strings.TrimSpace(a.Str("branch")), a.Str("input"), a.Int("pr", 0))
		},
	})
	s.register(&Tool{
		Name: "flow_status", Title: "Result of a workflow run", ReadOnly: true,
		Description: "How a run is going, and what each finished step said. Runs take minutes: do not ask more than about once a minute.",
		Schema:      obj(map[string]any{"run": str("The run id flow_run returned.")}, "run"),
		Run: func(a Args) (any, error) {
			e, err := engine()
			if err != nil {
				return nil, err
			}
			id, err := a.Require("run")
			if err != nil {
				return nil, err
			}
			return e.FlowStatus(id)
		},
	})
}
