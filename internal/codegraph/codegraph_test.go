package codegraph

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func put(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func newRepo(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	os.MkdirAll(dir, 0o755)
	dir, _ = filepath.EvalSymlinks(dir)
	run(t, dir, "init", "-q", "-b", "main")
	put(t, dir, files)
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "first")
	return dir
}

func names(e *Extract) string {
	var out []string
	for _, s := range e.Symbols {
		out = append(out, s.Kind+":"+qualified(s))
	}
	return strings.Join(out, " ")
}

func TestExtractLanguages(t *testing.T) {
	cases := []struct{ kind, src, want, imports string }{
		{"go", "package a\nimport \"x.org/y/z\"\ntype T struct{}\nfunc (t *T) M(a int) error { return nil }\nfunc F() {}\nconst C = 1\n",
			"struct:T method:T.M func:F const:C", "x.org/y/z"},
		{"ts", "import {a} from './a';\n// import b from './no'\nimport {\n  c,\n} from \"pkg\";\nexport class K<T> {\n  private x = 1;\n  async go(a: number): Promise<void> {\n    if (a) { const inner = () => 1; }\n  }\n}\nexport const run = async (q: string) => {\n  function nested() {}\n};\nexport interface I { a: string }\nexport type U = 'a' | 'b';\nexport function last() { return `}${ {a:1}.a }{`; }\nconst re = /[{/]\"/;\nexport function after() {}\n",
			"class:K method:K.go func:run interface:I type:U func:last const:re func:after", "./a pkg"},
		{"js", "(function () {\n  const { a } = require('./core');\n  function top() {\n    function hidden() {}\n  }\n  window.X = { top };\n  const T = 'function no() {';\n  function tail() {}\n})();\n",
			"func:top const:T func:tail", "./core"},
		{"python", "import os, json\nfrom .models import (User,\n  Order)\nMAX_ROWS = 5\nclass A(Base):\n    \"\"\"class Fake:\n    \"\"\"\n    def m(self, x=\"def no\"):\n        def inner(): pass\n        return x\n\nasync def f():\n    pass\n",
			"const:MAX_ROWS class:A method:A.m func:f", ".models#Order .models#User json os"},
		{"java", "package com.acme.pay;\nimport com.acme.core.Money;\nimport static com.acme.core.Util.go;\n@Service(\"x\")\npublic class Pay extends Base {\n  @Override public List<Money> all(int a) { if (a > 1) { return run(a); } return null; }\n  Pay() {}\n  public Pay(int a) {}\n  enum Kind { A }\n}\n",
			"class:Pay method:Pay.all method:Pay.Pay enum:Pay.Kind", "com.acme.core.Money com.acme.core.Util"},
		{"kotlin", "package a.b\nimport a.c.D\ndata class P(val x: Int)\nobject Q {\n  fun one() = 1\n  private suspend fun <T> two(a: T): T { return a }\n}\nfun String.top() {}\n",
			"class:P class:Q method:Q.one method:Q.two func:top", "a.c.D"},
		{"csharp", "using Acme.Core;\nnamespace Acme.Pay\n{\n  public class S : I\n  {\n    public async Task<int> Go(int a)\n    {\n      foreach (var x in y) { }\n    }\n  }\n}\n",
			"class:S method:S.Go", "Acme.Core"},
		{"rust", "use crate::a::b;\nmod util;\npub struct S<'a> { x: &'a str }\nimpl<'a> S<'a> {\n    pub fn new(c: char) -> Self { if c == '{' {} }\n}\npub async fn f() {}\n",
			"struct:S method:S.new func:f", "crate::a::b mod:util"},
		{"php", "<?php\nnamespace App\\Pay;\nuse App\\Core\\Money;\nfinal class P {\n  # note {\n  public function go() {}\n}\n", "class:P method:P.go", "App.Core.Money"},
		{"proto", "package p.v1;\nimport \"a/b.proto\";\nservice S {\n  rpc Go(Req) returns (Res);\n}\nmessage Req { string a = 1; }\n", "service:S rpc:S.Go message:Req", "a/b.proto"},
		{"c", "#include \"x/y.h\"\nstatic int add(int a, int b)\n{\n  return a;\n}\nint proto(int);\nvoid K::go() { }\n", "func:add method:K.go", "x/y.h"},
		{"sql", "CREATE TABLE IF NOT EXISTS app.orders (id int);\ncreate or replace view v as select 1;\n", "table:app.orders view:v", ""},
		{"ruby", "require_relative 'a/b'\nmodule M\n  class C\n    def go(x)\n    end\n  end\nend\n", "module:M class:M.C method:C.go", "./a/b"},
	}
	for _, c := range cases {
		e := extract(c.kind, []byte(c.src))
		if got := names(e); got != c.want {
			t.Errorf("%s symbols:\n got %s\nwant %s", c.kind, got, c.want)
		}
		if got := strings.Join(e.Imports, " "); got != c.imports {
			t.Errorf("%s imports: got %q want %q", c.kind, got, c.imports)
		}
	}
}

