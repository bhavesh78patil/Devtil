package codegraph

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
)

// RepoAt says exactly which state of a repository an answer is about.
type RepoAt struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Commit      string `json:"commit"`
	Uncommitted int    `json:"uncommittedFiles,omitempty"`
	// Note is set when the branch asked for does not exist here and the
	// checked-out one was used instead.
	Note  string `json:"note,omitempty"`
	Error string `json:"error,omitempty"`
}

// file is a node of the graph. Its id is its path within the workspace.
type file struct {
	id     string
	repo   int
	rel    string
	module *module
	*Extract
	deps []string // ids, or "dir/" for a whole package
	ext  []string // third-party packages
}

type module struct {
	id   string // folder within the workspace, "." for the top
	name string
	kind string
	desc string
}

// Graph is a workspace at one branch, with every import resolved.
type Graph struct {
	Workspace Workspace
	Branch    string
	Repos     []RepoAt

	repos   []repo
	targets []target
	files   map[string]*file
	ids     []string
	modules []*module
	rev     map[string][]string // id or "dir/" -> files that import it
	dirs    map[string][]string // "dir/" -> source files directly in it
	stat    indexStat
}

// Graph brings a workspace's graph for a branch up to date and returns it.
// Without a branch each repository is taken as it is checked out, uncommitted
// changes included. A repository that lacks the branch falls back to what it
// has checked out, and says so.
func (s *Store) Graph(w Workspace, branch string, force bool) (*Graph, error) {
	repos := reposOf(w)
	if len(repos) == 0 {
		return nil, fmt.Errorf("no git repository left in %s", strings.Join(w.Roots, ", "))
	}
	g := &Graph{Workspace: w, Branch: branch, repos: repos, Repos: make([]RepoAt, len(repos)), targets: make([]target, len(repos)),
		files: map[string]*file{}, rev: map[string][]string{}, dirs: map[string][]string{}}
	snaps := make([]*snapshot, len(repos))
	stats := make([]indexStat, len(repos))
	errs := make([]error, len(repos))
	found := make([]bool, len(repos))

	each := func(fn func(i int, r repo)) {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for i, r := range repos {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				fn(i, r)
			}()
		}
		wg.Wait()
	}
	each(func(i int, r repo) {
		g.targets[i], errs[i] = pick(r, branch)
		found[i] = errs[i] == nil && !g.targets[i].fallback
	})
	if branch != "" {
		any := false
		for _, f := range found {
			any = any || f
		}
		if !any {
			return nil, fmt.Errorf("no repository in this workspace has a branch %q", branch)
		}
	}
	each(func(i int, r repo) {
		if errs[i] == nil {
			snaps[i], stats[i], errs[i] = s.ensure(r, g.targets[i], force)
		}
	})

	g.stat.Reused = true
	ok := false
	for i, r := range repos {
		at := RepoAt{Repo: r.label(), Branch: g.targets[i].branch}
		if errs[i] != nil {
			at.Error = errs[i].Error()
			g.Repos[i] = at
			continue
		}
		ok = true
		at.Commit, at.Uncommitted = short(snaps[i].Commit), snaps[i].Uncommitted
		if g.targets[i].fallback {
			at.Note = fmt.Sprintf("has no branch %q; its checked-out branch is used", branch)
		}
		g.Repos[i] = at
		g.stat.Files += stats[i].Files
		g.stat.Parsed += stats[i].Parsed
		g.stat.Reused = g.stat.Reused && stats[i].Reused
		for p, key := range snaps[i].Files {
			id := join(r.prefix, p)
			g.files[id] = &file{id: id, repo: i, rel: p, Extract: snaps[i].extracts[key]}
		}
	}
	if !ok {
		return nil, fmt.Errorf("%s: %s", g.Repos[0].Repo, g.Repos[0].Error)
	}
	g.build()
	return g, nil
}

func short(c string) string {
	if len(c) > 10 {
		return c[:10]
	}
	return c
}

func join(prefix, p string) string {
	if prefix == "" {
		return p
	}
	return prefix + "/" + p
}

