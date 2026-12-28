package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/activity"
	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/codegraph"
	"github.com/bhavesh78patil/devtil/internal/flows"
	"github.com/bhavesh78patil/devtil/internal/mcp"
	"github.com/bhavesh78patil/devtil/internal/okf"
	"github.com/bhavesh78patil/devtil/internal/server"
	"github.com/bhavesh78patil/devtil/internal/store"
)

const memoryUsage = `devtil memory: what the agents remember, from a terminal or a script.
Devtil itself does not have to be running.

  devtil memory search <words>        best match first
  devtil memory list                  most recent first
  devtil memory add <title> <text>    use - as the text to read it from stdin

  -agent id       one agent's own memory (default: search and list look at
                  every agent's and the shared one; add writes to the shared one)
  -project name   the project, by name or folder (default: the one you are in).
                  It comes first; what other projects taught comes last
  -global         add: it holds in every project
  -limit int      how many to show (default 10)
  -full           show the whole text
  -json           for scripts
  -data string    data directory (default: <user config dir>/devtil)
`

// memoryCommand is "devtil memory …". What it prints may well be read by a
// coding CLI, so it goes through the same masking as an MCP answer.
func memoryCommand(argv []string, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("devtil memory", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	agent := fs.String("agent", "", "")
	project := fs.String("project", "", "")
	global := fs.Bool("global", false, "")
	limit := fs.Int("limit", 10, "")
	full := fs.Bool("full", false, "")
	asJSON := fs.Bool("json", false, "")
	dataDir := fs.String("data", "", "")
	var words []string
	for rest := argv; ; { // flags may come before, between or after the words
		if err := fs.Parse(rest); err != nil {
			if err == flag.ErrHelp {
				words = nil
				break
			}
			return fmt.Errorf("%w\n\n%s", err, memoryUsage)
		}
		ended := len(rest) > fs.NArg() && rest[len(rest)-fs.NArg()-1] == "--"
		if rest = fs.Args(); ended {
			words = append(words, rest...)
			break
		}
		if len(rest) == 0 {
			break
		}
		words, rest = append(words, rest[0]), rest[1:]
	}
	if len(words) == 0 || words[0] == "help" {
		_, err := io.WriteString(out, memoryUsage)
		return err
	}

	dir := *dataDir
	if dir == "" {
		dir = defaultDataDir()
	}
	st, err := store.New(dir)
	if err != nil {
		return err
	}
	b, err := okf.Open(filepath.Join(dir, "knowledge"))
	if err != nil {
		return err
	}
	mask := mcp.NewHTTPServer(mcpOptions(dir, st, b.Root(), "")).Mask
	var ag *agents.Agent
	if *agent != "" {
		if ag, err = agents.Get(b, *agent); err != nil {
			return err
		}
		if !ag.Memory {
			return fmt.Errorf("agent %q has its memory switched off", ag.Slug)
		}
	}
	code := codegraph.Open(filepath.Join(dir, "codegraph"))
	where := *project
	if where == "." || strings.HasPrefix(where, "./") || strings.HasPrefix(where, "..") {
		where, _ = filepath.Abs(where)
	}
	where = code.Project(where)
	if where == "" {
		if cwd, err := os.Getwd(); err == nil {
			where = code.ProjectAt(cwd)
		}
	}

	switch words[0] {
	case "search", "list":
		q := agents.Query{Text: strings.Join(words[1:], " "), Limit: *limit, Body: true, Project: where}
		if words[0] == "list" && q.Text != "" {
			return fmt.Errorf("list takes no words: use devtil memory search %s", q.Text)
		}
		if words[0] == "search" && strings.TrimSpace(q.Text) == "" {
			return fmt.Errorf("search for what? For example: devtil memory search refund limit")
		}
		var found []agents.Memory
		if ag != nil {
			found, err = agents.Recall(b, ag.Slug, q)
		} else {
			found, err = agents.RecallAll(b, q)
		}
		if err != nil {
			return err
		}
		for i := range found {
			m := &found[i]
			m.Title, m.Description, m.Body = mask(m.Title), mask(m.Description), mask(m.Body)
			sort.Strings(m.Tags)
		}
		if *asJSON {
			enc := json.NewEncoder(out)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{"project": where, "memories": found, "count": len(found)})
		}
		if len(found) == 0 {
			fmt.Fprintln(out, "Nothing found.")
		}
		for _, m := range found {
			from := m.Project
			if from == "" {
				from = "every project"
			}
			fmt.Fprintf(out, "%s\n  %s · %s\n", m.Title, from, m.Path)
			text := agents.Text(m.Body)
			if !*full {
				if m.Description != "" {
					text = m.Description
				}
				text = strings.Join(strings.Fields(text), " ")
				if r := []rune(text); len(r) > 200 {
					text = string(r[:200]) + "…"
				}
			}
			fmt.Fprintf(out, "  %s\n\n", strings.ReplaceAll(text, "\n", "\n  "))
		}
		return nil
	case "add":
		if len(words) != 3 {
			return fmt.Errorf(`add takes a title and a text, each in quotes: devtil memory add "Dates" "They are stored in UTC"`)
		}
		title, text := mask(words[1]), words[2]
		if text == "-" {
			raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
			if err != nil {
				return err
			}
			text = string(raw)
		}
		text = mask(text)
		if *global {
			if *project != "" {
				return fmt.Errorf("use either -global or -project")
			}
			where = ""
		}
		var doc *okf.Doc
		if ag != nil {
			doc, err = agents.Remember(b, ag, agents.RememberOptions{Title: title, Body: text, Project: where}, "cli:devtil")
		} else {
			doc, err = agents.ShareNote(b, title, text, where, "cli:devtil")
		}
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(out).Encode(map[string]any{"saved": doc.Path, "project": where})
		}
		if where == "" {
			where = "every project"
		}
		fmt.Fprintf(out, "Saved for %s: %s\n", where, doc.Path)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", words[0], memoryUsage)
}

func mcpOptions(dir string, st *store.Store, bundle, agent string) mcp.Options {
	return mcp.Options{Activity: activity.Open(filepath.Join(dir, "activity")), Store: st, OKFDir: bundle, Agent: agent,
		Secrets: func() []string { return flows.SecretsIn(filepath.Join(dir, "flows")) },
		Ports:   func() []int { return []int{server.LoadConfig(dir).Port} }}
}
