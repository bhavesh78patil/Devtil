// Package codegraph maps a developer's source: which modules exist, what each
// file defines, and what depends on what — per git branch.
//
// It is built to be cheap enough to keep current. A file's extract is keyed by
// its git blob hash and shared by every branch, so a second branch costs only
// the files that differ, and a refresh re-reads only what changed. Branches
// that are not checked out are read from git's object store, never by
// switching the working tree.
//
// Only names, positions and import relationships are kept — no source text —
// and only files git itself tracks (or would track) are looked at.
package codegraph

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const gitTimeout = 90 * time.Second

func gitBinary() string {
	if p, err := exec.LookPath("git"); err == nil {
		return p
	}
	// A desktop app launched from Finder does not inherit the shell's PATH.
	for _, p := range []string{"/usr/bin/git", "/opt/homebrew/bin/git", "/usr/local/bin/git"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "git"
}

// gitCmd prepares a git command that only observes: no optional locks, so a
// refresh never fights the developer's own git; no lazy fetches, so nothing
// goes over the network; and no fsmonitor hook from the repository's config.
func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	full := append([]string{"-C", dir, "-c", "core.fsmonitor=false", "-c", "core.quotepath=false"}, args...)
	cmd := exec.CommandContext(ctx, gitBinary(), full...)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR":
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return cmd
}

func git(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	var out, errb bytes.Buffer
	cmd := gitCmd(ctx, dir, args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", errors.New("git is not installed, and the code graph needs it")
		}
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("git %s: %s", args[0], msg)
	}
	return out.String(), nil
}

// worktree is one checkout of a repository.
type worktree struct {
	Path   string
	Branch string // "HEAD" when detached
	Commit string
}

func worktrees(dir string) ([]worktree, error) {
	out, err := git(dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []worktree
	for _, block := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n\n") {
		var w worktree
		skip := false
		for _, line := range strings.Split(block, "\n") {
			key, val, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				w.Path = filepath.Clean(filepath.FromSlash(val))
			case "HEAD":
				w.Commit = val
			case "branch":
				w.Branch = strings.TrimPrefix(val, "refs/heads/")
			case "detached":
				w.Branch = "HEAD"
			case "bare", "prunable":
				skip = true
			}
		}
		if w.Path != "" && !skip {
			list = append(list, w)
		}
	}
	return list, nil
}

// Branch is a branch a graph can be generated for.
type Branch struct {
	Name     string `json:"name"`
	Remote   bool   `json:"remote,omitempty"`
	Commit   string `json:"commit"`
	Date     string `json:"date,omitempty"`
	Worktree string `json:"worktree,omitempty"` // where it is checked out
	Current  bool   `json:"current,omitempty"`  // checked out in the workspace folder itself
	Indexed  string `json:"generatedAt,omitempty"`
	Stale    bool   `json:"stale,omitempty"` // moved since the graph was generated
}

func listBranches(dir string) ([]Branch, error) {
	out, err := git(dir, "for-each-ref", "--sort=-committerdate",
		"--format=%(refname)%09%(objectname)%09%(committerdate:iso-strict)", "refs/heads", "refs/remotes")
	if err != nil {
		return nil, err
	}
	var list []Branch
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		p := strings.Split(strings.TrimSpace(line), "\t")
		if len(p) != 3 || strings.HasSuffix(p[0], "/HEAD") {
			continue
		}
		b := Branch{Commit: p[1], Date: p[2]}
		if n, ok := strings.CutPrefix(p[0], "refs/heads/"); ok {
			b.Name = n
		} else {
			b.Name, b.Remote = strings.TrimPrefix(p[0], "refs/remotes/"), true
		}
		list = append(list, b)
	}
	return list, nil
}

