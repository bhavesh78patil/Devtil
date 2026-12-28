package flows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bhavesh78patil/devtil/internal/codegraph"
)

// PR is a pull request, in the words of GitHub's gh command.
type PR struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Head   string `json:"headRefName"`
	Commit string `json:"headRefOid"`
	Base   string `json:"baseRefName"`
	Draft  bool   `json:"isDraft"`
	Fork   bool   `json:"isCrossRepository"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	Kind string `json:"kind,omitempty"` // "bitbucket", or empty for GitHub
	At   string `json:"at,omitempty"`   // the repository in Bitbucket's REST API
}

// target is where a run works.
type target struct {
	repo   string // the developer's repository
	dir    string // where the CLIs run: the repository or a worktree
	branch string // what the code graph calls the branch being looked at
	commit string
	base   string // commit the changes are measured from
	// baseRef is the branch it goes into, by the name the code graph uses.
	baseRef string
	work    string // branch created for edits
	owned   bool   // dir is a worktree Devtil made
	changed bool   // work holds an earlier run's changes
	strip   []string
}

// git runs git for Devtil itself. The developer's hooks do not run on
// worktrees they did not ask for.
func (e *Engine) git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=" + e.noHooks, "-c", "core.quotepath=false", "-c", "core.fsmonitor=false"}, args...)...)
	for _, kv := range os.Environ() {
		if n, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(n, "GIT_") || n == "GIT_SSH_COMMAND" || n == "GIT_SSH" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := runGroup(ctx, cmd); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], codegraph.MaskSecrets(clipText(msg, 500)))
	}
	return out.String(), nil
}

func (e *Engine) gh(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	bin := lookPath("gh")
	if bin == "" {
		return "", errors.New("pull requests need a connection: for GitHub install its gh command from cli.github.com and run gh auth login, for your company's Bitbucket connect it under CLIs & connections")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.Command(bin, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, cleanEnv("GH_TOKEN", "GITHUB_TOKEN", "GH_HOST", "GH_CONFIG_DIR", "GH_ENTERPRISE_TOKEN"), strings.NewReader(stdin)
	cmd.Env = append(cmd.Env, "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := runGroup(ctx, cmd); err != nil {
		return "", fmt.Errorf("gh: %s", codegraph.MaskSecrets(clipText(strings.TrimSpace(errb.String()+" "+err.Error()), 500)))
	}
	return out.String(), nil
}

const maxPRs = 100

// PRs lists the open pull requests of a repository.
func (e *Engine) PRs(ctx context.Context, repo string) ([]PR, error) {
	if b, ok := e.bitbucket(); ok {
		at, err := b.find(ctx, e.remotes(ctx, repo))
		if err != nil {
			return nil, err
		}
		if at != "" {
			return b.prs(ctx, at)
		}
	}
	out, err := e.gh(ctx, repo, "", "pr", "list", "--state", "open", "--limit", strconv.Itoa(maxPRs),
		"--json", "number,title,url,headRefName,headRefOid,baseRefName,isDraft,isCrossRepository,author")
	if err != nil {
		return nil, err
	}
	list := []PR{}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("gh: %w", err)
	}
	return list, nil
}

// repoOf resolves the repository a workflow works on. It has to be in a code
// workspace the developer added.
func (e *Engine) repoOf(f Flow) (string, error) {
	w, _, err := e.code.Find(f.Workspace)
	if err != nil {
		return "", err
	}
	repos := e.code.Status(w).Repos
	if len(repos) == 0 {
		return "", errors.New("the workspace has no git repository")
	}
	if f.Repo == "" {
		return repos[0].Path, nil
	}
	for _, r := range repos {
		if r.Path == f.Repo {
			return r.Path, nil
		}
	}
	return "", fmt.Errorf("%s is not in the workspace any more", f.Repo)
}

func prRef(n int) string { return "devtil/pr-" + strconv.Itoa(n) }

// remotes lists a repository's remotes, a name and an address on each line:
// as they are written down, and as git rewrites them (url.insteadOf).
func (e *Engine) remotes(ctx context.Context, repo string) string {
	out := ""
	conf, _ := e.git(ctx, repo, "config", "--get-regexp", `^remote\..*\.url$`)
	for _, l := range strings.Split(conf, "\n") {
		if k, v, ok := strings.Cut(l, " "); ok {
			out += strings.TrimSuffix(strings.TrimPrefix(k, "remote."), ".url") + "\t" + v + "\n"
		}
	}
	v, _ := e.git(ctx, repo, "remote", "-v")
	return out + v
}

// remoteFor finds the remote a pull request belongs to.
func (e *Engine) remoteFor(ctx context.Context, repo string, pr *PR) string {
	url := pr.URL
	out := e.remotes(ctx, repo)
	first := "origin"
	path := ""
	if i := strings.Index(url, "://"); i >= 0 {
		if parts := strings.Split(url[i+3:], "/"); len(parts) >= 3 {
			path = strings.ToLower(parts[1] + "/" + parts[2])
		}
	}
	if f := strings.Split(pr.At, "/"); len(f) == 4 {
		path = strings.ToLower(f[1] + "/" + f[3])
	}
	for i, l := range strings.Split(strings.TrimSpace(out), "\n") {
		p := strings.Fields(l)
		if len(p) < 2 {
			continue
		}
		if i == 0 {
			first = p[0]
		}
		u := strings.TrimSuffix(strings.ToLower(p[1]), ".git")
		if path != "" && (strings.HasSuffix(u, "/"+path) || strings.HasSuffix(u, ":"+path)) {
			return p[0]
		}
	}
	return first
}

// agentConfig is what the CLIs read from a repository and may act on: hooks,
// servers to start, commands to allow. In a pull request that is code from
// whoever opened it, so it is taken out of the worktree before anything runs.
var agentConfig = []string{
	".mcp.json", ".claude", ".codex", ".gemini", ".cursor", ".devin", ".windsurf", ".opencode", "opencode.json", "opencode.jsonc",
	".copilot", ".github/hooks", ".github/copilot", ".github/mcp.json", ".vscode/mcp.json",
}

// fetch brings in a pull request and the branch it goes into.
func (e *Engine) fetch(ctx context.Context, repo, remote string, pr *PR, head, base string) error {
	from := func(ref string) error {
		_, err := e.git(ctx, repo, "fetch", "--no-tags", "--no-recurse-submodules", remote, "+"+ref+":"+head, "+refs/heads/"+pr.Base+":"+base)
		return err
	}
	if pr.Kind != onBitbucket {
		return from(fmt.Sprintf("refs/pull/%d/head", pr.Number))
	}
	// The branch itself is always current. Bitbucket brings the pull
	// request's own ref up to date only now and then, but a fork's branch
	// is nowhere else to be had.
	if !pr.Fork && branchOK.MatchString(pr.Head) && from("refs/heads/"+pr.Head) == nil {
		return nil
	}
	if err := from(fmt.Sprintf("refs/pull-requests/%d/from", pr.Number)); err != nil {
		return err
	}
	if got, err := e.git(ctx, repo, "rev-parse", head); err != nil || strings.TrimSpace(got) != pr.Commit {
		return fmt.Errorf("Bitbucket has not made the latest commits of #%d available yet: open the pull request there once and run this again", pr.Number)
	}
	return nil
}

func (e *Engine) prepare(ctx context.Context, r *Run, f Flow) (*target, error) {
	repo, err := e.repoOf(f)
	if err != nil {
		return nil, err
	}
	t := &target{repo: repo, dir: repo}
	cur, _ := e.git(ctx, repo, "symbolic-ref", "--quiet", "--short", "HEAD")
	cur = strings.TrimSpace(cur)
	rev := "HEAD"
	switch {
	case r.PR != nil:
		remote := e.remoteFor(ctx, repo, r.PR)
		if !branchOK.MatchString(r.PR.Base) {
			return nil, fmt.Errorf("unexpected base branch %q", r.PR.Base)
		}
		t.branch = prRef(r.PR.Number)
		base := "refs/remotes/" + remote + "/" + r.PR.Base
		if err := e.fetch(ctx, repo, remote, r.PR, "refs/remotes/"+t.branch, base); err != nil {
			return nil, err
		}
		rev, t.baseRef = "refs/remotes/"+t.branch, remote+"/"+r.PR.Base
		if mb, err := e.git(ctx, repo, "merge-base", base, rev); err == nil {
			t.base = strings.TrimSpace(mb)
		}
	case r.Branch != "" && r.Branch != cur:
		t.branch = r.Branch
		rev = ""
		for _, p := range []string{"refs/heads/", "refs/remotes/"} {
			if _, err := e.git(ctx, repo, "rev-parse", "--verify", "--quiet", p+r.Branch+"^{commit}"); err == nil {
				rev = p + r.Branch
				break
			}
		}
		if rev == "" {
			return nil, fmt.Errorf("there is no branch %q", r.Branch)
		}
	default:
		t.branch = cur
		if cur == "" {
			t.branch = "HEAD"
		}
	}
	out, err := e.git(ctx, repo, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return nil, err
	}
	t.commit = strings.TrimSpace(out)
	if err := t.same(r); err != nil {
		return nil, err
	}
	if t.base == "" {
		if b := codegraph.DefaultBase(repo, t.commit); b != "" {
			if mb, err := e.git(ctx, repo, "merge-base", b, t.commit); err == nil {
				if t.base = strings.TrimSpace(mb); t.base != t.commit {
					t.baseRef = b
				}
			}
		}
	}
	if t.base == "" {
		t.base = t.commit
	}
	if !f.edits() && !f.checks() && rev == "HEAD" {
		return t, nil // read where the developer works, uncommitted changes included
	}
	t.dir, t.owned = filepath.Join(e.dir, "worktrees", r.ID), true
	if err := os.MkdirAll(filepath.Dir(t.dir), 0o700); err != nil {
		return nil, err
	}
	add := []string{"worktree", "add", "--quiet", "--detach", t.dir, t.commit}
	if f.edits() {
		t.work = "devtil/" + f.ID + "-" + r.ID
		add = []string{"worktree", "add", "--quiet", "-b", t.work, t.dir, t.commit}
		if r.RetryOf != "" && r.WorkBranch != "" {
			t.work = r.WorkBranch
			if _, err := e.git(ctx, repo, "merge-base", "--is-ancestor", t.commit, "refs/heads/"+t.work); err != nil {
				return nil, fmt.Errorf("the branch %s with the changes so far is gone or was rebuilt: run it again instead", t.work)
			}
			add, t.changed = []string{"worktree", "add", "--quiet", t.dir, t.work}, true
		}
	}
	if _, err := e.git(ctx, repo, add...); err != nil {
		return nil, inUse(err, t.work)
	}
	if r.PR != nil {
		config := append([]string{}, agentConfig...)
		// The CLIs also obey instruction files. Those the project had before
		// are its own; one that this pull request changes is not, yet.
		out, err := e.git(ctx, repo, "diff", "--name-only", "--no-renames", "--diff-filter=d", "-z", t.base, t.commit)
		if err != nil {
			return t, err
		}
		for _, p := range strings.Split(out, "\x00") {
			if reInstructions.MatchString(p) {
				config = append(config, p)
			}
		}
		for _, p := range config {
			full := filepath.Join(t.dir, filepath.FromSlash(p))
			// a parent that is a link could lead out of the worktree
			if fi, err := os.Lstat(filepath.Dir(full)); err != nil || !fi.IsDir() {
				continue
			}
			if _, err := os.Lstat(full); err == nil {
				if err := os.RemoveAll(full); err != nil {
					return t, err
				}
				t.strip = append(t.strip, p)
			}
		}
	}
	return t, nil
}

// commit keeps what an editing step changed, on the run's own branch.
func (e *Engine) commit(ctx context.Context, t *target, title string) (bool, error) {
	if len(t.strip) > 0 { // put back what prepare took out
		if _, err := e.git(ctx, t.dir, append([]string{"checkout", t.commit, "--"}, t.strip...)...); err != nil {
			return false, err
		}
		defer func() {
			for _, p := range t.strip {
				os.RemoveAll(filepath.Join(t.dir, filepath.FromSlash(p)))
			}
		}()
	}
	if _, err := e.git(ctx, t.dir, "add", "-A"); err != nil {
		return false, err
	}
	if out, err := e.git(ctx, t.dir, "diff", "--cached", "--name-only"); err != nil || strings.TrimSpace(out) == "" {
		return false, err
	}
	args := []string{"commit", "--quiet", "--no-gpg-sign", "-m", title}
	if id, _ := e.git(ctx, t.dir, "config", "user.email"); strings.TrimSpace(id) == "" {
		args = append([]string{"-c", "user.name=Devtil", "-c", "user.email=devtil@localhost"}, args...)
	}
	_, err := e.git(ctx, t.dir, args...)
	return err == nil, err
}

// release removes the worktree. The branch stays only if it holds something.
func (e *Engine) release(t *target) {
	if t == nil || !t.owned {
		return
	}
	ctx := context.Background()
	if _, err := e.git(ctx, t.repo, "worktree", "remove", "--force", t.dir); err != nil {
		os.RemoveAll(t.dir)
		e.git(ctx, t.repo, "worktree", "prune")
	}
	if t.work == "" {
		return
	}
	if out, err := e.git(ctx, t.repo, "rev-parse", "refs/heads/"+t.work); err == nil && strings.TrimSpace(out) == t.commit {
		e.git(ctx, t.repo, "branch", "-D", t.work)
		t.work = ""
	}
}

const maxDiff = 150_000

// diff is the change under review, without files nobody reads.
func (e *Engine) diff(ctx context.Context, t *target) string {
	args := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--stat=120", "--patch", t.base}
	if t.owned {
		args = append(args, "HEAD") // not the settings prepare removed
	}
	args = append(args, "--", ".", ":(exclude,glob)**/*.lock", ":(exclude,glob)**/package-lock.json", ":(exclude,glob)**/pnpm-lock.yaml",
		":(exclude,glob)**/go.sum", ":(exclude,glob)**/*.min.js", ":(exclude,glob)**/*.map", ":(exclude,glob)**/.env", ":(exclude,glob)**/.env.*")
	out, err := e.git(ctx, t.dir, args...)
	if err != nil {
		return "(the diff could not be made: " + err.Error() + ")"
	}
	if out = codegraph.MaskSecrets(out); len(out) > maxDiff {
		return strings.ToValidUTF8(out[:maxDiff], "") + "\n\n(The diff is longer than this. The list of files at its start is complete: read the rest of them yourself.)"
	}
	return out
}

// OpenPRs lists the pull requests a workflow could be run on by hand.
func (e *Engine) OpenPRs(ctx context.Context, flow string) ([]PR, error) {
	f, err := e.Flow(flow)
	if err != nil {
		return nil, err
	}
	repo, err := e.repoOf(f)
	if err != nil {
		return nil, err
	}
	return e.PRs(ctx, repo)
}
