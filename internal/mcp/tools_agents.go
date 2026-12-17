package mcp

import (
	"fmt"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/okf"
)

// Agents are defined in Devtil's Agents space and stored in the knowledge
// bundle. These tools are how a coding tool picks one up: on the main /mcp
// endpoint any agent can be loaded by id; on an agent's own endpoint
// (/mcp/agents/<id>, or `devtil mcp --agent <id>`) they are pinned to that
// agent and cannot reach another one's memory.

func (s *Server) loadAgent(slug string) (*agents.Agent, error) {
	b, err := s.bundle()
	if err != nil {
		return nil, err
	}
	return agents.Get(b, slug)
}

// agentFor resolves which agent a call is about. On an agent's endpoint the
// answer is always that agent; naming a different one is refused, so one
// agent cannot read or rewrite another's memory.
func (s *Server) agentFor(a Args) (*agents.Agent, error) {
	name := strings.TrimSpace(a.Str("agent"))
	if s.agent != "" {
		if name != "" && name != s.agent {
			return nil, fmt.Errorf("this endpoint belongs to agent %q; it cannot act as %q", s.agent, name)
		}
		name = s.agent
	}
	if name == "" {
		return nil, fmt.Errorf(`"agent" is required — call agent_list to see the agents defined in Devtil`)
	}
	ag, err := s.loadAgent(name)
	if err != nil {
		return nil, err
	}
	return ag, nil
}

func (s *Server) memoryAgent(a Args) (*agents.Agent, error) {
	ag, err := s.agentFor(a)
	if err != nil {
		return nil, err
	}
	if !ag.Memory {
		return nil, fmt.Errorf("agent %q has memory switched off — the developer can enable it in Devtil's Agents space", ag.Slug)
	}
	return ag, nil
}

func (s *Server) agentActor(ag *agents.Agent) string { return "agent:" + ag.Slug }

func agentsBrief(b *okf.Bundle, a *agents.Agent) string { return agents.Brief(b, a, 15) }

