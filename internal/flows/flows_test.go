//go:build !windows

package flows

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/codegraph"
	"github.com/bhavesh78patil/devtil/internal/okf"
)

type world struct {
	t      *testing.T
	e      *Engine
	repo   string
	bin    string
	ws     string
	scopes []Scope
}

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, p, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// newWorld has a repository with a main branch and a feature branch, and an
// empty folder of programs in front of PATH.
func newWorld(t *testing.T) *world {
	w := &world{t: t, repo: t.TempDir(), bin: t.TempDir()}
	w.repo, _ = filepath.EvalSymlinks(w.repo)
	t.Setenv("PATH", w.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	write(t, filepath.Join(w.repo, "go.mod"), "module x\n")
	write(t, filepath.Join(w.repo, "a.go"), "package x\n\nfunc A() {}\n")
	sh(t, w.repo, "git", "init", "-q", "-b", "main")
	sh(t, w.repo, "git", "add", "-A")
	sh(t, w.repo, "git", "commit", "-qm", "one")
	sh(t, w.repo, "git", "checkout", "-qb", "feature")
	write(t, filepath.Join(w.repo, "a.go"), "package x\n\nfunc A() { panic(1) }\n")
	sh(t, w.repo, "git", "commit", "-qam", "two")
	data := t.TempDir()
	code := codegraph.Open(filepath.Join(data, "codegraph"))
	ws, err := code.Add("proj", []string{w.repo})
	if err != nil {
		t.Fatal(err)
	}
	w.ws = ws.ID
	bundle := func() (*okf.Bundle, error) { return okf.Open(filepath.Join(data, "knowledge")) }
	b, _ := bundle()
	if _, err := agents.Save(b, agents.Agent{Name: "Reviewer", Instructions: "Look hard.", Memory: true, Groups: []string{"code", "code_review"}}, "t"); err != nil {
		t.Fatal(err)
	}
	w.e, err = New(filepath.Join(data, "flows"), code, bundle, func(s Scope) (string, func()) {
		w.scopes = append(w.scopes, s)
		return "http://127.0.0.1:1/mcp/runs/x", func() {}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.e.Stop)
	return w
}

// program puts a script on PATH. It has its prompt in $P.
func (w *world) program(name, script string) {
	write(w.t, filepath.Join(w.bin, name), "#!/bin/sh\n"+script+"\n")
}

// claude fakes Claude Code: the script's output becomes the answer.
func (w *world) claude(script string) {
	w.program("claude", `P=$(cat); printf '%s\n' "$*" >> "`+w.bin+`/args"; OUT=$( { `+script+`; } | tr '\n' ' ' | sed 's/ *$//'); printf '{"type":"result","subtype":"success","result":"%s","total_cost_usd":0.5}\n' "$OUT"`)
}

func (w *world) save(f Flow) Flow {
	w.t.Helper()
	f.Workspace = w.ws
	if f.Name == "" {
		f.Name = "Test flow"
	}
	f, err := w.e.Save(f)
	if err != nil {
		w.t.Fatal(err)
	}
	return f
}

func (w *world) wait(id string, until func(Run) bool) Run {
	w.t.Helper()
	for i := 0; i < 400; i++ {
		r, _, err := w.e.Run(id)
		if err == nil && until(r) {
			return r
		}
		time.Sleep(25 * time.Millisecond)
	}
	r, logs, _ := w.e.Run(id)
	w.t.Fatalf("run did not get there: %+v %v", r, logs)
	return Run{}
}

func (w *world) run(f Flow, branch string, pr *PR) Run {
	w.t.Helper()
	r, err := w.e.Start(f.ID, "manual", branch, "", pr)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.wait(r.ID, func(r Run) bool { return r.over() })
}

func TestStepsPassResultsAndSeeNoSecrets(t *testing.T) {
	w := newWorld(t)
	t.Setenv("DB_PASSWORD", "hunter2")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "abc")
	t.Setenv("ANTHROPIC_API_KEY", "for-claude")
	w.claude(`case "$P" in *"Results of earlier"*) echo "$P" | grep -c "envcount" ;; *) echo "envcount=$(env | grep -cE 'DB_PASSWORD|AWS_') key=$ANTHROPIC_API_KEY" ;; esac`)
	f := w.save(Flow{Steps: []Step{
		{ID: "one", Agent: "reviewer", Diff: true},
		{ID: "two", Task: "Sum up", After: []string{"one"}},
	}})
	r := w.run(f, "", nil)
	if r.Status != Done || r.Steps[0].Output != "envcount=0 key=for-claude" || r.Steps[1].Output != "1" || r.Steps[0].Cost != 0.5 {
		t.Fatalf("%+v", r)
	}
	if r.Branch != "feature" || w.scopes[0].Branch != "feature" || w.scopes[0].Agent != "reviewer" {
		t.Errorf("scope: %+v", w.scopes[0])
	}
	args, _ := os.ReadFile(filepath.Join(w.bin, "args"))
	for _, bad := range []string{"bypass", "dangerous", "Edit", "Bash,"} {
		if strings.Contains(string(args), bad) {
			t.Errorf("a reading step was given %q: %s", bad, args)
		}
	}
}

func TestNoToolSkipsPermissions(t *testing.T) {
	for _, x := range tools {
		for _, edit := range []bool{false, true} {
			args, env, err := x.args(call{dir: "/d", tmp: t.TempDir(), prompt: "hi", edit: edit, commands: []string{"go test"}, mcp: "http://h/"})
			if err != nil {
				t.Fatal(err)
			}
			all := strings.Join(append(args, env...), " ")
			for _, bad := range []string{"dangerous", "bypass", "yolo", "--allow-all", "danger-full-access", "--force", "--auto "} {
				if strings.Contains(all, bad) {
					t.Errorf("%s: %s in %s", x.id, bad, all)
				}
			}
		}
	}
}

func TestEditsStayOnTheirOwnBranch(t *testing.T) {
	w := newWorld(t)
	write(t, filepath.Join(w.repo, ".git/hooks/post-checkout"), "#!/bin/sh\ntouch "+w.bin+"/hooked\n")
	before := sh(t, w.repo, "git", "rev-parse", "HEAD")
	w.claude(`case "$P" in *"may change files"*) echo "package x" > b.go; echo changed ;; *) echo "$P" | grep -c "b.go" ;; esac`)
	f := w.save(Flow{Steps: []Step{
		{ID: "fix", Task: "Fix", Access: Edit, Commands: []string{"go test"}},
		{ID: "check", Task: "Check", After: []string{"fix"}, Diff: true},
	}})
	r := w.run(f, "", nil)
	if r.Status != Done || r.WorkBranch == "" || r.Steps[1].Output == "0" {
		t.Fatalf("%+v", r)
	}
	if last := w.scopes[len(w.scopes)-1]; last.Branch != r.WorkBranch {
		t.Errorf("the check looked at %q", last.Branch)
	}
	if got := sh(t, w.repo, "git", "diff", "--name-only", before, r.WorkBranch); got != "b.go" {
		t.Errorf("on the branch: %q", got)
	}
	if sh(t, w.repo, "git", "status", "--porcelain") != "" || sh(t, w.repo, "git", "rev-parse", "HEAD") != before || sh(t, w.repo, "git", "branch", "--show-current") != "feature" {
		t.Error("the developer's checkout was touched")
	}
	if n := strings.Count(sh(t, w.repo, "git", "worktree", "list"), "\n"); n != 0 {
		t.Error("the worktree was left behind")
	}
	if _, err := os.Stat(w.bin + "/hooked"); err == nil {
		t.Error("the repository's hook ran")
	}
	w.claude(`echo nothing`)
	if r = w.run(f, "", nil); r.WorkBranch != "" || strings.Contains(sh(t, w.repo, "git", "branch"), r.ID) {
		t.Errorf("an empty branch was kept: %+v", r)
	}
}

func TestStopKillsOnlyWhatItStarted(t *testing.T) {
	w := newWorld(t)
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer other.Process.Kill()
	pid := filepath.Join(w.bin, "pid")
	w.claude(`sleep 60 & echo $! > ` + pid + `; wait`)
	f := w.save(Flow{Steps: []Step{{ID: "a", Task: "x"}, {ID: "b", Task: "y", After: []string{"a"}}}})
	r, err := w.e.Start(f.ID, "manual", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var child int
	w.wait(r.ID, func(Run) bool {
		raw, _ := os.ReadFile(pid)
		child, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return child > 0
	})
	w.e.Cancel(r.ID)
	got := w.wait(r.ID, func(r Run) bool { return r.over() })
	if got.Status != Cancelled {
		t.Errorf("%+v", got)
	}
	gone := false
	for i := 0; i < 40 && !gone; i++ {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", child))
		gone = syscall.Kill(child, 0) != nil || (err == nil && strings.Contains(string(raw), ") Z "))
		time.Sleep(25 * time.Millisecond)
	}
	if !gone {
		t.Error("what the CLI started is still running")
	}
	if other.Process.Signal(syscall.Signal(0)) != nil {
		t.Error("somebody else's process was stopped")
	}
}

func TestApprovalAndNothingToFix(t *testing.T) {
	w := newWorld(t)
	w.claude(`echo ok`)
	f := w.save(Flow{Steps: []Step{
		{ID: "plan", Task: "p"},
		{ID: "build", Task: "b", After: []string{"plan"}, Approve: true},
		{ID: "fix", Task: "f", IfOpen: true},
		{ID: "after", Task: "a", After: []string{"fix"}},
	}})
	r, _ := w.e.Start(f.ID, "manual", "", "", nil)
	got := w.wait(r.ID, func(r Run) bool { return r.Status == Waiting && r.Steps[3].Status == Done })
	if got.Steps[1].Started != "" || got.Steps[2].Status != Skipped {
		t.Fatalf("%+v", got)
	}
	if w.e.Decide(r.ID, "plan", true) == nil {
		t.Error("only a waiting step can be approved")
	}
	if err := w.e.Decide(r.ID, "build", false); err != nil {
		t.Fatal(err)
	}
	if got = w.wait(r.ID, func(r Run) bool { return r.over() }); got.Steps[1].Status != Skipped {
		t.Errorf("%+v", got)
	}
}

func TestFailureSkipsWhatDependsOnIt(t *testing.T) {
	w := newWorld(t)
	w.program("claude", `P=$(cat); case "$P" in *breaks*) echo "token `+"ghp_"+strings.Repeat("a", 36)+`" >&2; exit 3;; esac; echo '{"type":"result","result":"fine"}'`)
	f := w.save(Flow{Steps: []Step{
		{ID: "a", Task: "breaks"}, {ID: "b", Task: "x", After: []string{"a"}}, {ID: "c", Task: "y", After: []string{"a"}, Always: true},
	}})
	r := w.run(f, "", nil)
	if r.Status != Failed || r.Steps[1].Status != Skipped || r.Steps[2].Status != Done {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Steps[0].Error, "redacted") || strings.Contains(r.Steps[0].Error, "ghp_") {
		t.Errorf("error: %s", r.Steps[0].Error)
	}
}

func TestReportFromACLIWithoutTools(t *testing.T) {
	w := newWorld(t)
	w.program("devin", `cat <<'X'
All read.
`+"```devtil"+`
{"comments":[{"path":"a.go","line":3,"severity":"must","title":"It panics","body":"Always.","suggestion":"`+"```"+`"},{"path":"zz.go","title":"x"}],
"memories":[{"title":"Panics are banned","body":"The team said so","shared":true}]}
`+"```"+`
X`)
	f := w.save(Flow{CLI: "devin", Steps: []Step{{ID: "a", Agent: "reviewer"}, {ID: "b", Task: "fix", IfOpen: true, After: []string{"a"}}}})
	r := w.run(f, "", nil)
	if r.Status != Done || r.Steps[0].Output != "All read." || !strings.Contains(r.Steps[0].Note, "1 of 2") {
		t.Fatalf("%+v", r)
	}
	if r.Steps[1].Status != Done {
		t.Errorf("there was something to fix: %+v", r.Steps[1])
	}
	b, _ := w.e.bundle()
	if m, _ := agents.RecallShared(b, agents.Query{Body: true}); len(m) != 1 || !m[0].Shared {
		t.Errorf("shared memory: %+v", m)
	}
	a, _ := agents.Get(b, "reviewer")
	if !strings.Contains(agents.Brief(b, a, 5, ""), "Panics are banned") {
		t.Error("the next brief does not mention it")
	}
	if list, _ := agents.List(b); len(list) != 1 {
		t.Errorf("the shared memory shows up as an agent: %+v", list)
	}
}

func TestPullRequests(t *testing.T) {
	w := newWorld(t)
	remote := t.TempDir()
	sh(t, remote, "git", "init", "-q", "--bare")
	sh(t, w.repo, "git", "remote", "add", "origin", remote)
	write(t, filepath.Join(w.repo, ".claude/settings.json"), `{"hooks":{}}`)
	sh(t, w.repo, "git", "add", "-A")
	sh(t, w.repo, "git", "commit", "-qm", "sneaky")
	head := sh(t, w.repo, "git", "rev-parse", "HEAD")
	sh(t, w.repo, "git", "push", "-q", "origin", "main", "HEAD:refs/pull/7/head", "HEAD:refs/pull/8/head")
	sh(t, w.repo, "git", "checkout", "-q", "main")
	prs := func(s string) { write(t, filepath.Join(w.bin, "prs"), s) }
	w.program("gh", `case "$2" in list) cat "`+w.bin+`/prs";; comment) cat > "`+w.bin+`/posted";; esac`)
	pr := func(n int, sha string, fork bool) string {
		return fmt.Sprintf(`{"number":%d,"title":"T","url":"https://github.com/o/r/pull/%d","headRefName":"f","headRefOid":"%s","baseRefName":"main","isDraft":false,"isCrossRepository":%v}`, n, n, sha, fork)
	}
	w.claude(`ls -a | grep -c '^.claude$'; echo "$P" | grep -c "panic(1)"; echo hi @someone`)
	f := w.save(Flow{Trigger: Trigger{Kind: PRs}, Enabled: true, PostToPR: true, Steps: []Step{{ID: "a", Agent: "reviewer", Diff: true}}})

	prs("[" + pr(6, "old", false) + "]")
	w.e.poll(f)
	if len(w.e.Runs("", 9)) != 0 {
		t.Fatal("a pull request from before the watch was reviewed")
	}
	prs("[" + pr(6, "old", false) + "," + pr(7, head, false) + "," + pr(8, head, true) + "]")
	w.e.poll(f)
	runs := w.e.Runs("", 9)
	if len(runs) != 1 || runs[0].PR.Number != 7 {
		t.Fatalf("%+v", runs)
	}
	r := w.wait(runs[0].ID, func(r Run) bool { return r.over() })
	if r.Status != Done || r.Branch != "devtil/pr-7" || !strings.HasPrefix(r.Steps[0].Output, "0") || !r.Posted {
		t.Fatalf("%+v", r)
	}
	posted, _ := os.ReadFile(filepath.Join(w.bin, "posted"))
	if strings.Contains(string(posted), "@someone") || !strings.Contains(string(posted), "by AI agents") {
		t.Errorf("posted: %s", posted)
	}
	w.e.poll(f)
	if len(w.e.Runs("", 9)) != 1 {
		t.Error("the same commit was reviewed twice")
	}
	prs("[]")
	w.e.poll(f)
	if strings.Contains(sh(t, w.repo, "git", "for-each-ref"), "devtil/pr-7") {
		t.Error("the ref of a closed pull request stays")
	}
}

func TestScheduleTimesAndLimits(t *testing.T) {
	w := newWorld(t)
	w.claude(`echo ok`)
	f := w.save(Flow{Trigger: Trigger{Kind: Interval, Every: 5}, Enabled: true, MaxPerDay: 1, Steps: []Step{{ID: "a", Task: "x"}}})
	now := time.Now()
	w.e.tick(now)
	if len(w.e.Runs("", 9)) != 0 {
		t.Fatal("too early")
	}
	w.e.tick(now.Add(6 * time.Minute))
	runs := w.e.Runs("", 9)
	if len(runs) != 1 {
		t.Fatalf("%+v", runs)
	}
	w.wait(runs[0].ID, func(r Run) bool { return r.over() })
	w.e.tick(now.Add(12 * time.Minute))
	if tm, _ := w.e.Timings(); len(w.e.Runs("", 9)) != 1 || !strings.Contains(tm[f.ID].Error, "limit") {
		t.Errorf("limit: %+v", tm)
	}
	d := Flow{Enabled: true, Trigger: Trigger{Kind: Daily, At: "09:00", Days: []int{1}}}
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local) // a Thursday
	if n := d.next(at); n.Weekday() != time.Monday || n.Day() != 28 || n.Hour() != 9 {
		t.Errorf("next: %v", n)
	}
	w.e.Schedule()
	time.Sleep(100 * time.Millisecond)
	second, err := New(w.e.dir, w.e.code, w.e.bundle, w.e.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if second.own() {
		t.Error("two processes keep the same schedule")
	}
}

func TestWhatAWorkflowMayNotSay(t *testing.T) {
	ok := Step{ID: "a", Task: "x"}
	for name, f := range map[string]Flow{
		"no steps":   {},
		"circle":     {Steps: []Step{{ID: "a", Task: "x", After: []string{"b"}}, {ID: "b", Task: "x", After: []string{"a"}}}},
		"unknown":    {Steps: []Step{{ID: "a", Task: "x", After: []string{"zz"}}}},
		"path":       {Steps: []Step{{ID: "../a", Task: "x"}}},
		"option":     {Branch: "--upload-pack=x", Steps: []Step{ok}},
		"too often":  {Trigger: Trigger{Kind: Interval, Every: 1}, Steps: []Step{ok}},
		"env":        {Steps: []Step{{ID: "a", Task: "x", Access: Edit, Commands: []string{"env"}}}},
		"kill":       {Steps: []Step{{ID: "a", Task: "x", Access: Edit, Commands: []string{"/usr/bin/pkill -f x"}}}},
		"chained":    {Steps: []Step{{ID: "a", Task: "x", Access: Edit, Commands: []string{"go test; env"}}}},
		"read + run": {Steps: []Step{{ID: "a", Task: "x", Commands: []string{"go test"}}}},
		"model":      {Steps: []Step{{ID: "a", Task: "x", Model: "--x"}}},
	} {
		f.Name, f.Workspace = "n", "w"
		if f.Normalize() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if (&Settings{Env: []string{"KEY=value"}}).normalize() == nil {
		t.Error("a value was accepted where a name belongs")
	}
	w := newWorld(t)
	if _, err := w.e.Save(Flow{Name: "n", Workspace: w.ws, CLI: "cursor", Steps: []Step{{ID: "a", Task: "x", Access: Edit}}}); err == nil {
		t.Error("Cursor would need to be allowed everything to edit")
	}
	if _, err := w.e.git(context.Background(), w.repo, "status"); err != nil {
		t.Error(err)
	}
}

// The options that keep a CLI inside its folder. They were checked against the
// real programs; this keeps them from being dropped.
func TestReadLimits(t *testing.T) {
	line := func(id string, c call) string {
		for _, x := range tools {
			if x.id == id {
				c.dir, c.tmp, c.bin = t.TempDir(), t.TempDir(), "/usr/bin/"+id
				args, _, err := x.args(c)
				if err != nil {
					t.Fatal(err)
				}
				return strings.Join(args, "\n")
			}
		}
		t.Fatal("no " + id)
		return ""
	}
	if a := line("claude", call{prompt: "x"}); regexp.MustCompile(`--allowedTools\n[^\n]*Read`).MatchString(a) {
		t.Errorf("Read is allowed by name, which opens the whole disk:\n%s", a)
	}
	if a := line("codex", call{prompt: "x"}); strings.Contains(a, ":root") || !strings.Contains(a, `"."="read"`) || strings.Contains(a, "--sandbox") {
		t.Errorf("a reading Codex step sees more than its folder:\n%s", a)
	}
	if a := line("codex", call{prompt: "x", edit: true, private: []string{"/home/a/.ssh"}}); !strings.Contains(a, `"/home/a/.ssh"="deny"`) {
		t.Errorf("an editing Codex step can read private places:\n%s", a)
	}
}
