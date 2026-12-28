package codegraph

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// extractVersion is bumped whenever extraction changes, which makes every
// stored extract be produced again.
const extractVersion = 1

// Workspace is a set of folders mapped together: a monorepo, or a directory
// holding a system's separate repositories.
type Workspace struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Roots []string `json:"roots"`
}

// Store keeps the workspaces and their graphs under one directory.
type Store struct {
	dir string
	mu  sync.Mutex // guards workspaces.json and the maps
	// repoMu serialises work on one repository, so two agents asking at once
	// index it once.
	repoMu map[string]*sync.Mutex
	cache  map[string]*snapshot
}

var (
	openMu sync.Mutex
	opened = map[string]*Store{}
)

// Open returns the store for a directory. One is shared per process: the UI,
// the MCP endpoint and every agent's endpoint see the same graphs.
func Open(dir string) *Store {
	openMu.Lock()
	defer openMu.Unlock()
	dir = filepath.Clean(dir)
	if s := opened[dir]; s != nil {
		return s
	}
	s := &Store{dir: dir, repoMu: map[string]*sync.Mutex{}, cache: map[string]*snapshot{}}
	opened[dir] = s
	return s
}

// ErrNoWorkspace is returned when nothing has been added yet.
var ErrNoWorkspace = errors.New("no code workspace has been added yet — add one in Devtil's Code Graph tool")

func (s *Store) Workspaces() ([]Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *Store) load() ([]Workspace, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, "workspaces.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Workspace
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("workspaces.json: %w", err)
	}
	return list, nil
}

func (s *Store) save(list []Workspace) error {
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(s.dir, "workspaces.json"), data)
}

var reSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Add registers a workspace. Every root must be a folder that is, or
// contains, a git repository.
func (s *Store) Add(name string, roots []string) (Workspace, error) {
	var clean []string
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if r == "~" || strings.HasPrefix(r, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				r = filepath.Join(home, r[1:])
			}
		}
		if !filepath.IsAbs(r) {
			return Workspace{}, fmt.Errorf("%q is not a full path", r)
		}
		r = filepath.Clean(r)
		if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
			return Workspace{}, fmt.Errorf("%s is not a folder", r)
		}
		if real, err := filepath.EvalSymlinks(r); err == nil {
			r = real // git reports real paths, and the two are compared
		}
		found := discoverRepos(r)
		if len(found) == 0 {
			if _, err := git(r, "--version"); err != nil {
				return Workspace{}, err
			}
			return Workspace{}, fmt.Errorf("no git repository in %s — the graph is kept per branch, so it needs one", r)
		}
		if len(found) == 1 && within(r, found[0]) {
			r = found[0] // a subfolder of a repository stands for the repository
		}
		clean = append(clean, r)
	}
	clean = uniq(clean)
	if len(clean) == 0 {
		return Workspace{}, errors.New("a workspace needs at least one folder")
	}
	if name = strings.TrimSpace(name); name == "" {
		name = filepath.Base(clean[0])
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return Workspace{}, err
	}
	for _, w := range list {
		if strings.Join(w.Roots, "\n") == strings.Join(clean, "\n") {
			return w, nil // already there
		}
	}
	base := strings.Trim(reSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if base == "" {
		base = "workspace"
	}
	id := base
	for n := 2; ; n++ {
		taken := false
		for _, w := range list {
			taken = taken || w.ID == id
		}
		if !taken {
			break
		}
		id = fmt.Sprintf("%s-%d", base, n)
	}
	w := Workspace{ID: id, Name: name, Roots: clean}
	return w, s.save(append(list, w))
}

// Remove forgets a workspace and deletes the graphs no other workspace uses.
// The source itself is never touched.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return err
	}
	var kept []Workspace
	var gone *Workspace
	for i, w := range list {
		if w.ID == id {
			gone = &list[i]
		} else {
			kept = append(kept, w)
		}
	}
	if gone == nil {
		return fmt.Errorf("no workspace %q", id)
	}
	if err := s.save(kept); err != nil {
		return err
	}
	os.Remove(s.commentsFile(*gone))
	used := map[string]bool{}
	for _, w := range kept {
		for _, r := range reposOf(w) {
			used[r.key] = true
		}
	}
	for _, r := range reposOf(*gone) {
		if !used[r.key] {
			os.RemoveAll(filepath.Join(s.dir, "repos", r.key))
			for k := range s.cache {
				if strings.HasPrefix(k, r.key+"\x00") {
					delete(s.cache, k)
				}
			}
		}
	}
	return nil
}