func dirOf(id string) string {
	d := path.Dir(id)
	return d
}

func (f *file) source() bool {
	return !strings.HasPrefix(f.Lang, "manifest:") && f.Lang != "readme"
}

func (g *Graph) build() {
	for id := range g.files {
		g.ids = append(g.ids, id)
	}
	sort.Strings(g.ids)

	mods := map[string]*module{}
	readmes := map[string]string{}
	for _, id := range g.ids {
		f := g.files[id]
		if f.Lang == "readme" {
			readmes[dirOf(id)] = f.Pkg
			continue
		}
		kind, ok := strings.CutPrefix(f.Lang, "manifest:")
		if !ok || strings.Contains("/"+id, "/testdata/") || strings.Contains("/"+id, "/fixtures/") {
			continue
		}
		dir := dirOf(id)
		m := mods[dir]
		if m == nil {
			m = &module{id: dir, kind: kind}
			mods[dir] = m
		}
		if m.name == "" && f.Pkg != "" {
			m.name, m.kind = f.Pkg, kind
		}
	}
	// Every repository is a module even without a manifest, so no file is
	// left outside the map.
	for i, r := range g.repos {
		root := r.prefix
		if root == "" {
			root = "."
		}
		if g.Repos[i].Error == "" && mods[root] == nil {
			mods[root] = &module{id: root, kind: "repository", name: r.label()}
		}
	}
	for dir, m := range mods {
		if m.name == "" {
			m.name = path.Base(dir)
			if dir == "." {
				m.name = g.repos[0].label()
			}
		}
		m.desc = readmes[dir]
		g.modules = append(g.modules, m)
	}
	sort.Slice(g.modules, func(a, b int) bool { return g.modules[a].id < g.modules[b].id })

	for _, id := range g.ids {
		f := g.files[id]
		for d := dirOf(id); ; d = path.Dir(d) {
			if m := mods[d]; m != nil {
				f.module = m
				break
			}
			if d == "." || d == "/" {
				break
			}
		}
		if f.source() {
			d := dirOf(id) + "/"
			g.dirs[d] = append(g.dirs[d], id)
		}
	}
	g.resolve(mods)
	for _, id := range g.ids {
		for _, t := range g.files[id].deps {
			g.rev[t] = append(g.rev[t], id)
		}
	}
}

// ---- import resolution -----------------------------------------------------------

type resolver struct {
	g       *Graph
	goMods  map[string]string // module path -> folder
	goPaths []string          // longest first
	npm     map[string]string
	cargo   map[string]string
	dart    map[string]string
	types   map[string]string   // package-qualified type -> file (JVM, PHP)
	spaces  map[string][]string // package or namespace -> folders
	suffix  map[string][]string // base name -> files, for C and proto includes
}

func (g *Graph) resolve(mods map[string]*module) {
	r := &resolver{g: g, goMods: map[string]string{}, npm: map[string]string{}, cargo: map[string]string{}, dart: map[string]string{},
		types: map[string]string{}, spaces: map[string][]string{}, suffix: map[string][]string{}}
	for _, m := range g.modules {
		switch m.kind {
		case "go":
			r.goMods[m.name] = m.id
			r.goPaths = append(r.goPaths, m.name)
		case "npm":
			r.npm[m.name] = m.id
		case "cargo":
			r.cargo[strings.ReplaceAll(m.name, "-", "_")] = m.id
		case "dart":
			r.dart[m.name] = m.id
		}
	}
	sort.Slice(r.goPaths, func(a, b int) bool { return len(r.goPaths[a]) > len(r.goPaths[b]) })
	for _, id := range g.ids {
		f := g.files[id]
		switch f.Lang {
		case "java", "kotlin", "scala", "php", "csharp":
			if f.Pkg == "" {
				continue
			}
			dir := dirOf(id) + "/"
			if !has(r.spaces[f.Pkg], dir) {
				r.spaces[f.Pkg] = append(r.spaces[f.Pkg], dir)
			}
			for _, s := range f.Symbols {
				if s.In == "" {
					if _, taken := r.types[f.Pkg+"."+s.Name]; !taken {
						r.types[f.Pkg+"."+s.Name] = id
					}
				}
			}
		case "c", "proto":
			r.suffix[path.Base(id)] = append(r.suffix[path.Base(id)], id)
		}
	}
	for _, id := range g.ids {
		f := g.files[id]
		if !f.source() {
			continue
		}
		var deps, ext []string
		for _, imp := range f.Imports {
			t, e := r.one(f, imp)
			for _, d := range t {
				if d != id && d != dirOf(id)+"/" {
					deps = append(deps, d)
				}
			}
			if e != "" {
				ext = append(ext, e)
			}
		}
		f.deps, f.ext = uniq(deps), uniq(ext)
	}
}

