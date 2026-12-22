package mcp

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bhavesh78patil/devtil/internal/agents"
)

func codeRepo(t *testing.T) string {
	t.Helper()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644)
	}
	git("init", "-q", "-b", "main")
	write("go.mod", "module acme.dev/x\n")
	write("main.go", "package main\n\nimport \"acme.dev/x/store\"\n\nfunc main() { store.Open() }\n")
	write("store/store.go", "package store\n\nfunc Open() {}\n")
	git("add", "-A")
	git("commit", "-qm", "a")
	git("checkout", "-qb", "feat")
	write("store/extra.go", "package store\n\nfunc Extra() {}\n")
	git("add", "-A")
	git("commit", "-qm", "b")
	git("checkout", "-q", "main")
	return dir
}

func TestCodeTools(t *testing.T) {
	repo := codeRepo(t)
	st := stateWith(t, map[string]any{}, nil)
	c := newClient(t, Options{Store: st})

	if listedTools(t, c)["code_workspace_add"] {
		t.Error("adding workspaces must need an opt-in")
	}
	if text, isErr := c.call("code_overview", map[string]any{}); !isErr || !strings.Contains(text, "Code Graph") {
		t.Errorf("with no workspace the error should say what to do: %s", text)
	}
	if _, isErr := c.call("code_workspace_add", map[string]any{"paths": []any{repo}}); !isErr {
		t.Error("the add tool must be refused while it is off")
	}

	admin := stateWith(t, map[string]any{"groups": map[string]any{"code_admin": true}}, nil)
	c = newClient(t, Options{Store: admin})
	c.mustCall("code_workspace_add", map[string]any{"paths": []any{repo}})

	if got := c.mustCall("code_overview", map[string]any{"workspace": filepath.Join(repo, "store")}); !strings.Contains(got, "acme.dev/x") || !strings.Contains(got, `"branch": "main"`) {
		t.Errorf("overview: %s", got)
	}
	if got := c.mustCall("code_overview", map[string]any{"format": "mermaid"}); !strings.HasPrefix(got, "flowchart") {
		t.Errorf("mermaid: %s", got)
	}
	if got := c.mustCall("code_search", map[string]any{"query": "extra"}); !strings.Contains(got, `"total": 0`) {
		t.Errorf("main must not see feat's symbols: %s", got)
	}
	if got := c.mustCall("code_search", map[string]any{"query": "extra", "branch": "feat"}); !strings.Contains(got, "store/extra.go") {
		t.Errorf("feat: %s", got)
	}
	if got := c.mustCall("code_impact", map[string]any{"paths": []any{"store/store.go"}}); !strings.Contains(got, "main.go") {
		t.Errorf("impact: %s", got)
	}
	if got := c.mustCall("code_references", map[string]any{"symbol": "Open"}); !strings.Contains(got, `"in": "main"`) {
		t.Errorf("references: %s", got)
	}
	if got := c.mustCall("code_review_guide", map[string]any{"branch": "feat"}); !strings.Contains(got, "Extra") {
		t.Errorf("review: %s", got)
	}
	c.mustCall("code_graph_generate", map[string]any{"branch": "feat", "rebuild": true})
	c.mustCall("code_workspaces", map[string]any{})
	c.mustCall("code_file", map[string]any{"path": "store.go"})

	res := c.send("prompts/get", map[string]any{"name": "plan_change", "arguments": map[string]any{"change": "add caching"}})["result"].(map[string]any)
	msg := res["messages"].([]any)[0].(map[string]any)["content"].(map[string]any)["text"].(string)
	if !strings.Contains(msg, "code_impact") || !strings.Contains(msg, "add caching") {
		t.Errorf("plan prompt: %s", msg)
	}
}

// An agent may be given the graph, but never the means to widen it.
func TestCodeAdminNeverOnAgentEndpoint(t *testing.T) {
	a := agents.Agent{Name: "Planner", Instructions: "Plan.", Groups: []string{"code", "code_admin"}, Tools: []string{"code_workspace_add"}}
	dir := agentBundle(t, a)
	st := stateWith(t, map[string]any{"groups": map[string]any{"code_admin": true}}, nil)
	c := newClient(t, Options{Store: st, OKFDir: dir, Agent: "planner"})
	tools := listedTools(t, c)
	if !tools["code_overview"] {
		t.Error("the planner should have the code graph")
	}
	if tools["code_workspace_add"] {
		t.Error("an agent must not be able to add workspaces")
	}
	if _, isErr := c.call("code_workspace_add", map[string]any{"paths": []any{codeRepo(t)}}); !isErr {
		t.Error("and must be refused if it tries")
	}
}

// A reviewer leaves comments under its own name, and the fixer resolves them.
func TestReviewCommentsOverMCP(t *testing.T) {
	a := agents.Agent{Name: "Security reviewer", Instructions: "Look.", Groups: []string{"code", "code_review"}}
	dir := agentBundle(t, a)
	st := stateWith(t, map[string]any{"groups": map[string]any{"code_admin": true}}, nil)
	main := newClient(t, Options{Store: st, OKFDir: dir})
	main.mustCall("code_workspace_add", map[string]any{"paths": []any{codeRepo(t)}})
	c := newClient(t, Options{Store: st, OKFDir: dir, Agent: "security-reviewer"})

	got := c.mustCall("code_comment_add", map[string]any{"agent": "somebody-else", "comments": []any{
		map[string]any{"path": "store/store.go", "line": 3, "severity": "must", "title": "Anyone can open it", "body": "No check."},
		map[string]any{"path": "store/store.go", "line": 300, "severity": "must", "title": "Made up", "body": "x"},
	}})
	if !strings.Contains(got, `"kept": 1`) || !strings.Contains(got, "no line 300") {
		t.Fatalf("add: %s", got)
	}
	list := main.mustCall("code_comments", map[string]any{})
	if !strings.Contains(list, `"author": "Security reviewer"`) || strings.Contains(list, "somebody-else") {
		t.Errorf("an agent's endpoint comments as itself: %s", list)
	}
	id := strings.Split(strings.Split(list, `"id": "`)[1], `"`)[0]
	main.mustCall("code_comment_resolve", map[string]any{"ids": []any{id}, "note": "added a check"})
	if got := c.mustCall("code_comments", map[string]any{}); !strings.Contains(got, `"open": 0`) {
		t.Errorf("resolved: %s", got)
	}

	has := func(c *client) bool {
		for _, p := range c.send("prompts/list", nil)["result"].(map[string]any)["prompts"].([]any) {
			if p.(map[string]any)["name"] == "review_team" {
				return true
			}
		}
		return false
	}
	if !has(main) || has(c) {
		t.Error("review_team belongs on the main endpoint only")
	}
}
