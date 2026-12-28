// Package mcp exposes Devtil's tools to AI agents over the Model Context
// Protocol, so an agent working alongside a developer can consume a Kafka
// topic, run a query, tail pod logs or evaluate a JSONPath with the same
// code paths the UI uses.
//
// The transport is JSON-RPC 2.0 over stdio — newline-delimited JSON on
// stdin/stdout — which is what agent hosts launch a local MCP server with.
// Nothing is written to stdout except protocol messages; diagnostics go to
// stderr so they can never corrupt the stream.
package mcp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bhavesh78patil/devtil/internal/activity"
	"github.com/bhavesh78patil/devtil/internal/store"
)

// ProtocolVersion is the MCP revision Devtil implements. When a client asks
// for a different revision we echo theirs back if we know it, since the
// negotiated version is the client's choice among versions both support.
const ProtocolVersion = "2025-06-18"

var knownVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

// ServerName and ServerVersion identify Devtil in the initialize handshake.
const (
	ServerName    = "devtil"
	ServerVersion = "1.0.0"
)

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`

	client string // the coding tool that sent it, as it calls itself
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// JSON-RPC 2.0 error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
)

// Options configures what a server can reach on the local machine.
type Options struct {
	// Store is the UI's state file, used to resolve saved connections by
	// name. Optional — without it, callers must pass connection fields
	// inline.
	Store *store.Store
	// OKFDir is the Open Knowledge Format bundle the okf_* tools read and
	// write. Optional — without it those tools report that no bundle is
	// configured rather than disappearing from the list.
	OKFDir string
	// Agent scopes the server to one agent defined in the Agents space: its
	// instructions become the server's instructions, and its tools are the
	// agent's share of the toolbox. Empty serves the whole toolbox.
	Agent string
	// Run narrows the server further, to one step of a workflow.
	Run *RunScope
	// Flows lets the main endpoint list and start workflows. Nil where there
	// is no engine to run them, such as on stdio.
	Flows FlowRunner
	// Secrets are credentials Devtil keeps outside the state file. They never
	// leave in an answer.
	Secrets func() []string
	// Ports are the ones Devtil's own API may be on. Agents cannot call it:
	// it is how the UI reads every saved credential and sets their limits.
	Ports func() []int
	// Activity records every tool call. Nil records none.
	Activity *activity.Log
}

// Server speaks MCP over a reader/writer pair.
type Server struct {
	in  io.Reader
	out io.Writer

	store    *store.Store
	okfDir   string
	agent    string
	run      *RunScope
	flows    FlowRunner
	secrets  func() []string
	ports    func() []int
	sessions *sessions // Streamable HTTP transport only
	activity *activity.Log
	client   string // stdio transport only, which has a single client

	mu    sync.Mutex // serialises writes; one JSON message per line
	tools map[string]*Tool
	order []string
}

// NewServer builds a server with the full Devtil tool set registered, reading
// and writing MCP over the given stream pair (the stdio transport).
func NewServer(in io.Reader, out io.Writer, opt Options) *Server {
	s := &Server{in: in, out: out, store: opt.Store, okfDir: opt.OKFDir, agent: opt.Agent, run: opt.Run, flows: opt.Flows, secrets: opt.Secrets, ports: opt.Ports, activity: opt.Activity,
		tools: map[string]*Tool{}, sessions: newSessions()}
	s.registerAll()
	return s
}

// NewHTTPServer builds a server for the Streamable HTTP transport, which has
// no stream pair — every exchange is a request/response on the endpoint.
func NewHTTPServer(opt Options) *Server {
	return NewServer(strings.NewReader(""), io.Discard, opt)
}

// Serve reads requests until the input stream closes.
func (s *Server) Serve() error {
	sc := bufio.NewScanner(s.in)
	// Tool results can carry a large payload (a query result set, a log
	// window); the default 64 KiB line cap is far too small for the requests
	// that produce them.
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		s.handleLine([]byte(line))
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (s *Server) handleLine(line []byte) {
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeError(nil, codeParse, "invalid JSON: "+err.Error(), nil)
		return
	}
	if req.Method == "" {
		s.writeError(req.ID, codeInvalidRequest, "missing method", nil)
		return
	}
	// A request without an id is a notification: act on it, answer nothing.
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"

	if req.Method == "initialize" {
		s.client = clientName(req.Params)
	}
	req.client = s.client
	result, rpcErr := s.dispatch(req, s.loadPolicy())
	if isNotification {
		return
	}
	if rpcErr != nil {
		s.writeError(req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
		return
	}
	s.write(response{JSONRPC: "2.0", ID: req.ID, Result: result})
}

func (s *Server) dispatch(req request, policy Policy) (any, *rpcError) {
	out, rpcErr := s.route(req, policy)
	switch req.Method {
	case "initialize", "prompts/get", "prompts/list": // agents' instructions and memories
		m := s.masker()
		out = m.value(out, func(v any) any {
			if !policy.redactSecrets() {
				return m.onlySaved(v)
			}
			return m.walk(v, false, 0)
		})
	}
	return out, rpcErr
}

func (s *Server) route(req request, policy Policy) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return s.initialize(req.Params), nil

	case "notifications/initialized", "notifications/cancelled":
		return map[string]any{}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": s.toolDescriptors(policy)}, nil

	case "tools/call":
		start := time.Now()
		out, rerr := s.callTool(req.Params, policy)
		s.record(req.client, req.Params, out, rerr, time.Since(start))
		return out, rerr

	case "resources/list":
		return map[string]any{"resources": []any{}}, nil

	case "resources/templates/list":
		return map[string]any{"resourceTemplates": []any{}}, nil

	case "prompts/list":
		list := s.workflowPrompts(policy)
		if policy.AllowsTool("agent_load") {
			list = append(s.promptList(), list...)
		}
		return map[string]any{"prompts": list}, nil

	case "prompts/get":
		var p struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return nil, &rpcError{Code: codeInvalidParams, Message: "bad params: " + err.Error()}
			}
		}
		// Agent ids cannot contain "_", so the two kinds never collide.
		if w := workflowPrompt(policy, p.Name, p.Arguments); w != nil {
			return w, nil
		}
		if !policy.AllowsTool("agent_load") {
			return nil, &rpcError{Code: codeInvalidParams, Message: "agents are turned off in Devtil's MCP settings"}
		}
		return s.promptGet(p.Name, p.Arguments)

	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "unknown method " + req.Method}
	}
}

// clientName is what a coding tool calls itself when it connects.
func clientName(params json.RawMessage) string {
	var p struct {
		ClientInfo struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	}
	json.Unmarshal(params, &p)
	n := strings.Join(strings.Fields(p.ClientInfo.Name), " ")
	if len(n) > 60 {
		n = strings.ToValidUTF8(n[:60], "")
	}
	return n
}

func (s *Server) initialize(params json.RawMessage) any {
	version := ProtocolVersion
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(params) > 0 && json.Unmarshal(params, &p) == nil {
		if knownVersions[p.ProtocolVersion] {
			version = p.ProtocolVersion
		}
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools":   map[string]any{"listChanged": false},
			"prompts": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    s.serverName(),
			"version": ServerVersion,
		},
		"instructions": s.instructionsText(),
	}
}

func (s *Server) serverName() string {
	if s.agent != "" {
		return ServerName + "-" + s.agent
	}
	return ServerName
}

// instructionsText is the general Devtil guidance, or on an agent's endpoint
// the agent's own brief followed by it, so whichever coding tool connects
// starts out as that agent with its memory in view.
func (s *Server) instructionsText() string {
	if s.agent == "" {
		return instructions + agentsInstructions
	}
	b, err := s.bundle()
	if err != nil {
		return instructions
	}
	a, err := s.loadAgent(s.agent)
	if err != nil {
		return "This Devtil agent no longer exists. Tell the developer."
	}
	return s.agentsBrief(b, a) + "\n\n---\n\n" + instructions
}

const agentsInstructions = `

