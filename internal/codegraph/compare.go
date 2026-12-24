package codegraph

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Compare looks at a branch from the side of the one it merges into. A diff
// shows what a branch did; it cannot show that the target has since started
// calling a function the branch changed, which merges cleanly and then breaks.

// ContractChange is something whose signature changed or that is gone, and who
// on the target branch relies on it.
type ContractChange struct {
	Symbol string `json:"symbol"`
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after,omitempty"` // empty: removed
	// Callers are uses on the target in files this branch does not change.
	Callers []string `json:"callersOnTarget,omitempty"`
	Total   int      `json:"callersTotal,omitempty"`
	// New are those in files the target changed after the branch started.
	New []string `json:"newCallersOnTarget,omitempty"`
}

type Comparison struct {
	Branch string `json:"branch"`
	Target string `json:"target"`
	// Behind counts commits on the target that the branch does not have.
	Behind       int              `json:"targetCommitsNotInBranch"`
	BothChanged  []string         `json:"changedOnBothSides"`
	Contracts    []ContractChange `json:"changedContracts"`
	Modules      []string         `json:"newModuleDependencies"`
	TestsRemoved []string         `json:"testsRemoved"`
	Notes        []string         `json:"notes,omitempty"`
}

const maxContracts = 40

// Compare builds both graphs and compares them. Without a target it is the
// repository's main branch.
func (s *Store) Compare(w Workspace, branch, target string) (*Comparison, error) {
	g, err := s.Graph(w, branch, false)
	if err != nil {
		return nil, err
	}
	for i := 0; target == "" && i < len(g.repos); i++ {
		if g.Repos[i].Error == "" && !g.targets[i].fallback {
			target = DefaultBase(g.repos[i].path, g.targets[i].commit)
		}
	}
	if target == "" {
		return nil, fmt.Errorf("there is no main branch to compare with: pass target")
	}
	t, err := s.Graph(w, target, false)
	if err != nil {
		return nil, err
	}
	return g.Compare(t)
}

// Compare sets this graph's branch against the target's.
func (g *Graph) Compare(target *Graph) (*Comparison, error) {
	out := &Comparison{Branch: g.Branch, Target: target.Branch, BothChanged: []string{}, Contracts: []ContractChange{}, Modules: []string{}, TestsRemoved: []string{}}
	if len(g.repos) != len(target.repos) {
		return nil, fmt.Errorf("the two graphs are of different workspaces")
	}
	mine := map[string]bool{}
	left := 0
	for i, r := range g.repos {
		if g.Repos[i].Error != "" || target.Repos[i].Error != "" || g.targets[i].fallback || target.targets[i].fallback {
			continue
		}
		mb, err := git(r.path, "merge-base", target.targets[i].commit, g.targets[i].commit)
		if err != nil {
			return nil, fmt.Errorf("%s and %s share no history in %s", target.Branch, g.targets[i].branch, r.label())
		}
		mb = strings.TrimSpace(mb)
		files, _, err := g.diff(i, r, mb)
		if err != nil {
			return nil, err
		}
		for _, c := range files {
			mine[c.Path] = true
			if c.From != "" {
				mine[c.From] = true
			}
		}
		if n, err := git(r.path, "rev-list", "--count", g.targets[i].commit+".."+target.targets[i].commit); err == nil {
			k, _ := strconv.Atoi(strings.TrimSpace(n))
			out.Behind += k
		}
		theirs := map[string]bool{}
		names, err := git(r.path, "diff", "--name-only", "--no-renames", "-z", mb, target.targets[i].commit)
		if err != nil {
			return nil, err
		}
		for _, n := range strings.Split(names, "\x00") {
			if n != "" {
				id := join(r.prefix, n)
				theirs[id] = true
				if mine[id] {
					out.BothChanged = append(out.BothChanged, id)
				}
			}
		}
		n, err := g.contracts(out, target, i, r, mb, files, mine, theirs)
		if err != nil {
			return nil, err
		}
		left += n
	}
	if left > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d more changed contracts not listed", left))
	}
	if n := len(out.TestsRemoved); n > 40 {
		out.TestsRemoved = out.TestsRemoved[:40]
		out.Notes = append(out.Notes, fmt.Sprintf("%d more removed tests not listed", n-40))
	}
	sort.Strings(out.BothChanged)
	out.Modules = g.newModuleDeps(target, mine)
	// what already has a caller the branch cannot know about comes first
	sort.SliceStable(out.Contracts, func(a, b int) bool {
		x, y := out.Contracts[a], out.Contracts[b]
		if len(x.New) != len(y.New) {
			return len(x.New) > len(y.New)
		}
		return x.Total > y.Total
	})
	return out, nil
}

