// Package activity keeps a record of what agents did through Devtil: every
// tool call, on which system, and whether it was refused, and what workflows
// ran. One JSON object per line, one file per day, on this computer only.
package activity

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bhavesh78patil/devtil/internal/logging"
)

// Outcomes of an entry.
const (
	OK      = "ok"
	Error   = "error"
	Refused = "refused" // by a guardrail or a setting of the developer's
)

// Entry is one thing that happened. Nothing in it is a result: those can hold
// anything, and what was asked says enough.
type Entry struct {
	Time    string `json:"time"`
	Who     string `json:"who"`           // the agent, step or coding tool
	Via     string `json:"via,omitempty"` // mcp or workflow
	What    string `json:"what"`          // the tool, or what a workflow did
	On      string `json:"on,omitempty"`  // the connection or project
	Args    string `json:"args,omitempty"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
	Ms      int64  `json:"ms,omitempty"`
	Run     string `json:"run,omitempty"`
}

const keepDays = 90

// Log is the record in one folder. A nil Log records nothing.
type Log struct {
	dir   string
	mu    sync.Mutex
	swept string
}

// Open uses a folder, which is made when there is something to write.
func Open(dir string) *Log { return &Log{dir: dir} }

// Add writes an entry. A record that cannot be written is reported in the
// app's log and does not stop the work.
func (l *Log) Add(e Entry) {
	if l == nil {
		return
	}
	now := time.Now()
	if e.Time == "" {
		e.Time = now.UTC().Format(time.RFC3339)
	}
	if e.Outcome == "" {
		e.Outcome = OK
	}
	e.Args, e.Detail = clip(e.Args, 1000), clip(e.Detail, 400)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(e) != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	day := now.UTC().Format(time.DateOnly)
	err := os.MkdirAll(l.dir, 0o700)
	if err == nil {
		var f *os.File
		// several Devtil processes may write; one append is one write
		if f, err = os.OpenFile(filepath.Join(l.dir, day+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, err = f.Write(b.Bytes())
			f.Close()
		}
	}
	if err != nil {
		logging.Logf("activity: could not write the record: %v", err)
	}
	if l.swept != day {
		l.swept = day
		old := now.UTC().AddDate(0, 0, -keepDays).Format(time.DateOnly)
		for _, p := range l.files() {
			if strings.TrimSuffix(filepath.Base(p), ".jsonl") < old {
				os.Remove(p)
			}
		}
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// files are the record's files, oldest first.
func (l *Log) files() []string {
	all, _ := filepath.Glob(filepath.Join(l.dir, "????-??-??.jsonl"))
	sort.Strings(all)
	return all
}

// Filter narrows a listing.
type Filter struct {
	Text    string // every word has to occur somewhere in the entry
	Outcome string
	Limit   int
}

// List returns entries, newest first.
func (l *Log) List(f Filter) []Entry {
	out := []Entry{}
	if l == nil {
		return out
	}
	words := strings.Fields(strings.ToLower(f.Text))
	files := l.files()
	for i := len(files) - 1; i >= 0; i-- {
		raw, err := os.ReadFile(files[i])
		if err != nil {
			continue
		}
		lines := bytes.Split(raw, []byte("\n"))
	next:
		for j := len(lines) - 1; j >= 0; j-- {
			low := bytes.ToLower(lines[j])
			for _, w := range words {
				if !bytes.Contains(low, []byte(w)) {
					continue next
				}
			}
			var e Entry
			if json.Unmarshal(lines[j], &e) != nil || (f.Outcome != "" && e.Outcome != f.Outcome) {
				continue
			}
			if out = append(out, e); f.Limit > 0 && len(out) >= f.Limit {
				return out
			}
		}
	}
	return out
}

// All is the whole record, oldest first, as it is stored.
func (l *Log) All() []byte {
	var b bytes.Buffer
	if l != nil {
		for _, p := range l.files() {
			raw, _ := os.ReadFile(p)
			b.Write(raw)
		}
	}
	return b.Bytes()
}
