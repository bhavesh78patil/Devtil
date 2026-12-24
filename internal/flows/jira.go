package flows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bhavesh78patil/devtil/internal/codegraph"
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
	if readJSON(e.jiraFile(), &j) != nil {
		return j, false
	}
	return j, j.URL != "" && j.Token != ""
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
		if err := os.Remove(e.jiraFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if !strings.Contains(j.URL, "://") {
		j.URL = "https://" + j.URL
	}
	u, err := url.Parse(j.URL)
	if err != nil || u.Host == "" || u.User != nil {
		return errors.New("the address should look like https://yourteam.atlassian.net")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback()))) {
		return errors.New("the address must start with https, or the token would travel unprotected")
	}
	path := u.Path
	for _, cut := range []string{"/browse", "/rest/", "/projects/", "/secure/", "/jira/software", "/jira/your-work", "/jira/core"} {
		if i := strings.Index(path, cut); i >= 0 {
			path = path[:i]
		}
	}
	j.URL = u.Scheme + "://" + strings.ToLower(u.Host) + strings.TrimRight(path, "/")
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
	return writeJSON(e.jiraFile(), j)
}

// Ticket is one Jira issue, cut down to what a reviewer needs.
type Ticket struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	URL   string `json:"url"`
	text  string
}

func (j Jira) get(ctx context.Context, path string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.URL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if j.Email != "" {
		req.SetBasicAuth(j.Email, j.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+j.Token)
	}
	// a redirect is a sign-in page or another host; neither gets the token
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("Jira could not be reached: %w", err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusUnauthorized, res.StatusCode >= 300 && res.StatusCode < 400:
		return errors.New("Jira refused the sign-in: check the email and token")
	case res.StatusCode == http.StatusForbidden:
		return errors.New("Jira does not allow this account to do that")
	case res.StatusCode == http.StatusNotFound:
		return errors.New("Jira has no such ticket, or this account may not see it")
	case res.StatusCode != http.StatusOK:
		return fmt.Errorf("Jira answered %s", res.Status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(v); err != nil {
		return errors.New("Jira's answer could not be read: is the address right?")
	}
	return nil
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