// signatures lists what a file defines. Overloads share a name, so each has a
// list.
func signatures(e *Extract) map[string][]string {
	out := map[string][]string{}
	if e != nil {
		for _, s := range e.Symbols {
			out[qualified(s)] = append(out[qualified(s)], s.Sig)
		}
	}
	for _, l := range out {
		sort.Strings(l)
	}
	return out
}

func (g *Graph) contracts(out *Comparison, target *Graph, i int, r repo, mb string, files []ChangedFile, mine, theirs map[string]bool) (int, error) {
	var specs []string
	var idx []int
	for k, c := range files {
		kind := classify(c.old)
		if c.old == "" || strings.Contains(c.old, "\n") || kind == "" || kind == "readme" || strings.HasPrefix(kind, "manifest:") {
			continue
		}
		specs, idx = append(specs, mb+":"+c.old), append(idx, k)
	}
	old := make([]*Extract, len(files))
	if err := catFiles(r.path, specs, func(n int, data []byte) {
		old[idx[n]] = safeExtract(classify(files[idx[n]].old), data)
	}); err != nil {
		return 0, err
	}
	left := 0
	for k, c := range files {
		if old[k] == nil {
			continue
		}
		before, after := signatures(old[k]), map[string][]string{}
		if f := g.files[c.Path]; f != nil && c.Status != "deleted" {
			after = signatures(f.Extract)
		}
		if IsTest(c.old) {
			if c.Status == "deleted" {
				out.TestsRemoved = append(out.TestsRemoved, c.Path+" (whole file)")
				continue
			}
			for _, q := range sortedKeys(before) {
				if after[q] == nil && !g.defined(q[strings.LastIndexByte(q, '.')+1:]) {
					out.TestsRemoved = append(out.TestsRemoved, c.Path+": "+q)
				}
			}
			continue
		}
		for _, q := range sortedKeys(before) {
			was, is := strings.Join(before[q], " | "), strings.Join(after[q], " | ")
			name := q[strings.LastIndexByte(q, '.')+1:]
			if was == is && after[q] != nil {
				continue
			}
			if after[q] == nil {
				if g.defined(name) {
					continue // moved, or still there under another type
				}
				is = ""
			}
			if len(out.Contracts) >= maxContracts {
				left++
				continue
			}
			cc := ContractChange{Symbol: q, Path: c.Path, Before: was, After: is}
			if cc.Before == "" {
				cc.Before = q
			}
			if len(name) >= 3 && reIdent.MatchString(name) {
				refs, err := target.grep(i, r, name)
				if err != nil {
					return left, err
				}
				seen := map[string]bool{}
				for _, ref := range refs {
					// a file both sides changed may hold a call this branch
					// has never seen
					if (mine[ref.Path] && !theirs[ref.Path]) || ref.Path == join(r.prefix, c.old) {
						continue
					}
					at := ref.Path + ":" + strconv.Itoa(ref.Line)
					if seen[at] {
						continue
					}
					seen[at] = true
					cc.Total++
					if theirs[ref.Path] && len(cc.New) < 8 {
						cc.New = append(cc.New, at)
					} else if len(cc.Callers) < 8 {
						cc.Callers = append(cc.Callers, at)
					}
				}
			}
			out.Contracts = append(out.Contracts, cc)
		}
	}
	return left, nil
}

func sortedKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// newModuleDeps finds modules that only depend on each other because of the
// files changed here.
func (g *Graph) newModuleDeps(target *Graph, changed map[string]bool) []string {
	edges := func(x *Graph, only map[string]bool) map[[2]string]bool {
		out := map[[2]string]bool{}
		for id, f := range x.files {
			if only != nil && !only[id] {
				continue
			}
			from := x.moduleID(id)
			for _, d := range f.deps {
				for _, t := range x.expand(d) {
					if to := x.moduleID(t); to != from {
						out[[2]string{from, to}] = true
					}
				}
			}
		}
		return out
	}
	had, all := edges(target, nil), edges(g, nil)
	out := []string{}
	for e := range edges(g, changed) {
		if had[e] {
			continue
		}
		s := e[0] + " → " + e[1]
		if all[[2]string{e[1], e[0]}] {
			s += " (and back: this makes a cycle)"
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// InRepo gives a workspace path as it is within one repository.
func (g *Graph) InRepo(id, repoPath string) (string, bool) {
	for _, r := range g.repos {
		if r.path != repoPath {
			continue
		}
		if r.prefix == "" {
			return id, true
		}
		return strings.CutPrefix(id, r.prefix+"/")
	}
	return "", false
}

// Markdown is the comparison as text, for a prompt.
func (c *Comparison) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Compared with `%s` as it is now, which has %d commits this branch does not.\n\n", c.Target, c.Behind)
	section := func(title string, list []string) {
		if len(list) == 0 {
			return
		}
		b.WriteString("### " + title + "\n\n")
		for i, s := range list {
			if i == 40 {
				fmt.Fprintf(&b, "- … %d more\n", len(list)-i)
				break
			}
			b.WriteString("- " + s + "\n")
		}
		b.WriteString("\n")
	}
	list := []string{}
	for _, x := range c.Contracts {
		s := fmt.Sprintf("`%s` in %s: ", x.Symbol, x.Path)
		if x.After == "" {
			s += "removed"
		} else {
			s += fmt.Sprintf("was `%s`, now `%s`", x.Before, x.After)
		}
		if len(x.New) > 0 {
			s += ". **Used on the target in files changed there after this branch started:** " + strings.Join(x.New, ", ")
		}
		if len(x.Callers) > 0 {
			s += ". Used in files this branch does not touch: " + strings.Join(x.Callers, ", ")
		}
		if n := x.Total - len(x.New) - len(x.Callers); n > 0 {
			s += fmt.Sprintf(" and %d more", n)
		}
		list = append(list, s)
	}
	section("Signatures changed and things removed (uses are matched by name)", list)
	section("Changed on both branches since they parted", c.BothChanged)
	section("Modules that now depend on each other and did not before", c.Modules)
	section("Tests removed", c.TestsRemoved)
	section("Notes", c.Notes)
	return b.String()
}

// Markdown is the guide in brief, for an agent that cannot call for it.
func (r *Review) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d files changed, %d lines added, %d removed.\n\n", r.Files, r.Added, r.Removed)
	b.WriteString("### Read in this order\n\n")
	n := 0
	for _, s := range r.Steps {
		for _, f := range s.Files {
			if n++; n > 80 {
				continue
			}
			fmt.Fprintf(&b, "- %s (%s", f.Path, f.Status)
			if f.UsedBy > 0 {
				fmt.Fprintf(&b, ", used by %d files", f.UsedBy)
			}
			b.WriteString(")\n")
		}
	}
	if n > 80 {
		fmt.Fprintf(&b, "- … %d more\n", n-80)
	}
	if len(r.Attention) > 0 {
		b.WriteString("\n### Look closer at\n\n")
		for _, a := range r.Attention {
			at := a.Path
			if a.Line > 0 {
				at += ":" + strconv.Itoa(a.Line)
			}
			fmt.Fprintf(&b, "- %s: %s", at, a.Detail)
			if len(a.Where) > 0 {
				b.WriteString(" (" + strings.Join(a.Where, ", ") + ")")
			}
			b.WriteString("\n")
		}
	}
	if r.AffectedTotal > 0 {
		fmt.Fprintf(&b, "\n### Unchanged files that import what changed (%d)\n\n", r.AffectedTotal)
		for i, f := range r.Affected {
			if i == 40 {
				b.WriteString("- …\n")
				break
			}
			b.WriteString("- " + f.Path + " (through " + f.Via + ")\n")
		}
	}
	if len(r.Tests) > 0 {
		b.WriteString("\n### Tests that reach the change\n\n- " + strings.Join(r.Tests, "\n- ") + "\n")
	}
	return b.String() + "\n"
}
