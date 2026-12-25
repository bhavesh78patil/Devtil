package flows

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bhavesh78patil/devtil/internal/codegraph"
)

// call is one invocation of a CLI.
type call struct {
	dir      string // working directory
	tmp      string // private folder for this step's files
	prompt   string
	model    string
	edit     bool
	commands []string
	bin      string
	private  []string // never to be read, whatever else is
	mcp      string   // address of the step's own Devtil endpoint, or ""
	budget   float64  // dollars it may cost, for a CLI that can stop itself; 0 is no limit
}

// tool describes how one CLI is run without a person at the keyboard. args
// also returns extra environment for it.
type tool struct {
	id, label string
	bins      []string
	install   string
	env       []string // its own variables, passed on when set
	mcp       bool     // Devtil's tools can be handed to it for one run
	edits     bool     // it can edit without being allowed everything
	stdin     bool     // reads the prompt from standard input
	note      string
	args      func(c call) (args, env []string, err error)
	// parse turns a line of output into progress and, if it carries one, the
	// final answer. nil means plain text: output is the answer.
	parse func(line []byte, r *result) string
}

type result struct {
	text   string
	cost   float64
	priced bool // it said what it cost
	failed string
}

func jsonFile(dir, name string, v any) (string, error) {
	p := filepath.Join(dir, name)
	return p, writeJSON(p, v)
}

// deniedShell is refused even where a CLI's own rules would allow it.
var deniedShell = []string{"env", "printenv", "kill", "pkill", "killall", "ps", "git push", "gh"}

