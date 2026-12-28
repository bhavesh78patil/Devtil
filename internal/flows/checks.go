package flows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Checks are commands Devtil runs itself, such as the tests, so that whether a
// change works is a fact and not something an agent says. After an editing step
// they run on what the agent changed; if one fails, the agent gets its output
// and another try, a limited number of times. A step that has nothing but
// checks runs them on the branch as it is.

const (
	defaultTries = 2
	maxTries     = 5
	maxCheckText = 12_000
)

// CheckRun is one check, as it went.
type CheckRun struct {
	Command string `json:"command"`
	OK      bool   `json:"ok"`
	Seconds int    `json:"seconds"`
	Try     int    `json:"try"`              // 0 is before the step began
	Output  string `json:"output,omitempty"` // only of one that failed
	// MustFail: this one was meant to fail, and OK says that it did.
	MustFail bool `json:"mustFail,omitempty"`

	noProof string // why its failure says nothing about the code
}

// onlyChecks is a step without an agent: Devtil does all of it.
func (s Step) onlyChecks() bool {
	return s.Agent == "" && strings.TrimSpace(s.Task) == "" && len(s.Checks) > 0
}

// errCannotCheck is a check that could not even start. Asking an agent to fix
// that would only make it work around it.
var errCannotCheck = errors.New("the check could not be started")

