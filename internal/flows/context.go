package flows

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/codegraph"
)

// What a reviewer needs besides the diff: what was asked for, what merging
// would do to the target branch, and the rules the project set itself. Devtil
// works these out once per run, so every step sees the same and the CLIs
// without tools see it too.

// api splits a pull request's address into what gh api needs.
func (p *PR) api() (host, repo string, ok bool) {
	u, err := url.Parse(p.URL)
	if err != nil {
		return "", "", false
	}
	f := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(f) < 4 || u.Hostname() == "" {
		return "", "", false
	}
	return u.Hostname(), f[0] + "/" + f[1], true
}

// private says whether only invited people can read the repository. When that
// is unknown it counts as public.
func (e *Engine) privateRepo(ctx context.Context, repo string, p *PR) bool {
	if p.Kind == onBitbucket {
		return e.bbPrivate(ctx, p)
	}
	host, name, ok := p.api()
	if !ok {
		return false
	}
	out, err := e.gh(ctx, repo, "", "api", "--hostname", host, "repos/"+name, "--jq", ".private")
	return err == nil && strings.TrimSpace(out) == "true"
}

// purpose gathers what the change is for: the pull request's own words, its
// commits, its checks and the tickets it names.
func (e *Engine) purpose(ctx context.Context, a *active, t *target) string {
	r := a.run
	var b strings.Builder
	texts := []string{}
	if r.PR != nil {
		var pr struct {
			Body string `json:"body"`
		}
		n := strconv.Itoa(r.PR.Number)
		if r.PR.Kind == onBitbucket {
			pr.Body = e.bbBody(ctx, r.PR)
		} else if out, err := e.gh(ctx, t.repo, "", "pr", "view", n, "--json", "body"); err == nil {
			json.Unmarshal([]byte(out), &pr)
		}
		texts = append(texts, r.PR.Head, r.PR.Title, pr.Body)
		text := "Title: " + r.PR.Title + "\nBranch: " + r.PR.Head + " into " + r.PR.Base + "\nAuthor: " + r.PR.Author.Login + "\n\n" + clipText(strings.TrimSpace(pr.Body), 12_000)
		b.WriteString("## The pull request\n\n" + fence("pull-request", r.ID, codegraph.MaskSecrets(text)))
		if s := e.checks(ctx, t.repo, r.PR); s != "" {
			b.WriteString("## Its checks when this run started\n\n" + fence("checks", r.ID, s))
		}
	} else {
		texts = append(texts, t.branch, r.Input)
	}
	if t.base != t.commit {
		if out, err := e.git(ctx, t.repo, "log", "--no-merges", "--max-count=50", "--format=- %s%n%w(0,2,2)%b", t.base+".."+t.commit); err == nil && strings.TrimSpace(out) != "" {
			texts = append(texts, out)
			b.WriteString("## Its commits, newest first\n\n" + fence("commits", r.ID, codegraph.MaskSecrets(clipText(strings.TrimSpace(out), 8000))))
		}
	}

	b.WriteString("## Tickets\n\n")
	why := ""
	tickets := []Ticket{}
	j, ok := e.jira()
	switch {
	case !ok:
		why = "Jira is not connected to Devtil"
	case r.PR != nil && r.PR.Fork:
		// its author chooses the key, and could have any ticket summed up
		why = "tickets are not looked up for pull requests from forks"
	case r.PR != nil && a.flow.PostToPR && !e.privateRepo(ctx, t.repo, r.PR):
		why = "the result is posted on a public repository, where a ticket could leak"
	default:
		found := j.keys(texts...)
		if len(found) == 0 {
			why = "no ticket key was found in the branch name, title, description or commits"
		}
		for _, k := range found {
			tk, err := j.ticket(ctx, k)
			if err != nil {
				why = strings.TrimPrefix(why+"; "+k+": "+err.Error(), "; ")
				continue
			}
			tickets = append(tickets, tk)
			b.WriteString(fence("ticket", r.ID, tk.text))
		}
	}
	if why != "" {
		if len(tickets) == 0 {
			b.WriteString("None: " + why + ". Judge the change against the pull request and its commits instead, and say that no ticket was read.\n\n")
		} else {
			b.WriteString("Not read: " + why + ".\n\n")
		}
	}
	e.update(a, func(r *Run) { r.Tickets, r.NoTicket = tickets, why })
	return b.String()
}

