package codegraph

import (
	"bufio"
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The review guide turns a branch's diff into an order worth reading it in:
// what the change rests on first, then what builds on it, then tests, docs
// and wiring. The idea is n8n Werk's guided review; there a model writes the
// steps, here the graph derives them, so it costs nothing and is the same
// every time. The agent reading it adds the judgement.

type ChangedFile struct {
	Path     string   `json:"path"`
	Status   string   `json:"status"` // added, modified, deleted, renamed
	From     string   `json:"from,omitempty"`
	Added    int      `json:"added"`
	Removed  int      `json:"removed"`
	New      []string `json:"newSymbols,omitempty"`
	Changed  []string `json:"changedSymbols,omitempty"`
	Gone     []string `json:"removedSymbols,omitempty"`
	UsedBy   int      `json:"usedByFiles,omitempty"`
	repo     int
	rel, old string
	hunks    [][2]int // changed line ranges in the new file
}

type ReviewStep struct {
	Title      string        `json:"title"`
	Supporting bool          `json:"supporting,omitempty"`
	Files      []ChangedFile `json:"files"`
}

type Attention struct {
	Kind   string   `json:"kind"`
	Path   string   `json:"path,omitempty"`
	Line   int      `json:"line,omitempty"`
	Detail string   `json:"detail"`
	Where  []string `json:"where,omitempty"`
}

type RepoCompare struct {
	RepoAt
	Base      string `json:"base"`
	MergeBase string `json:"mergeBase"`
}

type Review struct {
	Workspace     string        `json:"workspace"`
	Compared      []RepoCompare `json:"compared"`
	Files         int           `json:"filesChanged"`
	Added         int           `json:"linesAdded"`
	Removed       int           `json:"linesRemoved"`
	Steps         []ReviewStep  `json:"readInThisOrder"`
	Attention     []Attention   `json:"lookCloserAt"`
	Affected      []ImpactFile  `json:"unchangedFilesAffected"`
	AffectedTotal int           `json:"unchangedFilesAffectedTotal"`
	Tests         []string      `json:"testsToRun"`
	Notes         []string      `json:"notes,omitempty"`
}

// Credentials with a shape of their own. Kept specific, so ordinary code does
// not trip them; the value itself is never reported.
var secretShapes = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"private key", regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY`)},
	{"Anthropic key", regexp.MustCompile(`\bsk-ant-[\w-]{20,}`)},
	{"OpenAI key", regexp.MustCompile(`\bsk-(?:proj-|svcacct-)?[A-Za-z0-9]{32,}`)},
	{"GitHub token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_\w{40,})`)},
	{"AWS access key", regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)},
	{"Google API key", regexp.MustCompile(`\bAIza[\w-]{35}`)},
	{"Slack token", regexp.MustCompile(`\bxox[abprs]-[\w-]{10,}`)},
	{"Stripe key", regexp.MustCompile(`\b[rs]k_(?:live|test)_[A-Za-z0-9]{20,}`)},
	{"JWT", regexp.MustCompile(`\beyJ[\w-]{10,}\.eyJ[\w-]{10,}\.[\w-]{10,}`)},
	{"password in a URL", regexp.MustCompile(`\b[a-z][a-z0-9+.-]{1,20}://[^\s/:@"'$<{]+:[^\s/@"'$<{]{3,}@`)},
}

// Review compares a branch with the one it will merge into, from where the
// two parted. For a checked-out branch uncommitted work is part of it.
func (g *Graph) Review(base string) (*Review, error) {
	out := &Review{Workspace: g.Workspace.ID, Steps: []ReviewStep{}, Attention: []Attention{}, Affected: []ImpactFile{}, Tests: []string{}}
	var changed []ChangedFile
	for i, r := range g.repos {
		if g.Repos[i].Error != "" {
			continue
		}
		if g.targets[i].fallback {
			continue // not part of this branch's work
		}
		b := base
		if b == "" {
			b = defaultBase(r.path, g.targets[i].commit)
		}
		commit, err := resolveBranch(r.path, b)
		if err != nil {
			if len(g.repos) == 1 {
				return nil, fmt.Errorf("nothing to compare with: %w — pass base", err)
			}
			out.Notes = append(out.Notes, fmt.Sprintf("%s: %v, skipped", r.label(), err))
			continue
		}
		mb, err := git(r.path, "merge-base", commit, g.targets[i].commit)
		if err != nil {
			return nil, fmt.Errorf("%s and %s share no history in %s", b, g.targets[i].branch, r.label())
		}
		mb = strings.TrimSpace(mb)
		files, attn, err := g.diff(i, r, mb)
		if err != nil {
			return nil, err
		}
		out.Compared = append(out.Compared, RepoCompare{g.Repos[i], b, short(mb)})
		if err := g.symbolChanges(r, mb, files); err != nil {
			return nil, err
		}
		changed = append(changed, files...)
		out.Attention = append(out.Attention, attn...)
	}
	g.arrange(out, changed)
	return out, nil
}

