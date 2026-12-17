package mcp

import (
	"strings"
	"testing"

	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/okf"
)

// agentBundle creates a bundle holding one agent, the way the Agents space
// saves it, and returns the bundle directory.
func agentBundle(t *testing.T, a agents.Agent) string {
	t.Helper()
	dir := t.TempDir()
	b, err := okf.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agents.Save(b, a, "test"); err != nil {
		t.Fatal(err)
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
	if len(list) != 1 || list[0].(map[string]any)["name"] != "reviewer" {
		t.Fatalf("expected the reviewer prompt, got %v", list)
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