// Signatures and constants carry names, never literal values: the graph is
// handed to agents and stored outside the repository.
func TestNoLiteralsInExtracts(t *testing.T) {
	for kind, src := range map[string]string{
		"go":     "package a\nconst Key = \"hunter2secret\"\nfunc F() { x := \"hunter2secret\"; _ = x }\n",
		"ts":     "export const KEY = 'hunter2secret';\nexport function f(a = 'hunter2secret') {}\n",
		"python": "API_KEY = 'hunter2secret'\ndef f(a='hunter2secret'):\n    pass\n",
		"java":   "class A { String k = \"hunter2secret\"; void f(@X(\"hunter2secret\") int a) {} }\n",
	} {
		b, _ := json.Marshal(extract(kind, []byte(src)))
		if strings.Contains(string(b), "hunter2") {
			t.Errorf("%s leaked a literal: %s", kind, b)
		}
	}
}

func TestExtractNeverPanics(t *testing.T) {
	for _, src := range []string{"", "`", "'", "\"\\", "/*", "${", "`${", "`${`${", "}}}}", "((((", "class", "function (", "/[", "\x00\x01", "'''", "#["} {
		for kind := range decls {
			extract(kind, []byte(src))
		}
		for _, kind := range []string{"go", "python", "ruby", "sql", "readme", "manifest:npm", "manifest:maven"} {
			extract(kind, []byte(src))
		}
	}
}

var system = map[string]string{
	"go.mod":                   "module acme.dev/api\n",
	"README.md":                "# API\n\nThe order service that everything\nelse talks to.\n",
	"main.go":                  "package main\n\nimport \"acme.dev/api/internal/store\"\n\nfunc main() { store.Open() }\n",
	"internal/store/store.go":  "package store\n\nfunc Open() {}\n\nfunc Close() {}\n",
	"internal/store/a_test.go": "package store\n\nfunc TestOpen() { Open() }\n",
	"web/package.json":         `{"name":"@acme/web"}`,
	"web/src/index.ts":         "import {fmt} from '@acme/lib/format';\nimport {x} from './x.js';\nimport React from 'react';\n",
	"web/src/x.ts":             "export const x = 1;\n",
	"lib/package.json":         `{"name":"@acme/lib"}`,
	"lib/src/format.ts":        "export function fmt() {}\n",
	"py/pyproject.toml":        "[project]\nname = \"jobs\"\n",
	"py/jobs/run.py":           "from jobs.util import helper\nimport requests\n",
	"py/jobs/util.py":          "def helper():\n    pass\n",
	"node_modules/junk/a.js":   "function junk() {}\n",
	".env":                     "SECRET=1\n",
	"svc/pom.xml":              "<project><parent><artifactId>up</artifactId></parent><artifactId>svc</artifactId></project>",
	"svc/src/A.java":           "package s;\nimport s.t.B;\nclass A {}\n",
	"svc/src/t/B.java":         "package s.t;\npublic class B {}\n",
}