// Find resolves what a caller calls a workspace: its id, its name, or any path
// inside it. A path inside a linked worktree also says which branch is meant.
// Empty works when there is only one.
func (s *Store) Find(ref string) (Workspace, string, error) {
	list, err := s.Workspaces()
	if err != nil {
		return Workspace{}, "", err
	}
	if len(list) == 0 {
		return Workspace{}, "", ErrNoWorkspace
	}
	var names []string
	for _, w := range list {
		names = append(names, w.ID)
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		if len(list) == 1 {
			return list[0], "", nil
		}
		return Workspace{}, "", fmt.Errorf("say which workspace: %s", strings.Join(names, ", "))
	}
	for _, w := range list {
		if w.ID == ref {
			return w, "", nil
		}
	}
	for _, w := range list {
		if strings.EqualFold(w.Name, ref) {
			return w, "", nil
		}
	}
	if filepath.IsAbs(ref) {
		p := filepath.Clean(ref)
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		best, bestLen, branch := -1, 0, ""
		for i, w := range list {
			for _, r := range w.Roots {
				if within(p, r) && len(r) > bestLen {
					best, bestLen, branch = i, len(r), ""
				}
			}
			for _, r := range reposOf(w) {
				trees, _ := worktrees(r.path)
				for _, t := range trees {
					if t.Path != r.path && within(p, t.Path) && len(t.Path) > bestLen {
						best, bestLen, branch = i, len(t.Path), t.Branch
					}
				}
			}
		}
		if best >= 0 {
			return list[best], branch, nil
		}
	}
	return Workspace{}, "", fmt.Errorf("no workspace %q — there are: %s", ref, strings.Join(names, ", "))
}

// Project names the project a caller means, for things that are kept per
// project: a workspace's name, or that of the repository or folder at a path.
// Any other name stays as it is.
func (s *Store) Project(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if w, _, err := s.Find(ref); err == nil {
		return w.Name
	}
	if !filepath.IsAbs(ref) {
		return ref
	}
	if name := repoName(ref); name != "" {
		return name
	}
	return filepath.Base(filepath.Clean(ref))
}

// ProjectAt is Project for a folder, or empty if it is in no project.
func (s *Store) ProjectAt(dir string) string {
	if w, _, err := s.Find(dir); err == nil && filepath.IsAbs(dir) {
		return w.Name
	}
	return repoName(dir)
}

// repoName is the folder name of the repository around a path, which for a
// linked worktree is the one it was made from.
func repoName(p string) string {
	for p = filepath.Clean(p); ; p = filepath.Dir(p) {
		git := filepath.Join(p, ".git")
		if st, err := os.Stat(git); err == nil {
			if !st.IsDir() {
				raw, _ := os.ReadFile(git)
				at := filepath.ToSlash(strings.TrimSpace(strings.TrimPrefix(string(raw), "gitdir:")))
				if i := strings.Index(at, "/.git/worktrees/"); i > 0 {
					return filepath.Base(at[:i])
				}
			}
			return filepath.Base(p)
		}
		if filepath.Dir(p) == p {
			return ""
		}
	}
}

func within(p, root string) bool {
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

// repo is one repository of a workspace.
type repo struct {
	path   string // folder on disk
	prefix string // what its files are prefixed with, "" for a single repository
	key    string // storage key, shared by all of the repository's worktrees
}

func (r repo) label() string {
	if r.prefix == "" {
		return filepath.Base(r.path)
	}
	return r.prefix
}

func reposOf(w Workspace) []repo {
	var out []repo
	seen := map[string]bool{}
	taken := map[string]bool{}
	for _, root := range w.Roots {
		for _, p := range discoverRepos(root) {
			if seen[p] {
				continue
			}
			seen[p] = true
			prefix := ""
			if rel, err := filepath.Rel(root, p); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				prefix = filepath.ToSlash(rel)
			}
			if len(w.Roots) > 1 {
				prefix = strings.TrimSuffix(filepath.Base(root)+"/"+prefix, "/")
				for base, n := prefix, 2; taken[prefix]; n++ {
					prefix = fmt.Sprintf("%s-%d", base, n)
				}
				taken[prefix] = true
			}
			common := filepath.Join(p, ".git")
			if out, err := git(p, "rev-parse", "--git-common-dir"); err == nil {
				common = strings.TrimSpace(out)
				if !filepath.IsAbs(common) {
					common = filepath.Join(p, common)
				}
			}
			sum := sha256.Sum256([]byte(filepath.Clean(common)))
			out = append(out, repo{path: p, prefix: prefix, key: hex.EncodeToString(sum[:8])})
		}
	}
	return out
}

