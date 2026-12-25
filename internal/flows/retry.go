package flows

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// key identifies what a step does, so that a retry notices when it was
// changed. What it may take or cost, and who approves it, does not count.
func (s Step) key() string {
	s.Name, s.Timeout, s.Tries, s.Approve, s.Always = "", 0, 0, false, false
	raw, _ := json.Marshal(s)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// Retry starts a run that takes over the steps of an earlier one that worked,
// and does the rest again: on the same commit, and on the branch with the
// earlier run's changes as it is now, corrections by hand included.
func (e *Engine) Retry(id string) (Run, error) {
	old, logs, err := e.Run(id)
	if err != nil {
		return Run{}, err
	}
	if !old.over() || old.Status == Done {
		return Run{}, errors.New("only a run that failed or was stopped can be retried")
	}
	f, err := e.Flow(old.FlowID)
	if err != nil {
		return Run{}, errors.New("the workflow does not exist any more")
	}
	if f.Workspace != old.Workspace {
		return Run{}, errors.New("the workflow is for another project now: run it again instead")
	}
	was := map[string]StepRun{}
	for _, s := range old.Steps {
		was[s.ID] = s
	}
	kept := map[string]StepRun{}
	for more := true; more; { // steps need not be listed in the order they run
		more = false
	next:
		for _, s := range f.Steps {
			p, ok := was[s.ID]
			if _, have := kept[s.ID]; have || !ok || p.Status != Done || (p.Key != "" && p.Key != s.key()) {
				continue
			}
			for _, d := range s.After {
				if _, ok := kept[d]; !ok {
					continue next
				}
			}
			p.Kept, p.Cost, p.Estimated = true, 0, false // paid for in the other run
			kept[s.ID], more = p, true
		}
	}
	if len(kept) == 0 {
		return Run{}, errors.New("no step of it can be kept: run it again instead")
	}
	r := &Run{Trigger: "retry", RetryOf: old.ID, Workspace: old.Workspace, Repo: old.Repo, PR: old.PR, Branch: old.Branch, Commit: old.Commit,
		WorkBranch: old.WorkBranch, Input: old.Input, Tickets: old.Tickets, NoTicket: old.NoTicket}
	if r.Branch == "HEAD" || r.PR != nil {
		r.Branch = "" // what prepare called it, not something to look up
	}
	return e.start(f, r, func() {
		dir := filepath.Join(e.runDir(), r.ID)
		for s := range kept {
			if logs[s] != "" && os.MkdirAll(dir, 0o700) == nil {
				os.WriteFile(filepath.Join(dir, s+".log"), []byte(logs[s]), 0o600)
			}
		}
	}, kept)
}

// same makes sure a retry looks at what the first run looked at: half a review
// of one state and half of another would be of neither.
func (t *target) same(r *Run) error {
	if r.RetryOf == "" {
		return nil
	}
	if r.Repo != "" && r.Repo != t.repo {
		return errors.New("the workflow is for another repository now: run it again instead")
	}
	if r.Commit != "" && r.Commit != t.commit {
		return fmt.Errorf("there are new commits since that run (%s, now %s), so its results no longer fit: run it again instead", short(r.Commit), short(t.commit))
	}
	return nil
}

func inUse(err error, branch string) error {
	if m := err.Error(); strings.Contains(m, "already used by worktree") || strings.Contains(m, "already checked out") {
		return fmt.Errorf("the branch %s is checked out: switch to another branch and retry", branch)
	}
	return err
}