Agents: the developer may have defined agents in Devtil, each with its own
instructions, toolset and memory (agent_list). When asked to work as one,
call agent_load and follow what it returns; keep its memory with memory_search
and memory_write using that agent's id. If agent_save is available you may
create or change agents when the developer asks for it; show them the
definition first. The /agents/ folder of the knowledge bundle is managed by
these tools and cannot be edited with okf_write.`

const instructions = `Devtil exposes a developer's local toolbox: JSON/JSONPath/XML utilities,
encoders, an HTTP client, Kafka, relational and Cassandra databases,
Elasticsearch/OpenSearch, Kubernetes and SSH — plus an OKF knowledge bundle
for recording what you learn.

Connections: infrastructure tools take a "connection" name that resolves
against the systems the user has saved in the Devtil UI. Prefer the saved name
— Devtil holds the credentials locally and never returns them to you.

Targeting the right system matters more than anything else here. A user
typically has several clusters and databases — dev, staging, production — and
they are different systems, not interchangeable copies. Call
devtil_connections first: it reports each connection's environment and which
is the default. If the user did not say which one they meant and more than one
could fit, ASK THEM. Do not guess. Devtil enforces this too: it refuses an
ambiguous request rather than picking for you, and it never auto-selects a
connection marked production. Every result tells you which connection was
used — check it.

Knowledge: okf_* tools read and write an Open Knowledge Format bundle
(markdown + YAML frontmatter, linked into a graph). Record durable findings
there — a table's meaning, a topic's schema, a runbook — so later sessions
can look them up instead of rediscovering them. Every document needs a
"type"; link related concepts with ordinary markdown links.

Code: code_* tools answer from a graph of the developer's repositories, kept
per git branch. Before planning a change, call code_overview with workspace
set to your working directory, then code_search, code_impact and
code_references to see what is involved and what it could break. Every answer
names the branch and commit it is about — check it is the one you are working
on. Before committing, code_review_guide lists what to double-check.`

func (s *Server) write(v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp: marshal response: %v\n", err)
		return
	}
	data = append(data, '\n')
	if _, err := s.out.Write(data); err != nil {
		fmt.Fprintf(os.Stderr, "mcp: write: %v\n", err)
	}
	if f, ok := s.out.(interface{ Sync() error }); ok {
		_ = f.Sync()
	}
}

func (s *Server) writeError(id json.RawMessage, code int, msg string, data any) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	s.write(response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg, Data: data}})
}
