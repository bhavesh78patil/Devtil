package flows

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/codegraph"
)

const maxInline = 30

// shown finds which lines of each file GitHub shows in the diff. It takes
// comments on those only, and turns down a whole review for one that is not.
func (e *Engine) shown(ctx context.Context, t *target) (map[string][][2]int, map[string]addedLines) {
	out, err := e.git(ctx, t.repo, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "-U3", "-M", "--src-prefix=a/", "--dst-prefix=b/", t.base, t.commit)
	if err != nil {
		return nil, nil
	}
	lines, added := map[string][][2]int{}, map[string]addedLines{}
	cur, old := "", ""
	minus, plus, at := 0, 0, 0
	for _, l := range strings.Split(out, "\n") {
		if minus > 0 || plus > 0 { // inside a hunk: content, whatever it looks like
			switch {
			case strings.HasPrefix(l, "-"):
				minus--
			case strings.HasPrefix(l, "+"):
				plus--
				if cur != "" {
					added[cur].at[at] = true
				}
				at++
			case strings.HasPrefix(l, `\`):
			default:
				minus--
				plus--
				at++
			}
			continue
		}
		if strings.HasPrefix(l, "diff ") {
			old = ""
		} else if p, ok := strings.CutPrefix(l, "rename from "); ok {
			old = p
		} else if p, ok := strings.CutPrefix(l, "+++ b/"); ok {
			cur = strings.TrimSuffix(p, "\t")
			added[cur] = addedLines{was: old, at: map[int]bool{}}
		} else if strings.HasPrefix(l, "+++ ") {
			cur = ""
		} else if f := strings.Fields(l); len(f) > 2 && f[0] == "@@" {
			span := func(s string) (int, int) {
				a, b, two := strings.Cut(s[1:], ",")
				at, _ := strconv.Atoi(a)
				n := 1
				if two {
					n, _ = strconv.Atoi(b)
				}
				return at, n
			}
			_, minus = span(f[1])
			at, plus = span(f[2])
			if cur != "" && plus > 0 {
				lines[cur] = append(lines[cur], [2]int{at, at + plus - 1})
			}
		}
	}
	return lines, added
}

// addedLines are the lines of a file that the change wrote. Bitbucket numbers
// the untouched ones differently from version to version, so comments go only
// on these there.
type addedLines struct {
	was string // its path before, if it was renamed
	at  map[int]bool
}

func placeBitbucket(c codegraph.Comment, rel string, added map[string]addedLines) (bbComment, bool) {
	f := added[rel]
	for n := c.Line; n <= max(c.Line, c.EndLine); n++ {
		if !f.at[n] {
			continue
		}
		b := fmt.Sprintf("**%s** · **%s**\n\n%s", c.Severity, quiet(c.Title), quiet(clipText(c.Body, 3000)))
		if c.EndLine > c.Line {
			b = fmt.Sprintf("%s\n\n(lines %d to %d)", b, c.Line, c.EndLine)
		}
		if c.Suggestion != "" {
			kind := ""
			if c.EndLine <= c.Line { // it replaces the one line it is on
				kind = "suggestion"
			}
			b += "\n\n" + codeFence(kind, c.Suggestion)
		}
		return bbComment{Text: b, Anchor: &bbAnchor{Line: n, LineType: "ADDED", FileType: "TO", Path: rel, SrcPath: f.was}}, true
	}
	return bbComment{}, false
}

// quiet keeps an @name from notifying somebody.
func quiet(s string) string { return strings.ReplaceAll(s, "@", "@\u200b") }

func codeFence(kind, s string) string {
	f := "```"
	for strings.Contains(s, f) {
		f += "`"
	}
	return f + kind + "\n" + strings.TrimRight(s, "\n") + "\n" + f
}

type inline struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	StartLine int    `json:"start_line,omitempty"`
	StartSide string `json:"start_side,omitempty"`
	Body      string `json:"body"`
}

func place(c codegraph.Comment, rel string, shown map[string][][2]int) (inline, bool) {
	for _, h := range shown[rel] {
		if c.Line < h[0] || c.Line > h[1] {
			continue
		}
		p := inline{Path: rel, Line: c.Line, Side: "RIGHT", Body: fmt.Sprintf("**%s** · **%s**\n\n%s", c.Severity, quiet(c.Title), quiet(clipText(c.Body, 3000)))}
		whole := c.EndLine <= c.Line
		if c.EndLine > c.Line && c.EndLine <= h[1] {
			p.StartLine, p.StartSide, p.Line, whole = c.Line, "RIGHT", c.EndLine, true
		}
		if c.Suggestion != "" {
			kind := "suggestion" // GitHub offers to commit it
			if !whole {
				kind = ""
			}
			p.Body += "\n\n" + codeFence(kind, c.Suggestion)
		}
		p.Body = codegraph.MaskSecrets(p.Body)
		return p, true
	}
	return inline{}, false
}

// already lists the comments that earlier runs put on this pull request.
func (e *Engine) already(url string) map[string]bool {
	out := map[string]bool{}
	names, _ := filepath.Glob(filepath.Join(e.runDir(), "*.json"))
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range names {
		var r Run
		if readJSON(n, &r) == nil && r.PR != nil && r.PR.URL == url {
			for _, id := range r.PostedComments {
				out[id] = true
			}
		}
	}
	return out
}

// post puts the outcome on the pull request as one review, if the workflow
// says so. It never approves or blocks: that stays with people.
func (e *Engine) post(ctx context.Context, x *execution) error {
	a, t := x.a, x.t
	g, err := e.graph(a.run.Workspace, x.branch)
	if err != nil {
		return err
	}
	list, _, err := e.code.Comments(g, codegraph.CommentFilter{})
	if err != nil {
		return err
	}
	e.mu.Lock()
	r := copyRun(a.run)
	e.mu.Unlock()
	before := e.already(r.PR.URL)
	shown, added := map[string][][2]int{}, map[string]addedLines{}
	if x.branch == t.branch { // after an edit the lines are those of another branch
		shown, added = e.shown(ctx, t)
	}
	needed := map[string]bool{}
	for _, s := range a.flow.Steps {
		for _, d := range s.After {
			needed[d] = true
		}
	}
	verdict := ""
	for _, s := range r.Steps {
		if s.Status == Done && !needed[s.ID] && s.Output != "" { // the last word, not every step's
			verdict += clipText(s.Output, 20_000) + "\n\n"
		}
	}
	var placed []inline
	var ids []string
	var inTable, all []codegraph.Comment
	repeated, onLines := 0, 0
	for _, c := range list {
		if before[c.ID] {
			repeated++
			continue
		}
		ids = append(ids, c.ID)
		all = append(all, c)
		rel, ok := g.InRepo(c.Path, r.Repo)
		if ok && c.Line > 0 && !c.Outdated && onLines < maxInline && r.PR.Kind == onBitbucket {
			if p, ok := placeBitbucket(c, rel, added); ok {
				p.Text = e.mask(p.Text)
				err := e.bbComment(ctx, r.PR, p)
				if err == nil {
					onLines++
					// noted one by one: they are there even if the rest fails
					e.update(a, func(r *Run) { r.PostedComments = append(r.PostedComments, c.ID) })
					continue
				}
				if !turnedDown(err) {
					return err
				}
			}
		} else if ok && r.PR.Kind != onBitbucket && c.Line > 0 && !c.Outdated && len(placed) < maxInline {
			if p, ok := place(c, rel, shown); ok {
				p.Body = e.mask(p.Body)
				placed = append(placed, p)
				continue
			}
		}
		inTable = append(inTable, c)
	}

	if verdict == "" && len(all) == 0 {
		return nil // every step failed: nothing worth telling the author
	}
	body := func(rest []codegraph.Comment) string {
		var b strings.Builder
		fmt.Fprintf(&b, "### %s\n\n%s", a.flow.Name, verdict)
		if len(rest) > 0 {
			b.WriteString("| | Where | What |\n|---|---|---|\n")
			cell := func(s string) string { return strings.NewReplacer("|", "\\|", "\n", " ", "\r", " ").Replace(s) }
			for i, c := range rest {
				if i == 60 {
					fmt.Fprintf(&b, "\n%d more in Devtil.\n", len(rest)-i)
					break
				}
				where := c.Path
				if c.Line > 0 {
					where = fmt.Sprintf("%s:%d", c.Path, c.Line)
				}
				fmt.Fprintf(&b, "| **%s** | `%s` | **%s** %s |\n", c.Severity, cell(where), cell(c.Title), cell(clipText(c.Body, 600)))
			}
		}
		if repeated > 0 {
			fmt.Fprintf(&b, "\nStill open from earlier reviews: %d.\n", repeated)
		}
		fmt.Fprintf(&b, "\n_Reviewed %s by AI agents, run by [Devtil](https://github.com/bhavesh78patil/devtil)._\n", short(r.Commit))
		limit := 60_000
		if r.PR.Kind == onBitbucket {
			limit = 30_000 // it takes 32768 characters
		}
		return clipText(e.mask(quiet(b.String())), limit)
	}

	if r.PR.Kind == onBitbucket {
		if err := e.bbComment(ctx, r.PR, bbComment{Text: body(inTable)}); err != nil {
			return err
		}
		e.update(a, func(r *Run) { r.Posted, r.PostedComments = true, ids })
		return nil
	}

	posted := false
	if host, repo, ok := r.PR.api(); ok && len(placed) > 0 {
		raw, err := json.Marshal(map[string]any{"commit_id": r.Commit, "event": "COMMENT", "body": body(inTable), "comments": placed})
		if err != nil {
			return err
		}
		_, err = e.gh(ctx, r.Repo, string(raw), "api", "--hostname", host, "--method", "POST", fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, r.PR.Number), "--input", "-")
		// Turned down, so nothing is there yet: say it all in one comment.
		// After any other failure it may be there, and twice is worse.
		if err != nil && !strings.Contains(err.Error(), "HTTP 422") {
			return err
		}
		posted = err == nil
	}
	if !posted {
		if _, err := e.gh(ctx, r.Repo, body(all), "pr", "comment", r.PR.URL, "--body-file", "-"); err != nil {
			return err
		}
	}
	e.update(a, func(r *Run) { r.Posted, r.PostedComments = true, ids })
	return nil
}
