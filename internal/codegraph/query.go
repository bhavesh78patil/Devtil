package codegraph

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Count is a name and how often it occurs.
type Count struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func top(m map[string]int, n int) []Count {
	out := make([]Count, 0, len(m))
	for k, v := range m {
		out = append(out, Count{k, v})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Count != out[b].Count {
			return out[a].Count > out[b].Count
		}
		return out[a].Name < out[b].Name
	})
	if n > 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

func (g *Graph) moduleID(id string) string {
	if f := g.files[id]; f != nil && f.module != nil {
		return f.module.id
	}
	return "."
}

// Generated is what bringing the graph up to date took.
type Generated struct {
	Files  int  `json:"files"`
	Read   int  `json:"filesRead"`
	Reused bool `json:"alreadyCurrent"`
}

func (g *Graph) Generated() Generated {
	return Generated{g.stat.Files, g.stat.Parsed, g.stat.Reused}
}

// ---- overview --------------------------------------------------------------------

type ModuleInfo struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Kind        string       `json:"kind"`
	Description string       `json:"description,omitempty"`
	Files       int          `json:"files"`
	Tests       int          `json:"testFiles"`
	Lines       int          `json:"lines"`
	Languages   []Count      `json:"languages,omitempty"`
	DependsOn   []Count      `json:"dependsOn,omitempty"`
	UsedBy      []Count      `json:"usedBy,omitempty"`
	External    []Count      `json:"externalPackages,omitempty"`
	EntryPoints []string     `json:"entryPoints,omitempty"`
	Folders     []FolderInfo `json:"folders,omitempty"`
}

type FolderInfo struct {
	Path      string   `json:"path"`
	Files     int      `json:"files"`
	Lines     int      `json:"lines"`
	DependsOn []string `json:"dependsOn,omitempty"`
	UsedBy    int      `json:"usedByFolders"`
	Defines   []string `json:"defines,omitempty"`
}

type KeyFile struct {
	Path    string   `json:"path"`
	UsedBy  int      `json:"usedByFiles"`
	Defines []string `json:"defines,omitempty"`
}

type Overview struct {
	Workspace string       `json:"workspace"`
	Repos     []RepoAt     `json:"repos"`
	Files     int          `json:"files"`
	Lines     int          `json:"lines"`
	Symbols   int          `json:"symbols"`
	Languages []Count      `json:"languages"`
	Modules   []ModuleInfo `json:"modules"`
	KeyFiles  []KeyFile    `json:"keyFiles,omitempty"`
	Notes     []string     `json:"notes,omitempty"`
}

