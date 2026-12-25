package codegraph

import (
	"os/exec"
	"testing"
	"time"
)

func TestQuality(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	s := Open(t.TempDir())
	w, err := s.Add("shop", []string{repo})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	c := func(author, status, by, sev, created string) storedComment {
		return storedComment{Comment: Comment{Author: author, Status: status, ClosedBy: by, Severity: sev, Created: created, Title: author + status, Note: "why"}}
	}
	if err := s.editComments(w, func([]storedComment) ([]storedComment, error) {
		return []storedComment{
			c("Security", CommentResolved, "You", "must", now), c("Security", CommentResolved, "Fixer", "must", now), c("security", CommentResolved, "Fixer", "should", now),
			c("Security", CommentDismissed, "You", "nit", now), c("Security", CommentDismissed, "You", "nit", now), c("Security", CommentOpen, "", "nit", now),
			c("Security", CommentDismissed, "You", "must", "2001-01-01T00:00:00Z"), c("Security", CommentOpen, "", "good", now),
			c("New", CommentResolved, "You", "must", now), c("You", CommentOpen, "", "must", now),
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Quality(time.Now().AddDate(0, 0, -90))
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if n := got[0]; n.Author != "New" || n.Percent != nil || n.ByYou != 1 {
		t.Errorf("%+v", n)
	}
	if x := got[1]; x.Open != 1 || x.ByYou != 1 || x.ByAgents != 2 || x.Dismissed != 2 || x.Percent == nil || *x.Percent != 60 || len(x.Wrong) != 2 || x.Wrong[0].Note != "why" {
		t.Errorf("%+v", x)
	}
}