func (g *Graph) diff(i int, r repo, mergeBase string) ([]ChangedFile, []Attention, error) {
	t := g.targets[i]
	dir, to := r.path, []string{mergeBase, t.commit}
	if t.worktree != "" {
		dir, to = t.worktree, []string{mergeBase} // against the files as they are now
	}
	common := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "-M"}
	names, err := git(dir, append(append(append([]string{}, common...), "--name-status", "-z"), to...)...)
	if err != nil {
		return nil, nil, err
	}
	var files []ChangedFile
	at := map[string]int{}
	add := func(rel, old, status string) {
		at[rel] = len(files)
		c := ChangedFile{Path: join(r.prefix, rel), Status: status, repo: i, rel: rel, old: old}
		if status == "renamed" {
			c.From = join(r.prefix, old)
		}
		files = append(files, c)
	}
	f := strings.Split(names, "\x00")
	for k := 0; k+1 < len(f); k += 2 {
		switch f[k][:min(1, len(f[k]))] {
		case "A":
			add(f[k+1], "", "added")
		case "D":
			add(f[k+1], f[k+1], "deleted")
		case "R", "C":
			if k+2 < len(f) {
				add(f[k+2], f[k+1], "renamed")
				k++
			}
		default:
			add(f[k+1], f[k+1], "modified")
		}
	}

	var attn []Attention
	scan := func(c *ChangedFile, line int, text string) {
		for _, s := range secretShapes {
			if s.re.MatchString(text) {
				a := Attention{Kind: "possible-secret", Path: c.Path, Line: line, Detail: "Possible " + s.kind + ". Remove it, and rotate it if it is real."}
				if IsTest(c.rel) {
					a.Kind, a.Detail = "secret-in-test", "Possible "+s.kind+" in a test. Fine if it is made up."
				}
				attn = append(attn, a)
				return
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := gitCmd(ctx, dir, append(append(append([]string{}, common...), "-U0", "--src-prefix=a/", "--dst-prefix=b/"), to...)...)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	rd := bufio.NewReaderSize(pipe, 1<<16)
	var cur *ChangedFile
	var minus, plus, line int
	oldName := ""
	for {
		text, long, err := readLine(rd)
		if err != nil {
			break
		}
		if minus > 0 || plus > 0 { // inside a hunk: content, whatever it looks like
			switch {
			case strings.HasPrefix(text, "-"):
				minus--
			case strings.HasPrefix(text, "+"):
				if cur != nil && !long {
					scan(cur, line, text[1:])
				}
				plus--
				line++
			}
			continue
		}
		switch {
		case strings.HasPrefix(text, "--- "):
			oldName = strings.TrimPrefix(unquote(text[4:]), "a/")
		case strings.HasPrefix(text, "+++ "):
			n := strings.TrimPrefix(unquote(text[4:]), "b/")
			if n == "/dev/null" {
				n = oldName
			}
			cur = nil
			if k, ok := at[n]; ok {
				cur = &files[k]
			}
		case strings.HasPrefix(text, "@@ "):
			var start int
			minus, start, plus = hunk(text)
			line = start
			if cur != nil {
				cur.Added += plus
				cur.Removed += minus
				if plus == 0 {
					cur.hunks = append(cur.hunks, [2]int{max(start, 1), max(start, 1)})
				} else {
					cur.hunks = append(cur.hunks, [2]int{start, start + plus - 1})
				}
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		return nil, nil, fmt.Errorf("git diff: %w", err)
	}

	if t.worktree != "" {
		if un, err := git(dir, "ls-files", "--others", "--exclude-standard", "-z", "--full-name"); err == nil {
			for _, p := range strings.Split(un, "\x00") {
				if p == "" {
					continue
				}
				if _, dup := at[p]; dup {
					continue
				}
				add(p, "", "added")
				c := &files[len(files)-1]
				if data, ok := readWorkFile(dir, p); ok {
					for n, l := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
						scan(c, n+1, l)
						c.Added++
					}
				}
			}
		}
	}
	return files, attn, nil
}

// readLine reads one line, keeping only the start of an extremely long one.
func readLine(r *bufio.Reader) (string, bool, error) {
	b, more, err := r.ReadLine()
	if err != nil {
		return "", false, err
	}
	s := string(b)
	long := more
	for more && err == nil {
		_, more, err = r.ReadLine()
	}
	return s, long, nil
}

func unquote(s string) string {
	s = strings.TrimSuffix(s, "\t")
	if strings.HasPrefix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	return s
}

// hunk reads "@@ -a,b +c,d @@" as (b, c, d).
func hunk(s string) (removed, start, added int) {
	f := strings.Fields(s)
	if len(f) < 3 {
		return
	}
	num := func(p string) (int, int) {
		a, b, ok := strings.Cut(p[1:], ",")
		x, _ := strconv.Atoi(a)
		n := 1
		if ok {
			n, _ = strconv.Atoi(b)
		}
		return x, n
	}
	_, removed = num(f[1])
	start, added = num(f[2])
	return
}

// symbolChanges works out what each changed file now defines that it did not,
// and the other way round.
func (g *Graph) symbolChanges(r repo, mergeBase string, files []ChangedFile) error {
	var specs []string
	var idx []int
	for i, c := range files {
		if c.old != "" && !strings.Contains(c.old, "\n") {
			if k := classify(c.old); k != "" && !strings.HasPrefix(k, "manifest:") && k != "readme" {
				specs = append(specs, mergeBase+":"+c.old)
				idx = append(idx, i)
			}
		}
	}
	old := map[int]*Extract{}
	err := catFiles(r.path, specs, func(i int, data []byte) {
		old[idx[i]] = safeExtract(classify(files[idx[i]].old), data)
	})
	if err != nil {
		return err
	}
	for i := range files {
		c := &files[i]
		before, after := map[string]bool{}, map[string]bool{}
		if o := old[i]; o != nil {
			for _, s := range o.Symbols {
				before[qualified(s)] = true
			}
		}
		f := g.files[c.Path]
		if c.Status != "deleted" && f != nil && f.source() {
			for _, s := range f.Symbols {
				after[qualified(s)] = true
				if !before[qualified(s)] {
					c.New = append(c.New, qualified(s))
				}
			}
			hit := map[string]bool{}
			for _, h := range c.hunks {
				for n := h[0]; n <= h[1]; n++ {
					if s := symbolAt(f.Symbols, n); s != nil {
						if q := qualified(*s); before[q] && !hit[q] {
							hit[q] = true
							c.Changed = append(c.Changed, q)
						}
					}
				}
			}
			c.UsedBy = len(g.dependents(c.Path))
		}
		for q := range before {
			if !after[q] {
				c.Gone = append(c.Gone, q)
			}
		}
		sort.Strings(c.Gone)
	}
	return nil
}

func supporting(c ChangedFile) string {
	low := strings.ToLower(c.Path)
	switch ext := path.Ext(low); {
	case IsTest(c.rel):
		return "Tests"
	case ext == ".md" || ext == ".rst" || ext == ".adoc" || strings.HasPrefix(low, "docs/") || strings.Contains(low, "/docs/"):
		return "Documentation"
	}
	if k := classify(c.rel); k == "" || strings.HasPrefix(k, "manifest:") {
		return "Configuration, assets and generated files"
	}
	return ""
}

func (g *Graph) arrange(out *Review, changed []ChangedFile) {
	core := map[string]*ChangedFile{}
	support := map[string][]ChangedFile{}
	var start []string
	tested := map[string]bool{}
	for i := range changed {
		c := &changed[i]
		out.Files++
		out.Added += c.Added
		out.Removed += c.Removed
		if s := supporting(*c); s != "" {
			support[s] = append(support[s], *c)
			if s == "Tests" {
				tested[g.moduleID(c.Path)] = true
			}
			continue
		}
		core[c.Path] = c
		if g.files[c.Path] != nil {
			start = append(start, c.Path)
		}
	}

	// Dependencies before the code that uses them; among equals, whatever
	// more of the workspace leans on.
	var order []string
	for p := range core {
		order = append(order, p)
	}
	sort.Slice(order, func(a, b int) bool {
		if core[order[a]].UsedBy != core[order[b]].UsedBy {
			return core[order[a]].UsedBy > core[order[b]].UsedBy
		}
		return order[a] < order[b]
	})
	done := map[string]bool{}
	var sorted []string
	var visit func(p string)
	visit = func(p string) {
		if done[p] {
			return
		}
		done[p] = true
		if f := g.files[p]; f != nil {
			for _, t := range f.deps {
				for _, d := range g.expand(t) {
					if core[d] != nil {
						visit(d)
					}
				}
			}
		}
		sorted = append(sorted, p)
	}
	for _, p := range order {
		visit(p)
	}
	at := map[string]int{}
	for _, p := range sorted {
		dir := dirOf(p)
		k, ok := at[dir]
		if !ok {
			k = len(out.Steps)
			at[dir] = k
			title := dir
			if dir == "." {
				title = "Top level"
			}
			out.Steps = append(out.Steps, ReviewStep{Title: title})
		}
		out.Steps[k].Files = append(out.Steps[k].Files, trim(*core[p]))
	}
	for _, s := range []string{"Tests", "Documentation", "Configuration, assets and generated files"} {
		if l := support[s]; len(l) > 0 {
			n := len(l)
			if n > 60 {
				l = l[:60]
				out.Notes = append(out.Notes, fmt.Sprintf("%s: %d more files not listed", s, n-60))
			}
			for i := range l {
				l[i] = trim(l[i])
			}
			out.Steps = append(out.Steps, ReviewStep{Title: s, Supporting: true, Files: l})
		}
	}

	// ---- what to look at twice
	checked := 0
	for _, p := range sorted {
		c := core[p]
		for _, q := range c.Gone {
			name := q[strings.LastIndexByte(q, '.')+1:]
			if checked >= 25 || len(name) < 4 || g.defined(name) {
				continue // moved, or still defined elsewhere
			}
			checked++
			var where []string
			for i, r := range g.repos {
				if g.Repos[i].Error != "" {
					continue
				}
				refs, _ := g.grep(i, r, name)
				for _, ref := range refs {
					where = append(where, ref.Path+":"+strconv.Itoa(ref.Line))
				}
			}
			if len(where) > 0 {
				out.Attention = append(out.Attention, Attention{Kind: "removed-but-mentioned", Path: p,
					Detail: q + " was removed or renamed, and its name still appears", Where: where[:min(len(where), 8)]})
			}
		}
		if c.UsedBy >= 5 && len(c.Changed)+len(c.Gone) > 0 {
			out.Attention = append(out.Attention, Attention{Kind: "widely-used", Path: p,
				Detail: fmt.Sprintf("%d files import this; check the callers of what changed", c.UsedBy)})
		}
	}
	untested := map[string]int{}
	for p, c := range core {
		if c.Status != "deleted" && !tested[g.moduleID(p)] {
			untested[g.moduleID(p)]++
		}
	}
	for _, u := range top(untested, 0) {
		out.Attention = append(out.Attention, Attention{Kind: "no-test-changed", Path: u.Name,
			Detail: fmt.Sprintf("%d source file(s) changed in this module and none of its tests", u.Count)})
	}
	rank := map[string]int{"possible-secret": 0, "removed-but-mentioned": 1, "widely-used": 2, "no-test-changed": 3, "secret-in-test": 4}
	sort.SliceStable(out.Attention, func(a, b int) bool { return rank[out.Attention[a].Kind] < rank[out.Attention[b].Kind] })
	if n := len(out.Attention); n > 60 {
		out.Attention = out.Attention[:60]
		out.Notes = append(out.Notes, fmt.Sprintf("%d more points not listed", n-60))
	}

	files, tests := g.reach(start, 1)
	out.AffectedTotal = len(files)
	out.Affected = append(out.Affected, files[:min(len(files), 60)]...)
	for _, c := range support["Tests"] {
		if c.Status != "deleted" && !has(tests, c.Path) && g.files[c.Path] != nil {
			tests = append(tests, c.Path)
		}
	}
	sort.Strings(tests)
	out.Tests = append(out.Tests, tests[:min(len(tests), 60)]...)
}

func (g *Graph) defined(name string) bool {
	for _, f := range g.files {
		for _, s := range f.Symbols {
			if s.Name == name {
				return true
			}
		}
	}
	return false
}

func trim(c ChangedFile) ChangedFile {
	cut := func(l []string) []string {
		if len(l) > 20 {
			return append(append([]string{}, l[:20]...), fmt.Sprintf("… %d more", len(l)-20))
		}
		return l
	}
	c.New, c.Changed, c.Gone = cut(c.New), cut(c.Changed), cut(c.Gone)
	return c
}
