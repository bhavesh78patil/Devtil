// Package flows runs agents by calling the coding CLIs already installed on
// the machine (Claude Code, Codex, Gemini, Copilot, Cursor, Devin, OpenCode or
// one the developer adds) and strings them together: steps in order or side by
// side, on demand, on a schedule or when a pull request changes.
//
// These runs happen while nobody is watching, so the rules are strict:
//
//   - only the developer defines workflows. No agent can create or change one.
//   - a step only reads unless it was told it may edit, and edits happen in a
//     worktree of their own, on a new branch that is never pushed.
//   - a CLI is started with the few environment variables it needs, not with
//     everything Devtil can see, and never with a flag that skips permissions.
//   - Devtil only ever stops the processes it started itself.
package flows

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/bhavesh78patil/devtil/internal/okf"
)

// Trigger kinds.
const (
	Manual   = "manual"
	Interval = "interval"
	Daily    = "daily"
	PRs      = "pr"
)

// Access levels of a step.
const (
	Read = "read"
	Edit = "edit"
)

// Trigger says when a workflow starts by itself.
type Trigger struct {
	Kind  string `json:"kind"`
	Every int    `json:"every,omitempty"` // minutes, for interval and pr
	At    string `json:"at,omitempty"`    // HH:MM local time, for daily
	Days  []int  `json:"days,omitempty"`  // 0 is Sunday; empty is every day
	// Base limits pr to pull requests into one branch.
	Base   string `json:"base,omitempty"`
	Drafts bool   `json:"drafts,omitempty"`
	// Forks also takes pull requests from other people's copies of the
	// repository. Off by default: anyone can open one, and its text and code
	// reach the agent.
	Forks bool `json:"forks,omitempty"`
}

// Step is one agent doing one job.
type Step struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Agent  string   `json:"agent,omitempty"` // slug; empty is a plain step
	Task   string   `json:"task,omitempty"`
	CLI    string   `json:"cli,omitempty"`   // empty is the workflow's
	Model  string   `json:"model,omitempty"` // empty is the CLI's default
	After  []string `json:"after,omitempty"`
	Access string   `json:"access"`
	// Commands the step may run without being asked, e.g. "go test". Only
	// for steps that edit.
	Commands []string `json:"commands,omitempty"`
	// Checks are commands Devtil runs after the step has edited, or all there
	// is to a step without an agent and task. Tries is how often the agent
	// may have another go at what fails; negative is not at all.
	Checks []string `json:"checks,omitempty"`
	Tries  int      `json:"tries,omitempty"`
	// MustFail is for a step that writes a test for something not built or
	// fixed yet: its last check has to pass before the step and fail after it.
	MustFail bool `json:"mustFail,omitempty"`
	Diff     bool `json:"diff,omitempty"` // include the branch's changes
	// What else Devtil works out and tells the step.
	Ticket    bool `json:"ticket,omitempty"`    // pull request text, commits, checks and Jira tickets
	Impact    bool `json:"impact,omitempty"`    // the code graph against the target branch
	Standards bool `json:"standards,omitempty"` // the project's written rules
	Approve   bool `json:"approve,omitempty"`   // wait for the developer first
	IfOpen    bool `json:"ifOpen,omitempty"`    // only with open must/should comments
	Always    bool `json:"always,omitempty"`    // run even if an earlier step failed
	AllTools  bool `json:"allTools,omitempty"`  // also the agent's tools that change things
	Timeout   int  `json:"timeout,omitempty"`   // minutes
}

// Flow is a workflow.
type Flow struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
	Workspace   string  `json:"workspace"`        // code workspace id
	Repo        string  `json:"repo,omitempty"`   // path; empty is its first repository
	Branch      string  `json:"branch,omitempty"` // empty is what is checked out
	CLI         string  `json:"cli,omitempty"`    // empty is the first one installed
	Trigger     Trigger `json:"trigger"`
	Enabled     bool    `json:"enabled"` // whether the trigger is live
	MaxPerDay   int     `json:"maxPerDay,omitempty"`
	MaxCost     float64 `json:"maxCost,omitempty"` // dollars per run; 0 takes the one in the settings
	PostToPR    bool    `json:"postToPR,omitempty"`
	Steps       []Step  `json:"steps"`
}

const (
	minEvery       = 5
	defaultTimeout = 20
	defaultPerDay  = 20
	maxSteps       = 20
)

