package mcp

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/codegraph"
)

// The code graph is the map an agent plans from: modules, symbols and what
// depends on what, per git branch. Every query brings the graph up to date
// first — only files whose content is new are read — so an agent cannot plan
// against a stale map or, worse, another branch's.
//
// Which folders are mapped is the developer's decision. Adding one is a
// separate group that ships off, because otherwise any connected agent could
// have Devtil read whichever repository on the disk it cares to name.

func (s *Server) codeStore() (*codegraph.Store, error) {
	if s.store == nil {
		return nil, errors.New("this server has no data directory, so there is no code graph")
	}
	return codegraph.Open(filepath.Join(filepath.Dir(s.store.Path()), "codegraph")), nil
}

func (s *Server) codeWorkspace(a Args) (*codegraph.Store, codegraph.Workspace, string, error) {
	cs, err := s.codeStore()
	if err != nil {
		return nil, codegraph.Workspace{}, "", err
	}
	if s.run != nil { // whatever it asks for, a step works on its own branch
		w, _, err := cs.Find(s.run.Workspace)
		branch := s.run.Branch
		if branch == "HEAD" {
			branch = ""
		}
		return cs, w, branch, err
	}
	w, branch, err := cs.Find(a.Str("workspace"))
	if errors.Is(err, codegraph.ErrNoWorkspace) && a.policy.AllowsTool("code_workspace_add") {
		err = errors.New("no code workspace has been added yet — add this project with code_workspace_add")
	}
	if b := strings.TrimSpace(a.Str("branch")); b != "" {
		branch = b
	}
	return cs, w, branch, err
}

func (s *Server) codeGraph(a Args, force bool) (*codegraph.Graph, error) {
	cs, w, branch, err := s.codeWorkspace(a)
	if err != nil {
		return nil, err
	}
	if s.run != nil && s.run.Base != "" && strings.TrimSpace(a.Str("branch")) == s.run.Base {
		branch = s.run.Base
	}
	return cs.Graph(w, branch, force)
}

// commentGraph is the graph comments belong to: for a workflow step always its
// own branch, never the one it merges into.
func (s *Server) commentGraph(a Args) (*codegraph.Graph, error) {
	cs, w, branch, err := s.codeWorkspace(a)
	if err != nil {
		return nil, err
	}
	return cs.Graph(w, branch, false)
}

var codeTarget = map[string]any{
	"workspace": str("Workspace id or name, or the full path of any folder inside it — pass your current working directory. A path in a git worktree also selects that worktree's branch. Optional when there is only one workspace."),
	"branch":    str("Git branch, e.g. feature/x or origin/main. It need not be checked out. Default: what is checked out, including uncommitted changes."),
}