// ---- snapshots -----------------------------------------------------------------

// snapshot is one repository at one branch. On disk it is only the list of
// files and which extract each one has.
type snapshot struct {
	Version     int               `json:"v"`
	Branch      string            `json:"branch"`
	Commit      string            `json:"commit"`
	Uncommitted int               `json:"uncommitted,omitempty"`
	At          time.Time         `json:"at"`
	Files       map[string]string `json:"files"` // path -> extract key

	extracts map[string]*Extract
	worktree string
}

func (s *Store) lock(key string) func() {
	s.mu.Lock()
	m := s.repoMu[key]
	if m == nil {
		m = &sync.Mutex{}
		s.repoMu[key] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (s *Store) repoDir(key string) string { return filepath.Join(s.dir, "repos", key) }

func branchFile(branch string) string {
	sum := sha256.Sum256([]byte(branch))
	return "branch-" + hex.EncodeToString(sum[:8]) + ".json.gz"
}

// indexStat reports what a refresh did.
type indexStat struct {
	Files  int  // files in the graph
	Parsed int  // files that had to be read
	Reused bool // nothing had changed
}

// target is the state of a branch right now, before any file is read.
type target struct {
	branch, commit, worktree string
	fallback                 bool // the repository has no such branch
}

// pick decides what to index in a repository: the named branch, or what is
// checked out. ok is false when there is nothing to index.
func pick(r repo, branch string) (target, error) {
	trees, err := worktrees(r.path)
	if err != nil {
		return target{}, err
	}
	var here target
	for _, t := range trees {
		if branch != "" && t.Branch == branch && branch != "HEAD" {
			return target{branch: branch, commit: t.Commit, worktree: t.Path}, nil
		}
		if t.Path == r.path {
			here = target{branch: t.Branch, commit: t.Commit, worktree: t.Path}
		}
	}
	if branch != "" && branch != here.branch {
		if commit, err := resolveBranch(r.path, branch); err == nil {
			return target{branch: branch, commit: commit}, nil
		}
		here.fallback = true
	}
	if here.commit == "" || strings.Trim(here.commit, "0") == "" {
		return target{}, errors.New("no commits yet")
	}
	return here, nil
}

// ensure returns an up-to-date snapshot, reading only files whose content has
// not been seen on any branch.
func (s *Store) ensure(r repo, t target, force bool) (*snapshot, indexStat, error) {
	defer s.lock(r.key)()
	files, err := lsTree(r.path, t.commit)
	if err != nil {
		return nil, indexStat{}, err
	}
	want := map[string]string{} // path -> extract key
	kinds := map[string]string{}
	hashes := map[string]string{}
	set := func(p, hash string) {
		if kind := classify(p); kind != "" {
			want[p] = hash + "." + kind
			kinds[p], hashes[p] = kind, hash
		}
	}
	for p, h := range files {
		set(p, h)
	}
	disk := map[string][]byte{} // extract key -> uncommitted content
	dirty := 0
	if t.worktree != "" {
		changed, err := uncommitted(t.worktree)
		if err != nil {
			return nil, indexStat{}, err
		}
		for _, p := range changed {
			if classify(p) == "" {
				continue
			}
			dirty++
			data, ok := readWorkFile(t.worktree, p)
			if !ok {
				delete(want, p)
				continue
			}
			set(p, blobHash(data))
			disk[want[p]] = data
		}
	}

	cacheKey := r.key + "\x00" + t.branch
	s.mu.Lock()
	snap := s.cache[cacheKey]
	s.mu.Unlock()
	if snap == nil {
		snap = s.readSnapshot(r.key, t.branch)
	}
	if !force && snap != nil && snap.extracts != nil && sameFiles(snap.Files, want) {
		if snap.Commit != t.commit || snap.Uncommitted != dirty {
			next := *snap
			next.Commit, next.Uncommitted = t.commit, dirty
			snap = &next
			if err := writeGz(filepath.Join(s.repoDir(r.key), branchFile(t.branch)), snap); err != nil {
				return nil, indexStat{}, err
			}
		}
		out := *snap
		out.worktree = t.worktree
		s.remember(cacheKey, &out)
		return &out, indexStat{Files: len(want), Reused: true}, nil
	}

	pool := map[string]*Extract{}
	if !force {
		pool = s.readPool(r.key)
	}
	have := make(map[string]*Extract, len(want))
	var specs []string
	var specKey []string
	queued := map[string]bool{}
	type job struct {
		key, kind string
		data      []byte
	}
	var fromDisk []job
	for p, key := range want {
		if e := pool[key]; e != nil {
			have[key] = e
			continue
		}
		if queued[key] {
			continue
		}
		queued[key] = true
		if data, ok := disk[key]; ok {
			fromDisk = append(fromDisk, job{key, kinds[p], data})
		} else {
			specs = append(specs, hashes[p])
			specKey = append(specKey, key)
		}
	}

	jobs := make(chan job, 64)
	var wg sync.WaitGroup
	var hmu sync.Mutex
	for i := 0; i < max(2, runtime.NumCPU()-1); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				e := safeExtract(j.kind, j.data)
				hmu.Lock()
				have[j.key] = e
				hmu.Unlock()
			}
		}()
	}
	for _, j := range fromDisk {
		jobs <- j
	}
	cerr := catFiles(r.path, specs, func(i int, data []byte) {
		_, kind, _ := strings.Cut(specKey[i], ".")
		jobs <- job{specKey[i], kind, data}
	})
	close(jobs)
	wg.Wait()
	if cerr != nil {
		return nil, indexStat{}, cerr
	}
	// What git would not hand over (too large) is remembered as seen, so it
	// is not asked for again on every refresh.
	for _, key := range specKey {
		if have[key] == nil {
			_, kind, _ := strings.Cut(key, ".")
			have[key] = &Extract{Lang: kind}
		}
	}

	next := &snapshot{Version: extractVersion, Branch: t.branch, Commit: t.commit, Uncommitted: dirty,
		At: time.Now().UTC().Truncate(time.Second), Files: want, extracts: have}
	if err := s.writeRepo(r, next); err != nil {
		return nil, indexStat{}, err
	}
	next.worktree = t.worktree
	s.remember(cacheKey, next)
	return next, indexStat{Files: len(want), Parsed: len(queued)}, nil
}