// Overview is the map to plan from: modules, how they depend on each other,
// and the files most of the code leans on. With a module it goes into that
// module's folders.
func (g *Graph) Overview(only string) (*Overview, error) {
	if only != "" {
		m := g.findModule(only)
		if m == nil {
			var ids []string
			for _, m := range g.modules {
				ids = append(ids, m.id)
			}
			return nil, fmt.Errorf("no module %q — there are: %s", only, listed(ids, 40))
		}
		only = m.id
	}
	o := &Overview{Workspace: g.Workspace.ID, Repos: g.Repos, Modules: []ModuleInfo{}}
	langs := map[string]int{}
	info := map[string]*ModuleInfo{}
	modLangs, modExt, out, in := map[string]map[string]int{}, map[string]map[string]int{}, map[string]map[string]int{}, map[string]map[string]int{}
	bump := func(m map[string]map[string]int, a, b string) {
		if m[a] == nil {
			m[a] = map[string]int{}
		}
		m[a][b]++
	}
	for _, m := range g.modules {
		info[m.id] = &ModuleInfo{ID: m.id, Name: m.name, Kind: m.kind, Description: m.desc}
	}
	for _, id := range g.ids {
		f := g.files[id]
		if !f.source() {
			continue
		}
		mid := g.moduleID(id)
		mi := info[mid]
		o.Files++
		o.Lines += f.Lines
		o.Symbols += len(f.Symbols)
		langs[f.Lang]++
		mi.Files++
		mi.Lines += f.Lines
		if IsTest(f.rel) {
			mi.Tests++
		} else if isEntry(f) {
			mi.EntryPoints = append(mi.EntryPoints, id)
		}
		bump(modLangs, mid, f.Lang)
		for _, e := range f.ext {
			bump(modExt, mid, e)
		}
		seen := map[string]bool{}
		for _, t := range f.deps {
			ex := g.expand(t)
			if len(ex) == 0 {
				continue
			}
			if to := g.moduleID(ex[0]); to != mid && !seen[to] {
				seen[to] = true
				bump(out, mid, to)
				bump(in, to, mid)
			}
		}
	}
	o.Languages = top(langs, 0)
	for _, m := range g.modules {
		mi := info[m.id]
		if (only != "" && m.id != only) || mi.Files == 0 {
			continue
		}
		mi.Languages, mi.DependsOn, mi.UsedBy = top(modLangs[m.id], 6), top(out[m.id], 0), top(in[m.id], 0)
		mi.External = top(modExt[m.id], 12)
		if len(mi.EntryPoints) > 10 {
			mi.EntryPoints = mi.EntryPoints[:10]
		}
		limit := 12
		if only != "" {
			limit = 80
		} else if len(g.modules) > 25 {
			limit = 0 // a long list of modules is a map already
		} else if len(g.modules) > 3 {
			limit = 5
		}
		if limit > 0 {
			mi.Folders = g.folders(m.id, limit)
		}
		if only == "" { // an agent pays for every line; module= has the rest
			for i := range mi.Folders {
				f := &mi.Folders[i]
				if n := len(f.DependsOn); n > 6 {
					f.DependsOn = append(f.DependsOn[:6:6], fmt.Sprintf("… %d more", n-6))
				}
			}
			mi.EntryPoints = mi.EntryPoints[:min(len(mi.EntryPoints), 4)]
			mi.External = mi.External[:min(len(mi.External), 8)]
		}
		o.Modules = append(o.Modules, *mi)
	}
	sort.SliceStable(o.Modules, func(a, b int) bool { return len(o.Modules[a].UsedBy) > len(o.Modules[b].UsedBy) })
	if n := len(o.Modules); n > 120 {
		o.Modules = o.Modules[:120]
		o.Notes = append(o.Notes, fmt.Sprintf("%d more modules not shown", n-120))
	}
	if only == "" && len(o.Modules) > 1 {
		o.Notes = append(o.Notes, "Main folders only. Pass module for all of one module's folders and dependencies.")
	}
	o.KeyFiles = g.keyFiles(only, 15)
	return o, nil
}

func (g *Graph) findModule(ref string) *module {
	ref = strings.Trim(strings.TrimSpace(ref), "/")
	for _, m := range g.modules {
		if m.id == ref {
			return m
		}
	}
	for _, m := range g.modules {
		if strings.EqualFold(m.name, ref) || path.Base(m.id) == ref {
			return m
		}
	}
	return nil
}

func isEntry(f *file) bool {
	base := path.Base(f.rel)
	stem := strings.TrimSuffix(base, path.Ext(base))
	switch f.Lang {
	case "go":
		if f.Pkg != "main" {
			return false
		}
		for _, s := range f.Symbols {
			if s.Name == "main" && s.Kind == "func" {
				return true
			}
		}
		return false
	case "java", "kotlin":
		return strings.HasSuffix(stem, "Application") || stem == "Main"
	case "csharp":
		return stem == "Program"
	case "proto", "sql", "c":
		return false
	}
	return stem == "main" || stem == "manage" || stem == "wsgi" || stem == "__main__" || stem == "cli" ||
		((stem == "index" || stem == "app" || stem == "server" || stem == "run") && strings.Count(f.rel, "/")-strings.Count(f.module.id, "/") <= 2)
}

// headline picks the names that say what a file is for: exported ones first,
// largest first.
func headline(symbols []Symbol, n int) []string {
	s := make([]Symbol, 0, len(symbols))
	for _, x := range symbols {
		if x.In == "" {
			s = append(s, x)
		}
	}
	sort.SliceStable(s, func(a, b int) bool {
		if s[a].Exported != s[b].Exported {
			return s[a].Exported
		}
		return s[a].End-s[a].Line > s[b].End-s[b].Line
	})
	var out []string
	for _, x := range s {
		if len(out) == n {
			break
		}
		out = append(out, x.Name)
	}
	return out
}

