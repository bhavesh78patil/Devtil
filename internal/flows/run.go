package flows

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bhavesh78patil/devtil/internal/activity"
	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/codegraph"
	"github.com/bhavesh78patil/devtil/internal/logging"
	"github.com/bhavesh78patil/devtil/internal/okf"
)

// States of a run and its steps.
const (
	Pending     = "pending"
	Running     = "running"
	Waiting     = "waiting" // for the developer's approval
	Done        = "done"
	Failed      = "failed"
	Skipped     = "skipped"
	Cancelled   = "cancelled"
	Interrupted = "interrupted"
)

// StepRun is what became of one step.
type StepRun struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Agent   string  `json:"agent,omitempty"`
	CLI     string  `json:"cli,omitempty"`
	Status  string  `json:"status"`
	Started string  `json:"started,omitempty"`
	Ended   string  `json:"ended,omitempty"`
	Output  string  `json:"output,omitempty"`
	Error   string  `json:"error,omitempty"`
	Note    string  `json:"note,omitempty"`
	Cost    float64 `json:"cost,omitempty"`
	// Estimated says that part of Cost is what the developer lets a call
	// count for, because the CLI does not tell.
	Estimated bool `json:"estimated,omitempty"`
	// Checks are what Devtil ran itself, over all tries.
	Checks []CheckRun `json:"checks,omitempty"`
	// Key says what the step was told to do. Kept is one taken over from the
	// run this one retries.
	Key  string `json:"key,omitempty"`
	Kept bool   `json:"kept,omitempty"`
}