// safeExtract keeps one unreadable file from failing a whole workspace.
func safeExtract(kind string, data []byte) (e *Extract) {
	defer func() {
		if recover() != nil {
			e = &Extract{Lang: kind}
		}
	}()
	return extract(kind, data)
}

func sameFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// remember keeps the few graphs in use in memory.
func (s *Store) remember(key string, snap *snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cache) > 2*maxRepos {
		clear(s.cache)
	}
	s.cache[key] = snap
}

func (s *Store) readSnapshot(key, branch string) *snapshot {
	var snap snapshot
	if readGz(filepath.Join(s.repoDir(key), branchFile(branch)), &snap) != nil || snap.Version != extractVersion || snap.Branch != branch {
		return nil
	}
	pool := s.readPool(key)
	snap.extracts = make(map[string]*Extract, len(snap.Files))
	for _, k := range snap.Files {
		e := pool[k]
		if e == nil {
			return nil // incomplete: rebuild rather than answer with holes
		}
		snap.extracts[k] = e
	}
	return &snap
}

type poolFile struct {
	Version  int                 `json:"v"`
	Extracts map[string]*Extract `json:"extracts"`
}

func (s *Store) readPool(key string) map[string]*Extract {
	var p poolFile
	if readGz(filepath.Join(s.repoDir(key), "extracts.json.gz"), &p) != nil || p.Version != extractVersion || p.Extracts == nil {
		return map[string]*Extract{}
	}
	return p.Extracts
}

