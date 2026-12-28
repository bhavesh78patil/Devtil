package mcp

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/agents"
)

// What an agent is allowed to reach is the developer's call, not the agent's.
// The Settings panel in the UI writes a policy into the same state file the
// rest of the app autosaves; every request reads it fresh, so unticking a
// group takes effect on the next tools/list without restarting anything.

// Group is a user-facing bundle of tools, the granularity the Settings panel
// toggles at. Individual tools can still be overridden inside a group.
type Group struct {
	ID    string
	Label string
	Desc  string
	Tools []string
	// DefaultOff groups stay off until the developer ticks them, instead of
	// shipping on like the rest.
	DefaultOff bool
}

// Groups is the display order in Settings, coarsest capability first.
var Groups = []Group{
	{
		ID: "text", Label: "Text & data utilities",
		Desc: "Offline only: no network, no credentials, no side effects.",
		Tools: []string{
			"json_format", "jsonpath_query", "xml_to_json", "json_to_xml",
			"base64", "url_encode", "jwt_decode", "hash_text",
			"uuid_generate", "timestamp_convert", "regex_test", "text_diff",
		},
	},
	{
		ID: "core", Label: "Saved connections",
		Desc:  "Lets an agent discover which connections it may reference by name. Names and hosts only — never credentials.",
		Tools: []string{"devtil_connections"},
	},
	{
		ID: "http", Label: "HTTP client",
		Desc:  "Sends requests from your machine, so it reaches internal hosts.",
		Tools: []string{"http_request"},
	},
	{
		ID: "kafka", Label: "Kafka",
		Desc:  "List topics and read messages; producing writes to a real topic.",
		Tools: []string{"kafka_topics", "kafka_consume", "kafka_produce"},
	},
	{
		ID: "db", Label: "Databases",
		Desc:  "Oracle, MySQL, PostgreSQL and Cassandra. Statements run for real.",
		Tools: []string{"db_query", "cassandra_query"},
	},
	{
		ID: "elastic", Label: "Elastic / OpenSearch",
		Desc:  "Any REST call against a configured cluster.",
		Tools: []string{"elastic_request"},
	},
	{
		ID: "kube", Label: "Kubernetes",
		Desc:  "Read pods and logs; exec runs commands inside a live pod.",
		Tools: []string{"kube_contexts", "kube_namespaces", "kube_services", "kube_pods", "kube_logs", "kube_exec"},
	},
	{
		ID: "ssh", Label: "SSH & SFTP",
		Desc:  "Runs commands on a remote host and lists remote directories.",
		Tools: []string{"ssh_exec", "sftp_list", "sftp_read"},
	},
	{
		ID: "workspace", Label: "The developer's workspace",
		Desc:  "The saved API requests, scratch pads and Devtil's own log. Sending a saved request performs a real HTTP call.",
		Tools: []string{"api_collections", "api_request", "notepad_list", "notepad_read", "devtil_logs"},
	},
	{
		ID: "code", Label: "Code graph",
		Desc:  "Modules, symbols and dependencies of the projects added in the Code Graph tool, per git branch. Read-only: names, positions and git diffs' outline, never file contents.",
		Tools: []string{"code_workspaces", "code_graph_generate", "code_overview", "code_search", "code_file", "code_references", "code_impact", "code_review_guide", "code_compare_branches"},
	},
	{
		ID: "code_review", Label: "Review comments",
		Desc:  "Leave review comments on a branch, pinned to file and line, and mark them resolved. They are kept in Devtil and shown under Code Graph → Branch review; nothing is posted anywhere else.",
		Tools: []string{"code_comment_add", "code_comments", "code_comment_resolve"},
	},
	{
		ID: "code_admin", Label: "Add code workspaces",
		Desc: "Lets an agent add a project to the code graph itself. Off unless you turn it on, so that you decide which repositories agents can look into; " +
			"never available on an agent's own endpoint.",
		Tools:      []string{"code_workspace_add"},
		DefaultOff: true,
	},
	{
		ID: "agents", Label: "Agents",
		Desc:  "The agents defined in Devtil's Agents space: load one's instructions and read or write its memory (kept in the knowledge bundle).",
		Tools: []string{"agent_list", "agent_load", "memory_search", "memory_read", "memory_write", "memory_forget"},
	},
	{
		ID: "agent_admin", Label: "Agent management",
		Desc: "Create, change and delete the agents themselves — their instructions, tools and connections. Off unless you turn it on, " +
			"and never available on an agent's own endpoint, so an agent cannot rewrite itself or spawn others.",
		Tools:      []string{"agent_save", "agent_delete"},
		DefaultOff: true,
	},
	{
		ID: "flows", Label: "Workflows",
		Desc: "List the workflows you made in the Agents space, start one and read its result. Starting one runs coding CLIs on your machine and uses your plan or credits, so it is off unless you turn it on. " +
			"Workflows cannot be created or changed over MCP, and an agent inside a workflow cannot start another.",
		Tools:      []string{"flow_list", "flow_run", "flow_status"},
		DefaultOff: true,
	},
	{
		ID: "knowledge", Label: "Knowledge bundle (OKF)",
		Desc:  "Read and write the knowledge graph. This is what lets an agent remember across sessions.",
		Tools: []string{"okf_search", "okf_read", "okf_write", "okf_delete", "okf_graph", "okf_neighbors", "okf_log", "okf_validate"},
	},
}