var tools = []tool{
	{
		id: "claude", label: "Claude Code", bins: []string{"claude"},
		install: "npm install -g @anthropic-ai/claude-code",
		env: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL", "CLAUDE_CODE_OAUTH_TOKEN",
			"CLAUDE_CONFIG_DIR", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX"},
		mcp: true, edits: true, stdin: true,
		args: func(c call) ([]string, []string, error) {
			// setting-sources and strict-mcp-config keep the repository's own
			// settings, hooks and servers out: in a pull request they are
			// somebody else's code.
			a := []string{"-p", "--output-format", "stream-json", "--verbose", "--setting-sources", "user", "--strict-mcp-config", "--no-session-persistence"}
			// Read is not in the allowed list on purpose: inside its folder it
			// needs no permission, and allowing it by name would open the
			// whole disk, Devtil's saved passwords included.
			names, allow := "Read,Grep,Glob", []string{}
			mode := "dontAsk"
			if c.edit {
				names, mode = names+",Edit,Write", "acceptEdits"
				if len(c.commands) > 0 {
					names += ",Bash"
				}
				for _, x := range c.commands {
					allow = append(allow, "Bash("+x+")", "Bash("+x+" *)")
				}
			}
			if c.mcp != "" {
				p, err := jsonFile(c.tmp, "mcp.json", map[string]any{"mcpServers": map[string]any{"devtil": map[string]any{"type": "http", "url": c.mcp}}})
				if err != nil {
					return nil, nil, err
				}
				a = append(a, "--mcp-config", p)
				allow = append(allow, "mcp__devtil")
			}
			deny := []string{"Read(**/.env)", "Read(**/.env.*)", "Read(~/.ssh/**)", "Read(~/.aws/**)", "Read(//proc/**)"}
			for _, x := range deniedShell {
				deny = append(deny, "Bash("+x+")", "Bash("+x+" *)")
			}
			if c.model != "" {
				a = append(a, "--model", c.model)
			}
			if c.budget > 0 {
				a = append(a, "--max-budget-usd", strconv.FormatFloat(max(c.budget, 0.01), 'f', 2, 64))
			}
			a = append(a, "--permission-mode", mode, "--tools", names, "--disallowedTools", strings.Join(deny, ","))
			if len(allow) > 0 {
				a = append(a, "--allowedTools", strings.Join(allow, ","))
			}
			// Keeps its own key from the commands it runs. It refuses to start
			// with this where the sandbox it relies on is missing.
			if runtime.GOOS == "linux" && lookPath("bwrap") != "" {
				return a, []string{"CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1"}, nil
			}
			return a, nil, nil
		},
		parse: parseClaude,
	},
	{
		id: "codex", label: "Codex", bins: []string{"codex"},
		install: "npm install -g @openai/codex",
		env:     []string{"OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL", "CODEX_HOME"},
		mcp:     true, edits: true, stdin: true,
		note: "Codex runs commands inside its own sandbox without network access, so an editing step is limited by that rather than by its list of commands.",
		args: func(c call) ([]string, []string, error) {
			// The simple --sandbox modes let it read the whole disk, so this
			// spells out a profile. A reading step sees its folder and the
			// system's basics. An editing one also needs toolchains, which
			// live anywhere, so there the places that hold secrets are shut.
			files, own := `":minimal"="read",`+quote(codexHome(c.bin))+`="read"`, "read"
			if c.edit {
				files, own = `":root"="read"`, "write"
				for _, p := range c.private {
					files += "," + quote(p) + `="deny"`
				}
			}
			files = "{" + files + `,":workspace_roots"={"."="` + own + `","**/.env"="deny","**/.env.*"="deny"}}`
			a := []string{"exec", "--ephemeral", "--ignore-user-config", "--skip-git-repo-check", "--color", "never", "-C", c.dir,
				"-c", `default_permissions="devtil"`, "-c", "permissions.devtil.filesystem=" + files,
				"-c", `approval_policy="never"`, "-c", `web_search="disabled"`, "-c", `shell_environment_policy.inherit="core"`}
			if c.mcp != "" {
				a = append(a, "-c", "mcp_servers.devtil.url="+quote(c.mcp), "-c", `mcp_servers.devtil.default_tools_approval_mode="approve"`)
			}
			if c.model != "" {
				a = append(a, "-m", c.model)
			}
			return append(a, "-"), nil, nil
		},
	},
	{
		id: "gemini", label: "Gemini CLI", bins: []string{"gemini"},
		install: "npm install -g @google/gemini-cli",
		env: []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_GCA", "GOOGLE_CLOUD_PROJECT",
			"GOOGLE_CLOUD_LOCATION", "GEMINI_CLI_HOME"},
		edits: true, stdin: true,
		note: "Reports its findings in its answer, and Devtil files them.",
		args: func(c call) ([]string, []string, error) {
			mode := "plan"
			if c.edit {
				mode = "auto_edit"
			}
			// headless runs refuse a folder that is not trusted; what a pull
			// request could configure has been removed from it by then
			a := []string{"--approval-mode", mode, "--skip-trust", "--allowed-mcp-server-names", "none", "-e", "none", "-o", "text"}
			if c.model != "" {
				a = append(a, "-m", c.model)
			}
			return append(a, "-p", "Do the task described above."), nil, nil
		},
	},
	{
		id: "copilot", label: "GitHub Copilot CLI", bins: []string{"copilot"},
		install: "npm install -g @github/copilot",
		env:     []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_HOME"},
		mcp:     true, edits: true,
		args: func(c call) ([]string, []string, error) {
			a := []string{"-s", "--no-ask-user", "--no-auto-update", "--no-color", "--disable-builtin-mcps", "--secret-env-vars=COPILOT_GITHUB_TOKEN,GH_TOKEN,GITHUB_TOKEN"}
			if c.mcp != "" {
				p, err := jsonFile(c.tmp, "mcp.json", map[string]any{"mcpServers": map[string]any{"devtil": map[string]any{"type": "http", "url": c.mcp, "tools": []string{"*"}}}})
				if err != nil {
					return nil, nil, err
				}
				a = append(a, "--additional-mcp-config", "@"+p, "--allow-tool=devtil")
			}
			if c.edit {
				a = append(a, "--allow-tool=write")
				for _, x := range c.commands {
					a = append(a, "--allow-tool=shell("+x+":*)")
				}
				for _, x := range deniedShell {
					a = append(a, "--deny-tool=shell("+x+":*)")
				}
			} else {
				a = append(a, "--deny-tool=write", "--deny-tool=shell")
			}
			if c.model != "" {
				a = append(a, "--model", c.model)
			}
			return append(a, "-p", c.prompt), nil, nil
		},
	},
	{
		id: "cursor", label: "Cursor CLI", bins: []string{"cursor-agent"},
		install: "see cursor.com/cli",
		env:     []string{"CURSOR_API_KEY"},
		note:    "Read-only here: its only way to edit unattended also allows every command. Reports its findings in its answer, and Devtil files them.",
		args: func(c call) ([]string, []string, error) {
			a := []string{"-p", "--output-format", "text", "--mode", "ask", "--trust"}
			if c.model != "" {
				a = append(a, "--model", c.model)
			}
			return append(a, c.prompt), nil, nil
		},
	},
	{
		id: "devin", label: "Devin CLI", bins: []string{"devin"},
		install: "see docs.devin.ai/cli",
		env:     []string{"DEVIN_API_KEY"},
		edits:   true,
		note:    "Reports its findings in its answer, and Devtil files them.",
		args: func(c call) ([]string, []string, error) {
			mode := "normal"
			if c.edit {
				mode = "accept-edits"
			}
			a := []string{"--permission-mode", mode, "--respect-workspace-trust", "false"}
			if c.model != "" {
				a = append(a, "--model", c.model)
			}
			return append(a, "-p", c.prompt), nil, nil
		},
	},
	{
		id: "opencode", label: "OpenCode", bins: []string{"opencode"},
		install: "npm install -g opencode-ai",
		env:     []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "OPENROUTER_API_KEY", "GROQ_API_KEY"},
		mcp:     true, edits: true, stdin: true,
		note: "Set a model on the step, or sign in to a provider first: without either, OpenCode sends your code to a free hosted model.",
		args: func(c call) ([]string, []string, error) {
			perm := map[string]any{"*": "deny", "read": map[string]string{"*": "allow", "*.env": "deny", "*.env.*": "deny"},
				"grep": "allow", "glob": "allow", "list": "allow", "devtil_*": "allow"}
			if c.edit {
				perm["edit"] = "allow"
				bash := map[string]string{"*": "deny"}
				for _, x := range c.commands {
					bash[x], bash[x+" *"] = "allow", "allow"
				}
				perm["bash"] = bash
			}
			cfg := map[string]any{"permission": perm, "share": "disabled"}
			if c.mcp != "" {
				cfg["mcp"] = map[string]any{"devtil": map[string]any{"type": "remote", "url": c.mcp, "enabled": true}}
			}
			raw, err := json.Marshal(cfg)
			if err != nil {
				return nil, nil, err
			}
			a := []string{"run"}
			if c.model != "" {
				a = append(a, "-m", c.model)
			}
			return a, []string{"OPENCODE_CONFIG_CONTENT=" + string(raw), "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_AUTOUPDATE=1"}, nil
		},
	},
}

