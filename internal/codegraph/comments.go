package codegraph

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Review comments belong to a branch and are pinned to a line. They are how a
// reviewer agent, the developer and the agent that fixes things talk to each
// other: written by one, resolved by another, dismissed only by the developer.
//
// Of the commented line only a hash is kept, enough to follow it when the file
// changes. The only source stored is what a reviewer chose to quote.

// Severities, most serious first.
var Severities = []string{"must", "should", "nit", "good"}

// Comment states.
const (
	CommentOpen      = "open"
	CommentResolved  = "resolved"
	CommentDismissed = "dismissed"
)

type Comment struct {
	ID         string `json:"id"`
	Branch     string `json:"branch"`
	Path       string `json:"path"`
	Line       int    `json:"line,omitempty"` // 0 is about the whole file
	EndLine    int    `json:"endLine,omitempty"`
	In         string `json:"in,omitempty"` // the function or type around it
	Severity   string `json:"severity"`
	Title      string `json:"title"`
	Body       string `json:"body,omitempty"`
	Suggestion string `json:"suggestion,omitempty"`
	Author     string `json:"author"`
	Commit     string `json:"commit"`
	Status     string `json:"status"`
	Note       string `json:"note,omitempty"` // how it was resolved, or why dismissed
	ClosedBy   string `json:"closedBy,omitempty"`
	Created    string `json:"created"`
	Outdated   bool   `json:"outdated,omitempty"` // the line it was about is gone
}

type storedComment struct {
	Comment
	Repo   string `json:"repo"` // storage key of the repository
	Rel    string `json:"rel"`
	Anchor string `json:"anchor,omitempty"`
}

const (
	maxOpenComments = 300 // per branch; past this nobody is reading them
	maxStored       = 5000
)

func (s *Store) commentsFile(w Workspace) string {
	return filepath.Join(s.dir, "comments", w.ID+".json")
}

func (s *Store) readComments(w Workspace) ([]storedComment, error) {
	data, err := os.ReadFile(s.commentsFile(w))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []storedComment
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("review comments: %w", err)
	}
	return list, nil
}

// editComments runs fn on the workspace's comments and stores what it returns.
func (s *Store) editComments(w Workspace, fn func([]storedComment) ([]storedComment, error)) error {
	defer s.lock("comments\x00" + w.ID)()
	file := s.commentsFile(w)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	defer fileLock(file + ".lock")()
	list, err := s.readComments(w)
	if err != nil {
		return err // never overwrite a file that could not be read
	}
	if list, err = fn(list); err != nil {
		return err
	}
	if n := len(list); n > maxStored { // oldest closed ones make room
		kept := list[:0]
		for _, c := range list {
			if n > maxStored && c.Status != CommentOpen {
				n--
				continue
			}
			kept = append(kept, c)
		}
		list = kept
	}
	data, err := json.MarshalIndent(list, "", " ")
	if err != nil {
		return err
	}
	return writeFile(file, data)
}

// AddResult reports what became of each comment, in order.
type AddResult struct {
	ID       string `json:"id,omitempty"`
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Updated  bool   `json:"updated,omitempty"`
	Rejected string `json:"rejected,omitempty"`
}

// AddComments stores review comments on the graph's branch. One that points
// at a file or line that does not exist is rejected rather than stored, so a
// reviewer that misremembers a location finds out. Repeating a comment
// updates it, and one the developer dismissed is not raised again.
func (s *Store) AddComments(g *Graph, author string, in []Comment) ([]AddResult, error) {
	if len(in) == 0 {
		return nil, errors.New("no comments given")
	}
	if len(in) > 100 {
		return nil, errors.New("at most 100 comments at a time")
	}
	if author = clip(strings.TrimSpace(author), 60); author == "" {
		author = "agent"
	}
	out := make([]AddResult, len(in))
	err := s.editComments(g.Workspace, func(list []storedComment) ([]storedComment, error) {
		open := map[string]int{}
		for _, c := range list {
			if c.Status == CommentOpen {
				open[c.Repo+"\x00"+c.Branch]++
			}
		}
		for i, c := range in {
			out[i] = AddResult{Path: c.Path, Line: c.Line}
			sc, err := g.pin(c)
			if err != nil {
				out[i].Rejected = err.Error()
				continue
			}
			out[i].Path = sc.Path
			sc.Author = author
			at := -1
			for k, old := range list {
				if old.Repo == sc.Repo && old.Branch == sc.Branch && old.Rel == sc.Rel && strings.EqualFold(old.Title, sc.Title) &&
					(old.Anchor == sc.Anchor || old.Status == CommentDismissed) {
					at = k
					if old.Status == CommentDismissed {
						break
					}
				}
			}
			if at >= 0 && list[at].Status == CommentDismissed {
				out[i].Rejected = "the developer dismissed this earlier"
				if n := list[at].Note; n != "" {
					out[i].Rejected += ": " + n
				}
				continue
			}
			if at >= 0 {
				sc.ID, sc.Created = list[at].ID, list[at].Created
				if list[at].Status != CommentOpen {
					open[sc.Repo+"\x00"+sc.Branch]++
				}
				list[at] = sc
				out[i].ID, out[i].Updated = sc.ID, true
				continue
			}
			key := sc.Repo + "\x00" + sc.Branch
			if open[key] >= maxOpenComments {
				out[i].Rejected = fmt.Sprintf("this branch already has %d open comments", maxOpenComments)
				continue
			}
			open[key]++
			list = append(list, sc)
			out[i].ID = sc.ID
		}
		return g.dropDeadBranches(list), nil
	})
	return out, err
}