// groupOfTool maps each tool to its group, built once from Groups.
var groupOfTool = func() map[string]string {
	m := map[string]string{}
	for _, g := range Groups {
		for _, t := range g.Tools {
			m[t] = g.ID
		}
	}
	return m
}()

// Policy is the developer's answer to "what may an agent do here?".
//
// Every field is a pointer or a map that distinguishes "not configured" from
// "configured off", because the defaults matter: a fresh install exposes
// everything, and only an explicit untick takes something away.
type Policy struct {
	// Enabled turns the HTTP endpoint on and off. Nil means "not configured",
	// which is on — the feature ships enabled.
	Enabled *bool `json:"enabled"`
	// Groups maps a group ID to whether it is exposed. A missing entry is on.
	Groups map[string]bool `json:"groups"`
	// Tools overrides individual tools inside an enabled group. A missing
	// entry follows the group.
	Tools map[string]bool `json:"tools"`
	// ConnectionsAll exposes every saved connection. Nil means on.
	ConnectionsAll *bool `json:"connectionsAll"`
	// Connections is the allowlist used when ConnectionsAll is false, keyed
	// "<toolType>/<connection name>".
	Connections map[string]bool `json:"connections"`
	// Defaults names the connection an agent gets when it does not say which
	// one it wants, keyed by tool type. Without one, an ambiguous request is
	// refused rather than guessed at.
	Defaults map[string]string `json:"defaults"`
	// Env labels a connection's environment, keyed like Connections. A
	// production connection is never selected automatically — an agent has
	// to name it, which means a human decided.
	Env map[string]string `json:"env"`
	// KubeExec is how much freedom kube_exec has: "readonly" (the default,
	// also when empty) accepts only a pipeline of read-only commands and
	// refuses paths that hold secrets; "unrestricted" passes the command
	// through. A connection labelled production is always read-only.
	KubeExec string `json:"kubeExec"`
	// SSHExec is the same choice for ssh_exec and sftp_read.
	SSHExec string `json:"sshExec"`
	// RedactSecrets masks what looks like a credential in every answer
	// before the model sees it. Nil means on. Credentials saved in Devtil
	// are masked either way.
	RedactSecrets *bool `json:"redactSecrets"`

	// scope narrows everything above to one agent's share of it, on that
	// agent's own endpoint. Never persisted: it is derived per request from
	// the agent's definition, so editing an agent takes effect at once.
	scope *agentScope
}

// agentScope is what an agent may use, on top of — never beyond — the global
// policy.
type agentScope struct {
	slug  string
	tools map[string]bool
	// conns is nil when the agent inherits every connection the global
	// policy shares.
	conns map[string]bool
}

// Environment labels. The distinction that actually matters is
// "production or not"; the rest is for the developer's own orientation.
const (
	EnvProduction  = "production"
	EnvStaging     = "staging"
	EnvDevelopment = "development"
)

// DefaultConnection returns the connection an agent should use for a tool
// type when it did not name one, or "" if the developer has not chosen.
func (p Policy) DefaultConnection(toolType string) string {
	def := strings.TrimSpace(p.Defaults[toolType])
	if def != "" && !p.AllowsConnection(toolType, def) {
		return "" // the global default is not one this agent may use
	}
	return def
}

