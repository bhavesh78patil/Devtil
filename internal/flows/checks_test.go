//go:build !windows

package flows

import (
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