// checks sums up what CI said, which a reviewer that cannot run tests has no
// other way to know.
func (e *Engine) checks(ctx context.Context, repo string, p *PR) string {
	if p.Kind == onBitbucket {
		return e.bbChecks(ctx, p)
	}
	n := strconv.Itoa(p.Number)
	out, err := e.gh(ctx, repo, "", "pr", "view", n, "--json", "statusCheckRollup")
	if err != nil {
		return ""
	}
	var v struct {
		Checks []struct {
			Name, Context, Status, Conclusion, State string
		} `json:"statusCheckRollup"`
	}
	if json.Unmarshal([]byte(out), &v) != nil {
		return ""
	}
	lines := []string{}
	for i, c := range v.Checks {
		if i == 60 {
			break
		}
		state := c.Conclusion
		for _, s := range []string{c.State, c.Status} {
			if state == "" {
				state = s
			}
		}
		lines = append(lines, "- "+clipText(c.Name+c.Context, 120)+": "+strings.ToLower(state))
	}
	return strings.Join(lines, "\n")
}

// impact is the code graph's view of the change against the branch it goes
// into.
func (e *Engine) impact(ws, branch, base string) string {
	g, err := e.graph(ws, branch)
	if err != nil {
		return "(could not be worked out: " + err.Error() + ")"
	}
	rev, err := g.Review(base)
	if err != nil {
		return "(could not be worked out: " + err.Error() + ")"
	}
	text := rev.Markdown()
	if w, _, err := e.code.Find(ws); err == nil {
		if branch == "HEAD" {
			branch = ""
		}
		if c, err := e.code.Compare(w, branch, base); err == nil {
			text = c.Markdown() + text
		} else {
			text = "(the target branch could not be compared: " + err.Error() + ")\n\n" + text
		}
	}
	return clipText(text, 40_000)
}

var (
	reRules = regexp.MustCompile(`(?i)(?:^|/)(?:agents|claude|gemini|contributing|(?:coding|code)[-_ ]?(?:standards?|style|guide(?:lines?)?|conventions?)|style[-_ ]?guide|conventions|definition[-_ ]of[-_ ]done)\.(?:md|rst|adoc|txt)$|(?:^|/)\.cursor/rules/[^/]+\.mdc?$|^\.github/(?:copilot-instructions|pull_request_template)\.md$|^\.windsurfrules$`)
	reLint  = regexp.MustCompile(`(?i)^(?:\.editorconfig|\.golangci\.ya?ml|\.eslintrc.*|eslint\.config\..+|\.prettierrc.*|biome\.jsonc?|ruff\.toml|pyproject\.toml|\.flake8|\.rubocop\.yml|\.stylelintrc.*|checkstyle\.xml|detekt\.yml|\.clang-format|rustfmt\.toml|clippy\.toml|tsconfig\.json|\.pre-commit-config\.yaml)$`)
	// reInstructions are files the CLIs obey without being told to.
	reInstructions = regexp.MustCompile(`(?:^|/)(?:CLAUDE(?:\.local)?|AGENTS(?:\.override)?|GEMINI)\.md$|^\.windsurfrules$|^\.github/copilot-instructions\.md$|^\.github/instructions/`)
)

// standards collects the project's written rules as they were where the
// branch started: a change does not get to rewrite the rules it is judged by.
func (e *Engine) standards(ctx context.Context, t *target) string {
	out, err := e.git(ctx, t.repo, "ls-tree", "-r", "-z", "--name-only", "--full-tree", t.base)
	if err != nil {
		return "(they could not be read: " + err.Error() + ")"
	}
	near := map[string]bool{".": true, "docs": true, "doc": true, ".github": true}
	if ch, err := e.git(ctx, t.repo, "diff", "--name-only", "-z", t.base, t.commit); err == nil {
		for _, p := range strings.Split(ch, "\x00") {
			for d := path.Dir(p); p != "" && d != "."; d = path.Dir(d) {
				near[d] = true
			}
		}
	}
	var b strings.Builder
	lint := []string{}
	left := 40_000
	for _, p := range strings.Split(out, "\x00") {
		if reLint.MatchString(p) {
			lint = append(lint, p)
		}
		dir := path.Dir(p)
		if strings.HasSuffix(dir, ".cursor/rules") {
			dir = path.Dir(path.Dir(dir))
		}
		if !reRules.MatchString(p) || !near[dir] || left <= 0 {
			continue
		}
		text, err := e.git(ctx, t.repo, "cat-file", "blob", t.base+":"+p)
		if err != nil || strings.TrimSpace(text) == "" {
			continue
		}
		text = clipText(strings.TrimSpace(text), min(left, 12_000))
		left -= len(text)
		fmt.Fprintf(&b, "=== %s ===\n%s\n\n", p, text)
	}
	if b.Len() == 0 {
		b.WriteString("The project has no written standards that Devtil knows how to find. Take the code around each change as the standard.\n\n")
	}
	if len(lint) > 0 {
		b.WriteString("Checked by tools already, so not worth a comment where they cover it: " + strings.Join(lint, ", ") + "\n")
	}
	return codegraph.MaskSecrets(b.String())
}