// dropDeadBranches forgets the comments of branches that were deleted.
func (g *Graph) dropDeadBranches(list []storedComment) []storedComment {
	live := map[string]map[string]bool{}
	for i, r := range g.repos {
		branches, err := listBranches(r.path)
		if err != nil || len(branches) == 0 {
			continue // cannot tell, so keep everything
		}
		m := map[string]bool{"HEAD": true, g.targets[i].branch: true}
		for _, b := range branches {
			m[b.Name] = true
		}
		live[r.key] = m
	}
	kept := list[:0]
	for _, c := range list {
		if m := live[c.Repo]; m == nil || m[c.Branch] {
			kept = append(kept, c)
		}
	}
	return kept
}

// pin validates a comment and ties it to its line.
func (g *Graph) pin(c Comment) (storedComment, error) {
	var sc storedComment
	c.Title, c.Body = strings.TrimSpace(c.Title), strings.TrimSpace(c.Body)
	if c.Title == "" {
		return sc, errors.New("a comment needs a title")
	}
	if c.Severity == "" {
		c.Severity = "should"
	}
	if !has(Severities, c.Severity) {
		return sc, fmt.Errorf("severity must be one of %s", strings.Join(Severities, ", "))
	}
	i, rel, err := g.locateAny(c.Path)
	if err != nil {
		return sc, err
	}
	data, ok := g.content(i, rel)
	if !ok {
		return sc, fmt.Errorf("%s cannot be read on this branch", c.Path)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if c.Line < 0 || c.Line > len(lines) {
		return sc, fmt.Errorf("%s has %d lines, so there is no line %d", c.Path, len(lines), c.Line)
	}
	if c.EndLine < c.Line || c.Line == 0 {
		c.EndLine = 0
	}
	c.EndLine = min(c.EndLine, len(lines))
	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return sc, err
	}
	c.ID = hex.EncodeToString(id)
	c.Path, c.In = join(g.repos[i].prefix, rel), ""
	if f := g.files[c.Path]; f != nil && c.Line > 0 {
		c.In = enclosing(f, c.Line)
	}
	c.Title, c.Body, c.Suggestion = maskSecrets(clip(c.Title, 200)), maskSecrets(clip(c.Body, 4000)), maskSecrets(clip(c.Suggestion, 6000))
	c.Branch, c.Commit = g.targets[i].branch, g.Repos[i].Commit
	c.Status, c.Note, c.ClosedBy, c.Outdated = CommentOpen, "", "", false
	c.Created = time.Now().UTC().Format(time.RFC3339)
	sc = storedComment{Comment: c, Repo: g.repos[i].key, Rel: rel}
	if c.Line > 0 {
		sc.Anchor = anchor(lines[c.Line-1])
	}
	return sc, nil
}

// maskSecrets keeps a reviewer from copying a credential it found into its
// comment.
func maskSecrets(s string) string {
	for _, x := range secretShapes {
		s = x.re.ReplaceAllString(s, "[redacted "+x.kind+"]")
	}
	return s
}

func anchor(line string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(line)))
	return hex.EncodeToString(sum[:6])
}

// locateAny finds a file of any kind, not only source: configuration and
// documentation get reviewed too. It has to be one git tracks or would track.
func (g *Graph) locateAny(p string) (int, string, error) {
	f, err := g.locate(p)
	if err == nil {
		return f.repo, f.rel, nil
	}
	p = g.relative(p)
	for i, r := range g.repos {
		rel := p
		if r.prefix != "" {
			var ok bool
			if rel, ok = strings.CutPrefix(p, r.prefix+"/"); !ok {
				continue
			}
		}
		if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, "\n\x00") {
			continue
		}
		t := g.targets[i]
		var out string
		if t.worktree != "" {
			out, _ = git(t.worktree, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ":(top,literal)"+rel)
		} else {
			out, _ = git(r.path, "ls-tree", "-r", "-z", "--name-only", "--full-tree", t.commit, "--", rel)
		}
		if name, _, _ := strings.Cut(out, "\x00"); name == rel {
			return i, rel, nil
		}
	}
	return 0, "", err
}