func has(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (r *resolver) file(id string) []string {
	if f := r.g.files[id]; f != nil && f.source() {
		return []string{id}
	}
	return nil
}

func (r *resolver) try(ids ...string) []string {
	for _, id := range ids {
		if t := r.file(path.Clean(id)); t != nil {
			return t
		}
	}
	return nil
}

var jsExts = []string{"", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".vue", ".svelte", "/index.ts", "/index.tsx", "/index.js", "/index.jsx", "/index.mjs"}

func (r *resolver) js(base string) []string {
	base = path.Clean(base)
	for _, x := range jsExts {
		if t := r.file(base + x); t != nil {
			return t
		}
	}
	// TypeScript sources import the .js file they will become.
	if e := path.Ext(base); e == ".js" || e == ".jsx" || e == ".mjs" {
		stem := strings.TrimSuffix(base, e)
		return r.try(stem+".ts", stem+".tsx", stem+".mts")
	}
	return nil
}

// one resolves an import to files in the workspace, or to the name of a
// third-party package. Neither means the standard library or something the
// resolver does not understand.
func (r *resolver) one(f *file, imp string) (deps []string, ext string) {
	g := r.g
	dir := dirOf(f.id)
	mod := "."
	if f.module != nil {
		mod = f.module.id
	}
	switch f.Lang {
	case "go":
		for _, m := range r.goPaths {
			if imp == m || strings.HasPrefix(imp, m+"/") {
				d := path.Join(r.goMods[m], strings.TrimPrefix(imp, m))
				if len(g.dirs[d+"/"]) > 0 {
					return []string{d + "/"}, ""
				}
				return nil, ""
			}
		}
		parts := strings.Split(imp, "/")
		if !strings.Contains(parts[0], ".") {
			return nil, ""
		}
		return nil, strings.Join(parts[:min(3, len(parts))], "/")

	case "js", "ts":
		if strings.HasPrefix(imp, ".") {
			return r.js(path.Join(dir, imp)), ""
		}
		if rest, ok := strings.CutPrefix(imp, "@/"); ok {
			if t := r.js(path.Join(mod, "src", rest)); t != nil {
				return t, ""
			}
			return r.js(path.Join(mod, rest)), ""
		}
		if rest, ok := strings.CutPrefix(imp, "~/"); ok {
			if t := r.js(path.Join(mod, "src", rest)); t != nil {
				return t, ""
			}
			return r.js(path.Join(mod, rest)), ""
		}
		parts := strings.SplitN(imp, "/", 3)
		name, sub := parts[0], strings.Join(parts[1:], "/")
		if strings.HasPrefix(imp, "@") && len(parts) > 1 {
			name, sub = parts[0]+"/"+parts[1], strings.Join(parts[2:], "/")
		}
		if d, ok := r.npm[name]; ok {
			if sub != "" {
				if t := r.js(path.Join(d, "src", sub)); t != nil {
					return t, ""
				}
				if t := r.js(path.Join(d, sub)); t != nil {
					return t, ""
				}
			}
			for _, c := range []string{"src/index", "src/main", "index", "lib/index", "main"} {
				if t := r.js(path.Join(d, c)); t != nil {
					return t, ""
				}
			}
			return []string{d + "/"}, ""
		}
		if strings.HasPrefix(imp, "node:") || strings.HasPrefix(imp, "/") || strings.HasPrefix(imp, "#") || nodeBuiltin[name] || strings.Contains(name, ":") {
			return nil, ""
		}
		return nil, name

	case "python":
		from, name, isFrom := strings.Cut(imp, "#")
		at := func(base, dotted string) []string {
			p := path.Join(base, strings.ReplaceAll(dotted, ".", "/"))
			var c []string
			if isFrom && name != "*" {
				c = append(c, p+"/"+name+".py", p+"/"+name+"/__init__.py")
			}
			return r.try(append(c, p+".py", p+"/__init__.py")...)
		}
		if strings.HasPrefix(from, ".") {
			rest := strings.TrimLeft(from, ".")
			base := dir
			for i := 1; i < len(from)-len(rest); i++ {
				base = path.Dir(base)
			}
			return at(base, rest), ""
		}
		root := g.repos[f.repo].prefix
		if root == "" {
			root = "."
		}
		for d := dir; ; d = path.Dir(d) {
			if t := at(d, from); t != nil {
				return t, ""
			}
			if d == root || d == "." || d == "/" {
				break
			}
		}
		if t := at(path.Join(mod, "src"), from); t != nil {
			return t, ""
		}
		top, _, _ := strings.Cut(from, ".")
		if pyStdlib[top] {
			return nil, ""
		}
		return nil, top

	case "java", "kotlin", "scala", "php":
		if pkg, ok := strings.CutSuffix(imp, ".*"); ok {
			return r.spaces[pkg], ""
		}
		for name := imp; ; { // a nested type is in the file of the outer one
			if id, ok := r.types[name]; ok {
				return []string{id}, ""
			}
			i := strings.LastIndexByte(name, '.')
			if i < 0 {
				break
			}
			name = name[:i]
		}
		for _, std := range []string{"java.", "javax.", "jdk.", "sun.", "kotlin.", "kotlinx.", "scala.", "android."} {
			if strings.HasPrefix(imp, std) {
				return nil, ""
			}
		}
		parts := strings.Split(imp, ".")
		return nil, strings.Join(parts[:min(3, max(1, len(parts)-1))], ".")

	case "csharp":
		if d := r.spaces[imp]; d != nil {
			return d, ""
		}
		if imp == "System" || strings.HasPrefix(imp, "System.") {
			return nil, ""
		}
		parts := strings.Split(imp, ".")
		return nil, strings.Join(parts[:min(2, len(parts))], ".")

	case "rust":
		stem := strings.TrimSuffix(path.Base(f.id), ".rs")
		own := path.Join(dir, stem) // where this file's submodules live
		if stem == "mod" || stem == "lib" || stem == "main" {
			own = dir
		}
		if m, ok := strings.CutPrefix(imp, "mod:"); ok {
			return r.try(path.Join(own, m+".rs"), path.Join(own, m, "mod.rs")), ""
		}
		parts := strings.Split(imp, "::")
		var base string
		switch parts[0] {
		case "crate":
			base = path.Join(mod, "src")
		case "self":
			base = own
		case "super":
			base = path.Dir(own)
		case "std", "core", "alloc":
			return nil, ""
		default:
			d, ok := r.cargo[parts[0]]
			if !ok {
				if parts[0] != "" && parts[0] == strings.ToLower(parts[0]) && len(r.try(path.Join(own, parts[0]+".rs"), path.Join(own, parts[0], "mod.rs"))) == 0 {
					return nil, parts[0]
				}
				return nil, ""
			}
			base = path.Join(d, "src")
		}
		rest := parts[1:]
		for len(rest) > 0 && rest[0] == "super" {
			base, rest = path.Dir(base), rest[1:]
		}
		for n := len(rest); n > 0; n-- {
			p := path.Join(append([]string{base}, rest[:n]...)...)
			if t := r.try(p+".rs", p+"/mod.rs"); t != nil {
				return t, ""
			}
		}
		return r.try(base+"/lib.rs", base+"/mod.rs", base+".rs"), ""

	case "ruby":
		if strings.HasPrefix(imp, "./") {
			p := path.Join(dir, imp)
			return r.try(p, p+".rb"), ""
		}
		if t := r.try(path.Join(mod, "lib", imp+".rb"), path.Join(mod, imp+".rb"), path.Join(mod, "app", imp+".rb")); t != nil {
			return t, ""
		}
		top, _, _ := strings.Cut(imp, "/")
		return nil, top

	case "dart":
		if strings.HasPrefix(imp, "dart:") {
			return nil, ""
		}
		if p, ok := strings.CutPrefix(imp, "package:"); ok {
			name, sub, _ := strings.Cut(p, "/")
			if d, ok := r.dart[name]; ok {
				return r.try(path.Join(d, "lib", sub)), ""
			}
			return nil, name
		}
		return r.try(path.Join(dir, imp)), ""

	case "c", "proto":
		if t := r.try(path.Join(dir, imp), path.Join(mod, imp), path.Join(mod, "include", imp), path.Join(mod, "src", imp)); t != nil {
			return t, ""
		}
		var match []string
		for _, id := range r.suffix[path.Base(imp)] {
			if strings.HasSuffix(id, "/"+strings.TrimPrefix(imp, "./")) {
				match = append(match, id)
			}
		}
		if len(match) == 1 {
			return match, ""
		}
	}
	return nil, ""
}

func set(names string) map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(names) {
		m[n] = true
	}
	return m
}