func (g *Graph) folders(mod string, limit int) []FolderInfo {
	type agg struct {
		FolderInfo
		syms []Symbol
		out  map[string]bool
	}
	m := map[string]*agg{}
	users := map[string]map[string]bool{}
	for _, id := range g.ids {
		f := g.files[id]
		if !f.source() || g.moduleID(id) != mod || IsTest(f.rel) {
			continue
		}
		d := dirOf(id)
		a := m[d]
		if a == nil {
			a = &agg{FolderInfo: FolderInfo{Path: d}, out: map[string]bool{}}
			m[d] = a
		}
		a.Files++
		a.Lines += f.Lines
		a.syms = append(a.syms, f.Symbols...)
		for _, t := range f.deps {
			for _, x := range g.expand(t) {
				if to := dirOf(x); to != d {
					a.out[to] = true
				}
			}
		}
	}
	for _, id := range g.ids {
		for _, t := range g.files[id].deps {
			for _, x := range g.expand(t) {
				to := dirOf(x)
				if from := dirOf(id); from != to && !IsTest(g.files[id].rel) {
					if users[to] == nil {
						users[to] = map[string]bool{}
					}
					users[to][from] = true
				}
			}
		}
	}
	var out []FolderInfo
	for d, a := range m {
		a.UsedBy = len(users[d])
		a.Defines = headline(a.syms, 6)
		for t := range a.out {
			a.DependsOn = append(a.DependsOn, t)
		}
		sort.Strings(a.DependsOn)
		out = append(out, a.FolderInfo)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].UsedBy != out[b].UsedBy {
			return out[a].UsedBy > out[b].UsedBy
		}
		if out[a].Lines != out[b].Lines {
			return out[a].Lines > out[b].Lines
		}
		return out[a].Path < out[b].Path
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (g *Graph) keyFiles(mod string, n int) []KeyFile {
	var out []KeyFile
	pkgs := map[string]bool{}
	for _, id := range g.ids {
		f := g.files[id]
		if !f.source() || IsTest(f.rel) || (mod != "" && g.moduleID(id) != mod) {
			continue
		}
		if f.Lang == "go" { // imported as a package, so listed as one
			dir := dirOf(id) + "/"
			if !pkgs[dir] {
				pkgs[dir] = true
				if u := len(g.rev[dir]); u > 1 {
					var syms []Symbol
					for _, x := range g.dirs[dir] {
						if !IsTest(x) {
							syms = append(syms, g.files[x].Symbols...)
						}
					}
					out = append(out, KeyFile{dir, u, headline(syms, 5)})
				}
			}
			continue
		}
		if u := len(g.dependents(id)); u > 1 {
			out = append(out, KeyFile{id, u, headline(f.Symbols, 5)})
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].UsedBy > out[b].UsedBy })
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func listed(s []string, n int) string {
	if len(s) > n {
		return strings.Join(s[:n], ", ") + fmt.Sprintf(" and %d more", len(s)-n)
	}
	return strings.Join(s, ", ")
}

// ---- map ---------------------------------------------------------------------------

type MapNode struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Module string `json:"module"`
	Files  int    `json:"files"`
	Lines  int    `json:"lines"`
}

type MapEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Weight int    `json:"weight"`
}

type Map struct {
	Level   string    `json:"level"`
	Nodes   []MapNode `json:"nodes"`
	Edges   []MapEdge `json:"edges"`
	Dropped int       `json:"notShown,omitempty"`
}