// EnvOf returns the environment label for a connection, or "".
func (p Policy) EnvOf(toolType, name string) string {
	return strings.TrimSpace(p.Env[connKey(toolType, name)])
}

// IsProduction reports whether a connection is labelled production, which
// bars it from being picked automatically.
func (p Policy) IsProduction(toolType, name string) bool {
	return strings.EqualFold(p.EnvOf(toolType, name), EnvProduction)
}

// DefaultPolicy is what an unconfigured devtil uses: everything available
// except the groups that need an opt-in (agent management).
func DefaultPolicy() Policy {
	on := true
	return Policy{Enabled: &on, ConnectionsAll: &on}
}

// Kube exec modes.
const (
	KubeExecReadOnly     = "readonly"
	KubeExecUnrestricted = "unrestricted"
)

// kubeExecGuarded reports whether kube_exec must go through the read-only
// guard for a connection in the given environment.
func (p Policy) kubeExecGuarded(env string) bool {
	return p.KubeExec != KubeExecUnrestricted || strings.EqualFold(env, EnvProduction)
}

func (p Policy) sshGuarded(env string) bool {
	return p.SSHExec != KubeExecUnrestricted || strings.EqualFold(env, EnvProduction)
}

func (p Policy) redactSecrets() bool { return p.RedactSecrets == nil || *p.RedactSecrets }

func (p Policy) IsEnabled() bool { return p.Enabled == nil || *p.Enabled }

func (p Policy) allConnections() bool { return p.ConnectionsAll == nil || *p.ConnectionsAll }

// AllowsTool reports whether a tool may be listed and called.
func (p Policy) AllowsTool(name string) bool {
	if p.scope != nil && !p.scope.tools[name] {
		return false
	}
	return p.allowsToolGlobally(name)
}

func (p Policy) allowsToolGlobally(name string) bool {
	if explicit, ok := p.Tools[name]; ok {
		return explicit
	}
	group, known := groupOfTool[name]
	if !known {
		return true // a tool with no group is not something the UI can gate
	}
	if enabled, ok := p.Groups[group]; ok {
		return enabled
	}
	return !groupDefaultOff[group]
}

// adminGroup reports whether a group is reserved for the main endpoint: its
// tools widen what agents can reach, so no agent may be given them.
func adminGroup(id string) bool { return id == "agent_admin" || id == "code_admin" || id == "flows" }

// groupDefaultOff lists the groups that need an explicit opt-in.
var groupDefaultOff = func() map[string]bool {
	m := map[string]bool{}
	for _, g := range Groups {
		if g.DefaultOff {
			m[g.ID] = true
		}
	}
	return m
}()

// AllowsConnection reports whether a saved connection may be resolved by name.
func (p Policy) AllowsConnection(toolType, name string) bool {
	if p.scope != nil && p.scope.conns != nil && !p.scope.conns[strings.ToLower(connKey(toolType, name))] {
		return false
	}
	if p.allConnections() {
		return true
	}
	return p.Connections[connKey(toolType, name)]
}

func connKey(toolType, name string) string {
	return toolType + "/" + strings.TrimSpace(name)
}

// Tools whose access an agent's Knowledge setting decides, rather than its
// capability checklist.
var (
	knowledgeReadTools  = []string{"okf_search", "okf_read", "okf_graph", "okf_neighbors", "okf_validate"}
	knowledgeWriteTools = []string{"okf_write", "okf_delete", "okf_log"}
	memoryTools         = []string{"memory_search", "memory_read", "memory_write", "memory_forget"}
)

