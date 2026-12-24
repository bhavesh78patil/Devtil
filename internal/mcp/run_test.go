package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bhavesh78patil/devtil/internal/agents"
)

func names(c *client) map[string]bool {
	out := map[string]bool{}
	for _, x := range c.send("tools/list", nil)["result"].(map[string]any)["tools"].([]any) {
		out[x.(map[string]any)["name"].(string)] = true
	}
	return out
}

func TestAWorkflowStepGetsLess(t *testing.T) {
	a := agents.Agent{Name: "On call", Groups: []string{"code", "code_review", "kafka", "kube", "db", "http"}, Memory: true, Knowledge: agents.KnowledgeWrite}
	dir := agentBundle(t, a)
	st := stateWith(t, map[string]any{"groups": map[string]any{"code_admin": true, "agent_admin": true, "flows": true}}, nil)
	main := newClient(t, Options{Store: st, OKFDir: dir})
	main.mustCall("code_workspace_add", map[string]any{"paths": []any{codeRepo(t)}})
	if !names(main)["flow_run"] {
		t.Error("flow_run was turned on")
	}
	ws := strings.Split(strings.Split(main.mustCall("code_workspaces", nil), `"id": "`)[1], `"`)[0]
	scope := RunScope{Name: "Step", Workspace: ws, Branch: "main"}
	step := newClient(t, Options{Store: st, OKFDir: dir, Agent: "on-call", Run: &scope})
	got := names(step)
	for _, n := range []string{"code_search", "code_comment_add", "memory_write", "kafka_consume", "okf_read"} {
		if !got[n] {
			t.Errorf("%s is missing", n)
		}
	}
	for _, n := range []string{"kafka_produce", "kube_exec", "db_query", "http_request", "okf_write", "flow_run", "flow_list", "agent_save", "code_workspace_add"} {
		if got[n] {
			t.Errorf("%s is available to an unattended step", n)
		}
	}
	// it cannot look at another branch by naming one
	if out := step.mustCall("code_overview", map[string]any{"branch": "nope", "workspace": "nope"}); !strings.Contains(out, `"branch": "main"`) {
		t.Errorf("overview: %s", out)
	}
	// except the one it merges into, and then only to look
	based := scope
	based.Branch, based.Base = "feat", "main"
	step = newClient(t, Options{Store: st, OKFDir: dir, Agent: "on-call", Run: &based})
	if out := step.mustCall("code_overview", map[string]any{"branch": "main"}); !strings.Contains(out, `"branch": "main"`) {
		t.Errorf("target: %s", out)
	}
	if out := step.mustCall("code_comments", map[string]any{"branch": "main"}); !strings.Contains(out, `"branch": "feat"`) {
		t.Errorf("comments: %s", out)
	}
	if out := step.mustCall("code_compare_branches", map[string]any{"target": "nope"}); !strings.Contains(out, `"target": "main"`) {
		t.Errorf("compare: %s", out)
	}
	fork := scope
	fork.NoMemory = true
	if got := names(newClient(t, Options{Store: st, OKFDir: dir, Agent: "on-call", Run: &fork})); got["memory_write"] {
		t.Error("a stranger's pull request can leave memories")
	}
	all := scope
	all.AllTools = true
	if got := names(newClient(t, Options{Store: st, OKFDir: dir, Agent: "on-call", Run: &all})); !got["kafka_produce"] || got["flow_run"] || got["agent_save"] {
		t.Error("all tools means the agent's own, and no more")
	}
	if got := names(newClient(t, Options{Store: st, OKFDir: dir, Run: &scope})); !got["code_comment_add"] || got["agent_load"] || got["memory_search"] || got["kafka_consume"] {
		t.Errorf("a step without an agent: %v", got)
	}
}

func TestSharedMemory(t *testing.T) {
	dir := agentBundle(t, agents.Agent{Name: "One", Memory: true}, agents.Agent{Name: "Two", Memory: true})
	one := newClient(t, Options{OKFDir: dir, Agent: "one"})
	two := newClient(t, Options{OKFDir: dir, Agent: "two"})
	one.mustCall("memory_write", map[string]any{"title": "Mine", "body": "private"})
	one.mustCall("memory_write", map[string]any{"title": "Use UTC", "body": "everywhere", "shared": true})
	got := two.mustCall("memory_search", map[string]any{})
	if !strings.Contains(got, "Use UTC") || strings.Contains(got, "Mine") {
		t.Errorf("search: %s", got)
	}
	p := agents.SharedDir + "/use-utc.md"
	if got := two.mustCall("memory_read", map[string]any{"path": p}); !strings.Contains(got, "everywhere") {
		t.Errorf("read: %s", got)
	}
	if r := two.send("tools/call", map[string]any{"name": "memory_forget", "arguments": map[string]any{"path": p}}); !strings.Contains(toText(r), "another agent") {
		t.Errorf("forget: %v", r)
	}
	if r := two.send("tools/call", map[string]any{"name": "memory_read", "arguments": map[string]any{"path": agents.SharedDir + "/../../one/memory/mine.md"}}); !strings.Contains(toText(r), "not one of") {
		t.Errorf("read outside: %v", r)
	}
	one.mustCall("memory_forget", map[string]any{"path": p})
}

func toText(r map[string]any) string { return strings.ReplaceAll(mustJSON(r), `\"`, `"`) }

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
