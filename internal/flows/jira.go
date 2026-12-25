package flows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/codegraph"

	"github.com/bhavesh78patil/devtil/internal/vault"
)

// Jira is how Devtil reads tickets. Devtil fetches them itself and hands an
// agent the text, so no agent ever holds the token.
type Jira struct {
	URL   string `json:"url"`
	Email string `json:"email,omitempty"` // empty: the token is a personal access token of Jira Data Center
	Token string `json:"token,omitempty"`
	// Projects limits which keys count, e.g. PAY. Empty accepts any that
	// look like one.
	Projects []string `json:"projects,omitempty"`
}

// JiraStatus is what the UI gets to see: everything but the token.
type JiraStatus struct {
	URL      string   `json:"url"`
	Email    string   `json:"email"`
	Projects []string `json:"projects"`
	HasToken bool     `json:"hasToken"`
}

var projectOK = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,19}$`)

func (e *Engine) jiraFile() string { return filepath.Join(e.dir, "jira.json") }

func (e *Engine) jira() (Jira, bool) {
	var j Jira
	if readSecret(e.jiraFile(), &j) != nil {
		return j, false
	}
	return j, j.URL != "" && j.Token != "" && !vault.Sealed(j.Token)
}

// SecretsIn lists the tokens kept in a workflow folder, for the MCP server to
// hold back.
func SecretsIn(dir string) []string {
	out := []string{}
	for _, n := range []string{"jira.json", "bitbucket.json"} {
		var c struct {
			Token string `json:"token"`
		}
		if readSecret(filepath.Join(dir, n), &c) == nil && c.Token != "" {
			out = append(out, c.Token)
		}
	}
	return out
}

func (e *Engine) Secrets() []string { return SecretsIn(e.dir) }

// readSecret and writeSecret are readJSON and writeJSON for a file with a
// credential in it, which is encrypted on disk if the developer's system can
// keep a key.
func readSecret(file string, v any) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return json.Unmarshal(vaultOf(file).OpenJSON(raw), v)
}

func writeSecret(file string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if raw, err = vaultOf(file).SealJSON(raw); err != nil {
		return err
	}
	return writeJSON(file, json.RawMessage(raw))
}

// vaultOf is that of the data directory the workflow folder is in.
func vaultOf(file string) *vault.Vault { return vault.For(filepath.Dir(filepath.Dir(file))) }

// Refile encrypts the tokens that are stored already, or decrypts them after
// encryption was switched off.
func (e *Engine) Refile() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return errors.Join(vaultOf(e.jiraFile()).Refile(e.jiraFile()), vaultOf(e.bitbucketFile()).Refile(e.bitbucketFile()))
}

// Jira reports the connection without its token.
func (e *Engine) Jira() JiraStatus {
	j, _ := e.jira()
	return JiraStatus{URL: j.URL, Email: j.Email, Projects: append([]string{}, j.Projects...), HasToken: j.Token != ""}
}

// SaveJira stores the connection. An empty token keeps the one there is, as
// long as it still goes to the same place; an empty address removes it all.
func (e *Engine) SaveJira(j Jira) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	j.URL, j.Email, j.Token = strings.TrimSpace(j.URL), strings.TrimSpace(j.Email), strings.TrimSpace(j.Token)
	if j.URL == "" {
		return remove(e.jiraFile())
	}
	var err error
	if j.URL, err = address(j.URL, "https://yourteam.atlassian.net", "/browse", "/rest/", "/projects/", "/secure/", "/jira/software", "/jira/your-work", "/jira/core"); err != nil {
		return err
	}
	if j.Token == "" {
		old, _ := e.jira()
		if old.Token == "" || old.URL != j.URL || old.Email != j.Email {
			return errors.New("enter the token")
		}
		j.Token = old.Token
	}
	keys := []string{}
	for _, p := range j.Projects {
		if p = strings.ToUpper(strings.TrimSpace(p)); p == "" {
			continue
		}
		if !projectOK.MatchString(p) {
			return fmt.Errorf("%q is not a project key: it is the part before the dash, such as PAY in PAY-123", p)
		}
		keys = append(keys, p)
	}
	j.Projects = keys
	return writeSecret(e.jiraFile(), j)
}

// Ticket is one Jira issue, cut down to what a reviewer needs.
type Ticket struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	URL   string `json:"url"`
	text  string
}

func (j Jira) get(ctx context.Context, path string, v any) error {
	_, err := rest(ctx, "Jira", http.MethodGet, j.URL+path, j.Email, j.Token, nil, v)
	return err
}

// TestJira checks the sign-in and says whose it is.
func (e *Engine) TestJira(ctx context.Context) (string, error) {
	j, ok := e.jira()
	if !ok {
		return "", errors.New("Jira is not set up yet")
	}
	var me struct {
		DisplayName string `json:"displayName"`
	}
	if err := j.get(ctx, "/rest/api/2/myself", &me); err != nil {
		return "", err
	}
	return me.DisplayName, nil
}

type jiraIssue struct {
	Key    string                     `json:"key"`
	Names  map[string]string          `json:"names"`
	Fields map[string]json.RawMessage `json:"fields"`
}

func (i jiraIssue) named(field string) string {
	var v struct {
		Name string `json:"name"`
	}
	json.Unmarshal(i.Fields[field], &v)
	return v.Name
}

func (i jiraIssue) str(field string) string {
	var s string
	json.Unmarshal(i.Fields[field], &s)
	return strings.TrimSpace(s)
}

// wanted are the custom fields where teams write down what done means. Their
// ids differ everywhere, so they are found by name.
var wanted = regexp.MustCompile(`(?i)accept|criteria|requirement|definition of done|test (?:case|scenario|note|plan)|steps to reproduce|expected|user story`)

const issueText = 16_000

func (j Jira) ticket(ctx context.Context, key string) (Ticket, error) {
	t := Ticket{Key: key, URL: j.URL + "/browse/" + key}
	var i jiraIssue
	if err := j.get(ctx, "/rest/api/2/issue/"+url.PathEscape(key)+"?fields=*all&expand=names", &i); err != nil {
		return t, err
	}
	t.Title = clipText(codegraph.MaskSecrets(i.str("summary")), 300)
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\nType: %s. Status: %s. Priority: %s.\n", key, i.str("summary"), i.named("issuetype"), i.named("status"), i.named("priority"))
	if d := i.str("description"); d != "" {
		b.WriteString("\nDescription:\n" + clipText(d, issueText) + "\n")
	}
	ids := make([]string, 0, len(i.Names))
	for id, name := range i.Names {
		if strings.HasPrefix(id, "customfield_") && wanted.MatchString(name) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		if s := i.str(id); s != "" {
			b.WriteString("\n" + i.Names[id] + ":\n" + clipText(s, 8000) + "\n")
		}
	}
	type ref struct {
		Key    string `json:"key"`
		Fields struct {
			Summary string `json:"summary"`
			Status  struct {
				Name string `json:"name"`
			} `json:"status"`
		} `json:"fields"`
	}
	line := func(r ref) string { return r.Key + ": " + r.Fields.Summary + " (" + r.Fields.Status.Name + ")" }
	var parent ref
	if json.Unmarshal(i.Fields["parent"], &parent) == nil && parent.Key != "" {
		b.WriteString("\nPart of " + line(parent) + "\n")
	}
	var subs []ref
	json.Unmarshal(i.Fields["subtasks"], &subs)
	for n, s := range subs {
		if n == 0 {
			b.WriteString("\nSubtasks:\n")
		}
		if n < 20 {
			b.WriteString("- " + line(s) + "\n")
		}
	}
	var links []struct {
		Type struct {
			Inward  string `json:"inward"`
			Outward string `json:"outward"`
		} `json:"type"`
		Inward  *ref `json:"inwardIssue"`
		Outward *ref `json:"outwardIssue"`
	}
	json.Unmarshal(i.Fields["issuelinks"], &links)
	for n, l := range links {
		if n == 0 {
			b.WriteString("\nLinked:\n")
		}
		switch {
		case n >= 20:
		case l.Inward != nil:
			b.WriteString("- " + l.Type.Inward + " " + line(*l.Inward) + "\n")
		case l.Outward != nil:
			b.WriteString("- " + l.Type.Outward + " " + line(*l.Outward) + "\n")
		}
	}
	var talk struct {
		Comments []struct {
			Author struct {
				Name string `json:"displayName"`
			} `json:"author"`
			Body string `json:"body"`
		} `json:"comments"`
	}
	json.Unmarshal(i.Fields["comment"], &talk)
	if n := len(talk.Comments); n > 0 {
		b.WriteString("\nLatest comments (they may change what the description says):\n")
		for _, c := range talk.Comments[max(0, n-10):] {
			b.WriteString("- " + c.Author.Name + ": " + clipText(strings.TrimSpace(c.Body), 1500) + "\n")
		}
	}
	t.text = codegraph.MaskSecrets(b.String())
	return t, nil
}

var (
	reKey    = regexp.MustCompile(`\b[A-Z][A-Z0-9_]{1,19}-[1-9][0-9]{0,6}\b`)
	reAnyKey = regexp.MustCompile(`(?i)\b[A-Z][A-Z0-9]{1,19}-[1-9][0-9]{0,6}\b`)
	// what looks like a key and is not
	notProjects = map[string]bool{"UTF": true, "SHA": true, "ISO": true, "RFC": true, "CVE": true, "CWE": true, "HTTP": true, "TLS": true, "AES": true, "MD": true, "GPT": true, "ES": true, "WCAG": true}
)

const maxTickets = 4

// keys finds ticket keys in texts, the most telling text first. Where the
// project keys are known, small letters count too: feature/pay-123.
func (j Jira) keys(texts ...string) []string {
	known := map[string]bool{}
	for _, p := range j.Projects {
		known[p] = true
	}
	re := reKey
	if len(known) > 0 {
		re = reAnyKey
	}
	out, seen := []string{}, map[string]bool{}
	for _, t := range texts {
		for _, k := range re.FindAllString(t, -1) {
			k = strings.ToUpper(k)
			p := k[:strings.LastIndexByte(k, '-')]
			if seen[k] || (len(known) > 0 && !known[p]) || (len(known) == 0 && notProjects[p]) {
				continue
			}
			seen[k] = true
			if out = append(out, k); len(out) == maxTickets {
				return out
			}
		}
	}
	return out
}
