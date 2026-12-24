package mcp

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/codegraph"
)

// Review comments: how a reviewer agent leaves findings where the developer,
// and the agent that fixes them, will see them. They stay in Devtil; posting
// to a pull request is the coding tool's business, and the developer's call.

// commentAuthor names who is commenting: the endpoint's own agent, which
// cannot pose as another, or on the main endpoint the agent that was named.
func (s *Server) commentAuthor(a Args) string {
	if s.run != nil && s.agent == "" {
		return s.run.Name
	}
	slug := s.agent
	if slug == "" {
		slug = strings.TrimSpace(a.Str("agent"))
	}
	if slug == "" {
		return "coding agent"
	}
	if b, err := s.bundle(); err == nil {
		if ag, err := agents.Get(b, slug); err == nil {
			return ag.Name
		}
	}
	return slug
}

func (s *Server) registerCodeComments() {
	who := str("Id of the agent you are working as, if any. Ignored on an agent's own endpoint.")

	s.register(&Tool{
		Name: "code_comment_add", Title: "Leave review comments",
		Description: "Leave review comments on a branch, pinned to file and line, for the developer to see in Devtil under Branch review. Send all of a review's findings in one call. " +
			"Each is checked against the branch: a wrong path or line is rejected, with the reason, and the rest are kept. Repeating a comment updates it. A comment the developer dismissed is not accepted again. Changes nothing in the repository.",
		Schema: obj(merge(codeTarget, map[string]any{
			"agent": who,
			"comments": map[string]any{
				"type": "array", "description": "The findings.", "minItems": 1, "maxItems": 100,
				"items": obj(map[string]any{
					"path":       str("File, as code_review_guide names it."),
					"line":       num("Line in the file as it is now on the branch. Leave out for a comment on the whole file."),
					"endLine":    num("Last line, if it covers several."),
					"severity":   enum("must: a bug or risk that should block merging. should: a real problem, not urgent. nit: small polish. good: something done notably well.", codegraph.Severities...),
					"title":      str("What goes wrong, in a few plain words, as a statement: \"Retries never stop\"."),
					"body":       str("One to three sentences: what happens in practice and why, then the fix."),
					"suggestion": str("Replacement code for exactly these lines, when the fix is that small."),
				}, "path", "severity", "title", "body"),
			},
		}), "comments"),
		Run: func(a Args) (any, error) {
			raw, err := json.Marshal(a.Raw("comments"))
			if err != nil {
				return nil, err
			}
			var in []struct {
				Path, Severity, Title, Body, Suggestion string
				Line, EndLine                           int
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, errors.New("comments must be a list of objects with path, line, severity, title and body")
			}
			list := make([]codegraph.Comment, len(in))
			for i, c := range in {
				list[i] = codegraph.Comment{Path: c.Path, Line: c.Line, EndLine: c.EndLine, Severity: strings.ToLower(strings.TrimSpace(c.Severity)),
					Title: c.Title, Body: c.Body, Suggestion: c.Suggestion}
			}
			cs, err := s.codeStore()
			if err != nil {
				return nil, err
			}
			g, err := s.codeGraph(a, false)
			if err != nil {
				return nil, err
			}
			res, err := cs.AddComments(g, s.commentAuthor(a), list)
			if err != nil {
				return nil, err
			}
			kept := 0
			for _, r := range res {
				if r.Rejected == "" {
					kept++
				}
			}
			return map[string]any{"repos": g.Repos, "kept": kept, "rejected": len(res) - kept, "comments": res}, nil
		},
	})

	s.register(&Tool{
		Name: "code_comments", Title: "List review comments", ReadOnly: true,
		Description: "The review comments on a branch, worst first, with lines updated to where the code is now. Read them before reviewing, so you do not repeat what is there or was dismissed, and to fix what is open.",
		Schema: obj(merge(codeTarget, map[string]any{
			"status": enum("Which ones (default open).", "open", "resolved", "dismissed", "all"),
			"path":   str("Only this file or folder."),
		})),
		Run: func(a Args) (any, error) {
			cs, err := s.codeStore()
			if err != nil {
				return nil, err
			}
			g, err := s.codeGraph(a, false)
			if err != nil {
				return nil, err
			}
			list, counts, err := cs.Comments(g, codegraph.CommentFilter{Status: a.Str("status"), Path: a.Str("path")})
			if err != nil {
				return nil, err
			}
			return map[string]any{"repos": g.Repos, "counts": counts, "comments": list}, nil
		},
	})

	s.register(&Tool{
		Name: "code_comment_resolve", Title: "Resolve review comments",
		Description: "Mark comments resolved once the problem is fixed and checked, saying how. If you disagree with a comment or will not fix it, leave it open and tell the developer: only they can dismiss it.",
		Schema: obj(merge(codeTarget, map[string]any{
			"ids": strArray("Comment ids."), "note": str("What was done, in one sentence."), "agent": who,
		}), "ids", "note"),
		Run: func(a Args) (any, error) {
			note, err := a.Require("note")
			if err != nil {
				return nil, err
			}
			cs, w, _, err := s.codeWorkspace(a)
			if err != nil {
				return nil, err
			}
			if s.run != nil && s.run.Note != "" {
				note += " (" + s.run.Note + ")"
			}
			if err := cs.SetComment(w, a.StrSlice("ids"), codegraph.CommentResolved, note, s.commentAuthor(a)); err != nil {
				return nil, err
			}
			return map[string]any{"resolved": a.StrSlice("ids")}, nil
		},
	})
}