var (
	idOK      = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	branchOK  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./+@#-]*$`)
	commandOK = regexp.MustCompile(`^[A-Za-z0-9_./][A-Za-z0-9_./:@= -]*$`)
	modelOK   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./:@\[\]-]*$`)
)

// forbiddenCommands can never be allowed for an unattended step, whatever a
// workflow says: they reveal the environment, stop processes, run anything at
// all, or publish.
var forbiddenCommands = map[string]bool{
	"env": true, "printenv": true, "set": true, "export": true,
	"kill": true, "pkill": true, "killall": true, "taskkill": true, "xkill": true,
	"sudo": true, "su": true, "doas": true, "sh": true, "bash": true, "zsh": true, "fish": true,
	"cmd": true, "powershell": true, "pwsh": true, "eval": true, "exec": true, "xargs": true,
	"ssh": true, "scp": true, "curl": true, "wget": true, "nc": true, "gh": true,
	"rm": true, "cat": true, "git": true, "kubectl": true, "devtil": true, "security": true, "ps": true,
}

// Normalize fills in defaults and reports what is wrong with a workflow.
func (f *Flow) Normalize() error {
	f.Name = strings.TrimSpace(f.Name)
	if f.Name == "" {
		return errors.New("the workflow needs a name")
	}
	if f.Workspace == "" {
		return errors.New("choose the code workspace it works on")
	}
	if f.Branch != "" && !branchOK.MatchString(f.Branch) {
		return fmt.Errorf("%q is not a branch name", f.Branch)
	}
	t := &f.Trigger
	switch t.Kind {
	case "", Manual:
		t.Kind, f.Enabled = Manual, false
	case Interval, PRs:
		if t.Every == 0 {
			t.Every = map[string]int{Interval: 60, PRs: 10}[t.Kind]
		}
		if t.Every < minEvery {
			return fmt.Errorf("the shortest interval is %d minutes", minEvery)
		}
		if t.Every > 7*24*60 {
			return errors.New("the longest interval is a week")
		}
	case Daily:
		if _, err := time.Parse("15:04", t.At); err != nil {
			return errors.New("the time must look like 09:30")
		}
		for _, d := range t.Days {
			if d < 0 || d > 6 {
				return errors.New("days go from 0 (Sunday) to 6")
			}
		}
	default:
		return fmt.Errorf("unknown trigger %q", t.Kind)
	}
	if t.Base != "" && !branchOK.MatchString(t.Base) {
		return fmt.Errorf("%q is not a branch name", t.Base)
	}
	f.MaxCost = max(f.MaxCost, 0)
	if f.MaxPerDay <= 0 {
		f.MaxPerDay = defaultPerDay
	}
	if len(f.Steps) == 0 {
		return errors.New("add at least one step")
	}
	if len(f.Steps) > maxSteps {
		return fmt.Errorf("a workflow has at most %d steps", maxSteps)
	}
	index := map[string]int{}
	for i := range f.Steps {
		s := &f.Steps[i]
		if !idOK.MatchString(s.ID) || len(s.ID) > 40 {
			return fmt.Errorf("step %d needs an id of small letters, digits and dashes", i+1)
		}
		if _, dup := index[s.ID]; dup {
			return fmt.Errorf("two steps are called %q", s.ID)
		}
		index[s.ID] = i
		if s.Name = strings.TrimSpace(s.Name); s.Name == "" {
			s.Name = s.ID
		}
		if s.Agent == "" && strings.TrimSpace(s.Task) == "" && len(s.Checks) == 0 {
			return fmt.Errorf("step %q needs an agent, a task or checks", s.Name)
		}
		if s.Model != "" && !modelOK.MatchString(s.Model) {
			return fmt.Errorf("%q is not a model name", s.Model)
		}
		if s.Access == "" {
			s.Access = Read
		}
		if s.Access != Read && s.Access != Edit {
			return fmt.Errorf("unknown access %q", s.Access)
		}
		if s.Timeout <= 0 {
			s.Timeout = defaultTimeout
		}
		s.Timeout = min(s.Timeout, 240)
		var err error
		if s.Commands, err = commands(s.Commands); err != nil {
			return err
		}
		if s.Checks, err = commands(s.Checks); err != nil {
			return err
		}
		if s.onlyChecks() {
			s.Access, s.Commands, s.IfOpen = Read, nil, false
		} else if s.Access != Edit && len(s.Commands) > 0 {
			return fmt.Errorf("step %q only reads, so it cannot run commands", s.Name)
		} else if s.Access != Edit && len(s.Checks) > 0 {
			return fmt.Errorf("step %q only reads, so there is nothing of its own to check: give the checks a step without an agent and task", s.Name)
		}
		if s.MustFail && (s.Access != Edit || len(s.Checks) == 0) {
			return fmt.Errorf("step %q has to show that its test fails, so give it the command that runs the tests under Checks", s.Name)
		}
		if s.Tries == 0 && len(s.Checks) > 0 {
			s.Tries = defaultTries
		}
		s.Tries = min(s.Tries, maxTries)
	}
	// every dependency exists, and there is no way round in a circle
	state := map[string]int{}
	var visit func(id string) error
	visit = func(id string) error {
		i, ok := index[id]
		if !ok {
			return fmt.Errorf("there is no step %q to wait for", id)
		}
		if state[id] == 1 {
			return errors.New("the steps wait for each other in a circle")
		}
		if state[id] == 2 {
			return nil
		}
		state[id] = 1
		for _, d := range f.Steps[i].After {
			if err := visit(d); err != nil {
				return err
			}
		}
		state[id] = 2
		return nil
	}
	for _, s := range f.Steps {
		if err := visit(s.ID); err != nil {
			return err
		}
	}
	return nil
}

func commands(list []string) ([]string, error) {
	out := []string{}
	for _, c := range list {
		if c = strings.Join(strings.Fields(c), " "); c == "" {
			continue
		}
		name := strings.ToLower(filepath.Base(strings.Fields(c)[0]))
		if !commandOK.MatchString(c) || forbiddenCommands[strings.TrimSuffix(name, ".exe")] {
			return nil, fmt.Errorf("%q cannot be allowed for an unattended step", c)
		}
		out = append(out, c)
	}
	return out, nil
}

func (f Flow) checks() bool {
	for _, s := range f.Steps {
		if len(s.Checks) > 0 {
			return true
		}
	}
	return false
}

func (f Flow) edits() bool {
	for _, s := range f.Steps {
		if s.Access == Edit {
			return true
		}
	}
	return false
}

// next is when the trigger is due after now; zero for never.
func (f Flow) next(now time.Time) time.Time {
	t := f.Trigger
	if !f.Enabled {
		return time.Time{}
	}
	switch t.Kind {
	case Interval, PRs:
		return now.Add(time.Duration(t.Every) * time.Minute)
	case Daily:
		at, err := time.Parse("15:04", t.At)
		if err != nil {
			return time.Time{}
		}
		for i := 0; i < 9; i++ {
			d := time.Date(now.Year(), now.Month(), now.Day()+i, at.Hour(), at.Minute(), 0, 0, now.Location())
			ok := len(t.Days) == 0
			for _, x := range t.Days {
				ok = ok || int(d.Weekday()) == x
			}
			if ok && d.After(now) {
				return d
			}
		}
	}
	return time.Time{}
}

// CustomCLI is a command the developer added themselves. The prompt goes to
// its standard input, or in place of {prompt}.
type CustomCLI struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Command string `json:"command"`
	// Edits says its steps may be given edit access. Devtil cannot enforce
	// read-only on a command it does not know.
	Edits bool `json:"edits,omitempty"`
}

// Settings apply to every workflow.
type Settings struct {
	Paused      bool              `json:"paused,omitempty"` // no trigger fires
	MaxParallel int               `json:"maxParallel,omitempty"`
	Paths       map[string]string `json:"paths,omitempty"` // CLI id to executable
	Env         []string          `json:"env,omitempty"`   // extra variable names to pass on
	Custom      []CustomCLI       `json:"custom,omitempty"`
	// Spending limits in dollars; 0 is none. CallCost is what a call counts
	// for when its CLI does not say what it cost.
	MaxRunCost   float64 `json:"maxRunCost,omitempty"`
	MaxDayCost   float64 `json:"maxDayCost,omitempty"`
	MaxMonthCost float64 `json:"maxMonthCost,omitempty"`
	CallCost     float64 `json:"callCost,omitempty"`
	Notify       string  `json:"notify,omitempty"` // all, attention or off
}

var envOK = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s *Settings) normalize() error {
	if s.MaxParallel <= 0 {
		s.MaxParallel = 3
	}
	s.MaxParallel = min(s.MaxParallel, 10)
	if s.Notify != NotifyAttention && s.Notify != NotifyOff {
		s.Notify = NotifyAll
	}
	for _, v := range []float64{s.MaxRunCost, s.MaxDayCost, s.MaxMonthCost, s.CallCost} {
		if v < 0 || v > 1e6 {
			return errors.New("a spending limit is a number of dollars, or empty for none")
		}
	}
	for id, p := range s.Paths {
		if p = strings.TrimSpace(p); p == "" {
			delete(s.Paths, id)
		} else if !filepath.IsAbs(p) {
			return fmt.Errorf("give the full path of %s", id)
		} else {
			s.Paths[id] = p
		}
	}
	env := []string{}
	for _, e := range s.Env {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		if !envOK.MatchString(e) {
			return fmt.Errorf("%q is not the name of an environment variable (give the name only, never the value)", e)
		}
		env = append(env, e)
	}
	s.Env = env
	seen := map[string]bool{}
	for i := range s.Custom {
		c := &s.Custom[i]
		if c.ID == "" {
			c.ID = "x-" + okf.Slug(c.Name)
		}
		if !idOK.MatchString(c.ID) || !strings.HasPrefix(c.ID, "x-") || seen[c.ID] {
			return fmt.Errorf("the command %q needs a name of its own", c.Name)
		}
		seen[c.ID] = true
		if w, err := splitCommand(c.Command); err != nil || len(w) == 0 {
			return fmt.Errorf("the command of %q cannot be read", c.Name)
		}
	}
	return nil
}

// splitCommand splits a command line on spaces, honouring quotes. No shell is
// involved, so nothing in it is expanded.
func splitCommand(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	quote, open := rune(0), false
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote, open = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if open || cur.Len() > 0 {
				out = append(out, cur.String())
			}
			cur.Reset()
			open = false
		default:
			cur.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, errors.New("a quote is not closed")
	}
	if open || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out, nil
}

func readJSON(p string, v any) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// writeJSON replaces a file in one go. Runs hold what agents said about the
// developer's code, so only they can read it.
func writeJSON(p string, v any) error {
	data, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}