// resolveBranch turns a branch name into a commit. Only branches are accepted,
// not arbitrary revisions, so the name can never be read as an option or a
// range.
func resolveBranch(dir, name string) (string, error) {
	for _, ref := range []string{"refs/heads/" + name, "refs/remotes/" + name} {
		out, err := git(dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err == nil {
			return strings.TrimSpace(out), nil
		}
	}
	return "", fmt.Errorf("no branch %q", name)
}

// defaultBase is the branch work on commit is normally compared with. A local
// main is often behind the one on the server, and comparing with it would
// blame the branch for work that is already merged, so of the two the one the
// branch parted from most recently wins.
func defaultBase(dir, commit string) string {
	names := []string{"main", "master", "develop"}
	if out, err := git(dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		names = append([]string{strings.TrimPrefix(strings.TrimSpace(out), "origin/")}, names...)
	}
	for _, n := range names {
		best, bestAt := "", ""
		for _, b := range []string{n, "origin/" + n} {
			c, err := resolveBranch(dir, b)
			if err != nil {
				continue
			}
			mb, err := git(dir, "merge-base", c, commit)
			if err != nil {
				continue
			}
			mb = strings.TrimSpace(mb)
			if best == "" {
				best, bestAt = b, mb
			} else if mb != bestAt {
				if _, err := git(dir, "merge-base", "--is-ancestor", bestAt, mb); err == nil {
					best, bestAt = b, mb
				}
			}
		}
		if best != "" {
			return best
		}
	}
	return ""
}

// lsTree lists the regular files of a commit as path -> blob hash. Symlinks
// and submodules are left out: one points elsewhere, the other is another
// repository.
func lsTree(dir, commit string) (map[string]string, error) {
	out, err := git(dir, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, rec := range strings.Split(out, "\x00") {
		meta, path, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || !strings.HasPrefix(f[0], "100") {
			continue
		}
		files[path] = f[2]
	}
	return files, nil
}

// uncommitted lists paths in a worktree that differ from HEAD, untracked
// files included and ignored ones not.
func uncommitted(dir string) ([]string, error) {
	out, err := git(dir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=all")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, rec := range strings.Split(out, "\x00") {
		if len(rec) > 3 {
			paths = append(paths, rec[3:])
		}
	}
	return paths, nil
}

func blobHash(data []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// readWorkFile reads an uncommitted file. A symlink is refused rather than
// followed: it could lead out of the repository.
func readWorkFile(root, rel string) ([]byte, bool) {
	full := filepath.Join(root, filepath.FromSlash(rel))
	fi, err := os.Lstat(full)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxFileBytes {
		return nil, false
	}
	data, err := os.ReadFile(full)
	return data, err == nil
}

// catFiles streams objects from git's store, calling fn for each one found.
// Objects larger than maxFileBytes are skipped without being kept in memory.
func catFiles(dir string, specs []string, fn func(i int, data []byte)) error {
	if len(specs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := gitCmd(ctx, dir, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		w := bufio.NewWriter(in)
		for _, s := range specs {
			w.WriteString(s + "\n")
		}
		w.Flush()
		in.Close()
	}()
	r := bufio.NewReaderSize(out, 1<<16)
	read := func() error {
		for i := range specs {
			head, err := r.ReadString('\n')
			if err != nil {
				return err
			}
			f := strings.Fields(head)
			if len(f) < 3 || f[len(f)-2] != "blob" {
				if len(f) >= 3 { // some other object type: skip its body
					if n, err := strconv.ParseInt(f[len(f)-1], 10, 64); err == nil {
						if _, err := io.CopyN(io.Discard, r, n+1); err != nil {
							return err
						}
					}
				}
				continue // missing
			}
			n, err := strconv.ParseInt(f[len(f)-1], 10, 64)
			if err != nil {
				return err
			}
			if n > maxFileBytes {
				if _, err := io.CopyN(io.Discard, r, n+1); err != nil {
					return err
				}
				continue
			}
			buf := make([]byte, n+1)
			if _, err := io.ReadFull(r, buf); err != nil {
				return err
			}
			fn(i, buf[:n])
		}
		return nil
	}
	rerr := read()
	if rerr != nil {
		cancel()
	}
	werr := cmd.Wait()
	if rerr != nil {
		return fmt.Errorf("reading from git: %w", rerr)
	}
	return werr
}

// discoverRepos finds the git repositories of a workspace folder: the folder
// itself, or the repositories inside it. A linked worktree is not a
// repository of its own — it is a branch of the one it belongs to.
func discoverRepos(root string) []string {
	if out, err := git(root, "rev-parse", "--show-toplevel"); err == nil {
		top := filepath.Clean(filepath.FromSlash(strings.TrimSpace(out)))
		return []string{top}
	}
	var repos []string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if len(repos) >= maxRepos {
			return
		}
		if fi, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			if fi.IsDir() {
				repos = append(repos, dir)
			}
			return
		}
		if depth == 0 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			n := e.Name()
			if !e.IsDir() || strings.HasPrefix(n, ".") || skipDirs[n] {
				continue
			}
			walk(filepath.Join(dir, n), depth-1)
		}
	}
	walk(root, 4)
	return repos
}