// Map is the graph to draw, at one of three zoom levels. within limits it to
// a folder and what is below it.
func (g *Graph) Map(level, within string, limit int) (*Map, error) {
	within = strings.Trim(strings.TrimSpace(within), "/")
	if within == "." {
		within = ""
	}
	group := func(id string) string { return id }
	switch level {
	case "", "auto":
		level = "folder"
		if len(g.modules) >= 4 && within == "" {
			level = "module"
		}
	case "module", "folder", "file":
	default:
		return nil, fmt.Errorf("level must be module, folder or file")
	}
	switch level {
	case "module":
		group = g.moduleID
	case "folder":
		group = dirOf
	}
	nodes := map[string]*MapNode{}
	weight := map[[2]string]int{}
	inScope := func(id string) bool {
		f := g.files[id]
		return f.source() && !IsTest(f.rel) && (within == "" || strings.HasPrefix(id, within+"/"))
	}
	for _, id := range g.ids {
		if !inScope(id) {
			continue
		}
		f, k := g.files[id], group(id)
		n := nodes[k]
		if n == nil {
			n = &MapNode{ID: k, Name: path.Base(k), Module: g.moduleID(id)}
			if k == "." {
				n.Name = f.module.name
			}
			if level == "module" {
				n.Name = f.module.name
			}
			nodes[k] = n
		}
		n.Files++
		n.Lines += f.Lines
		seen := map[string]bool{}
		for _, t := range f.deps {
			for _, x := range g.expand(t) {
				if to := group(x); to != k && inScope(x) && !seen[to] {
					seen[to] = true
					weight[[2]string{k, to}]++
				}
			}
		}
	}
	degree := map[string]int{}
	for e, w := range weight {
		degree[e[0]] += w
		degree[e[1]] += w
	}
	m := &Map{Level: level, Nodes: []MapNode{}, Edges: []MapEdge{}}
	for _, n := range nodes {
		m.Nodes = append(m.Nodes, *n)
	}
	sort.Slice(m.Nodes, func(a, b int) bool {
		x, y := m.Nodes[a], m.Nodes[b]
		if degree[x.ID] != degree[y.ID] {
			return degree[x.ID] > degree[y.ID]
		}
		return x.ID < y.ID
	})
	if limit > 0 && len(m.Nodes) > limit {
		m.Dropped = len(m.Nodes) - limit
		m.Nodes = m.Nodes[:limit]
	}
	kept := map[string]bool{}
	for _, n := range m.Nodes {
		kept[n.ID] = true
	}
	for e, w := range weight {
		if kept[e[0]] && kept[e[1]] {
			m.Edges = append(m.Edges, MapEdge{e[0], e[1], w})
		}
	}
	sort.Slice(m.Edges, func(a, b int) bool {
		if m.Edges[a].From != m.Edges[b].From {
			return m.Edges[a].From < m.Edges[b].From
		}
		return m.Edges[a].To < m.Edges[b].To
	})
	return m, nil
}

var reMermaid = regexp.MustCompile(`[^\w ./@:-]`)

// Mermaid renders a map as a diagram most agent hosts and Markdown viewers
// can draw.
func (m *Map) Mermaid() string {
	var b strings.Builder
	b.WriteString("flowchart LR\n")
	ref := map[string]string{}
	for i, n := range m.Nodes {
		ref[n.ID] = "n" + strconv.Itoa(i)
		label := n.ID
		if m.Level == "module" || n.ID == "." {
			label = n.Name
		}
		fmt.Fprintf(&b, "  %s[\"%s\"]\n", ref[n.ID], reMermaid.ReplaceAllString(label, "_"))
	}
	for _, e := range m.Edges {
		fmt.Fprintf(&b, "  %s --> %s\n", ref[e.From], ref[e.To])
	}
	return b.String()
}

// ---- search ------------------------------------------------------------------------

type Hit struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	In       string `json:"in,omitempty"`
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Sig      string `json:"signature,omitempty"`
	Exported bool   `json:"exported,omitempty"`
	score    int
}

