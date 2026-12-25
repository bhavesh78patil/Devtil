package mcp

import (
	"encoding/json"
	"github.com/bhavesh78patil/devtil/internal/activity"
	"github.com/bhavesh78patil/devtil/internal/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/okf"
)

// agentBundle creates a bundle holding one agent, the way the Agents space
// saves it, and returns the bundle directory.
func agentBundle(t *testing.T, list ...agents.Agent) string {
	t.Helper()
	dir := t.TempDir()
	b, err := okf.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if _, err := agents.Save(b, a, "test"); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func reviewer() agents.Agent {
	return agents.Agent{
		Name: "Reviewer", Description: "Reviews diffs", Instructions: "Be terse. Flag missing tests.",
		Groups: []string{"text"}, Connections: []string{"kafka/dev-cluster"}, Memory: true, Knowledge: agents.KnowledgeRead,
	}
}

// An agent endpoint offers only what the agent was given, plus its memory.
func TestAgentEndpointNarrowsTools(t *testing.T) {
	dir := agentBundle(t, reviewer())
	st := stateWith(t, map[string]any{}, []map[string]any{kafkaTab("dev-cluster", "prod-payments")})
	c := newClient(t, Options{Store: st, OKFDir: dir, Agent: "reviewer"})

	tools := listedTools(t, c)
	for _, want := range []string{"agent_load", "memory_search", "memory_write", "memory_forget", "okf_search", "okf_read"} {
		if !tools[want] {
			t.Errorf("%s should be offered to the agent", want)
		}
	}
	for _, not := range []string{"okf_write", "okf_delete", "agent_list", "kafka_topics", "http_request"} {
		if tools[not] {
			t.Errorf("%s should not be offered to the agent", not)
		}
	}
	if _, isErr := c.call("kafka_topics", map[string]any{"connection": "dev-cluster"}); !isErr {
		t.Error("a tool outside the agent's groups must be refused on call too")
	}

	init := c.send("initialize", map[string]any{"protocolVersion": "2025-06-18"})["result"].(map[string]any)
	if init["serverInfo"].(map[string]any)["name"] != "devtil-reviewer" {
		t.Errorf("server name should identify the agent: %v", init["serverInfo"])
	}
	if !strings.Contains(init["instructions"].(string), "Flag missing tests.") {
		t.Errorf("the agent's instructions should reach the client: %q", init["instructions"])
	}
}

// Memory written over MCP is scoped to the agent, found by search, and the
// agent can't be swapped for another one on its own endpoint.
func TestAgentMemoryOverMCP(t *testing.T) {
	dir := agentBundle(t, reviewer())
	c := newClient(t, Options{OKFDir: dir, Agent: "reviewer"})

	out := c.mustCall("memory_write", map[string]any{"title": "Flaky checkout test", "body": "Retries hide a race in cart.go."})
	if !strings.Contains(out, "/agents/reviewer/memory/flaky-checkout-test.md") {
		t.Fatalf("memory should land in the agent's folder: %s", out)
	}
	if got := c.mustCall("memory_search", map[string]any{"query": "race"}); !strings.Contains(got, "Flaky checkout test") {
		t.Errorf("memory_search should find it: %s", got)
	}
	if got := c.mustCall("agent_load", map[string]any{}); !strings.Contains(got, "Flaky checkout test") || !strings.Contains(got, "Be terse.") {
		t.Errorf("agent_load should carry instructions and recent memory: %s", got)
	}
	if text, isErr := c.call("memory_search", map[string]any{"agent": "someone-else", "query": "x"}); !isErr {
		t.Errorf("an agent endpoint must not act as another agent: %s", text)
	}
	c.mustCall("memory_forget", map[string]any{"path": "flaky-checkout-test"})
	if got := c.mustCall("memory_search", map[string]any{"query": "race"}); strings.Contains(got, "Flaky") {
		t.Errorf("forgotten memory still found: %s", got)
	}
}

// Agents appear as prompts, so a coding tool can pick one as a slash command.
func TestAgentPrompts(t *testing.T) {
	dir := agentBundle(t, reviewer())
	c := newClient(t, Options{OKFDir: dir})

	list := c.send("prompts/list", nil)["result"].(map[string]any)["prompts"].([]any)
	// agents first, then the built-in workflows
	if len(list) != 1+len(workflows) || list[0].(map[string]any)["name"] != "reviewer" {
		t.Fatalf("expected the reviewer prompt, got %v", list)
	}
	own := newClient(t, Options{OKFDir: dir, Agent: "reviewer"})
	if l := own.send("prompts/list", nil)["result"].(map[string]any)["prompts"].([]any); len(l) != 1 {
		t.Errorf("an agent without the code tools should offer only itself, got %v", l)
	}
	got := c.send("prompts/get", map[string]any{"name": "reviewer", "arguments": map[string]any{"task": "review PR 12"}})
	res := got["result"].(map[string]any)
	msg := res["messages"].([]any)[0].(map[string]any)["content"].(map[string]any)["text"].(string)
	if !strings.Contains(msg, "Be terse.") || !strings.Contains(msg, "review PR 12") {
		t.Errorf("prompt should carry instructions and task: %s", msg)
	}
	if e := c.send("prompts/get", map[string]any{"name": "nobody"})["error"]; e == nil {
		t.Error("an unknown prompt should be an error")
	}

	// The main endpoint lists every agent.
	if got := c.mustCall("agent_list", map[string]any{}); !strings.Contains(got, "/mcp/agents/reviewer") {
		t.Errorf("agent_list should give the agent's endpoint: %s", got)
	}
}

// A connection allowlist on the agent narrows what the global policy allows.
func TestAgentConnectionScope(t *testing.T) {
	a := reviewer()
	a.Groups = []string{"kafka"}
	dir := agentBundle(t, a)
	st := stateWith(t, map[string]any{}, []map[string]any{kafkaTab("dev-cluster", "prod-payments")})
	c := newClient(t, Options{Store: st, OKFDir: dir, Agent: "reviewer"})

	listing := c.mustCall("devtil_connections", map[string]any{})
	if !strings.Contains(listing, "dev-cluster") || strings.Contains(listing, "prod-payments") {
		t.Errorf("only the agent's connections should be listed: %s", listing)
	}
	if text, isErr := c.call("kafka_topics", map[string]any{"connection": "prod-payments"}); !isErr {
		t.Errorf("a connection outside the agent's list must be refused: %s", text)
	}
}

// Agent management ships off: the tools are neither listed nor callable
// until the developer ticks the group.
func TestAgentAdminIsOffByDefault(t *testing.T) {
	dir := agentBundle(t, reviewer())
	c := newClient(t, Options{Store: stateWith(t, map[string]any{}, nil), OKFDir: dir})
	tools := listedTools(t, c)
	if tools["agent_save"] || tools["agent_delete"] {
		t.Fatal("agent management must be off until enabled")
	}
	if !tools["agent_load"] {
		t.Error("the rest of the agents group should still be on")
	}
	if text, isErr := c.call("agent_save", map[string]any{"name": "Sneaky"}); !isErr {
		t.Errorf("a disabled tool must be refused on call: %s", text)
	}
}

func TestAgentSaveAndDeleteOverMCP(t *testing.T) {
	dir := agentBundle(t, reviewer())
	st := stateWith(t, map[string]any{"groups": map[string]any{"agent_admin": true}}, nil)
	c := newClient(t, Options{Store: st, OKFDir: dir})

	out := c.mustCall("agent_save", map[string]any{
		"name": "Kafka helper", "instructions": "Find messages.", "groups": []any{"kafka"},
		"tools": []any{"http_request"}, "knowledge": "none",
	})
	if !strings.Contains(out, `"kafka-helper"`) || !strings.Contains(out, "/mcp/agents/kafka-helper") {
		t.Fatalf("create should report the new id and endpoint: %s", out)
	}

	// Only the fields passed change on update.
	c.mustCall("agent_save", map[string]any{"agent": "kafka-helper", "description": "Kafka triage"})
	b, _ := okf.Open(dir)
	got, err := agents.Get(b, "kafka-helper")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != "Kafka triage" || got.Instructions != "Find messages." || got.Knowledge != "none" || len(got.Groups) != 1 {
		t.Errorf("partial update clobbered fields: %+v", got)
	}

	// The new agent is live on its own endpoint straight away.
	scoped := newClient(t, Options{Store: st, OKFDir: dir, Agent: "kafka-helper"})
	if tl := listedTools(t, scoped); !tl["kafka_consume"] || !tl["http_request"] || tl["okf_search"] {
		t.Errorf("created agent has the wrong toolset: %v", tl)
	}

	for name, args := range map[string]map[string]any{
		"unknown group":       {"name": "x", "groups": []any{"nope"}},
		"unknown tool":        {"name": "x", "tools": []any{"rm_rf"}},
		"self-granting admin": {"name": "x", "tools": []any{"agent_save"}},
		"admin group":         {"name": "x", "groups": []any{"agent_admin"}},
		"knowledge via tools": {"name": "x", "tools": []any{"okf_write"}},
		"missing name":        {"description": "x"},
		"update unknown":      {"agent": "ghost", "name": "x"},
	} {
		if text, isErr := c.call("agent_save", args); !isErr {
			t.Errorf("%s should be refused, got %s", name, text)
		}
	}

	c.mustCall("agent_delete", map[string]any{"agent": "kafka-helper"})
	if _, err := agents.Get(b, "kafka-helper"); err == nil {
		t.Error("agent should be gone")
	}
	if text, isErr := c.call("agent_delete", map[string]any{"agent": "kafka-helper"}); !isErr {
		t.Errorf("deleting a missing agent should fail: %s", text)
	}
}

// Even with agent management switched on, an agent's own endpoint can never
// create, change or delete agents — including itself.
func TestAgentCannotManageAgents(t *testing.T) {
	a := reviewer()
	a.Knowledge = agents.KnowledgeWrite
	dir := agentBundle(t, a)
	st := stateWith(t, map[string]any{"groups": map[string]any{"agent_admin": true}}, nil)
	c := newClient(t, Options{Store: st, OKFDir: dir, Agent: "reviewer"})

	if tl := listedTools(t, c); tl["agent_save"] || tl["agent_delete"] {
		t.Error("agent management must not be offered on an agent endpoint")
	}
	if text, isErr := c.call("agent_save", map[string]any{"agent": "reviewer", "groups": []any{"ssh"}}); !isErr {
		t.Errorf("an agent must not be able to widen itself: %s", text)
	}
	// Server-side guard, independent of the policy.
	if err := c.srv.refuseOnAgentEndpoint(); err == nil {
		t.Error("refuseOnAgentEndpoint should refuse on an agent endpoint")
	}
}

// The generic knowledge tools cannot reach into /agents/, which would let an
// agent with write access rewrite its own definition.
func TestOKFToolsCannotTouchAgents(t *testing.T) {
	a := reviewer()
	a.Knowledge = agents.KnowledgeWrite
	dir := agentBundle(t, a)
	c := newClient(t, Options{OKFDir: dir, Agent: "reviewer"})
	main := newClient(t, Options{OKFDir: dir})

	for _, cl := range []*client{c, main} {
		for _, p := range []string{"/agents/reviewer/agent.md", "/Agents/evil/agent.md", "agents/x/memory/m.md", "/agents/../agents/x.md"} {
			if text, isErr := cl.call("okf_write", map[string]any{"path": p, "type": "Agent", "body": "x"}); !isErr {
				t.Errorf("okf_write %s should be refused: %s", p, text)
			}
		}
		if text, isErr := cl.call("okf_delete", map[string]any{"path": "/agents/reviewer/agent.md"}); !isErr {
			t.Errorf("okf_delete into /agents should be refused: %s", text)
		}
	}
	// the agent's definition is untouched, and ordinary writes still work
	b, _ := okf.Open(dir)
	if got, err := agents.Get(b, "reviewer"); err != nil || len(got.Groups) != 1 {
		t.Fatalf("definition changed: %+v %v", got, err)
	}
	c.mustCall("okf_write", map[string]any{"path": "/runbooks/agents-guide.md", "type": "Runbook", "body": "ok"})
}

func TestMemoryWriteMasksAndKnowsTheProject(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := okf.Open(filepath.Join(dir, "knowledge"))
	agents.Save(b, agents.Agent{Name: "R", Memory: true}, "t")
	s := NewHTTPServer(Options{Store: st, OKFDir: b.Root(), Agent: "r", Secrets: func() []string { return []string{"corp-Tok3n-xyz"} }})
	shop := filepath.Join(t.TempDir(), "shop")
	os.MkdirAll(filepath.Join(shop, ".git"), 0o755)
	call := func(tool string, args map[string]any) string {
		raw, _ := json.Marshal(args)
		v, rerr := s.route(request{Method: "tools/call", Params: json.RawMessage(`{"name":"` + tool + `","arguments":` + string(raw) + `}`)}, s.loadPolicy())
		if rerr != nil {
			t.Fatal(rerr)
		}
		out, _ := json.Marshal(v)
		return string(out)
	}
	call("memory_write", map[string]any{"title": "Login", "body": "old"})
	out := call("memory_write", map[string]any{"title": "Login", "body": "token corp-Tok3n-xyz works", "project": filepath.Join(shop, "src")})
	if !strings.Contains(out, "/agents/r/memory/shop/login.md") || !strings.Contains(out, "memory_forget") {
		t.Error(out)
	}
	d, err := b.Read("/agents/r/memory/shop/login.md")
	if err != nil || strings.Contains(d.Body, "corp-Tok3n") || d.Frontmatter["project"] != "shop" {
		t.Errorf("%+v %v", d, err)
	}
	if out = call("memory_search", map[string]any{"query": "works token", "project": "shop"}); !strings.Contains(out, "shop/login.md") {
		t.Error(out)
	}
}

func TestCallsAreRecorded(t *testing.T) {
	l := activity.Open(t.TempDir())
	s := NewHTTPServer(Options{OKFDir: agentBundle(t), Activity: l, Secrets: func() []string { return []string{"corp-Tok3n-xyz"} }})
	h := httptest.NewServer(s.Handler())
	defer h.Close()
	id := ""
	post := func(body string) {
		req, _ := http.NewRequest("POST", h.URL, strings.NewReader(body))
		if id != "" {
			req.Header.Set(sessionHeader, id)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if v := res.Header.Get(sessionHeader); v != "" {
			id = v
		}
	}
	post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"claude-code"}}}`)
	post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"base64","arguments":{"action":"encode","text":"corp-Tok3n-xyz"}}}`)
	post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"http_request","arguments":{"url":"http://169.254.169.254/latest","headers":{"X-Api-Key":"abc123def"},"password":"hunter2"}}}`)
	got := l.List(activity.Filter{})
	if len(got) != 2 || got[0].Outcome != activity.Refused || got[0].Who != "claude-code" || got[1].Outcome != activity.OK || !strings.Contains(got[0].Args, "169.254") {
		t.Fatalf("%+v", got)
	}
	for _, bad := range []string{"corp-Tok3n", "abc123def", "hunter2"} {
		if strings.Contains(string(l.All()), bad) {
			t.Errorf("%s was written down", bad)
		}
	}
}