// scopeFor turns an agent's definition into the tool and connection sets its
// endpoint may use.
func scopeFor(a *agents.Agent) *agentScope {
	// agent_load is how the agent learns who it is; devtil_connections only
	// lists what this scope already allows, so both are always on.
	sc := &agentScope{slug: a.Slug, tools: map[string]bool{"agent_load": true, "devtil_connections": true}}
	knowledgeTool := map[string]bool{}
	for _, t := range append(append([]string{}, knowledgeReadTools...), knowledgeWriteTools...) {
		knowledgeTool[t] = true
	}
	add := func(name string) {
		// the knowledge bundle and the agents group are governed by the
		// agent's own Knowledge and Memory settings, not by its checklist;
		// agent management is never available to an agent at all
		if knowledgeTool[name] || groupOfTool[name] == "agents" || adminGroup(groupOfTool[name]) {
			return
		}
		sc.tools[name] = true
	}
	for _, gid := range a.Groups {
		for _, g := range Groups {
			if g.ID == gid {
				for _, t := range g.Tools {
					add(t)
				}
			}
		}
	}
	for _, t := range a.Tools {
		add(t)
	}
	if a.Memory {
		for _, t := range memoryTools {
			sc.tools[t] = true
		}
	}
	if a.Knowledge == agents.KnowledgeRead || a.Knowledge == agents.KnowledgeWrite {
		for _, t := range knowledgeReadTools {
			sc.tools[t] = true
		}
	}
	if a.Knowledge == agents.KnowledgeWrite {
		for _, t := range knowledgeWriteTools {
			sc.tools[t] = true
		}
	}
	if len(a.Connections) > 0 {
		sc.conns = map[string]bool{}
		for _, c := range a.Connections {
			sc.conns[strings.ToLower(strings.TrimSpace(c))] = true
		}
	}
	return sc
}

// loadPolicy reads the global policy and, on an agent's endpoint, narrows it
// to that agent. An agent that has been deleted gets nothing at all.
func (s *Server) loadPolicy() Policy {
	p := s.loadGlobalPolicy()
	if s.run != nil {
		p.scope = s.runScope()
		return p
	}
	if s.agent == "" {
		return p
	}
	a, err := s.loadAgent(s.agent)
	if err != nil {
		p.scope = &agentScope{slug: s.agent, tools: map[string]bool{}, conns: map[string]bool{}}
		return p
	}
	p.scope = scopeFor(a)
	return p
}

// loadGlobalPolicy reads settings.mcp out of the UI's state file. Anything missing
// or unparseable falls back to the permissive default rather than locking the
// user out of their own tools.
func (s *Server) loadGlobalPolicy() Policy {
	if s.store == nil {
		return DefaultPolicy()
	}
	raw, err := s.store.Load()
	if err != nil {
		return DefaultPolicy()
	}
	var wrapper struct {
		Settings struct {
			MCP *Policy `json:"mcp"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil || wrapper.Settings.MCP == nil {
		return DefaultPolicy()
	}
	return *wrapper.Settings.MCP
}

// GroupsForUI describes the available groups and their tools so the Settings
// panel does not have to keep its own copy of the tool list in sync.
func (s *Server) GroupsForUI() []map[string]any {
	out := make([]map[string]any, 0, len(Groups))
	for _, g := range Groups {
		tools := make([]map[string]any, 0, len(g.Tools))
		for _, name := range g.Tools {
			t, ok := s.tools[name]
			if !ok {
				continue
			}
			tools = append(tools, map[string]any{
				"name":     t.Name,
				"title":    t.Title,
				"readOnly": t.ReadOnly,
			})
		}
		out = append(out, map[string]any{
			"id": g.ID, "label": g.Label, "desc": g.Desc, "tools": tools, "defaultOff": g.DefaultOff,
		})
	}
	return out
}

// ConnectionsForUI lists saved connections so Settings can offer an allowlist,
// an environment label and a per-tool default.
func (s *Server) ConnectionsForUI() []map[string]any {
	idx := loadConnections(s.store)
	// never nil: a fresh install has no connections, and the Settings panel
	// reads .length off whatever this marshals to
	out := []map[string]any{}
	for toolType, list := range idx.byTool {
		for _, c := range list {
			out = append(out, map[string]any{
				"key":       connKey(toolType, c.Name),
				"tool":      toolType,
				"toolLabel": toolLabel(toolType),
				"name":      c.Name,
				"workspace": c.Workspace,
				"summary":   summarizeConn(toolType, c.Fields),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i]["tool"] != out[j]["tool"] {
			return out[i]["tool"].(string) < out[j]["tool"].(string)
		}
		return out[i]["name"].(string) < out[j]["name"].(string)
	})
	return out
}

// Enabled reports whether the developer has the MCP server switched on.
func (s *Server) Enabled() bool { return s.loadGlobalPolicy().IsEnabled() }