// content reads one file as it is on the graph's branch.
func (g *Graph) content(i int, rel string) ([]byte, bool) {
	t := g.targets[i]
	if t.worktree != "" {
		return readWorkFile(t.worktree, rel)
	}
	var data []byte
	found := false
	err := catFiles(g.repos[i].path, []string{t.commit + ":" + rel}, func(_ int, d []byte) { data, found = d, true })
	return data, err == nil && found
}

// CommentFilter narrows what Comments returns.
type CommentFilter struct {
	Status string // empty is open; "all" is every one
	Path   string // a file or folder
}

// Comments lists the comments on the graph's branch, worst first, with each
// one moved to where its line is now.
func (s *Store) Comments(g *Graph, f CommentFilter) ([]Comment, map[string]int, error) {
	list, err := s.readComments(g.Workspace)
	if err != nil {
		return nil, nil, err
	}
	at := map[string]int{}
	for i, r := range g.repos {
		if g.Repos[i].Error == "" {
			at[r.key] = i
		}
	}
	if f.Status == "" {
		f.Status = CommentOpen
	}
	folder := ""
	if f.Path != "" {
		folder = strings.Trim(path.Clean(g.relative(f.Path)), "/")
	}
	counts := map[string]int{CommentOpen: 0, CommentResolved: 0, CommentDismissed: 0}
	files := map[string][]string{} // current line hashes per file
	out := []Comment{}
	for _, c := range list {
		i, ok := at[c.Repo]
		if !ok || c.Branch != g.targets[i].branch {
			continue
		}
		c.Path = join(g.repos[i].prefix, c.Rel)
		if folder != "" && folder != "." && c.Path != folder && !strings.HasPrefix(c.Path, folder+"/") {
			continue
		}
		counts[c.Status]++
		if f.Status != "all" && c.Status != f.Status {
			continue
		}
		hashes, seen := files[c.Path]
		if !seen {
			if data, ok := g.content(i, c.Rel); ok {
				hashes = []string{}
				for _, l := range strings.Split(string(data), "\n") {
					hashes = append(hashes, anchor(l))
				}
			}
			files[c.Path] = hashes
		}
		if hashes == nil {
			c.Outdated = true
		} else if c.Line > 0 {
			best := 0
			for n, h := range hashes {
				if h == c.Anchor && (best == 0 || abs(n+1-c.Line) < abs(best-c.Line)) {
					best = n + 1
				}
			}
			if best == 0 {
				c.Outdated = true
			} else if best != c.Line {
				if c.EndLine > 0 {
					c.EndLine = min(c.EndLine+best-c.Line, len(hashes))
				}
				c.Line = best
			}
		}
		out = append(out, c.Comment)
	}
	rank := map[string]int{}
	for i, x := range Severities {
		rank[x] = i
	}
	sort.SliceStable(out, func(a, b int) bool {
		x, y := out[a], out[b]
		if (x.Status == CommentOpen) != (y.Status == CommentOpen) {
			return x.Status == CommentOpen
		}
		if rank[x.Severity] != rank[y.Severity] {
			return rank[x.Severity] < rank[y.Severity]
		}
		if x.Path != y.Path {
			return x.Path < y.Path
		}
		return x.Line < y.Line
	})
	return out, counts, nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// SetComment changes the state of comments by id.
func (s *Store) SetComment(w Workspace, ids []string, status, note, by string) error {
	if status != CommentOpen && status != CommentResolved && status != CommentDismissed {
		return fmt.Errorf("unknown status %q", status)
	}
	if len(ids) == 0 {
		return errors.New("no comment ids given")
	}
	return s.editComments(w, func(list []storedComment) ([]storedComment, error) {
		left := map[string]bool{}
		for _, id := range ids {
			left[id] = true
		}
		for i := range list {
			c := &list[i]
			if !left[c.ID] {
				continue
			}
			delete(left, c.ID)
			if c.Status == CommentDismissed && status == CommentResolved {
				return nil, fmt.Errorf("comment %s was dismissed by the developer", c.ID)
			}
			c.Status, c.Note, c.ClosedBy = status, maskSecrets(clip(strings.TrimSpace(note), 1000)), clip(by, 60)
			if status == CommentOpen {
				c.Note, c.ClosedBy = "", ""
			}
		}
		for id := range left {
			return nil, fmt.Errorf("no comment %q", id)
		}
		return list, nil
	})
}