func (s *Server) registerCode() {
	s.register(&Tool{
		Name: "code_workspaces", Title: "List mapped code workspaces", ReadOnly: true,
		Description: "List the code workspaces the developer has added, their repositories, and each repository's branches: which are checked out and where, and which already have a graph. " +
			"Start here if you do not know what is available.",
		Schema: obj(map[string]any{"branches": boolean("Include branches (default true).")}),
		Run: func(a Args) (any, error) {
			cs, err := s.codeStore()
			if err != nil {
				return nil, err
			}
			list, err := cs.Workspaces()
			if err != nil {
				return nil, err
			}
			if s.run != nil {
				w, _, err := cs.Find(s.run.Workspace)
				if err != nil {
					return nil, err
				}
				list = []codegraph.Workspace{w}
			}
			if len(list) == 0 {
				return nil, codegraph.ErrNoWorkspace
			}
			out := make([]codegraph.Status, 0, len(list))
			for _, w := range list {
				st := cs.Status(w)
				for i := range st.Repos {
					r := &st.Repos[i]
					if !a.Bool("branches", true) {
						r.Branches = nil
					} else if n := len(r.Branches); n > 40 {
						r.Branches, r.Truncated = r.Branches[:40], r.Truncated+n-40
					}
				}
				out = append(out, st)
			}
			return map[string]any{"workspaces": out}, nil
		},
	})

	s.register(&Tool{
		Name: "code_graph_generate", Title: "Generate the code graph for a branch",
		Description: "Generate and store the code graph of a workspace for one branch. The other code_* tools do this by themselves when needed, so call it only to prepare a branch in advance, or with rebuild if the graph looks wrong. " +
			"Files already read on another branch are reused. Changes nothing in the repository.",
		Schema: obj(merge(codeTarget, map[string]any{"rebuild": boolean("Discard what is stored and read every file again.")})),
		Run: func(a Args) (any, error) {
			g, err := s.codeGraph(a, a.Bool("rebuild", false))
			if err != nil {
				return nil, err
			}
			o, err := g.Overview("")
			if err != nil {
				return nil, err
			}
			return map[string]any{"workspace": g.Workspace.ID, "repos": g.Repos, "generated": g.Generated(),
				"modules": len(o.Modules), "files": o.Files, "symbols": o.Symbols, "languages": o.Languages}, nil
		},
	})

	s.register(&Tool{
		Name: "code_overview", Title: "Architecture overview", ReadOnly: true,
		Description: "The map to plan from: every module with its purpose, size, entry points, main folders, what it depends on and what uses it, plus the files most of the code leans on. " +
			"Call this first when planning a change or getting to know a codebase, instead of listing directories. Pass module to go into one. " +
			"format=mermaid returns a dependency diagram you can show the developer.",
		Schema: obj(merge(codeTarget, map[string]any{
			"module": str("Limit to one module, by id or name."),
			"format": enum("Result format (default json).", "json", "mermaid"),
			"level":  enum("What a node is in the diagram (mermaid only). Default: modules if there are several, else folders.", "module", "folder"),
		})),
		Run: func(a Args) (any, error) {
			g, err := s.codeGraph(a, false)
			if err != nil {
				return nil, err
			}
			o, err := g.Overview(a.Str("module"))
			if err != nil {
				return nil, err
			}
			if a.Str("format") != "mermaid" {
				return o, nil
			}
			in := ""
			if a.Str("module") != "" && len(o.Modules) > 0 {
				in = o.Modules[0].ID
			}
			m, err := g.Map(a.Str("level"), in, 40)
			if err != nil {
				return nil, err
			}
			return m.Mermaid(), nil
		},
	})

	s.register(&Tool{
		Name: "code_search", Title: "Search symbols and files", ReadOnly: true,
		Description: "Find functions, types, classes, tables, routes' handlers or files by name on a branch. Returns path, line and signature. Every word must match, in the name, its type or the path: \"order repository save\" works.",
		Schema: obj(merge(codeTarget, map[string]any{
			"query":  str("Words to look for."),
			"kind":   str("Only this kind: func, method, class, struct, interface, type, enum, const, table, message, rpc, file…"),
			"module": str("Only in this module."),
			"limit":  num("Maximum results (default 40)."),
		}), "query"),
		Run: func(a Args) (any, error) {
			q, err := a.Require("query")
			if err != nil {
				return nil, err
			}
			g, err := s.codeGraph(a, false)
			if err != nil {
				return nil, err
			}
			hits, total, err := g.Search(q, a.Str("kind"), a.Str("module"), min(a.Int("limit", 40), 200))
			if err != nil {
				return nil, err
			}
			if hits == nil {
				hits = []codegraph.Hit{}
			}
			return map[string]any{"repos": g.Repos, "total": total, "results": hits}, nil
		},
	})

	s.register(&Tool{
		Name: "code_file", Title: "Describe a file", ReadOnly: true,
		Description: "Outline of one file: what it defines with line ranges and signatures, what it imports and which files import it. Use it to decide which lines are worth reading.",
		Schema:      obj(merge(codeTarget, map[string]any{"path": str("Path in the workspace, a full path, or an unambiguous ending such as store/user.go.")}), "path"),
		Run: func(a Args) (any, error) {
			p, err := a.Require("path")
			if err != nil {
				return nil, err
			}
			g, err := s.codeGraph(a, false)
			if err != nil {
				return nil, err
			}
			return g.File(p)
		},
	})

	s.register(&Tool{
		Name: "code_references", Title: "Find uses of a symbol", ReadOnly: true,
		Description: "Where a function, type or constant is defined and used on a branch: path, line and the function around each use. Matching is by name. Check this before changing or removing something.",
		Schema: obj(merge(codeTarget, map[string]any{
			"symbol": str("Name, or Type.name to choose among definitions."),
			"limit":  num("Maximum uses (default 60)."),
		}), "symbol"),
		Run: func(a Args) (any, error) {
			sym, err := a.Require("symbol")
			if err != nil {
				return nil, err
			}
			g, err := s.codeGraph(a, false)
			if err != nil {
				return nil, err
			}
			return g.References(sym, min(a.Int("limit", 60), 500))
		},
	})

	s.register(&Tool{
		Name: "code_impact", Title: "What a change could affect", ReadOnly: true,
		Description: "Everything that depends on the given files or folders, directly and indirectly, by module, and the tests that reach them. Use it while planning to size a change and choose what to test.",
		Schema: obj(merge(codeTarget, map[string]any{
			"paths": strArray("Files or folders you intend to change."),
			"depth": num("How many hops to follow (default 2)."),
			"limit": num("Maximum files listed (default 80)."),
		}), "paths"),
		Run: func(a Args) (any, error) {
			g, err := s.codeGraph(a, false)
			if err != nil {
				return nil, err
			}
			return g.Impact(a.StrSlice("paths"), min(a.Int("depth", 2), 10), min(a.Int("limit", 80), 500))
		},
	})

	s.register(&Tool{
		Name: "code_review_guide", Title: "Guide to reviewing a branch", ReadOnly: true,
		Description: "Everything a branch changes against its base, uncommitted work included, in the order worth reading: what the change rests on first, then what builds on it, then tests, docs and configuration. " +
			"Lists symbols added, changed and removed per file, and points to look at closely: removed names still mentioned, widely used files, modules changed without tests, and credentials that slipped in. Use it to review a branch, or to check your own work before committing.",
		Schema: obj(merge(codeTarget, map[string]any{"base": str("Branch to compare with (default: the repository's main branch).")})),
		Run: func(a Args) (any, error) {
			g, err := s.codeGraph(a, false)
			if err != nil {
				return nil, err
			}
			base := strings.TrimSpace(a.Str("base"))
			if s.run != nil && s.run.Base != "" {
				base = s.run.Base
			}
			return g.Review(base)
		},
	})

	s.register(&Tool{
		Name: "code_compare_branches", Title: "Compare a branch with its target", ReadOnly: true,
		Description: "What merging a branch would do to the branch it goes into, from the code graphs of both: signatures changed and things removed with who uses them on the target, including callers added there after the branch started, which merge cleanly and then break; " +
			"files changed on both sides; new dependencies between modules, cycles included; and tests that were removed.",
		Schema: obj(merge(codeTarget, map[string]any{"target": str("Branch it will be merged into, e.g. origin/develop (default: the repository's main branch).")})),
		Run: func(a Args) (any, error) {
			cs, w, branch, err := s.codeWorkspace(a)
			if err != nil {
				return nil, err
			}
			target := strings.TrimSpace(a.Str("target"))
			if s.run != nil {
				target = s.run.Base
			}
			c, err := cs.Compare(w, branch, target)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
	})

	s.registerCodeComments()

	s.register(&Tool{
		Name: "code_workspace_add", Title: "Add a code workspace",
		Description: "Add a project to the code graph: a git repository, or a folder holding several. Nothing in it is changed.",
		Schema: obj(map[string]any{
			"paths": strArray("Full paths of the folders that make up the workspace."),
			"name":  str("A name for it (default: the folder's name)."),
		}, "paths"),
		Run: func(a Args) (any, error) {
			if s.agent != "" {
				return nil, errors.New("workspaces cannot be added from an agent's own endpoint")
			}
			cs, err := s.codeStore()
			if err != nil {
				return nil, err
			}
			w, err := cs.Add(a.Str("name"), a.StrSlice("paths"))
			if err != nil {
				return nil, err
			}
			g, err := cs.Graph(w, "", false)
			if err != nil {
				return nil, err
			}
			return map[string]any{"workspace": w, "repos": g.Repos, "generated": g.Generated()}, nil
		},
	})
}

// ---- workflow prompts --------------------------------------------------------------

// workflow is a repeatable way of working, offered as an MCP prompt so any
// coding tool can start it as a slash command.
type workflow struct {
	name, title, desc, arg, argDesc, tool, text string
}

var workflows = []workflow{
	{
		name: "plan_change", title: "Plan a change", tool: "code_overview",
		desc: "Plan a change from the code graph of the current branch and what is already known, before writing code.",
		arg:  "change", argDesc: "What should change.",
		text: `Plan this change. Do not write code yet.

1. Call code_overview with workspace set to your current working directory, and check the result names the branch you are on.
2. If okf_search is available, look up earlier decisions and findings about this area.
3. Find the code involved with code_search and code_file. Read only the line ranges that matter.
4. Run code_impact on the files you intend to change, and code_references on any symbol whose signature or behaviour will change.
5. Write the plan: the approach and the alternative you rejected; the files to change, in dependency order, each with what changes; the callers affected; the tests to add or run; and what is still uncertain.

If something you need to know is not in the code or the knowledge bundle, ask rather than assume.`,
	},
	{
		name: "review_branch", title: "Review a branch", tool: "code_review_guide",
		desc: "Review the current branch as a guided walkthrough: core change first, with what it could break.",
		arg:  "focus", argDesc: "Branch, base or area to focus on (optional).",
		text: `Review a branch.

1. Call code_review_guide with workspace set to your current working directory.
2. Read the diff in the order of readInThisOrder. Skim supporting steps.
3. Follow up every entry in lookCloserAt. For symbols that changed or were removed, check the callers with code_references.
4. Report findings by severity (must fix, should fix, nit), each with path:line, what goes wrong in practice and the fix. If code_comment_add is available, record them with it as well. Do not flag style a formatter would fix, and do not invent problems: finding none is fine.
5. End with one or two sentences: what the change does, whether it is ready to merge, and which tests from testsToRun were or were not run.`,
	},
	{
		// agent_list is what an agent's own endpoint never has: one reviewer
		// cannot run the others.
		name: "review_team", title: "Review a branch with every reviewer", tool: "agent_list",
		desc: "Run each reviewer agent defined in Devtil over the current branch and combine what they find.",
		arg:  "focus", argDesc: "Branch, base or area to focus on (optional).",
		text: `Review the current branch with every reviewer agent the developer has set up in Devtil.

1. Call agent_list. Pick the agents whose purpose is reviewing code. If there are none, say that the review team can be added in Devtil's Agents space, and stop.
2. For each one, call agent_load and do that review, following only that agent's instructions for that pass. If you can run subagents, give each reviewer its own so they do not influence each other.
3. Each reviewer records its findings with code_comment_add, passing its own id as agent.
4. Then call code_comments. Where two reviewers raised the same problem, resolve the weaker one with the note "duplicate of <id>".
5. Finish with a verdict: ready to merge or not, the must-fix list with path:line, and one line per reviewer. Do not change any code.`,
	},
}

func (s *Server) workflowPrompts(p Policy) []map[string]any {
	out := []map[string]any{}
	for _, w := range workflows {
		if p.AllowsTool(w.tool) {
			out = append(out, map[string]any{"name": w.name, "title": w.title, "description": w.desc,
				"arguments": []map[string]any{{"name": w.arg, "description": w.argDesc, "required": false}}})
		}
	}
	return out
}

func workflowPrompt(p Policy, name string, args map[string]string) any {
	for _, w := range workflows {
		if w.name != name || !p.AllowsTool(w.tool) {
			continue
		}
		text := w.text
		if v := strings.TrimSpace(args[w.arg]); v != "" {
			text += "\n\n## " + strings.ToUpper(w.arg[:1]) + w.arg[1:] + "\n\n" + v
		}
		return map[string]any{"description": w.title, "messages": []map[string]any{{
			"role": "user", "content": map[string]any{"type": "text", "text": text},
		}}}
	}
	return nil
}