// check runs one command in the run's copy, without a shell.
func (e *Engine) check(ctx context.Context, dir, command string, limit time.Duration, log io.Writer) (CheckRun, error) {
	c := CheckRun{Command: command}
	f := strings.Fields(command)
	bin := ""
	if strings.ContainsAny(f[0], `/\`) && !filepath.IsAbs(f[0]) {
		if p := filepath.Join(dir, filepath.FromSlash(f[0])); filepath.IsLocal(filepath.FromSlash(f[0])) {
			bin, _ = exec.LookPath(p) // a script of the project's own, like ./gradlew
		}
	} else {
		bin = lookPath(f[0])
	}
	if bin == "" {
		return c, fmt.Errorf("%w: %s was not found on this computer or in the project", errCannotCheck, f[0])
	}
	fmt.Fprintf(log, "\n$ %s\n", command)
	var out tail
	out.max = maxCheckText
	cmd := exec.Command(bin, f[1:]...)
	cmd.Dir = dir
	cmd.Env = append(cleanEnv(), "CI=1") // no watch modes, no questions
	both := io.MultiWriter(&capped{w: log, left: maxLog}, &out)
	cmd.Stdout, cmd.Stderr = both, both
	start := time.Now()
	stop, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := runGroup(stop, cmd)
	c.Seconds = int(time.Since(start).Round(time.Second).Seconds())
	if ctx.Err() != nil {
		return c, ctx.Err()
	}
	c.OK = err == nil
	if !c.OK {
		c.Output = strings.ToValidUTF8(ansi.ReplaceAllString(out.String(), ""), "")
		var exit *exec.ExitError
		if errors.As(err, &exit) && (exit.ExitCode() == 126 || exit.ExitCode() == 127) {
			c.noProof = "a program it needs was not found"
		}
		if stop.Err() != nil {
			c.noProof = fmt.Sprintf("it was stopped after %s", limit)
			c.Output += fmt.Sprintf("\n(stopped after %s)", limit)
		} else {
			c.Output += "\n(" + err.Error() + ")"
		}
		c.Output = e.mask(strings.TrimSpace(c.Output))
	}
	return c, nil
}

// before makes sure that the last check of a step that must make it fail passes
// without the step. Tests that were red already would "prove" anything.
func (x *execution) before(ctx context.Context, i int, s Step, log io.Writer) (string, error) {
	if x.head(ctx) != x.t.commit {
		return "The tests were not run before this step, because the branch already had changes from this run.", nil
	}
	plain := s
	plain.MustFail = false
	bad, err := x.checks(ctx, i, plain, 0, log)
	if err == nil && bad != nil {
		err = fmt.Errorf("%s already fails before this step, so a failure after it would prove nothing: get it to pass first, or give a narrower command", bad.Command)
	}
	return "", err
}

// checks runs a step's checks in order, up to the first that does not go as it
// should.
func (x *execution) checks(ctx context.Context, i int, s Step, try int, log io.Writer) (*CheckRun, error) {
	if !x.t.owned {
		return nil, errors.New("checks only run in a copy of the repository")
	}
	defer x.e.clean(context.WithoutCancel(ctx), x.t)
	for n, command := range s.Checks {
		c, err := x.e.check(ctx, x.t.dir, command, time.Duration(s.Timeout)*time.Minute, log)
		if err != nil {
			return nil, err
		}
		c.Try = try
		if s.MustFail && n == len(s.Checks)-1 {
			if c.noProof != "" {
				return nil, fmt.Errorf("%s does not show that the test fails: %s", command, c.noProof)
			}
			c.MustFail, c.OK = true, !c.OK
			if !c.OK {
				c.Output = "It passed. It should have failed."
			}
		}
		var failed error
		if !c.OK {
			failed = errors.New("it failed")
			if c.MustFail {
				failed = errors.New("it passed, but had to fail")
			}
		}
		x.e.record(x.a.run, s.Name, "ran a check", command, failed)
		x.e.update(x.a, func(r *Run) { r.Steps[i].Checks = append(r.Steps[i].Checks, c) })
		if !c.OK {
			return &c, nil
		}
	}
	return nil, nil
}

// clean undoes what checks left behind in the run's copy, so that a later step
// does not commit it. Ignored files stay: they are caches and dependencies.
func (e *Engine) clean(ctx context.Context, t *target) {
	if !t.owned || !within(t.dir, filepath.Join(e.dir, "worktrees")) {
		return // never in the developer's own checkout
	}
	e.git(ctx, t.dir, "reset", "--quiet", "--hard", "HEAD")
	e.git(ctx, t.dir, "clean", "-fdq")
	for _, p := range t.strip {
		os.RemoveAll(filepath.Join(t.dir, filepath.FromSlash(p)))
	}
}

func within(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// failure tells an agent what to do about a check that failed.
func failure(id string, c *CheckRun, left int) string {
	if c.MustFail {
		return fmt.Sprintf("# Your test passes, but it has to fail\n\nDevtil committed what you changed so far, which is still in this folder, and ran `%s`. Everything passed. "+
			"So the test does not show the problem, or it is not run at all. Look at what it really exercises, and change it so that it fails because of what is missing or wrong in the code. "+
			"Do not make it fail in any other way, and do not touch the code under test. Tries left after this one: %d.", c.Command, left)
	}
	last := ""
	if left == 0 {
		last = "This is the last try. If you do not see the cause now, do not guess: change nothing, and say what each attempt showed and whether the design is the real problem.\n\n"
	}
	return fmt.Sprintf("# A check failed after your last change\n\nDevtil committed what you changed so far, which is still in this folder, and ran `%s`. It failed. "+
		"Find the cause and fix it. Do not remove, skip or weaken a test or a rule to get past it. If it fails for a reason that has nothing to do with this change, say so and change nothing. Tries left after this one: %d.\n\n%s%s",
		c.Command, left, last, fence("check", id, c.Output))
}

func checkSummary(list []CheckRun) string {
	var b strings.Builder
	for _, c := range list {
		if c.OK && c.MustFail {
			fmt.Fprintf(&b, "- Fails, as it should at this point: `%s` (%ds)\n\n%s\n", c.Command, c.Seconds, codeFence("", c.Output))
		} else if c.OK {
			fmt.Fprintf(&b, "- Passed: `%s` (%ds)\n", c.Command, c.Seconds)
		} else {
			fmt.Fprintf(&b, "- **Failed**: `%s` (%ds)\n\n%s\n", c.Command, c.Seconds, codeFence("", c.Output))
		}
	}
	return strings.TrimSpace(b.String())
}

// runChecks is a step made of checks alone.
func (x *execution) runChecks(ctx context.Context, i int, s Step, log io.Writer) (result, string, error) {
	if pr := x.a.run.PR; pr != nil && pr.Fork {
		return result{text: "The checks were not run: this code is from a fork."}, "Not run, because this would run code from somebody's fork on your computer.", nil
	}
	bad, err := x.checks(ctx, i, s, 1, log)
	if err != nil {
		return result{}, "", err
	}
	x.e.mu.Lock()
	text := checkSummary(x.a.run.Steps[i].Checks)
	x.e.mu.Unlock()
	if bad != nil {
		return result{text: text}, "", fmt.Errorf("%s failed", bad.Command)
	}
	return result{text: text}, "", nil
}

// SuggestChecks proposes checks from what lies at the root of a repository.
func (e *Engine) SuggestChecks(workspace, repo string) ([]string, error) {
	dir, err := e.repoOf(Flow{Workspace: workspace, Repo: repo})
	if err != nil {
		return nil, err
	}
	out := []string{}
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	if has("go.mod") {
		out = append(out, "go build ./...", "go vet ./...", "go test ./...")
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		var p struct {
			Scripts map[string]string `json:"scripts"`
		}
		json.Unmarshal(raw, &p)
		pm, install := "npm", "npm ci"
		switch {
		case has("pnpm-lock.yaml"):
			pm, install = "pnpm", "pnpm install --frozen-lockfile"
		case has("yarn.lock"):
			pm, install = "yarn", "yarn install"
		case !has("package-lock.json"):
			install = "npm install"
		}
		out = append(out, install)
		for _, s := range []string{"lint", "typecheck", "build", "test"} {
			if p.Scripts[s] != "" {
				out = append(out, pm+" run "+s)
			}
		}
	}
	switch {
	case has("mvnw"):
		out = append(out, "./mvnw -q verify")
	case has("pom.xml"):
		out = append(out, "mvn -q verify")
	case has("gradlew"):
		out = append(out, "./gradlew check")
	case has("build.gradle"), has("build.gradle.kts"):
		out = append(out, "gradle check")
	}
	if has("Cargo.toml") {
		out = append(out, "cargo test")
	}
	if has("pyproject.toml") || has("pytest.ini") || has("setup.py") || has("requirements.txt") {
		out = append(out, "python3 -m pytest")
	}
	return out, nil
}