func (s *Server) registerAgents() {
	agentArg := str("The agent's id, from agent_list. On an agent's own endpoint this is implied and can be left out.")

	s.register(&Tool{
		Name:  "agent_list",
		Title: "List agents",
		Description: "List the agents the developer has defined in Devtil — each with its own instructions, toolset and memory. " +
			"Load one with agent_load to work as that agent.",
		ReadOnly: true,
		Schema:   obj(nil),
		Run: func(a Args) (any, error) {
			b, err := s.bundle()
			if err != nil {
				return nil, err
			}
			list, err := agents.List(b)
			if err != nil {
				return nil, err
			}
			out := []map[string]any{}
			for _, ag := range list {
				if s.agent != "" && ag.Slug != s.agent {
					continue
				}
				mems, _ := agents.Recall(b, ag.Slug, "", 0, false)
				out = append(out, map[string]any{
					"id": ag.Slug, "name": ag.Name, "description": ag.Description,
					"memory": ag.Memory, "memories": len(mems), "endpoint": "/mcp/agents/" + ag.Slug,
				})
			}
			return map[string]any{"agents": out, "count": len(out)}, nil
		},
	})

	s.register(&Tool{
		Name:  "agent_load",
		Title: "Load an agent",
		Description: "Load an agent's brief: who it is, its instructions, and its most recent memories. " +
			"Follow the returned instructions for the rest of the task, and use memory_* with the same agent id.",
		ReadOnly: true,
		Schema: obj(map[string]any{
			"agent":  agentArg,
			"recent": num("How many recent memories to include (default 15)."),
		}),
		Run: func(a Args) (any, error) {
			ag, err := s.agentFor(a)
			if err != nil {
				return nil, err
			}
			b, err := s.bundle()
			if err != nil {
				return nil, err
			}
			return agents.Brief(b, ag, a.Int("recent", 15)), nil
		},
	})

	s.register(&Tool{
		Name:  "memory_search",
		Title: "Search an agent's memory",
		Description: "Search what an agent remembers from earlier sessions, newest first. Call this before investigating " +
			"anything — a previous session, in this or another coding tool, may already have the answer.",
		ReadOnly: true,
		Schema: obj(map[string]any{
			"agent": agentArg,
			"query": str("Text to match against title, description and body. Omit for the most recent memories."),
			"limit": num("Maximum memories to return (default 20)."),
			"body":  boolean("Include each memory's full text (default false)."),
		}),
		Run: func(a Args) (any, error) {
			ag, err := s.memoryAgent(a)
			if err != nil {
				return nil, err
			}
			b, err := s.bundle()
			if err != nil {
				return nil, err
			}
			mems, err := agents.Recall(b, ag.Slug, a.Str("query"), a.Int("limit", 20), a.Bool("body", false))
			if err != nil {
				return nil, err
			}
			return map[string]any{"agent": ag.Slug, "memories": mems, "count": len(mems)}, nil
		},
	})

	s.register(&Tool{
		Name:        "memory_read",
		Title:       "Read a memory",
		Description: "Read one of an agent's memories in full.",
		ReadOnly:    true,
		Schema: obj(map[string]any{
			"agent": agentArg,
			"path":  str("The memory's path, as memory_search returns it."),
		}, "path"),
		Run: func(a Args) (any, error) {
			ag, err := s.memoryAgent(a)
			if err != nil {
				return nil, err
			}
			p, err := a.Require("path")
			if err != nil {
				return nil, err
			}
			if !strings.HasPrefix(p, agents.MemoryDir(ag.Slug)+"/") {
				return nil, fmt.Errorf("%s is not one of %s's memories", p, ag.Slug)
			}
			b, err := s.bundle()
			if err != nil {
				return nil, err
			}
			return b.Read(p)
		},
	})

	s.register(&Tool{
		Name:  "memory_write",
		Title: "Remember something",
		Description: "Save something worth knowing next time — a finding, a decision, a fix, a preference the developer stated. " +
			"It is stored as a concept in the knowledge bundle and is there for this agent in every coding tool. " +
			"Writing the same title again updates that memory instead of adding a duplicate. Never store secrets.",
		Schema: obj(map[string]any{
			"agent":       agentArg,
			"title":       str("Short name for the memory; also its identity, so reuse it to update."),
			"body":        str("What to remember, in markdown. Say how you established it, so it can be re-checked. Link related concepts with markdown links to their bundle paths."),
			"type":        str(`Concept type: Memory (default), Finding, Decision, Bug, Runbook, Preference…`),
			"description": str("One-sentence summary shown in listings."),
			"tags":        strArray("Extra tags."),
		}, "title", "body"),
		Run: func(a Args) (any, error) {
			ag, err := s.memoryAgent(a)
			if err != nil {
				return nil, err
			}
			b, err := s.bundle()
			if err != nil {
				return nil, err
			}
			doc, err := agents.Remember(b, ag, agents.RememberOptions{
				Title: a.Str("title"), Body: a.Str("body"), Type: a.Str("type"),
				Description: a.Str("description"), Tags: a.StrSlice("tags"),
			}, s.agentActor(ag))
			if err != nil {
				return nil, err
			}
			_ = b.AppendLog(fmt.Sprintf("%s remembered [%s](%s)", ag.Name, doc.Title(), doc.Path), s.agentActor(ag))
			return map[string]any{"saved": doc.Path, "title": doc.Title(), "type": doc.Type()}, nil
		},
	})

	s.register(&Tool{
		Name:        "memory_forget",
		Title:       "Forget a memory",
		Description: "Delete one of an agent's memories — for something that turned out to be wrong or no longer applies.",
		Schema: obj(map[string]any{
			"agent": agentArg,
			"path":  str("The memory's path, as memory_search returns it."),
		}, "path"),
		Run: func(a Args) (any, error) {
			ag, err := s.memoryAgent(a)
			if err != nil {
				return nil, err
			}
			p, err := a.Require("path")
			if err != nil {
				return nil, err
			}
			b, err := s.bundle()
			if err != nil {
				return nil, err
			}
			if err := agents.Forget(b, ag.Slug, p); err != nil {
				return nil, err
			}
			_ = b.AppendLog(fmt.Sprintf("%s forgot %s", ag.Name, p), s.agentActor(ag))
			return map[string]any{"forgotten": p}, nil
		},
	})
}

// prompts are how most coding tools surface an MCP server's agents to a
// person: Claude Code lists them as slash commands, Cursor and VS Code in
// their prompt pickers. Each agent becomes one prompt whose message is its
// brief.
func (s *Server) promptList() []map[string]any {
	b, err := s.bundle()
	if err != nil {
		return []map[string]any{}
	}
	list, err := agents.List(b)
	if err != nil {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, ag := range list {
		if s.agent != "" && ag.Slug != s.agent {
			continue
		}
		desc := ag.Description
		if desc == "" {
			desc = "Work as the " + ag.Name + " agent defined in Devtil."
		}
		out = append(out, map[string]any{
			"name":        ag.Slug,
			"title":       ag.Name,
			"description": desc,
			"arguments": []map[string]any{{
				"name": "task", "description": "What you want the agent to do (optional).", "required": false,
			}},
		})
	}
	return out
}

func (s *Server) promptGet(name string, args map[string]string) (any, *rpcError) {
	if s.agent != "" && name != s.agent {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown prompt " + name}
	}
	b, err := s.bundle()
	if err != nil {
		return nil, &rpcError{Code: codeInternal, Message: err.Error()}
	}
	ag, err := agents.Get(b, name)
	if err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown prompt " + name}
	}
	text := agents.Brief(b, ag, 15)
	if s.agent == "" {
		text += fmt.Sprintf("\n\nUse the memory_* tools with agent: %q.", ag.Slug)
	}
	if task := strings.TrimSpace(args["task"]); task != "" {
		text += "\n\n## Task\n\n" + task
	}
	return map[string]any{
		"description": ag.Name,
		"messages": []map[string]any{{
			"role":    "user",
			"content": map[string]any{"type": "text", "text": text},
		}},
	}, nil
}