// codexHome is where Codex itself is installed, which its sandbox has to see.
func codexHome(bin string) string {
	real, err := filepath.EvalSymlinks(bin)
	if err != nil {
		real = bin
	}
	if i := strings.Index(filepath.ToSlash(real), "/@openai/"); i >= 0 {
		return real[:i+len("/@openai")]
	}
	return filepath.Dir(real)
}

// private lists the places that hold keys and passwords, Devtil's own among
// them.
func (e *Engine) private() []string {
	data := filepath.Dir(e.dir)
	out := []string{filepath.Join(data, "state.json"), filepath.Join(data, "state.json.bak"), filepath.Join(data, "vault.json"), filepath.Join(data, "devtil.log"), filepath.Join(data, "activity"), e.runDir(), e.jiraFile(), e.bitbucketFile()}
	home, err := os.UserHomeDir()
	if err != nil {
		return out
	}
	for _, d := range []string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure", ".config", ".netrc", ".npmrc", ".pypirc", ".git-credentials", ".m2/settings.xml",
		".claude", ".codex", ".gemini", ".copilot", ".bash_history", ".zsh_history", "Library/Application Support", "Library/Keychains", "Library/Cookies"} {
		p := filepath.Join(home, filepath.FromSlash(d))
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func customTool(c CustomCLI) (tool, error) {
	words, err := splitCommand(c.Command)
	if err != nil {
		return tool{}, err
	}
	if len(words) == 0 {
		return tool{}, errors.New("the command is empty")
	}
	inArgs := strings.Contains(c.Command, "{prompt}")
	return tool{
		id: c.ID, label: c.Name, bins: words[:1], edits: c.Edits, stdin: !inArgs,
		note: "Your own command. Devtil cannot enforce what it may do.",
		args: func(k call) ([]string, []string, error) {
			out := []string{}
			for _, w := range words[1:] {
				out = append(out, strings.ReplaceAll(w, "{prompt}", k.prompt))
			}
			return out, nil, nil
		},
	}, nil
}

// baseEnv is what any program needs to start, find its files and reach the
// network. Everything else Devtil was started with stays behind: a developer's
// shell is full of keys that no reviewer should be able to read.
var baseEnv = []string{
	"HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR", "TEMP", "TMP",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
	"SystemRoot", "SYSTEMROOT", "SystemDrive", "ComSpec", "COMSPEC", "PATHEXT", "USERPROFILE", "USERNAME", "HOMEDRIVE", "HOMEPATH",
	"APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles", "ProgramFiles(x86)", "WINDIR",
}

func cleanEnv(extra ...string) []string {
	out, seen := []string{"NO_COLOR=1", "PATH=" + searchPath()}, map[string]bool{"PATH": true, "NO_COLOR": true}
	for _, n := range append(append([]string{}, baseEnv...), extra...) {
		if v, ok := os.LookupEnv(n); ok && !seen[n] {
			seen[n] = true
			out = append(out, n+"="+v)
		}
	}
	return out
}

// searchPath is PATH plus the places these CLIs get installed to. An app
// opened from the Dock or the Start menu does not see the shell's PATH.
func searchPath() string {
	dirs := filepath.SplitList(os.Getenv("PATH"))
	if home, err := os.UserHomeDir(); err == nil {
		for _, d := range []string{".local/bin", ".claude/local", ".npm-global/bin", ".bun/bin", ".volta/bin", ".opencode/bin", ".cargo/bin", ".asdf/shims",
			".local/share/mise/shims", ".local/share/pnpm", "Library/pnpm", "go/bin", "bin"} {
			dirs = append(dirs, filepath.Join(home, filepath.FromSlash(d)))
		}
		nvm, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin"))
		sort.Sort(sort.Reverse(sort.StringSlice(nvm)))
		dirs = append(dirs, nvm...)
	}
	if runtime.GOOS == "windows" {
		if a := os.Getenv("APPDATA"); a != "" {
			dirs = append(dirs, filepath.Join(a, "npm"))
		}
	} else {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin", "/usr/local/go/bin")
	}
	seen, out := map[string]bool{}, []string{}
	for _, d := range dirs {
		if filepath.IsAbs(d) && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// lookPath finds a program along searchPath.
func lookPath(name string) string {
	if filepath.IsAbs(name) {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
		return ""
	}
	if strings.ContainsAny(name, `/\`) {
		return ""
	}
	for _, d := range filepath.SplitList(searchPath()) {
		if p, err := exec.LookPath(filepath.Join(d, name)); err == nil {
			return p
		}
	}
	return ""
}

// CLI is a tool as the UI shows it.
type CLI struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Found   bool   `json:"found"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	Install string `json:"install,omitempty"`
	Edits   bool   `json:"edits"`
	Tools   bool   `json:"tools"`
	Custom  bool   `json:"custom,omitempty"`
	Note    string `json:"note,omitempty"`
}

func (e *Engine) allTools() []tool {
	list := append([]tool{}, tools...)
	for _, c := range e.Settings().Custom {
		if t, err := customTool(c); err == nil {
			list = append(list, t)
		}
	}
	return list
}

func (e *Engine) pathOf(t tool) string {
	if p := e.Settings().Paths[t.id]; p != "" {
		return lookPath(p)
	}
	for _, b := range t.bins {
		if p := lookPath(b); p != "" {
			return p
		}
	}
	return ""
}

// CLIs lists every CLI Devtil can use and which are installed.
func (e *Engine) CLIs() []CLI {
	list := e.allTools()
	out := make([]CLI, len(list))
	var wg sync.WaitGroup
	for i, t := range list {
		p := e.pathOf(t)
		out[i] = CLI{ID: t.id, Name: t.label, Found: p != "", Path: p, Install: t.install, Edits: t.edits, Tools: t.mcp,
			Custom: strings.HasPrefix(t.id, "x-"), Note: t.note}
		if p == "" || out[i].Custom {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i].Version = e.version(p)
		}()
	}
	wg.Wait()
	return out
}

func (e *Engine) version(p string) string {
	key := p
	if fi, err := os.Stat(p); err == nil {
		key += fi.ModTime().String()
	}
	if v, ok := e.versions.Load(key); ok {
		return v.(string)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.Command(p, "--version")
	cmd.Env, cmd.Stdout, cmd.Dir = cleanEnv(), &out, os.TempDir()
	if runGroup(ctx, cmd) != nil {
		return ""
	}
	v, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	if len(v) > 60 {
		v = v[:60]
	}
	e.versions.Store(key, v)
	return v
}

// pick resolves a CLI id, or the first installed one for "".
func (e *Engine) pick(id string) (tool, string, error) {
	for _, t := range e.allTools() {
		if id != "" && t.id != id {
			continue
		}
		if p := e.pathOf(t); p != "" {
			return t, p, nil
		}
		if id != "" {
			return t, "", fmt.Errorf("%s is not installed, or Devtil cannot find it — set its path under Workflows → CLIs", t.label)
		}
	}
	if id != "" {
		return tool{}, "", fmt.Errorf("unknown CLI %q", id)
	}
	return tool{}, "", errors.New("no coding CLI was found — install one, or set its path under Workflows → CLIs")
}

const (
	maxAnswer = 60_000
	maxLog    = 2 << 20
	maxLine   = 8 << 20
)

// invoke runs a CLI to the end and returns its answer. log receives progress.
func (e *Engine) invoke(ctx context.Context, t tool, bin string, c call, log io.Writer) (result, error) {
	var r result
	if !t.stdin {
		// the prompt is an argument, and the system limits how long those get
		limit := 120_000
		if runtime.GOOS == "windows" {
			limit = 28_000
		}
		c.prompt = clipText(c.prompt, limit)
	}
	c.bin, c.private = bin, e.private()
	args, env, err := t.args(c)
	if err != nil {
		return r, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = c.dir
	cmd.Env = append(cleanEnv(append(append([]string{}, t.env...), e.Settings().Env...)...), env...)
	if t.stdin {
		cmd.Stdin = strings.NewReader(c.prompt)
	}
	sink := &capped{w: log, left: maxLog}
	var plain, errTail tail
	plain.max, errTail.max = maxAnswer, 4000
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = io.MultiWriter(sink, &errTail)
	read := make(chan struct{})
	go func() {
		defer close(read)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), maxLine)
		for sc.Scan() {
			line := sc.Bytes()
			if t.parse != nil {
				if s := t.parse(line, &r); s != "" {
					io.WriteString(sink, s+"\n")
				}
				continue
			}
			sink.Write(append(append([]byte{}, line...), '\n'))
			plain.Write(append(append([]byte{}, line...), '\n'))
		}
		io.Copy(io.Discard, pr) // a line too long to read must not block it
	}()
	err = runGroup(ctx, cmd)
	pw.Close()
	<-read
	if t.parse == nil {
		r.text = ansi.ReplaceAllString(plain.String(), "")
	}
	r.text = codegraph.MaskSecrets(strings.TrimSpace(r.text))
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return r, errors.New("ran out of time and was stopped")
	case ctx.Err() != nil:
		return r, ctx.Err()
	case r.failed != "":
		return r, errors.New(codegraph.MaskSecrets(r.failed))
	case err != nil:
		msg := strings.TrimSpace(ansi.ReplaceAllString(errTail.String(), ""))
		if msg == "" {
			msg = clipText(r.text, 600)
		}
		return r, fmt.Errorf("%s stopped with an error (%v): %s", t.label, err, codegraph.MaskSecrets(msg))
	case r.text == "":
		return r, fmt.Errorf("%s gave no answer", t.label)
	}
	return r, nil
}

// parseClaude reads one stream-json event.
func parseClaude(line []byte, r *result) string {
	var ev struct {
		Type    string          `json:"type"`
		Subtype string          `json:"subtype"`
		Result  string          `json:"result"`
		IsError bool            `json:"is_error"`
		Cost    float64         `json:"total_cost_usd"`
		Message json.RawMessage `json:"message"`
		Tool    string          `json:"tool_name"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return string(line)
	}
	switch ev.Type {
	case "assistant":
		var parts []struct {
			Type, Text, Name string
			Input            map[string]any
		}
		var msg struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(ev.Message, &msg) != nil || json.Unmarshal(msg.Content, &parts) != nil {
			return ""
		}
		var out []string
		for _, p := range parts {
			switch p.Type {
			case "text":
				out = append(out, p.Text)
			case "tool_use":
				s := "→ " + p.Name
				for _, k := range []string{"file_path", "path", "pattern", "command", "query", "symbol"} {
					if v, ok := p.Input[k].(string); ok {
						s += " " + clipText(v, 160)
						break
					}
				}
				out = append(out, s)
			}
		}
		return strings.Join(out, "\n")
	case "system":
		if ev.Subtype == "permission_denied" {
			var why string
			json.Unmarshal(ev.Message, &why)
			return "✗ " + why
		}
	case "result":
		r.text, r.cost, r.priced = ev.Result, ev.Cost, true
		if ev.IsError || (ev.Subtype != "" && ev.Subtype != "success") {
			r.failed = "Claude Code: " + clipText(ev.Result, 600)
			if ev.Result == "" {
				r.failed += strings.ReplaceAll(ev.Subtype, "_", " ")
			}
			if ev.Subtype == "error_max_budget_usd" {
				r.failed = "stopped at the spending limit"
			}
		}
	}
	return ""
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "\n… (shortened)"
}

// ansi matches terminal colours, which some CLIs print regardless.
var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")

// capped stops writing after a limit, without failing the writer.
type capped struct {
	mu   sync.Mutex
	w    io.Writer
	left int
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.left > 0 {
		q := p
		if len(q) > c.left {
			q = append(append([]byte{}, q[:c.left]...), "\n… (log shortened)\n"...)
		}
		c.left -= len(p)
		io.WriteString(c.w, codegraph.MaskSecrets(ansi.ReplaceAllString(string(q), "")))
	}
	return len(p), nil
}

// tail keeps the last bytes written.
type tail struct {
	b   []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte{}, t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.ToValidUTF8(string(t.b), "") }

// Test asks a CLI for a one-word answer, which shows it is installed, signed
// in and accepts the options Devtil passes.
func (e *Engine) Test(ctx context.Context, id string) (string, error) {
	t, bin, err := e.pick(id)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "devtil-test-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	r, err := e.invoke(ctx, t, bin, call{dir: tmp, tmp: tmp, prompt: "Reply with the single word: ready"}, io.Discard)
	return clipText(r.text, 300), err
}