func open(t *testing.T, files map[string]string) (*Store, Workspace, string) {
	t.Helper()
	dir := newRepo(t, filepath.Join(t.TempDir(), "sys"), files)
	s := Open(filepath.Join(t.TempDir(), "cg"))
	w, err := s.Add("", []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	return s, w, dir
}

func graph(t *testing.T, s *Store, w Workspace, branch string) *Graph {
	t.Helper()
	g, err := s.Graph(w, branch, false)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestModulesAndEdges(t *testing.T) {
	s, w, _ := open(t, system)
	g := graph(t, s, w, "")
	o, err := g.Overview("")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ModuleInfo{}
	for _, m := range o.Modules {
		got[m.ID] = m
	}
	for id, name := range map[string]string{".": "acme.dev/api", "web": "@acme/web", "lib": "@acme/lib", "py": "jobs", "svc": "svc"} {
		if got[id].Name != name {
			t.Errorf("module %s: got %q want %q", id, got[id].Name, name)
		}
	}
	if d := got["."].Description; d != "The order service that everything else talks to." {
		t.Errorf("description %q", d)
	}
	if d := got["web"].DependsOn; len(d) != 1 || d[0].Name != "lib" {
		t.Errorf("web depends on %v", d)
	}
	if e := got["web"].External; len(e) != 1 || e[0].Name != "react" {
		t.Errorf("external %v", e)
	}
	for file, by := range map[string]string{
		"internal/store/store.go": "main.go", "web/src/x.ts": "web/src/index.ts", "lib/src/format.ts": "web/src/index.ts",
		"py/jobs/util.py": "py/jobs/run.py", "svc/src/t/B.java": "svc/src/A.java",
	} {
		if d := g.dependents(file); !has(d, by) {
			t.Errorf("%s should be used by %s, got %v", file, by, d)
		}
	}
	if g.files["node_modules/junk/a.js"] != nil || g.files[".env"] != nil {
		t.Error("vendored code and .env must stay out")
	}
	im, err := g.Impact([]string{"internal/store/store.go"}, 0, 0)
	if err != nil || im.Total != 1 || !has(im.Tests, "internal/store/a_test.go") {
		t.Errorf("impact %+v %v", im, err)
	}
	m, _ := g.Map("module", "", 0)
	if !strings.Contains(m.Mermaid(), "-->") {
		t.Error("mermaid has no edge")
	}
}

// The point of the feature: each branch answers for itself, without a
// checkout, and a second branch reads only what differs.
func TestPerBranch(t *testing.T) {
	s, w, dir := open(t, system)
	first := graph(t, s, w, "main")
	run(t, dir, "checkout", "-qb", "feature/x")
	put(t, dir, map[string]string{"internal/store/new.go": "package store\n\nfunc OnlyHere() {}\n"})
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "x")
	run(t, dir, "checkout", "-q", "main")

	g := graph(t, s, w, "feature/x")
	if g.stat.Parsed != 1 {
		t.Errorf("second branch read %d files, want 1 (of %d)", g.stat.Parsed, first.stat.Files)
	}
	if h, _, _ := g.Search("onlyhere", "", "", 0); len(h) != 1 {
		t.Errorf("feature branch: %v", h)
	}
	if h, _, _ := graph(t, s, w, "").Search("onlyhere", "", "", 0); len(h) != 0 {
		t.Errorf("main sees another branch's symbol: %v", h)
	}
	if r, err := g.References("OnlyHere", 0); err != nil || len(r.Definitions) != 1 {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := s.Graph(w, "nope", false); err == nil {
		t.Error("an unknown branch must be an error")
	}
	if _, err := s.Graph(w, "--upload-pack=x", false); err == nil {
		t.Error("an option is not a branch")
	}

	// deleting the branch drops its graph on the next write
	run(t, dir, "branch", "-qD", "feature/x")
	put(t, dir, map[string]string{"web/src/x.ts": "export const y = 1;\n"})
	graph(t, s, w, "")
	files, _ := filepath.Glob(filepath.Join(s.dir, "repos", "*", "branch-*"))
	if len(files) != 1 {
		t.Errorf("stored branches: %v", files)
	}
	pool := s.readPool(reposOf(w)[0].key)
	for _, e := range pool {
		if strings.Contains(names(e), "OnlyHere") {
			t.Error("extract of a deleted branch was kept")
		}
	}
}

func TestUncommittedWork(t *testing.T) {
	s, w, dir := open(t, system)
	graph(t, s, w, "")
	put(t, dir, map[string]string{"internal/store/wip.go": "package store\n\nfunc Draft() {}\n"})
	os.Remove(filepath.Join(dir, "lib/src/format.ts"))
	secret := filepath.Join(t.TempDir(), "outside.go")
	os.WriteFile(secret, []byte("package x\nfunc Outside() {}\n"), 0o644)
	os.Symlink(secret, filepath.Join(dir, "link.go"))

	g := graph(t, s, w, "")
	if h, _, _ := g.Search("draft", "", "", 0); len(h) != 1 {
		t.Error("an uncommitted file should be in the graph")
	}
	if g.files["lib/src/format.ts"] != nil {
		t.Error("a deleted file is still there")
	}
	if h, _, _ := g.Search("outside", "", "", 0); len(h) != 0 {
		t.Error("a symlink was followed out of the repository")
	}
	if g.Repos[0].Uncommitted != 3 {
		t.Errorf("uncommitted = %d", g.Repos[0].Uncommitted)
	}
	// a fresh process reads the same thing from disk
	fresh := &Store{dir: s.dir, repoMu: s.repoMu, cache: map[string]*snapshot{}}
	if g := graph(t, fresh, w, ""); !g.stat.Reused {
		t.Error("the stored graph was not reused")
	}
	out, _ := exec.Command("git", "-C", dir, "status", "--porcelain").Output()
	if strings.Count(string(out), "\n") != 3 {
		t.Errorf("indexing changed the repository: %s", out)
	}
}

func TestWorktrees(t *testing.T) {
	s, w, dir := open(t, system)
	wt := filepath.Join(filepath.Dir(dir), "wt")
	run(t, dir, "worktree", "add", "-q", "-b", "side", wt)
	put(t, wt, map[string]string{"internal/store/side.go": "package store\n\nfunc Sideways() {}\n"})

	found, branch, err := s.Find(filepath.Join(wt, "internal"))
	if err != nil || found.ID != w.ID || branch != "side" {
		t.Fatalf("a path in a worktree should name its branch: %v %q %v", found, branch, err)
	}
	if h, _, _ := graph(t, s, w, "side").Search("sideways", "", "", 0); len(h) != 1 {
		t.Error("uncommitted work in another worktree belongs to its branch")
	}
	if h, _, _ := graph(t, s, w, "main").Search("sideways", "", "", 0); len(h) != 0 {
		t.Error("and to no other")
	}
	st := s.Status(w)
	seen := false
	for _, b := range st.Repos[0].Branches {
		seen = seen || (b.Name == "side" && b.Worktree != "" && b.Indexed != "")
	}
	if !seen {
		t.Errorf("status %+v", st.Repos)
	}
}

// A folder of separate repositories is one workspace; one that lacks the
// branch is taken as checked out, and says so.
func TestSeveralRepositories(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	newRepo(t, filepath.Join(root, "api"), map[string]string{"package.json": `{"name":"@a/api"}`, "index.js": "import '@a/core';\n"})
	core := newRepo(t, filepath.Join(root, "libs", "core"), map[string]string{"package.json": `{"name":"@a/core"}`, "index.js": "export function c() {}\n"})
	run(t, core, "checkout", "-qb", "feat")
	put(t, core, map[string]string{"new.js": "export function brandNew() {}\n"})
	run(t, core, "add", "-A")
	run(t, core, "commit", "-qm", "n")
	run(t, core, "checkout", "-q", "main")

	s := Open(filepath.Join(t.TempDir(), "cg"))
	w, err := s.Add("All", []string{root})
	if err != nil {
		t.Fatal(err)
	}
	g := graph(t, s, w, "feat")
	if d := g.dependents("libs/core/index.js"); !has(d, "api/index.js") {
		t.Errorf("cross-repository import: %v", d)
	}
	if h, _, _ := g.Search("brandnew", "", "", 0); len(h) != 1 {
		t.Error("branch of one repository")
	}
	noted := false
	for _, r := range g.Repos {
		noted = noted || (r.Repo == "api" && r.Note != "" && r.Branch == "main")
	}
	if !noted {
		t.Errorf("repos %+v", g.Repos)
	}
	if err := s.Remove(w.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, "repos", "*")); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

func TestReview(t *testing.T) {
	s, w, dir := open(t, system)
	run(t, dir, "checkout", "-qb", "work")
	key := "AKIA" + "ABCDEFGHIJKLMNOP" // assembled so this file does not trip a scanner
	put(t, dir, map[string]string{
		"internal/store/store.go": "package store\n\nfunc Open() { println(1) }\n\nfunc Flush() {}\n",
		"main.go":                 "package main\n\nimport \"acme.dev/api/internal/store\"\n\nfunc main() { store.Open(); store.Close() }\n",
		"docs/x.md":               "hi\n",
	})
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "w")
	put(t, dir, map[string]string{"web/src/k.ts": "export const k = '" + key + "';\n"})

	r, err := graph(t, s, w, "work").Review("")
	if err != nil {
		t.Fatal(err)
	}
	if r.Steps[0].Title != "internal/store" {
		t.Errorf("a dependency should be read first: %+v", r.Steps)
	}
	c := r.Steps[0].Files[0]
	if strings.Join(c.New, ",") != "Flush" || strings.Join(c.Changed, ",") != "Open" || strings.Join(c.Gone, ",") != "Close" {
		t.Errorf("symbols %+v", c)
	}
	if last := r.Steps[len(r.Steps)-1]; !last.Supporting {
		t.Errorf("docs come last: %+v", last)
	}
	kinds := map[string]Attention{}
	for _, a := range r.Attention {
		kinds[a.Kind] = a
	}
	if a := kinds["removed-but-mentioned"]; !strings.Contains(strings.Join(a.Where, " "), "main.go:5") {
		t.Errorf("store.Close is still called: %+v", r.Attention)
	}
	if kinds["possible-secret"].Path != "web/src/k.ts" {
		t.Errorf("uncommitted secret missed: %+v", r.Attention)
	}
	if b, _ := json.Marshal(r); strings.Contains(string(b), key) {
		t.Error("the review repeats the secret")
	}
	if !has(r.Tests, "internal/store/a_test.go") {
		t.Errorf("tests %v", r.Tests)
	}
}

func TestAddRefuses(t *testing.T) {
	s := Open(t.TempDir())
	for _, p := range []string{"", "relative/path", "/definitely/not/here", t.TempDir()} {
		if _, err := s.Add("x", []string{p}); err == nil {
			t.Errorf("%q should be refused", p)
		}
	}
}

// Local main is stale, origin/main has moved: what was merged there is not
// this branch's work.
func TestReviewBasePrefersFreshest(t *testing.T) {
	s, w, dir := open(t, system)
	run(t, dir, "checkout", "-qb", "merged")
	put(t, dir, map[string]string{"lib/src/old.ts": "export const old = 1;\n"})
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "merged")
	run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	run(t, dir, "checkout", "-qb", "mine")
	put(t, dir, map[string]string{"lib/src/mine.ts": "export const mine = 1;\n"})
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-qm", "mine")
	r, err := graph(t, s, w, "").Review("")
	if err != nil {
		t.Fatal(err)
	}
	if r.Files != 1 || r.Compared[0].Base != "origin/main" {
		t.Errorf("%d files against %s", r.Files, r.Compared[0].Base)
	}
}

