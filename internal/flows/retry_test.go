//go:build !windows

package flows

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetryKeepsWhatWorked(t *testing.T) {
	w := newWorld(t)
	w.claude(`case "$P" in *PLANTASK*) echo theplan; echo x >> ` + w.bin + `/plans;; *BUILDTASK*) echo built > built.txt; echo ok;; *FIXTASK*) if [ -f ` + w.bin + `/fail ]; then echo half > half.txt; exit 0; fi; cat built.txt half.txt > all.txt; echo fixed;; *) echo sum;; esac`)
	os.WriteFile(filepath.Join(w.bin, "fail"), nil, 0o600)
	w.program("chk", `test -f all.txt`)
	f := w.save(Flow{Steps: []Step{
		{ID: "plan", Task: "PLANTASK"},
		{ID: "build", Task: "BUILDTASK", Access: Edit, After: []string{"plan"}},
		{ID: "fix", Task: "FIXTASK", Access: Edit, After: []string{"build"}, Checks: []string{"chk"}, Tries: -1},
		{ID: "sum", Task: "SUM", After: []string{"fix"}},
	}})
	r := w.run(f, "", nil)
	if r.Status != Failed || r.WorkBranch == "" {
		t.Fatalf("%+v", r)
	}
	os.Remove(filepath.Join(w.bin, "fail"))
	n, err := w.e.Retry(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := w.wait(n.ID, func(r Run) bool { return r.over() })
	if got.Status != Done || !got.Steps[0].Kept || !got.Steps[1].Kept || got.Steps[2].Kept || got.Steps[0].Cost != 0 || got.WorkBranch != r.WorkBranch || got.RetryOf != r.ID {
		t.Fatalf("%+v", got)
	}
	if p := read(t, filepath.Join(w.bin, "plans")); strings.Count(p, "x") != 1 {
		t.Error("a kept step ran again")
	}
	if s := sh(t, w.repo, "git", "show", got.WorkBranch+":all.txt"); !strings.Contains(s, "built") || !strings.Contains(s, "half") {
		t.Error(s)
	}
	if _, err := w.e.Retry(got.ID); err == nil {
		t.Error("a run that worked was retried")
	}
	// a step that was changed is not kept, and neither is what follows it
	f.Steps[0].Task = "PLANTASK better"
	w.save(f)
	if _, err := w.e.Retry(r.ID); err == nil || !strings.Contains(err.Error(), "no step") {
		t.Error(err)
	}
	f.Steps[0].Task = "PLANTASK"
	w.save(f)
	// checked out by the developer
	sh(t, w.repo, "git", "checkout", "-q", r.WorkBranch)
	n, _ = w.e.Retry(r.ID)
	if got = w.wait(n.ID, func(r Run) bool { return r.over() }); got.Status != Failed || got.Error == "" {
		t.Errorf("%+v", got)
	}
	sh(t, w.repo, "git", "checkout", "-q", "feature")
	sh(t, w.repo, "git", "commit", "-q", "--allow-empty", "-m", "newer")
	n, _ = w.e.Retry(r.ID)
	if got = w.wait(n.ID, func(r Run) bool { return r.over() }); !strings.Contains(got.Error, "new commits since") {
		t.Errorf("%+v", got)
	}
	if out := sh(t, w.repo, "git", "branch"); !strings.Contains(out, r.WorkBranch) {
		t.Error("the branch with the changes was lost")
	}
}
