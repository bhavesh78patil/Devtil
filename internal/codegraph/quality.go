package codegraph

import (
	"math"
	"sort"
	"strings"
	"time"
)

// A reviewer is only worth reading if its findings are. What became of them
// says so: fixed ones were right, and those the developer dismissed were not.

// Score is how one reviewer's comments fared.
type Score struct {
	Author    string `json:"author"`
	Open      int    `json:"open"`
	ByYou     int    `json:"byYou"`    // resolved by the developer
	ByAgents  int    `json:"byAgents"` // resolved by an agent, which says it fixed them
	Dismissed int    `json:"dismissed"`
	// Percent of the decided ones that were accepted. Left out while there are
	// too few to say anything.
	Percent *int `json:"percent,omitempty"`
	// Wrong are the latest dismissed ones, with the reason if one was given.
	Wrong []Wrong `json:"wrong,omitempty"`
}

type Wrong struct {
	Title     string `json:"title"`
	Note      string `json:"note,omitempty"`
	Severity  string `json:"severity"`
	Path      string `json:"path"`
	Workspace string `json:"workspace"`
	created   string
}

const (
	enoughDecided = 5
	maxWrong      = 10
)

// Quality scores every reviewer on the comments made since a time, over all
// workspaces. The developer's own comments and praise do not count.
func (s *Store) Quality(since time.Time) ([]Score, error) {
	spaces, err := s.Workspaces()
	if err != nil {
		return nil, err
	}
	by := map[string]*Score{}
	from := since.UTC().Format(time.RFC3339)
	for _, w := range spaces {
		list, err := s.readComments(w)
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			key := strings.ToLower(c.Author)
			if key == "you" || key == "" || c.Severity == "good" || c.Created < from {
				continue
			}
			sc := by[key]
			if sc == nil {
				sc = &Score{Author: c.Author}
				by[key] = sc
			}
			switch {
			case c.Status == CommentDismissed:
				sc.Dismissed++
				sc.Wrong = append(sc.Wrong, Wrong{Title: c.Title, Note: c.Note, Severity: c.Severity, Path: c.Path, Workspace: w.Name, created: c.Created})
			case c.Status == CommentResolved && strings.EqualFold(c.ClosedBy, "you"):
				sc.ByYou++
			case c.Status == CommentResolved:
				sc.ByAgents++
			default:
				sc.Open++
			}
		}
	}
	out := []Score{}
	for _, sc := range by {
		good := sc.ByYou + sc.ByAgents
		if n := good + sc.Dismissed; n >= enoughDecided {
			p := int(math.Round(100 * float64(good) / float64(n)))
			sc.Percent = &p
		}
		sort.SliceStable(sc.Wrong, func(i, j int) bool { return sc.Wrong[i].created > sc.Wrong[j].created })
		sc.Wrong = sc.Wrong[:min(len(sc.Wrong), maxWrong)]
		out = append(out, *sc)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Author) < strings.ToLower(out[j].Author) })
	return out, nil
}