// Run is one execution of a workflow.
type Run struct {
	ID       string `json:"id"`
	FlowID   string `json:"flowId"`
	FlowName string `json:"flowName"`
	Trigger  string `json:"trigger"` // manual, agent, schedule, pr or retry
	RetryOf  string `json:"retryOf,omitempty"`
	Status   string `json:"status"`
	Created  string `json:"created"`
	Ended    string `json:"ended,omitempty"`

	Workspace string `json:"workspace"`
	Repo      string `json:"repo,omitempty"`
	PR        *PR    `json:"pr,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Commit    string `json:"commit,omitempty"`
	// WorkBranch holds what the run changed, if anything.
	WorkBranch string `json:"workBranch,omitempty"`
	Input      string `json:"input,omitempty"`
	Posted     bool   `json:"posted,omitempty"`
	// PostedComments are the review comments this run put on the pull
	// request, so that the next one does not repeat them.
	PostedComments []string `json:"postedComments,omitempty"`
	// Tickets were read for this run; NoTicket says why one was not.
	Tickets  []Ticket  `json:"tickets,omitempty"`
	NoTicket string    `json:"noTicket,omitempty"`
	Error    string    `json:"error,omitempty"`
	Steps    []StepRun `json:"steps"`
}

func (r *Run) over() bool { return r.Status != Running && r.Status != Waiting && r.Status != Pending }

// Scope is what a step's own MCP endpoint is bound to.
type Scope struct {
	Run       string
	Agent     string
	Name      string // who comments are from when there is no agent
	Workspace string
	Branch    string
	Base      string // what the branch merges into
	AllTools  bool   // include tools that change things
	NoMemory  bool   // may recall but not remember
	Note      string // added to the note of a comment it resolves
}

type active struct {
	run    *Run
	flow   Flow
	cancel context.CancelFunc
	gates  map[string]chan bool
}

// Engine owns the workflows and runs them.
type Engine struct {
	dir     string
	noHooks string
	code    *codegraph.Store
	bundle  func() (*okf.Bundle, error)
	// endpoint opens an MCP address for one step; the function closes it. An
	// empty address means Devtil's MCP server is switched off.
	endpoint func(Scope) (string, func())
	// Mask, if set, takes credentials out of what goes to a CLI, and so to
	// its provider, or onto a pull request. Set before anything runs.
	Mask func(string) string
	// Activity, if set, records what runs. Set before anything runs.
	Activity *activity.Log

	mu       sync.Mutex
	flows    []Flow
	settings Settings
	state    schedState
	spend    map[string]Spend // by day
	notices  []Notice
	seq      int64
	noticed  chan struct{} // closed when there is a new one

	active   map[string]*active
	sem      chan struct{}
	stopping bool

	owner    bool // this process holds the schedule
	unlock   func()
	polling  sync.Mutex
	versions sync.Map
	wg       sync.WaitGroup
	quit     chan struct{}
}

// New opens the engine on a data directory. Nothing runs until Start or Run.
func New(dir string, code *codegraph.Store, bundle func() (*okf.Bundle, error), endpoint func(Scope) (string, func())) (*Engine, error) {
	dir, err := filepath.Abs(dir) // git and the CLIs run in other folders
	if err != nil {
		return nil, err
	}
	e := &Engine{dir: dir, code: code, bundle: bundle, endpoint: endpoint, active: map[string]*active{}, noticed: make(chan struct{}), quit: make(chan struct{})}
	e.noHooks = filepath.Join(dir, "no-hooks")
	if err := os.MkdirAll(e.noHooks, 0o700); err != nil {
		return nil, err
	}
	for p, v := range map[string]any{"flows.json": &e.flows, "settings.json": &e.settings, "schedule.json": &e.state, "spend.json": &e.spend} {
		if err := readJSON(filepath.Join(dir, p), v); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	if err := e.settings.normalize(); err != nil {
		return nil, err
	}
	e.state.init()
	if e.spend == nil {
		e.spend = map[string]Spend{}
	}
	e.sem = make(chan struct{}, e.settings.MaxParallel)
	return e, nil
}

// Settings returns the current settings.
func (e *Engine) Settings() Settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings
}

// SaveSettings replaces the settings.
func (e *Engine) SaveSettings(s Settings) error {
	if err := s.normalize(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := writeJSON(filepath.Join(e.dir, "settings.json"), s); err != nil {
		return err
	}
	if s.MaxParallel != e.settings.MaxParallel {
		e.sem = make(chan struct{}, s.MaxParallel) // steps already running keep their old slot
	}
	e.settings = s
	return nil
}

// Flows lists the workflows.
func (e *Engine) Flows() []Flow {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Flow{}, e.flows...)
}

// Flow finds one by id.
func (e *Engine) Flow(id string) (Flow, error) {
	for _, f := range e.Flows() {
		if f.ID == id {
			return f, nil
		}
	}
	return Flow{}, fmt.Errorf("no workflow %q", id)
}

// Save creates a workflow (empty ID) or replaces one.
func (e *Engine) Save(f Flow) (Flow, error) {
	if err := f.Normalize(); err != nil {
		return f, err
	}
	w, _, err := e.code.Find(f.Workspace)
	if err != nil {
		return f, err
	}
	f.Workspace = w.ID
	if _, err := e.repoOf(f); err != nil {
		return f, err
	}
	known := map[string]tool{}
	for _, t := range e.allTools() {
		known[t.id] = t
	}
	b, err := e.bundle()
	if err != nil {
		return f, err
	}
	for _, s := range f.Steps {
		if s.Agent != "" {
			if _, err := agents.Get(b, s.Agent); err != nil {
				return f, fmt.Errorf("step %q: there is no agent %q", s.Name, s.Agent)
			}
		}
		id := s.CLI
		if id == "" {
			id = f.CLI
		}
		if id == "" {
			continue
		}
		t, ok := known[id]
		if !ok {
			return f, fmt.Errorf("unknown CLI %q", id)
		}
		if s.Access == Edit && !t.edits {
			return f, fmt.Errorf("step %q edits, and %s is only used for reading", s.Name, t.label)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	list := append([]Flow{}, e.flows...)
	at := -1
	for i := range list {
		if f.ID != "" && list[i].ID == f.ID {
			at = i
		}
	}
	if f.ID != "" && at < 0 {
		return f, fmt.Errorf("no workflow %q", f.ID)
	}
	if at < 0 {
		base := okf.Slug(f.Name)
		if len(base) > 40 {
			base = strings.Trim(base[:40], "-")
		}
		if base == "" {
			base = "workflow"
		}
		f.ID = base
		for n := 2; ; n++ {
			taken := false
			for _, x := range list {
				taken = taken || x.ID == f.ID
			}
			if !taken {
				break
			}
			f.ID = fmt.Sprintf("%s-%d", base, n)
		}
		list = append(list, f)
	} else {
		if t := list[at].Trigger; t.Kind != f.Trigger.Kind || !list[at].Enabled || list[at].Repo != f.Repo || list[at].Workspace != f.Workspace {
			delete(e.state.Seen, f.ID) // a new watch starts from now
		}
		list[at] = f
	}
	if err := writeJSON(filepath.Join(e.dir, "flows.json"), list); err != nil {
		return f, err
	}
	e.flows = list
	e.state.Next[f.ID] = f.next(time.Now())
	if f.Enabled && f.Trigger.Kind == PRs && e.state.Seen[f.ID] == nil {
		e.state.Next[f.ID] = time.Now() // take note of what is open already
	}
	e.saveState()
	return f, nil
}

// Delete removes a workflow. Its past runs stay.
func (e *Engine) Delete(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	list := []Flow{}
	for _, f := range e.flows {
		if f.ID != id {
			list = append(list, f)
		}
	}
	if len(list) == len(e.flows) {
		return fmt.Errorf("no workflow %q", id)
	}
	if err := writeJSON(filepath.Join(e.dir, "flows.json"), list); err != nil {
		return err
	}
	e.flows = list
	e.state.forget(id)
	e.saveState()
	return nil
}

// Start begins a run and returns at once.
func (e *Engine) Start(flowID, trigger, branch, input string, pr *PR) (Run, error) {
	f, err := e.Flow(flowID)
	if err != nil {
		return Run{}, err
	}
	if branch == "" {
		branch = f.Branch
	}
	if branch != "" && !branchOK.MatchString(branch) {
		return Run{}, fmt.Errorf("%q is not a branch name", branch)
	}
	if pr == nil && f.Trigger.Kind == PRs && trigger != "manual" && trigger != "agent" {
		return Run{}, errors.New("this workflow needs a pull request")
	}
	return e.start(f, &Run{Trigger: trigger, Workspace: f.Workspace, Branch: branch, PR: pr, Input: clipText(strings.TrimSpace(input), 20_000)}, nil, nil)
}

// start fills in and begins a run. kept are steps that are done already, and
// first is called before anything runs.
func (e *Engine) start(f Flow, r *Run, first func(), kept map[string]StepRun) (Run, error) {
	id := make([]byte, 3)
	if _, err := rand.Read(id); err != nil {
		return Run{}, err
	}
	now := time.Now()
	r.ID = now.UTC().Format("20060102-150405-") + hex.EncodeToString(id)
	r.FlowID, r.FlowName, r.Status, r.Created = f.ID, f.Name, Running, stamp(now)
	for _, s := range f.Steps {
		st, ok := kept[s.ID]
		if !ok {
			st = StepRun{ID: s.ID, Agent: s.Agent, Status: Pending}
		}
		st.Name, st.Key = s.Name, s.key()
		r.Steps = append(r.Steps, st)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &active{run: r, flow: f, cancel: cancel, gates: map[string]chan bool{}}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping {
		cancel()
		return Run{}, errors.New("Devtil is closing")
	}
	if len(e.active) >= 50 {
		cancel()
		return Run{}, errors.New("too many runs are already going")
	}
	if err := e.overLimit(now); err != nil {
		cancel()
		return Run{}, errors.New(err.Error() + ". Raise it under CLIs & connections to go on")
	}
	if first != nil {
		first()
	}
	e.active[r.ID] = a
	e.persist(r)
	e.record(r, f.Name, "started a run", "by: "+r.Trigger, nil)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		e.execute(ctx, a)
	}()
	return copyRun(r), nil
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// record notes something a run did.
func (e *Engine) record(r *Run, who, what, args string, err error) {
	x := activity.Entry{Via: "workflow", Who: who, What: what, On: r.Workspace, Args: e.mask(args), Run: r.ID}
	if err != nil {
		x.Outcome, x.Detail = activity.Error, e.mask(err.Error())
	}
	e.Activity.Add(x)
}

func (e *Engine) mask(s string) string {
	s = codegraph.MaskSecrets(s)
	if e.Mask != nil {
		s = e.Mask(s)
	}
	return s
}

func copyRun(r *Run) Run {
	c := *r
	c.Steps = append([]StepRun{}, r.Steps...)
	return c
}

func (e *Engine) runDir() string { return filepath.Join(e.dir, "runs") }

// persist writes a run; the caller holds mu.
func (e *Engine) persist(r *Run) {
	if err := writeJSON(filepath.Join(e.runDir(), r.ID+".json"), r); err != nil {
		logging.Logf("flows: could not save run %s: %v", r.ID, err)
	}
}

// update changes a run under the lock and saves it.
func (e *Engine) update(a *active, fn func(r *Run)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	fn(a.run)
	if !a.run.over() {
		a.run.Status = Running
		waiting, running := false, false
		for _, s := range a.run.Steps {
			waiting = waiting || s.Status == Waiting
			running = running || s.Status == Running
		}
		if waiting && !running {
			a.run.Status = Waiting
		}
	}
	e.persist(a.run)
}

func (e *Engine) execute(ctx context.Context, a *active) {
	r, f := a.run, a.flow
	logging.Logf("flows: run %s of %s started (%s)", r.ID, f.ID, r.Trigger)
	t, err := e.prepare(ctx, r, f)
	if err != nil {
		e.release(t)
		e.finish(a, err)
		return
	}
	e.update(a, func(r *Run) { r.Repo, r.Branch, r.Commit = t.repo, t.branch, t.commit })

	x := &execution{e: e, a: a, t: t, branch: t.branch}
	if t.changed { // by the run this one goes on from
		x.branch, t.base = t.work, t.commit
	}
	done := map[string]chan struct{}{}
	for _, s := range f.Steps {
		done[s.ID] = make(chan struct{})
	}
	var wg sync.WaitGroup
	for i, s := range f.Steps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done[s.ID])
			for _, d := range s.After {
				<-done[d]
			}
			x.step(ctx, i, s)
		}()
	}
	wg.Wait()
	if t.work != "" {
		e.release(t)
		e.update(a, func(r *Run) { r.WorkBranch = t.work })
	} else {
		e.release(t)
	}
	if ctx.Err() == nil && f.PostToPR && r.PR != nil {
		err := e.post(ctx, x)
		e.record(r, f.Name, "posted on a pull request", r.PR.URL, err)
		if err != nil {
			e.finish(a, fmt.Errorf("the review was not posted: %w", err))
			return
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	e.finish(a, err)
}

func (e *Engine) finish(a *active, err error) {
	e.update(a, func(r *Run) {
		r.Ended, r.Status = stamp(time.Now()), Done
		for i := range r.Steps {
			s := &r.Steps[i]
			if s.Status == Pending || s.Status == Waiting {
				s.Status = Skipped
			}
			if s.Status == Failed {
				r.Status = Failed
			}
		}
		switch {
		case errors.Is(err, context.Canceled):
			r.Status = Cancelled
			if e.stopping {
				r.Status, r.Error = Interrupted, "Devtil was closed while this ran"
			}
		case err != nil:
			r.Status, r.Error = Failed, err.Error()
		}
		e.ended(r)
	})
	e.mu.Lock()
	delete(e.active, a.run.ID)
	e.mu.Unlock()
	logging.Logf("flows: run %s ended: %s", a.run.ID, a.run.Status)
	if err == nil && a.run.Status == Failed {
		err = errors.New("a step failed")
	}
	e.record(a.run, a.flow.Name, "ended a run", "status: "+a.run.Status, err)
	e.prune()
}

// execution is the shared state of a run's steps.
type execution struct {
	e *Engine
	a *active
	t *target
	// files is held by one editing step, or by any number that read.
	files sync.RWMutex
	// what every step is told alike, worked out when the first one asks
	known    sync.Mutex
	purpose  *string
	rules    *string
	impacted map[string]string // by branch
	// branch is what reading steps look at: the source, until something has
	// been changed. Guarded by files.
	branch string
}

// base is the branch the changes are compared with: where a pull request goes,
// or for a fix the branch it started from.
func (x *execution) base() string {
	switch {
	case x.branch == x.t.branch:
		return x.t.baseRef
	case x.t.branch == "HEAD":
		return ""
	}
	return x.t.branch
}

// tell adds what the step asked to be told.
func (x *execution) tell(ctx context.Context, s Step, in *promptInput) {
	x.known.Lock()
	defer x.known.Unlock()
	if s.Ticket {
		if x.purpose == nil {
			p := x.e.purpose(ctx, x.a, x.t)
			x.purpose = &p
		}
		in.purpose = *x.purpose
	}
	if s.Standards {
		if x.rules == nil {
			p := x.e.standards(ctx, x.t)
			x.rules = &p
		}
		in.standards = *x.rules
	}
	if s.Impact {
		if _, ok := x.impacted[x.branch]; !ok {
			x.impacted = map[string]string{x.branch: x.e.impact(x.a.run.Workspace, x.branch, x.base())}
		}
		in.impact = x.impacted[x.branch]
	}
}

func (x *execution) step(ctx context.Context, i int, s Step) {
	e, a := x.e, x.a
	if a.run.Steps[i].Kept {
		return
	}
	set := func(fn func(s *StepRun)) { e.update(a, func(r *Run) { fn(&r.Steps[i]) }) }
	end := func(status, why string) {
		set(func(s *StepRun) { s.Status, s.Error, s.Ended = status, why, stamp(time.Now()) })
	}
	if ctx.Err() != nil {
		end(Cancelled, "")
		return
	}
	prior := []StepRun{}
	e.mu.Lock()
	for _, d := range s.After {
		for _, p := range a.run.Steps {
			if p.ID == d {
				prior = append(prior, p)
			}
		}
	}
	e.mu.Unlock()
	for _, p := range prior {
		if p.Status != Done && !s.Always {
			// a step skipped for having nothing to do does not hold up the rest
			if p.Status == Skipped && p.Note != "" {
				continue
			}
			end(Skipped, fmt.Sprintf("%s did not finish", p.Name))
			return
		}
	}
	if s.IfOpen {
		x.files.RLock()
		n, err := e.openComments(a.run.Workspace, x.branch)
		x.files.RUnlock()
		if err != nil {
			end(Failed, err.Error())
			return
		}
		if n == 0 {
			set(func(s *StepRun) {
				s.Status, s.Note, s.Ended = Skipped, "No open must or should comments, so there was nothing to do.", stamp(time.Now())
			})
			return
		}
	}
	if s.Approve {
		gate := make(chan bool, 1)
		e.mu.Lock()
		a.gates[s.ID] = gate
		e.mu.Unlock()
		set(func(st *StepRun) {
			st.Status = Waiting
			e.notify(a.run, Waiting, "needs your approval", "Before the step "+s.Name)
		})
		select {
		case ok := <-gate:
			if !ok {
				end(Skipped, "You declined it")
				return
			}
		case <-ctx.Done():
			end(Cancelled, "")
			return
		}
		set(func(s *StepRun) { s.Status = Pending })
	}
	if s.Access == Edit || len(s.Checks) > 0 { // a check may write, too
		x.files.Lock()
		defer x.files.Unlock()
	} else {
		x.files.RLock()
		defer x.files.RUnlock()
	}
	e.mu.Lock()
	sem := e.sem
	e.mu.Unlock()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		end(Cancelled, "")
		return
	}
	set(func(s *StepRun) { s.Status, s.Started = Running, stamp(time.Now()) })
	res, note, err := x.call(ctx, i, s, prior)
	set(func(st *StepRun) {
		st.Output, st.Note, st.Ended = clipText(res.text, maxAnswer), note, stamp(time.Now())
		switch {
		case errors.Is(err, context.Canceled):
			st.Status = Cancelled
		case err != nil:
			st.Status, st.Error = Failed, err.Error()
		default:
			st.Status = Done
		}
	})
}

func (x *execution) call(ctx context.Context, i int, s Step, prior []StepRun) (res result, note string, err error) {
	e, r := x.e, x.a.run
	logDir := filepath.Join(e.runDir(), r.ID)
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return res, "", err
	}
	var log io.Writer = io.Discard
	if f, ferr := os.OpenFile(filepath.Join(logDir, s.ID+".log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); ferr == nil {
		defer f.Close()
		log = f
	}
	if s.onlyChecks() {
		return x.runChecks(ctx, i, s, log)
	}
	id := s.CLI
	if id == "" {
		id = x.a.flow.CLI
	}
	t, bin, err := e.pick(id)
	if err != nil {
		return res, "", err
	}
	if s.Access == Edit && !t.edits {
		return res, "", fmt.Errorf("%s is only used for reading", t.label)
	}
	e.update(x.a, func(r *Run) { r.Steps[i].CLI = t.label })
	b, err := e.bundle()
	if err != nil {
		return res, "", err
	}
	var ag *agents.Agent
	if s.Agent != "" {
		if ag, err = agents.Get(b, s.Agent); err != nil {
			return res, "", err
		}
	}
	fork := r.PR != nil && r.PR.Fork
	url := ""
	if t.mcp {
		sc := Scope{Run: r.ID, Agent: s.Agent, Name: s.Name, Workspace: r.Workspace, Branch: x.branch, Base: x.base(), AllTools: s.AllTools, NoMemory: fork}
		if x.t.work != "" {
			sc.Note = "on branch " + x.t.work
		}
		var closeIt func()
		url, closeIt = e.endpoint(sc)
		defer closeIt()
	}
	tmp, err := os.MkdirTemp(e.dir, "step-")
	if err != nil {
		return res, "", err
	}
	defer os.RemoveAll(tmp)
	in := promptInput{project: e.code.Project(r.Workspace), run: r, step: s, agent: ag, bundle: b, t: x.t, branch: x.branch, mcp: url != "", prior: prior}
	if s.Diff {
		in.diff = e.diff(ctx, x.t)
	}
	in.base = x.base()
	x.tell(ctx, s, &in)
	c := call{dir: x.t.dir, tmp: tmp, prompt: e.mask(buildPrompt(in)), model: s.Model, edit: s.Access == Edit, commands: s.Commands, mcp: url}
	notes := []string{}
	if s.MustFail && !fork {
		n, err := x.before(ctx, i, s, log)
		if err != nil {
			return res, "", err
		}
		if n != "" {
			notes = append(notes, n)
		}
	}
	res, err = x.ask(ctx, i, s, t, bin, c, "access: "+s.Access, log)
	keep := func() {
		// also after a failure or a stop: half a change on a branch can be
		// looked at, one in a deleted folder is lost
		changed, cerr := e.commit(context.WithoutCancel(ctx), x.t, s.Name+" (Devtil workflow "+x.a.flow.Name+")")
		if cerr != nil && err == nil {
			err = cerr
		}
		if changed {
			if x.branch != x.t.work {
				x.branch, x.t.base = x.t.work, x.t.commit
			}
			x.known.Lock()
			x.impacted = nil
			x.known.Unlock()
			e.update(x.a, func(r *Run) { r.WorkBranch = x.t.work }) // known also if Devtil is closed now
			if n := "Changes are on " + x.t.work + "."; !slices.Contains(notes, n) {
				notes = append(notes, n)
			}
		} else if cerr == nil && !slices.ContainsFunc(notes, func(n string) bool { return strings.HasPrefix(n, "Changes are on ") }) && !slices.Contains(notes, "It changed no files.") {
			notes = append(notes, "It changed no files.")
		}
	}
	if s.Access == Edit && x.t.owned {
		keep()
	}
	switch {
	case len(s.Checks) == 0 || err != nil:
	case fork:
		notes = append(notes, "The checks were not run, because this would run code from somebody's fork on your computer.")
	default:
		prompt := c.prompt
		for try := 1; ; try++ {
			bad, cerr := x.checks(ctx, i, s, try, log)
			if cerr != nil {
				err = cerr
				break
			}
			if bad == nil {
				n := "All checks passed"
				if s.MustFail {
					n = "The new test fails, as it should"
				}
				if try > 1 {
					n += fmt.Sprintf(", after %d tries", try)
				}
				n += "."
				notes = append(notes, n)
				break
			}
			if try > s.Tries {
				err = fmt.Errorf("%s still fails after %d tries", bad.Command, try)
				if try == 1 {
					err = fmt.Errorf("%s fails", bad.Command)
				}
				if bad.MustFail {
					err = fmt.Errorf("%s still passes after %d tries, so no test shows the problem", bad.Command, try)
				}
				break
			}
			before := x.head(ctx)
			fmt.Fprintf(log, "\n--- %s failed, try %d ---\n", bad.Command, try+1)
			c.prompt = prompt + "\n\n" + e.mask(failure(r.ID, bad, s.Tries-try))
			next, ierr := x.ask(ctx, i, s, t, bin, c, fmt.Sprintf("access: %s · try: %d", s.Access, try+1), log)
			if next.text == "" {
				next.text = res.text
			}
			res, err = next, ierr
			keep()
			if err == nil && x.head(ctx) == before {
				err = fmt.Errorf("%s fails, and the agent changed nothing about it", bad.Command)
				if bad.MustFail {
					err = fmt.Errorf("%s passes, and the agent changed nothing about it, so no test shows the problem", bad.Command)
				}
			}
			if err != nil {
				break
			}
		}
	}
	if err != nil || url != "" {
		return res, strings.Join(notes, " "), err
	}
	text, rep, rerr := takeReport(res.text)
	res.text = text
	if rerr != nil {
		notes = append(notes, "Its comments could not be filed: "+rerr.Error()+".")
	}
	n, ferr := e.file(r, x.branch, s, ag, b, rep, fork)
	if n != "" {
		notes = append(notes, n)
	}
	return res, strings.Join(notes, " "), ferr
}

// head is the commit the run's copy is at.
func (x *execution) head(ctx context.Context) string {
	out, _ := x.e.git(ctx, x.t.dir, "rev-parse", "HEAD")
	return strings.TrimSpace(out)
}

// file stores the comments and memories of an agent that could not do so
// itself.
func (e *Engine) file(r *Run, branch string, s Step, ag *agents.Agent, b *okf.Bundle, rep report, fork bool) (string, error) {
	notes := []string{}
	if len(rep.Comments) > 0 {
		g, err := e.graph(r.Workspace, branch)
		if err != nil {
			return "", err
		}
		who := s.Name
		if ag != nil {
			who = ag.Name
		}
		list := rep.Comments[:min(len(rep.Comments), 100)]
		out, err := e.code.AddComments(g, who, list)
		if err != nil {
			return "", err
		}
		kept, why := 0, ""
		for _, o := range out {
			if o.Rejected == "" {
				kept++
			} else if why == "" {
				why = o.Rejected
			}
		}
		n := fmt.Sprintf("%d of %d comments filed.", kept, len(rep.Comments))
		if why != "" {
			n += " One was refused because " + why + "."
		}
		notes = append(notes, n)
	}
	if ag != nil && ag.Memory && !fork {
		for _, m := range rep.Memories[:min(len(rep.Memories), 10)] {
			opt := agents.RememberOptions{Title: e.mask(m.Title), Body: e.mask(m.Body), Shared: m.Shared, Project: e.code.Project(r.Workspace)}
			if _, err := agents.Remember(b, ag, opt, "agent:"+ag.Slug); err != nil {
				notes = append(notes, "A memory was not saved: "+err.Error()+".")
			}
		}
	}
	return strings.Join(notes, " "), nil
}

func (e *Engine) graph(ws, branch string) (*codegraph.Graph, error) {
	w, _, err := e.code.Find(ws)
	if err != nil {
		return nil, err
	}
	if branch == "HEAD" {
		branch = ""
	}
	return e.code.Graph(w, branch, false)
}

func (e *Engine) openComments(ws, branch string) (int, error) {
	g, err := e.graph(ws, branch)
	if err != nil {
		return 0, err
	}
	list, _, err := e.code.Comments(g, codegraph.CommentFilter{})
	n := 0
	for _, c := range list {
		if c.Severity == "must" || c.Severity == "should" {
			n++
		}
	}
	return n, err
}

// Cancel stops a run and the CLIs it started.
func (e *Engine) Cancel(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.active[id]
	if a == nil {
		return errors.New("that run is not going")
	}
	a.cancel()
	return nil
}

// Decide answers a step that waits for approval.
func (e *Engine) Decide(run, step string, ok bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.active[run]
	if a == nil || a.gates[step] == nil {
		return errors.New("nothing is waiting for approval there")
	}
	a.gates[step] <- ok
	e.record(a.run, "you", map[bool]string{true: "approved a step", false: "declined a step"}[ok], "step: "+step, nil)
	delete(a.gates, step)
	return nil
}

// Runs lists runs, newest first, without what the steps said.
func (e *Engine) Runs(flow string, limit int) []Run {
	names, _ := filepath.Glob(filepath.Join(e.runDir(), "*.json"))
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	out := []Run{}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range names {
		if len(out) == limit {
			break
		}
		var r Run
		if readJSON(n, &r) != nil || (flow != "" && r.FlowID != flow) {
			continue
		}
		for i := range r.Steps {
			r.Steps[i].Output = ""
		}
		out = append(out, r)
	}
	return out
}

// Run returns one run in full, with the end of each step's log.
func (e *Engine) Run(id string) (Run, map[string]string, error) {
	var r Run
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return r, nil, errors.New("no such run")
	}
	e.mu.Lock()
	err := readJSON(filepath.Join(e.runDir(), id+".json"), &r)
	e.mu.Unlock()
	if err != nil {
		return r, nil, errors.New("no such run")
	}
	logs := map[string]string{}
	for _, s := range r.Steps {
		f, err := os.Open(filepath.Join(e.runDir(), id, s.ID+".log"))
		if err != nil {
			continue
		}
		if fi, err := f.Stat(); err == nil && fi.Size() > 40_000 {
			f.Seek(-40_000, io.SeekEnd)
		}
		data, _ := io.ReadAll(f)
		f.Close()
		logs[s.ID] = strings.ToValidUTF8(string(data), "")
	}
	return r, logs, nil
}

const keepRuns = 200

func (e *Engine) prune() {
	names, _ := filepath.Glob(filepath.Join(e.runDir(), "*.json"))
	sort.Strings(names)
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range names[:max(0, len(names)-keepRuns)] {
		id := strings.TrimSuffix(filepath.Base(n), ".json")
		if e.active[id] == nil {
			os.Remove(n)
			os.RemoveAll(filepath.Join(e.runDir(), id))
		}
	}
}