var (
	nodeBuiltin = set("assert async_hooks buffer child_process cluster console constants crypto dgram dns domain events fs http http2 https inspector module net os path perf_hooks process punycode querystring readline repl stream string_decoder timers tls tty url util v8 vm worker_threads zlib")
	pyStdlib    = set("__future__ abc argparse array ast asyncio atexit base64 binascii bisect builtins bz2 calendar cgi cmath cmd code codecs collections colorsys concurrent configparser contextlib contextvars copy csv ctypes curses dataclasses datetime dbm decimal difflib dis doctest email encodings enum errno faulthandler fcntl filecmp fileinput fnmatch fractions ftplib functools gc getopt getpass gettext glob graphlib grp gzip hashlib heapq hmac html http imaplib importlib inspect io ipaddress itertools json keyword linecache locale logging lzma mailbox marshal math mimetypes mmap multiprocessing netrc numbers operator optparse os pathlib pdb pickle pkgutil platform plistlib poplib posixpath pprint profile pstats pty pwd queue quopri random re readline reprlib resource runpy sched secrets select selectors shelve shlex shutil signal site smtplib socket socketserver sqlite3 ssl stat statistics string struct subprocess symtable sys sysconfig syslog tarfile tempfile termios textwrap threading time timeit tkinter token tokenize tomllib trace traceback tracemalloc tty turtle types typing unicodedata unittest urllib uuid venv warnings wave weakref webbrowser winreg wsgiref xml xmlrpc zipapp zipfile zipimport zlib zoneinfo")
)

// expand turns a dependency target into the files it stands for.
func (g *Graph) expand(t string) []string {
	if strings.HasSuffix(t, "/") {
		return g.dirs[t]
	}
	return []string{t}
}

// dependents are the files that import a file, directly or through its
// package.
func (g *Graph) dependents(id string) []string {
	f := g.files[id]
	out := append([]string{}, g.rev[id]...)
	// Nothing outside a Go package can import its _test files.
	if f != nil && !(f.Lang == "go" && IsTest(id)) {
		for _, d := range g.rev[dirOf(id)+"/"] {
			if g.files[d].Lang == f.Lang || (jsFamily(g.files[d].Lang) && jsFamily(f.Lang)) || (jvm(g.files[d].Lang) && jvm(f.Lang)) {
				out = append(out, d)
			}
		}
	}
	sort.Strings(out)
	return uniq(out)
}

func jsFamily(l string) bool { return l == "js" || l == "ts" }
func jvm(l string) bool      { return l == "java" || l == "kotlin" || l == "scala" }
