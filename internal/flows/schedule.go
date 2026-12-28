package flows

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bhavesh78patil/devtil/internal/logging"
)

// schedState survives a restart, so that a time missed while the computer was
// asleep or Devtil was closed is made up for once, and a pull request is not
// reviewed twice.
type schedState struct {
	Next map[string]time.Time `json:"next"`
	// Seen is the commit each open pull request was last looked at, by
	// workflow and number.
	Seen   map[string]map[string]string `json:"seen"`
	Day    string                       `json:"day"`
	Count  map[string]int               `json:"count"`
	Errors map[string]string            `json:"errors"`
}

func (s *schedState) init() {
	if s.Next == nil {
		s.Next = map[string]time.Time{}
	}
	if s.Seen == nil {
		s.Seen = map[string]map[string]string{}
	}
	if s.Count == nil {
		s.Count = map[string]int{}
	}
	if s.Errors == nil {
		s.Errors = map[string]string{}
	}
}

func (s *schedState) forget(id string) {
	delete(s.Next, id)
	delete(s.Seen, id)
	delete(s.Count, id)
	delete(s.Errors, id)
}

func (e *Engine) saveState() {
	if err := writeJSON(filepath.Join(e.dir, "schedule.json"), e.state); err != nil {
		logging.Logf("flows: could not save the schedule: %v", err)
	}
}

// Timing is a workflow's schedule as the UI shows it.
type Timing struct {
	Next  string `json:"next,omitempty"`
	Today int    `json:"today"`
	Error string `json:"error,omitempty"`
}

// Timings reports the schedule of every workflow, and whether this process is
// the one that keeps it.
func (e *Engine) Timings() (map[string]Timing, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]Timing{}
	for _, f := range e.flows {
		t := Timing{Error: e.state.Errors[f.ID]}
		if e.state.Day == time.Now().Format(time.DateOnly) {
			t.Today = e.state.Count[f.ID]
		}
		if n := e.state.Next[f.ID]; f.Enabled && !n.IsZero() {
			t.Next = stamp(n)
		}
		out[f.ID] = t
	}
	return out, e.owner
}

// Schedule keeps the triggers going until Stop. Only one Devtil process does
// this for a data directory; another takes over when it ends.
func (e *Engine) Schedule() {
	go func() {
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			if e.own() {
				e.tick(time.Now())
			}
			select {
			case <-tick.C:
			case <-e.quit:
				return
			}
		}
	}()
}

func (e *Engine) own() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.owner {
		return true
	}
	unlock, ok := lockFile(filepath.Join(e.dir, "schedule.lock"))
	if !ok {
		return false
	}
	e.owner, e.unlock = true, unlock
	// whatever is still marked as running belonged to a process that is gone
	names, _ := filepath.Glob(filepath.Join(e.runDir(), "*.json"))
	for _, n := range names {
		var r Run
		if readJSON(n, &r) != nil || r.over() || e.active[r.ID] != nil {
			continue
		}
		r.Status, r.Error, r.Ended = Interrupted, "Devtil was closed while this ran", stamp(time.Now())
		for i := range r.Steps {
			if s := &r.Steps[i]; s.Status == Running || s.Status == Pending || s.Status == Waiting {
				s.Status = Interrupted
			}
		}
		e.persist(&r)
		e.release(&target{repo: r.Repo, dir: filepath.Join(e.dir, "worktrees", r.ID), owned: r.Repo != ""})
	}
	left, _ := filepath.Glob(filepath.Join(e.dir, "step-*"))
	for _, d := range left {
		os.RemoveAll(d)
	}
	return true
}

// tick starts what is due.
func (e *Engine) tick(now time.Time) {
	e.mu.Lock()
	if e.settings.Paused || e.stopping {
		e.mu.Unlock()
		return
	}
	due := []Flow{}
	for _, f := range e.flows {
		if !f.Enabled {
			continue
		}
		next, ok := e.state.Next[f.ID]
		if !ok || next.IsZero() {
			e.state.Next[f.ID] = f.next(now)
			continue
		}
		if !now.Before(next) {
			due = append(due, f)
			e.state.Next[f.ID] = f.next(now)
		}
	}
	if len(due) > 0 {
		e.saveState()
	}
	e.mu.Unlock()
	for _, f := range due {
		if f.Trigger.Kind == PRs {
			go e.poll(f)
			continue
		}
		if e.busy(f.ID, nil) {
			e.note(f.ID, "Skipped once: the run before it was still going")
			continue
		}
		if !e.take(f, now) {
			continue
		}
		if _, err := e.Start(f.ID, "schedule", "", "", nil); err != nil {
			e.note(f.ID, err.Error())
		}
	}
}

