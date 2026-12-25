package mcp

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bhavesh78patil/devtil/internal/activity"
)

// record notes a tool call: who asked for what, on which system, and how it
// ended. Credentials in the arguments are masked whatever the developer chose
// for answers, since this stays on disk.
func (s *Server) record(client string, params json.RawMessage, out any, rerr *rpcError, took time.Duration) {
	if s.activity == nil {
		return
	}
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	json.Unmarshal(params, &p)
	e := activity.Entry{Via: "mcp", What: p.Name, Ms: took.Milliseconds(), Who: client}
	if s.run != nil {
		e.Via, e.Who, e.Run = "workflow", s.run.Name, s.run.ID
	} else if s.agent != "" {
		e.Who = strings.TrimPrefix(client+" as "+s.agent, " as ")
	} else if a, ok := p.Arguments["agent"].(string); ok && a != "" {
		e.Who = strings.TrimPrefix(client+" as "+a, " as ")
	}
	if e.Who == "" {
		e.Who = "a coding tool"
	}
	m := s.masker()
	keys := []string{}
	for k := range p.Arguments {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	m.walk(p.Arguments, true, 0)
	args := []string{}
	for _, k := range keys {
		v := p.Arguments[k]
		if k == "connection" {
			e.On = fmt.Sprint(v)
			continue
		}
		t, ok := v.(string)
		if !ok {
			raw, _ := json.Marshal(v)
			t = string(raw)
		}
		if len(t) > 300 {
			t = strings.ToValidUTF8(t[:300], "") + "…"
		}
		args = append(args, k+": "+strings.Join(strings.Fields(t), " "))
	}
	e.Args = strings.Join(args, " · ")
	if rerr != nil {
		e.Outcome, e.Detail = activity.Error, rerr.Message
	} else if res, ok := out.(map[string]any); ok {
		if data, ok := res["structuredContent"].(map[string]any); ok {
			if c, ok := data["connection"].(map[string]any); ok { // the one that was really used
				if n, _ := c["name"].(string); n != "" {
					e.On = n
				}
				if env, _ := c["environment"].(string); env != "" {
					e.On += " (" + env + ")"
				}
			}
		}
		if bad, _ := res["isError"].(bool); bad {
			e.Outcome = activity.Error
			if list, _ := res["content"].([]any); len(list) > 0 {
				first, _ := list[0].(map[string]any)
				e.Detail, _ = first["text"].(string)
			}
			for _, sign := range []string{"Devtil's guardrails", "turned off in Devtil's", "cannot be changed on the saved connection", "this endpoint belongs to agent", "cannot be changed with okf_write"} {
				if strings.Contains(e.Detail, sign) {
					e.Outcome = activity.Refused
				}
			}
		}
	}
	e.Detail = m.text(e.Detail, true, 0)
	s.activity.Add(e)
}