func TestComments(t *testing.T) {
	s, w, dir := open(t, system)
	run(t, dir, "branch", "other")
	g := graph(t, s, w, "")
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	add := func(g *Graph, c ...Comment) []AddResult {
		t.Helper()
		r, err := s.AddComments(g, "Reviewer", c)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := add(g,
		Comment{Path: "internal/store/store.go", Line: 5, Severity: "must", Title: "Close leaks", Body: "uses " + key},
		Comment{Path: "README.md", Line: 3, Severity: "nit", Title: "Vague"},
		Comment{Path: "internal/store/store.go", Line: 999, Title: "x"},
		Comment{Path: "nope.go", Title: "x"},
		Comment{Path: "../outside.go", Title: "x"},
		Comment{Path: "main.go", Severity: "urgent", Title: "x"},
	)
	for i, x := range r {
		if (x.Rejected == "") != (i < 2) {
			t.Errorf("%d: %+v", i, x)
		}
	}
	// the line moves, and the comment with it
	put(t, dir, map[string]string{"internal/store/store.go": "package store\n\n// new\n\nfunc Open() {}\n\nfunc Close() {}\n"})
	g = graph(t, s, w, "")
	list, counts, err := s.Comments(g, CommentFilter{})
	if err != nil || len(list) != 2 || counts["open"] != 2 {
		t.Fatalf("%v %v %v", list, counts, err)
	}
	if c := list[0]; c.Severity != "must" || c.Line != 7 || c.Outdated || c.In != "Close" {
		t.Errorf("%+v", c)
	}
	data, _ := os.ReadFile(s.commentsFile(w))
	if strings.Contains(string(data), key) {
		t.Error("a credential was stored in a comment")
	}
	// another branch has its own
	if l, _, _ := s.Comments(graph(t, s, w, "other"), CommentFilter{Status: "all"}); len(l) != 0 {
		t.Errorf("leaked to another branch: %v", l)
	}
	if x := add(graph(t, s, w, "other"), Comment{Path: "README.md", Line: 1, Title: "On other"}); x[0].Rejected != "" {
		t.Errorf("a branch that is not checked out: %+v", x)
	}
	// repeating updates; dismissing is final for agents
	if x := add(g, Comment{Path: "internal/store/store.go", Line: 7, Severity: "should", Title: "close leaks"}); !x[0].Updated || x[0].ID != list[0].ID {
		t.Errorf("repeat: %+v", x)
	}
	if err := s.SetComment(w, []string{list[0].ID}, CommentDismissed, "by design", "You"); err != nil {
		t.Fatal(err)
	}
	if x := add(g, Comment{Path: "internal/store/store.go", Line: 7, Title: "Close leaks"}); !strings.Contains(x[0].Rejected, "by design") {
		t.Errorf("dismissed came back: %+v", x)
	}
	if s.SetComment(w, []string{list[0].ID}, CommentResolved, "", "a") == nil || s.SetComment(w, []string{"zz"}, CommentResolved, "", "a") == nil {
		t.Error("resolving a dismissed or unknown comment must fail")
	}
	os.Remove(filepath.Join(dir, "README.md"))
	if l, _, _ := s.Comments(graph(t, s, w, ""), CommentFilter{}); len(l) != 1 || !l[0].Outdated {
		t.Errorf("a comment on a deleted file is outdated: %+v", l)
	}
	run(t, dir, "branch", "-qD", "other")
	add(g, Comment{Path: "main.go", Title: "again"})
	data, _ = os.ReadFile(s.commentsFile(w))
	if strings.Contains(string(data), "On other") {
		t.Error("comments of a deleted branch stay")
	}
}