// take counts an automatic run against the day's limit.
func (e *Engine) take(f Flow, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if day := now.Format(time.DateOnly); e.state.Day != day {
		e.state.Day, e.state.Count = day, map[string]int{}
	}
	if err := e.overLimit(now); err != nil {
		e.state.Errors[f.ID] = "Not started: " + err.Error()
		e.saveState()
		return false
	}
	if e.state.Count[f.ID] >= f.MaxPerDay {
		e.state.Errors[f.ID] = "Reached today's limit of " + strconv.Itoa(f.MaxPerDay) + " runs"
		e.saveState()
		return false
	}
	e.state.Count[f.ID]++
	delete(e.state.Errors, f.ID)
	e.saveState()
	return true
}

func (e *Engine) note(id, msg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state.Errors[id] == msg {
		return
	}
	if msg == "" {
		delete(e.state.Errors, id)
	} else {
		e.state.Errors[id] = msg
	}
	e.saveState()
}

// busy reports whether the workflow is running, on this pull request if one
// is given.
func (e *Engine) busy(flow string, pr *PR) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, a := range e.active {
		if a.run.FlowID == flow && (pr == nil || (a.run.PR != nil && a.run.PR.Number == pr.Number)) {
			return true
		}
	}
	return false
}

// poll looks for pull requests that are new or have new commits.
func (e *Engine) poll(f Flow) {
	e.polling.Lock()
	defer e.polling.Unlock()
	ctx := context.Background()
	repo, err := e.repoOf(f)
	var list []PR
	if err == nil {
		list, err = e.PRs(ctx, repo)
	}
	if err != nil {
		e.note(f.ID, err.Error())
		return
	}
	e.mu.Lock()
	seen, known := e.state.Seen[f.ID]
	open := map[string]string{}
	todo := []PR{}
	for _, p := range list {
		n := strconv.Itoa(p.Number)
		if (p.Draft && !f.Trigger.Drafts) || (p.Fork && !f.Trigger.Forks) || (f.Trigger.Base != "" && p.Base != f.Trigger.Base) {
			continue
		}
		switch {
		case !known:
			open[n] = p.Commit // open before the watch began: not ours to review
		case seen[n] == p.Commit:
			open[n] = p.Commit
		default:
			if old, ok := seen[n]; ok {
				open[n] = old
			}
			todo = append(todo, p)
		}
	}
	gone := []string{}
	for n := range seen {
		if _, ok := open[n]; !ok && len(list) < maxPRs {
			still := false
			for _, p := range list {
				still = still || strconv.Itoa(p.Number) == n
			}
			if !still {
				gone = append(gone, n)
			}
		}
	}
	e.state.Seen[f.ID] = open
	e.saveState()
	e.mu.Unlock()
	e.note(f.ID, "")
	for _, p := range todo {
		if e.busy(f.ID, &p) {
			continue // looked at again next time, with whatever is newest then
		}
		if !e.take(f, time.Now()) {
			return
		}
		if _, err := e.Start(f.ID, "pr", "", "", &p); err != nil {
			e.note(f.ID, err.Error())
			return
		}
		e.mu.Lock()
		if m := e.state.Seen[f.ID]; m != nil { // nil if the workflow was changed meanwhile
			m[strconv.Itoa(p.Number)] = p.Commit
		}
		e.saveState()
		e.mu.Unlock()
	}
	for _, n := range gone {
		if _, err := strconv.Atoi(n); err == nil && !strings.HasPrefix(n, "-") {
			e.git(ctx, repo, "update-ref", "-d", "refs/remotes/devtil/pr-"+n)
		}
	}
}

// Stop ends every run and waits for the CLIs to be gone.
func (e *Engine) Stop() {
	e.mu.Lock()
	if e.stopping {
		e.mu.Unlock()
		return
	}
	e.stopping = true
	close(e.quit)
	for _, a := range e.active {
		a.cancel()
	}
	e.mu.Unlock()
	done := make(chan struct{})
	go func() { e.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
	if e.unlock != nil {
		e.unlock()
	}
}
