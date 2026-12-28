package server

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/bhavesh78patil/devtil/internal/flows"
	"github.com/bhavesh78patil/devtil/internal/store"
)

func TestOnlyThisComputer(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, fstest.MapFS{}, filepath.Join(dir, "knowledge"))
	s.SetListening(dir, 8347)
	h := s.Handler()
	get := func(host, origin, path string) int {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for _, x := range []struct {
		host, origin string
		want         int
	}{
		{"127.0.0.1:8347", "", 200}, {"localhost:8347", "http://localhost:8347", 200}, {"[::1]:8347", "", 200},
		{"evil.example:8347", "", 403}, {"127.0.0.1:8347", "https://evil.example", 403}, {"127.0.0.1:8347", "null", 403},
		{"127.0.0.1.evil.example", "", 403},
	} {
		if got := get(x.host, x.origin, "/api/flows"); got != x.want {
			t.Errorf("host %s origin %q: %d", x.host, x.origin, got)
		}
	}

	url, done := s.openRunEndpoint(flows.Scope{Name: "x", Workspace: "none"})
	path := strings.TrimPrefix(url, "http://127.0.0.1:8347")
	post := func() int {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Host = "127.0.0.1:8347"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if post() != 200 {
		t.Error("a step's address does not work")
	}
	done()
	if post() != 404 {
		t.Error("a step's address outlives the step")
	}
}
