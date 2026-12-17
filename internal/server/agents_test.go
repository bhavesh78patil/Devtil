package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bhavesh78patil/devtil/internal/store"
)

func do(t *testing.T, method, url, body string, out any) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: not JSON: %q", method, url, raw)
		}
	}
	return res.StatusCode
}

// Creating an agent in the UI makes it reachable at its own MCP endpoint,
// and memory added in the UI is what that endpoint recalls.
func TestAgentsAPIAndEndpoint(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(st, nil, dir+"/knowledge").Handler())
	defer srv.Close()

	var created struct{ Agent struct{ Slug string } }
	if code := do(t, "POST", srv.URL+"/api/agents", `{"name":"Release Captain","instructions":"Ship carefully.","memory":true,"knowledge":"read"}`, &created); code != 200 {
		t.Fatalf("create: %d", code)
	}
	if created.Agent.Slug != "release-captain" {
		t.Fatalf("slug = %q", created.Agent.Slug)
	}
	if code := do(t, "POST", srv.URL+"/api/agents/release-captain/memory", `{"title":"Freeze on Fridays","body":"No deploys after 3pm Friday."}`, nil); code != 200 {
		t.Fatalf("remember: %d", code)
	}
	var list struct {
		Agents []struct {
			Memories int `json:"memories"`
		} `json:"agents"`
	}
	do(t, "GET", srv.URL+"/api/agents", "", &list)
	if len(list.Agents) != 1 || list.Agents[0].Memories != 1 {
		t.Fatalf("list = %+v", list)
	}

	var init map[string]any
	code := do(t, "POST", srv.URL+"/mcp/agents/release-captain",
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, &init)
	if code != 200 {
		t.Fatalf("agent endpoint: %d %v", code, init)
	}
	res := init["result"].(map[string]any)
	if !strings.Contains(res["instructions"].(string), "Freeze on Fridays") {
		t.Errorf("agent endpoint should brief with its memory: %v", res["instructions"])
	}

	if code := do(t, "POST", srv.URL+"/mcp/agents/nobody", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil); code != 404 {
		t.Errorf("unknown agent: %d, want 404", code)
	}
	if code := do(t, "DELETE", srv.URL+"/api/agents/release-captain", "", nil); code != 200 {
		t.Errorf("delete: %d", code)
	}
	if code := do(t, "POST", srv.URL+"/mcp/agents/release-captain", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil); code != 404 {
		t.Errorf("deleted agent should be gone: %d", code)
	}
}

func TestServerConfigPersistsPort(t *testing.T) {
	dir := t.TempDir()
	if got := LoadConfig(dir).Port; got != DefaultPort {
		t.Fatalf("default port = %d", got)
	}
	if err := SaveConfig(dir, Config{Port: 80}); err == nil {
		t.Error("privileged ports should be refused")
	}
	if err := SaveConfig(dir, Config{Port: 9123}); err != nil {
		t.Fatal(err)
	}
	if got := LoadConfig(dir).Port; got != 9123 {
		t.Errorf("saved port = %d", got)
	}
}
