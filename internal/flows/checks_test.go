//go:build !windows

package flows

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChecksAreRunByDevtilAndFailuresGoBack(t *testing.T) {
	w := newWorld(t)
	// passes once the file says so, and leaves litter behind
	w.program("mycheck", `echo litter > litter.txt; if grep -q good fix.txt 2>/dev/null; then exit 0; fi; echo "want good, got $(cat fix.txt)"; echo secret=$MY_SECRET; exit 3`)
	t.Setenv("MY_SECRET", "hunter2hunter2")
	w.claude(`printf '%s' "$P" > "` + w.bin + `/prompt"; if printf '%s' "$P" | grep -q "want good"; then echo good > fix.txt; echo fixed; else echo bad > fix.txt; echo tried; fi`)
	f := w.save(Flow{Steps: []Step{{ID: "build", Task: "b", Access: Edit, Checks: []string{"mycheck now"}}}})
	r := w.run(f, "", nil)
	s := r.Steps[0]
	if r.Status != Done || len(s.Checks) != 2 || s.Checks[0].OK || !s.Checks[1].OK || !strings.Contains(s.Note, "after 2 tries") || s.Cost != 1 {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(s.Checks[0].Output, "hunter2") {
		t.Error("the environment reached a check")
	}
	if got := sh(t, w.repo, "git", "ls-tree", "--name-only", r.WorkBranch); !strings.Contains(got, "fix.txt") || strings.Contains(got, "litter") {
		t.Errorf("on the branch: %s", got)
	}
	if sh(t, w.repo, "git", "status", "--porcelain") != "" {
		t.Error("the developer's checkout was touched")
	}

	// an agent that cannot do it is stopped, and its work kept
	w.claude(`date +%N > fix.txt; echo again`)
	f.Steps[0].Tries = 1
	f = w.save(f)
	if r = w.run(f, "", nil); r.Status != Failed || !strings.Contains(r.Steps[0].Error, "still fails after 2 tries") || r.WorkBranch == "" {
		t.Errorf("%+v", r)
	}
	w.claude(`echo same > fix.txt; echo hm`)
	if r = w.run(f, "", nil); !strings.Contains(r.Steps[0].Error, "changed nothing about it") {
		t.Errorf("%+v", r)
	}
	// a missing program is not something to fix in the code
	f.Steps[0].Checks = []string{"nosuchprogram"}
	f = w.save(f)
	if r = w.run(f, "", nil); !strings.Contains(r.Steps[0].Error, "was not found") || r.Steps[0].Cost != 0.5 {
		t.Errorf("%+v", r)
	}
}

func TestCheckOnlyStep(t *testing.T) {
	w := newWorld(t)
	w.claude(`printf '%s' "$P" > "` + w.bin + `/prompt"; echo ok`)
	write(t, filepath.Join(w.repo, "run.sh"), "#!/bin/sh\necho broken here\nexit 1\n")
	sh(t, w.repo, "git", "add", "-A")
	sh(t, w.repo, "git", "commit", "-qm", "script")
	f := w.save(Flow{Steps: []Step{{ID: "checks", Checks: []string{"git-is-forbidden-not", "x"}}, {ID: "sum", Task: "s", After: []string{"checks"}, Always: true}}})
	f.Steps[0].Checks = []string{"./run.sh"}
	f = w.save(f)
	r := w.run(f, "", nil)
	if r.Steps[0].Status != Failed || r.Steps[0].CLI != "" || r.Steps[1].Status != Done || r.WorkBranch != "" {
		t.Errorf("%+v", r)
	}
	if p := read(t, filepath.Join(w.bin, "prompt")); !strings.Contains(p, "broken here") || !strings.Contains(p, "checks run by Devtil") {
		t.Error(p)
	}
	for _, bad := range []Step{{ID: "a", Checks: []string{"curl x"}}, {ID: "a", Checks: []string{"x; y"}}, {ID: "a", Task: "t", Checks: []string{"go test"}}} {
		g := Flow{Name: "x", Workspace: w.ws, Steps: []Step{bad}}
		if g.Normalize() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	list, err := w.e.SuggestChecks(w.ws, "")
	if err != nil || strings.Join(list, ",") != "go build ./...,go vet ./...,go test ./..." {
		t.Error(list, err)
	}
	f.Steps[0].Checks = []string{"../../../run.sh"}
	f = w.save(f)
	if r = w.run(f, "", nil); !strings.Contains(r.Steps[0].Error, "not found") {
		t.Errorf("%+v", r.Steps[0])
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestStepThatMustMakeATestFail(t *testing.T) {
	w := newWorld(t)
	w.program("builds", `exit 0`)
	// the suite: red once a test is there and the fix is not
	w.program("suite", `if [ -f red.txt ]; then exit 1; fi; if [ -f new_test.txt ] && [ ! -f fixed.txt ]; then echo "want 3, got 2"; exit 1; fi; exit 0`)
	w.claude(`printf '%s' "$P" >> "` + w.bin + `/prompts"; case "$P" in *WRITE-IT*"it has to fail"*) echo t > new_test.txt;; *WRITE-IT*) echo x > wrong_test.txt;; *) echo f > fixed.txt;; esac; echo ok`)
	checks := []string{"builds", "suite"}
	f := w.save(Flow{Steps: []Step{
		{ID: "test", Task: "WRITE-IT", Access: Edit, Checks: checks, MustFail: true},
		{ID: "fix", Task: "repair", Access: Edit, Checks: checks, After: []string{"test"}}}})
	r := w.run(f, "", nil)
	s := r.Steps[0]
	if r.Status != Done || !strings.Contains(s.Note, "The new test fails, as it should, after 2 tries.") || r.Steps[1].Status != Done {
		t.Fatalf("%+v", r)
	}
	got := ""
	for _, c := range s.Checks {
		got += fmt.Sprintf("%d %s %v %v,", c.Try, c.Command, c.MustFail, c.OK)
	}
	if got != "0 builds false true,0 suite false true,1 builds false true,1 suite true false,2 builds false true,2 suite true true," {
		t.Error(got)
	}
	if p := read(t, filepath.Join(w.bin, "prompts")); !strings.Contains(p, "has to FAIL after your change") || !strings.Contains(p, "Fails, as it should at this point: `suite`") || !strings.Contains(p, "want 3, got 2") {
		t.Error(p)
	}

	one := func(check string) StepRun {
		f.Steps = []Step{{ID: "test", Task: "WRITE-IT", Access: Edit, Checks: []string{check}, MustFail: true}}
		f = w.save(f)
		return w.run(f, "", nil).Steps[0]
	}
	// a test that never fails
	w.claude(`date +%N > other.txt; echo ok`)
	if s = one("suite"); s.Status != Failed || !strings.Contains(s.Error, "still passes after 3 tries") {
		t.Errorf("%+v", s)
	}
	// a retry goes on from what that left on the branch, and says so
	f.Steps = []Step{{ID: "look", Task: "look"}, {ID: "test", Task: "WRITE-IT", Access: Edit, Checks: []string{"suite"}, MustFail: true, After: []string{"look"}}}
	f = w.save(f)
	last := w.run(f, "", nil)
	w.claude(`echo t > new_test.txt; echo ok`)
	again, err := w.e.Retry(last.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s = w.wait(again.ID, func(r Run) bool { return r.over() }).Steps[1]; s.Status != Done || !strings.Contains(s.Note, "not run before this step") {
		t.Errorf("%+v", s)
	}
	// a program that goes missing is no proof
	w.claude(`echo x > other.txt; echo ok`)
	w.program("wrapper", `[ -f other.txt ] && exit 127; exit 0`)
	if s = one("wrapper"); s.Status != Failed || !strings.Contains(s.Error, "does not show that the test fails") {
		t.Errorf("%+v", s)
	}
	// tests that were red already stop it before the agent costs anything
	write(t, filepath.Join(w.repo, "red.txt"), "x")
	sh(t, w.repo, "git", "add", "-A")
	sh(t, w.repo, "git", "commit", "-qm", "red")
	if s = one("suite"); s.Status != Failed || !strings.Contains(s.Error, "already fails before this step") || s.Cost != 0 {
		t.Errorf("%+v", s)
	}
	for _, bad := range []Step{{ID: "a", Task: "t", Access: Edit, MustFail: true}, {ID: "a", Checks: []string{"x"}, MustFail: true}} {
		g := Flow{Name: "x", Workspace: w.ws, Steps: []Step{bad}}
		if g.Normalize() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}
