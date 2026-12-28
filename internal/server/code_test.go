package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/bhavesh78patil/devtil/internal/store"
)

func TestCodeGraphAPI(t *testing.T) {
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "a.py"), []byte("import b\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "b.py"), []byte("def hello():\n    pass\n"), 0o644)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "a"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, fstest.MapFS{}, filepath.Join(dir, "knowledge")).Handler()
	do := func(method, url, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Host = "127.0.0.1:8347"
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, url, w.Code, w.Body)
		}
		return w.Body.String()
	}
	body, _ := json.Marshal(map[string]any{"name": "Demo", "paths": []string{repo}})
	do("POST", "/api/code/workspaces", string(body), 200)
	do("POST", "/api/code/workspaces", `{"paths":["/nope"]}`, 400)
	do("POST", "/api/code/workspaces/demo/generate?branch=main", "", 200)
	for url, want := range map[string]string{
		"/api/code/workspaces":                              "demo",
		"/api/code/workspaces/demo":                         "generatedAt",
		"/api/code/workspaces/demo/overview":                "python",
		"/api/code/workspaces/demo/map?level=file":          "flowchart",
		"/api/code/workspaces/demo/search?q=hello":          "b.py",
		"/api/code/workspaces/demo/file?path=b.py":          "a.py",
		"/api/code/workspaces/demo/impact?path=b.py":        "a.py",
		"/api/code/workspaces/demo/references?symbol=hello": "definitions",
		"/api/code/workspaces/demo/review?base=main":        "readInThisOrder",
	} {
		if got := do("GET", url, "", 200); !strings.Contains(got, want) {
			t.Errorf("%s: %s", url, got)
		}
	}
	do("GET", "/api/code/workspaces/demo/overview?branch=nope", "", 400)
	do("DELETE", "/api/code/workspaces/demo", "", 200)
	do("GET", "/api/code/workspaces/demo", "", 404)
}