// Search finds symbols and files by name. Every word must match somewhere in
// the name, the type it belongs to, or the path.
func (g *Graph) Search(query, kind, mod string, limit int) ([]Hit, int, error) {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return nil, 0, errors.New("query is empty")
	}
	if mod != "" {
		m := g.findModule(mod)
		if m == nil {
			return nil, 0, fmt.Errorf("no module %q", mod)
		}
		mod = m.id
	}
	if limit <= 0 {
		limit = 40
	}
	var hits []Hit
	match := func(name, in, p string) int {
		ln, lp := strings.ToLower(name), strings.ToLower(p)
		li := strings.ToLower(in)
		score, inName := 0, false
		for _, w := range words {
			switch {
			case ln == w || li+"."+ln == w:
				score += 100
				inName = true
			case strings.HasPrefix(ln, w):
				score += 40
				inName = true
			case strings.Contains(ln, w):
				score += 20
				inName = true
			case strings.Contains(li, w):
				score += 8
			case strings.Contains(lp, w):
				score += 4
			default:
				return 0
			}
		}
		if !inName {
			return 0
		}
		return score
	}
	for _, id := range g.ids {
		f := g.files[id]
		if !f.source() || (mod != "" && g.moduleID(id) != mod) {
			continue
		}
		penalty := 0
		if IsTest(f.rel) {
			penalty = 15
		}
		if kind == "" || kind == "file" {
			if s := match(path.Base(id), "", id); s > 0 {
				hits = append(hits, Hit{Name: path.Base(id), Kind: "file", Path: id, score: s - penalty})
			}
		}
		if kind == "file" {
			continue
		}
		for _, s := range f.Symbols {
			if kind != "" && s.Kind != kind {
				continue
			}
			if sc := match(s.Name, s.In, id); sc > 0 {
				if s.Exported {
					sc += 3
				}
				hits = append(hits, Hit{s.Name, s.Kind, s.In, id, s.Line, s.Sig, s.Exported, sc - penalty})
			}
		}
	}
	sort.SliceStable(hits, func(a, b int) bool { return hits[a].score > hits[b].score })
	total := len(hits)
	if total > limit {
		hits = hits[:limit]
	}
	return hits, total, nil
}

// ---- one file ------------------------------------------------------------------------

type SymbolInfo struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	In       string `json:"in,omitempty"`
	Line     int    `json:"line"`
	End      int    `json:"endLine,omitempty"`
	Sig      string `json:"signature,omitempty"`
	Exported bool   `json:"exported,omitempty"`
}

type FileInfo struct {
	Path       string       `json:"path"`
	Disk       string       `json:"diskPath,omitempty"` // only when the branch is checked out
	Module     string       `json:"module"`
	Language   string       `json:"language"`
	Lines      int          `json:"lines"`
	Test       bool         `json:"test,omitempty"`
	Symbols    []SymbolInfo `json:"symbols"`
	Imports    []string     `json:"imports"`
	External   []string     `json:"externalPackages,omitempty"`
	ImportedBy []string     `json:"importedBy"`
	Siblings   []string     `json:"samePackage,omitempty"` // Go: visible without an import
}