// writeRepo stores a branch and the shared pool, dropping graphs of branches
// that no longer exist and extracts no branch refers to.
func (s *Store) writeRepo(r repo, snap *snapshot) error {
	dir := s.repoDir(r.key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// A stdio `devtil mcp` may be writing the same repository.
	unlock := fileLock(filepath.Join(dir, "lock"))
	defer unlock()

	live := map[string]bool{"HEAD": true, snap.Branch: true}
	branches, berr := listBranches(r.path)
	for _, b := range branches {
		live[b.Name] = true
	}
	pool := s.readPool(r.key)
	merged := make(map[string]*Extract, len(pool)+len(snap.extracts))
	names, _ := filepath.Glob(filepath.Join(dir, "branch-*.json.gz"))
	for _, n := range names {
		var old snapshot
		if readGz(n, &old) != nil || old.Version != extractVersion || (berr == nil && !live[old.Branch]) {
			os.Remove(n)
			continue
		}
		if old.Branch == snap.Branch {
			continue
		}
		for _, k := range old.Files {
			if e := pool[k]; e != nil {
				merged[k] = e
			}
		}
	}
	for k, e := range snap.extracts {
		merged[k] = e
	}
	// The pool goes first: a branch must never point at extracts not on disk.
	if err := writeGz(filepath.Join(dir, "extracts.json.gz"), poolFile{extractVersion, merged}); err != nil {
		return err
	}
	return writeGz(filepath.Join(dir, branchFile(snap.Branch)), snap)
}

func fileLock(p string) func() {
	for i := 0; i < 100; i++ {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			return func() { os.Remove(p) }
		}
		if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > time.Minute {
			os.Remove(p) // left behind by a crash
			continue
		}
		time.Sleep(100 * time.Millisecond)
	}
	return func() {} // worst case one refresh is lost and done again
}

func writeFile(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

func writeGz(p string, v any) error {
	var b strings.Builder
	zw := gzip.NewWriter(&b)
	if err := json.NewEncoder(zw).Encode(v); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return writeFile(p, []byte(b.String()))
}

func readGz(p string, v any) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	return json.NewDecoder(zr).Decode(v)
}

// ---- status --------------------------------------------------------------------

// RepoStatus is a repository of a workspace and its branches.
type RepoStatus struct {
	Repo      string   `json:"repo"`
	Path      string   `json:"path"`
	Current   string   `json:"currentBranch"`
	Branches  []Branch `json:"branches"`
	Truncated int      `json:"branchesNotShown,omitempty"`
}

// Status is a workspace as the picker shows it.
type Status struct {
	Workspace
	Repos       []RepoStatus `json:"repos"`
	StoredBytes int64        `json:"storedBytes"`
}

const maxBranches = 200

// Status lists a workspace's repositories and branches, and which of them
// have a graph.
func (s *Store) Status(w Workspace) Status {
	st := Status{Workspace: w, Repos: []RepoStatus{}}
	repos := reposOf(w)
	list := make([]RepoStatus, len(repos))
	var wg sync.WaitGroup
	for i, r := range repos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rs := RepoStatus{Repo: r.label(), Path: r.path, Branches: []Branch{}}
			trees, _ := worktrees(r.path)
			at := map[string]worktree{}
			for _, t := range trees {
				at[t.Branch] = t
				if t.Path == r.path {
					rs.Current = t.Branch
				}
			}
			stored := map[string]snapshot{}
			names, _ := filepath.Glob(filepath.Join(s.repoDir(r.key), "branch-*.json.gz"))
			for _, n := range names {
				var snap snapshot
				if readGz(n, &snap) == nil && snap.Version == extractVersion {
					stored[snap.Branch] = snap
				}
			}
			branches, _ := listBranches(r.path)
			for _, b := range branches {
				if t, ok := at[b.Name]; ok && !b.Remote {
					b.Worktree, b.Current = t.Path, t.Path == r.path
				}
				if snap, ok := stored[b.Name]; ok {
					b.Indexed, b.Stale = snap.At.Format(time.RFC3339), snap.Commit != b.Commit
				}
				rs.Branches = append(rs.Branches, b)
			}
			sort.SliceStable(rs.Branches, func(a, b int) bool {
				x, y := rs.Branches[a], rs.Branches[b]
				if x.Current != y.Current {
					return x.Current
				}
				return !x.Remote && y.Remote
			})
			if n := len(rs.Branches); n > maxBranches {
				rs.Branches, rs.Truncated = rs.Branches[:maxBranches], n-maxBranches
			}
			list[i] = rs
		}()
	}
	wg.Wait()
	st.Repos = append(st.Repos, list...)
	seen := map[string]bool{}
	for _, r := range repos {
		if seen[r.key] {
			continue
		}
		seen[r.key] = true
		names, _ := filepath.Glob(filepath.Join(s.repoDir(r.key), "*.json.gz"))
		for _, n := range names {
			if fi, err := os.Stat(n); err == nil {
				st.StoredBytes += fi.Size()
			}
		}
	}
	return st
}