// relative turns a full path inside a repository or its worktree into a
// workspace path, and tidies any other.
func (g *Graph) relative(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, `\`, "/"))
	for i, r := range g.repos {
		for _, root := range []string{r.path, g.targets[i].worktree} {
			if root == "" {
				continue
			}
			if rest, ok := strings.CutPrefix(p, strings.ReplaceAll(root, `\`, "/")+"/"); ok {
				p = join(r.prefix, rest)
			}
		}
	}
	return path.Clean(strings.TrimPrefix(p, "./"))
}

// locate accepts a workspace path, a full path, or an unambiguous tail of one.
func (g *Graph) locate(p string) (*file, error) {
	p = g.relative(p)
	if f := g.files[p]; f != nil && f.source() {
		return f, nil
	}
	var near []string
	for _, id := range g.ids {
		if g.files[id].source() && strings.HasSuffix(id, "/"+p) {
			near = append(near, id)
		}
	}
	switch len(near) {
	case 1:
		return g.files[near[0]], nil
	case 0:
		return nil, fmt.Errorf("%s is not in the graph for this branch", p)
	}
	return nil, fmt.Errorf("%s could be: %s", p, listed(near, 10))
}

func (g *Graph) File(p string) (*FileInfo, error) {
	f, err := g.locate(p)
	if err != nil {
		return nil, err
	}
	info := &FileInfo{Path: f.id, Module: g.moduleID(f.id), Language: f.Lang, Lines: f.Lines, Test: IsTest(f.rel),
		Symbols: []SymbolInfo{}, Imports: []string{}, External: f.ext, ImportedBy: g.dependents(f.id)}
	if t := g.targets[f.repo]; t.worktree != "" {
		info.Disk = path.Join(strings.ReplaceAll(t.worktree, `\`, "/"), f.rel)
	}
	for _, s := range f.Symbols {
		info.Symbols = append(info.Symbols, SymbolInfo{s.Name, s.Kind, s.In, s.Line, s.End, s.Sig, s.Exported})
	}
	info.Imports = append(info.Imports, f.deps...)
	if f.Lang == "go" {
		for _, id := range g.dirs[dirOf(f.id)+"/"] {
			if id != f.id {
				info.Siblings = append(info.Siblings, id)
			}
		}
	}
	return info, nil
}

// ---- references ------------------------------------------------------------------------

type Ref struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	In   string `json:"in,omitempty"` // the function or type around it
	Test bool   `json:"test,omitempty"`
}

type References struct {
	Symbol      string `json:"symbol"`
	Definitions []Hit  `json:"definitions"`
	Uses        []Ref  `json:"uses"`
	Total       int    `json:"totalUses"`
	Note        string `json:"note"`
}

var reIdent = regexp.MustCompile(`^[\pL_$][\pL\pN_$]*$`)

// References finds where a name is used. git searches the branch itself, so
// nothing about uses has to be stored, and other branches need no checkout.
// Matches are by name: two things that share one are both found.
func (g *Graph) References(symbol string, limit int) (*References, error) {
	symbol = strings.TrimSpace(symbol)
	in := ""
	if i := strings.LastIndexByte(symbol, '.'); i >= 0 {
		in, symbol = symbol[:i], symbol[i+1:]
	}
	if !reIdent.MatchString(symbol) {
		return nil, fmt.Errorf("%q is not a symbol name", symbol)
	}
	if limit <= 0 {
		limit = 60
	}
	out := &References{Symbol: symbol, Definitions: []Hit{}, Uses: []Ref{},
		Note: "Matched by name, so unrelated things with the same name are included, as are mentions in comments and strings."}
	defs := map[string]bool{}
	for _, id := range g.ids {
		for _, s := range g.files[id].Symbols {
			if s.Name == symbol {
				defs[id+":"+strconv.Itoa(s.Line)] = true
				if in == "" || s.In == in {
					out.Definitions = append(out.Definitions, Hit{Name: s.Name, Kind: s.Kind, In: s.In, Path: id, Line: s.Line, Sig: s.Sig, Exported: s.Exported})
				}
			}
		}
	}
	for i, r := range g.repos {
		if g.Repos[i].Error != "" {
			continue
		}
		refs, err := g.grep(i, r, symbol)
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if !defs[ref.Path+":"+strconv.Itoa(ref.Line)] {
				out.Uses = append(out.Uses, ref)
			}
		}
	}
	sort.SliceStable(out.Uses, func(a, b int) bool { return !out.Uses[a].Test && out.Uses[b].Test })
	out.Total = len(out.Uses)
	if out.Total > limit {
		out.Uses = out.Uses[:limit]
	}
	return out, nil
}

const maxGrep = 5000

func (g *Graph) grep(i int, r repo, symbol string) ([]Ref, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	t := g.targets[i]
	args := []string{"grep", "-n", "-w", "-F", "-I", "-z", "--no-color", "--full-name", "-e", symbol}
	dir := r.path
	if t.worktree != "" {
		dir = t.worktree
		args = append(args, "--untracked")
	} else {
		args = append(args, t.commit)
	}
	cmd := gitCmd(ctx, dir, args...)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var out []Ref
	sc := bufio.NewScanner(pipe)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() && len(out) < maxGrep {
		p := strings.SplitN(sc.Text(), "\x00", 3) // path, line, text
		if len(p) < 3 {
			continue
		}
		name := p[0]
		if t.worktree == "" {
			name = strings.TrimPrefix(name, t.commit+":")
		}
		id := join(r.prefix, name)
		f := g.files[id]
		if f == nil || !f.source() {
			continue
		}
		n, _ := strconv.Atoi(p[1])
		out = append(out, Ref{Path: id, Line: n, In: enclosing(f, n), Test: IsTest(f.rel)})
	}
	cancel()   // only matters if the limit was hit
	cmd.Wait() // exits 1 when nothing matched
	return out, nil
}

// enclosing names the smallest symbol around a line.
func enclosing(f *file, line int) string {
	if s := symbolAt(f.Symbols, line); s != nil {
		return qualified(*s)
	}
	return ""
}

func qualified(s Symbol) string {
	if s.In != "" {
		return s.In + "." + s.Name
	}
	return s.Name
}

func symbolAt(symbols []Symbol, line int) *Symbol {
	var best *Symbol
	for i := range symbols {
		s := &symbols[i]
		if s.Line <= line && line <= max(s.End, s.Line) && (best == nil || s.End-s.Line <= best.End-best.Line) {
			best = s
		}
	}
	return best
}

// ---- impact --------------------------------------------------------------------------------

type ImpactFile struct {
	Path string `json:"path"`
	Hops int    `json:"hops"`
	Via  string `json:"via,omitempty"`
}

type Impact struct {
	Of      []string     `json:"of"`
	Modules []Count      `json:"modulesAffected"`
	Files   []ImpactFile `json:"files"`
	Tests   []string     `json:"tests"`
	Total   int          `json:"totalFiles"`
	Note    string       `json:"note,omitempty"`
}

// Impact follows imports backwards: what could break if these files change,
// and which tests reach them.
func (g *Graph) Impact(paths []string, depth, limit int) (*Impact, error) {
	if len(paths) == 0 {
		return nil, errors.New("give at least one path")
	}
	if depth <= 0 {
		depth = 2
	}
	if limit <= 0 {
		limit = 80
	}
	out := &Impact{Files: []ImpactFile{}, Tests: []string{}}
	var start []string
	for _, p := range paths {
		f, err := g.locate(p)
		if err != nil {
			dir := strings.Trim(path.Clean(strings.TrimSpace(p)), "/")
			n := 0
			for _, id := range g.ids {
				if g.files[id].source() && (dir == "." || strings.HasPrefix(id, dir+"/")) {
					start, n = append(start, id), n+1
				}
			}
			if n == 0 {
				return nil, err
			}
			out.Of = append(out.Of, dir+"/")
			continue
		}
		start = append(start, f.id)
		out.Of = append(out.Of, f.id)
	}
	reached, tests := g.reach(start, depth)
	mods := map[string]int{}
	for _, r := range reached {
		mods[g.moduleID(r.Path)]++
	}
	out.Modules, out.Total = top(mods, 0), len(reached)
	if len(reached) > limit {
		reached = reached[:limit]
	}
	out.Files = append(out.Files, reached...)
	out.Tests = append(out.Tests, tests[:min(len(tests), limit)]...)
	out.Note = fmt.Sprintf("Files that import these, up to %d hops. In Go an import is of the whole package; use code_references to narrow to one symbol.", depth)
	return out, nil
}

func (g *Graph) reach(start []string, depth int) (files []ImpactFile, tests []string) {
	seen := map[string]bool{}
	testSeen := map[string]bool{}
	addTest := func(id string) {
		if !testSeen[id] {
			testSeen[id] = true
			tests = append(tests, id)
		}
	}
	for _, s := range start {
		seen[s] = true
	}
	for _, s := range start {
		// Go tests sit in the package and import nothing to reach it.
		if g.files[s].Lang == "go" {
			for _, id := range g.dirs[dirOf(s)+"/"] {
				if IsTest(id) && !seen[id] {
					addTest(id)
				}
			}
		}
	}
	frontier := start
	for hop := 1; hop <= depth && len(frontier) > 0; hop++ {
		var next []string
		for _, s := range frontier {
			for _, id := range g.dependents(s) {
				if seen[id] {
					continue
				}
				seen[id] = true
				if IsTest(g.files[id].rel) {
					addTest(id)
					continue
				}
				files = append(files, ImpactFile{id, hop, s})
				next = append(next, id)
			}
		}
		frontier = next
	}
	return files, tests
}
