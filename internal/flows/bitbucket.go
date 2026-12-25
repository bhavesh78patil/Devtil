package flows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/vault"
)

// Bitbucket is a Bitbucket Data Center or Server, once called Stash, that a
// company runs itself. git moves the commits; everything about a pull request
// is only in its REST API.
type Bitbucket struct {
	URL      string `json:"url"`
	Username string `json:"username,omitempty"` // empty: the token is an HTTP access token
	Token    string `json:"token,omitempty"`
}

// BitbucketStatus is what the UI gets to see: everything but the token.
type BitbucketStatus struct {
	URL      string `json:"url"`
	Username string `json:"username"`
	HasToken bool   `json:"hasToken"`
}

const onBitbucket = "bitbucket"

func (e *Engine) bitbucketFile() string { return filepath.Join(e.dir, "bitbucket.json") }

func (e *Engine) bitbucket() (Bitbucket, bool) {
	var b Bitbucket
	if readSecret(e.bitbucketFile(), &b) != nil {
		return b, false
	}
	return b, b.URL != "" && b.Token != "" && !vault.Sealed(b.Token)
}

// Bitbucket reports the connection without its token.
func (e *Engine) Bitbucket() BitbucketStatus {
	b, _ := e.bitbucket()
	return BitbucketStatus{URL: b.URL, Username: b.Username, HasToken: b.Token != ""}
}

// SaveBitbucket stores the connection, by the same rules as SaveJira.
func (e *Engine) SaveBitbucket(b Bitbucket) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	b.Username, b.Token = strings.TrimSpace(b.Username), strings.TrimSpace(b.Token)
	if strings.TrimSpace(b.URL) == "" {
		return remove(e.bitbucketFile())
	}
	var err error
	if b.URL, err = address(b.URL, "https://bitbucket.yourcompany.com", "/projects", "/users/", "/repos", "/scm/", "/rest/", "/dashboard", "/plugins/", "/login", "/account"); err != nil {
		return err
	}
	if u, _ := url.Parse(b.URL); u.Hostname() == "bitbucket.org" {
		return errors.New("bitbucket.org is Bitbucket Cloud, which works differently and is not supported yet: this is for a Bitbucket your company runs itself")
	}
	if b.Token == "" {
		old, _ := e.bitbucket()
		if old.Token == "" || old.URL != b.URL || old.Username != b.Username {
			return errors.New("enter the token")
		}
		b.Token = old.Token
	}
	return writeSecret(e.bitbucketFile(), b)
}

func (b Bitbucket) call(ctx context.Context, method, path string, in, out any) (http.Header, error) {
	return rest(ctx, "Bitbucket", method, b.URL+"/rest/"+path, b.Username, b.Token, in, out)
}

// TestBitbucket checks the sign-in and says whose it is.
func (e *Engine) TestBitbucket(ctx context.Context) (string, error) {
	b, ok := e.bitbucket()
	if !ok {
		return "", errors.New("Bitbucket is not set up yet")
	}
	h, err := b.call(ctx, http.MethodGet, "api/1.0/application-properties", nil, nil)
	if err != nil {
		return "", err
	}
	if who, err := url.QueryUnescape(h.Get("X-AUSERNAME")); err == nil && who != "" {
		return who, nil
	}
	// that page is open to anyone; this one is about whoever is signed in
	if _, err := b.call(ctx, http.MethodGet, "api/1.0/dashboard/pull-requests?limit=1", nil, nil); err != nil {
		return "", err
	}
	if b.Username != "" {
		return b.Username, nil
	}
	return "the token's owner", nil
}

var (
	bbKey  = regexp.MustCompile(`^~?[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	bbSlug = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	scpURL = regexp.MustCompile(`^(?:[^@/\s]+@)?([^:/\s]+):([^/].*)$`)
	// hosts that are certainly something else, and not worth asking about
	elsewhere = map[string]bool{"github.com": true, "ssh.github.com": true, "gitlab.com": true, "bitbucket.org": true, "ssh.dev.azure.com": true, "dev.azure.com": true, "codeberg.org": true}
)

// splitRemote takes a remote's address apart into its host and the project
// and repository at the end.
func splitRemote(raw string) (host, key, slug string, ok bool) {
	p := ""
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		host, p = u.Hostname(), u.Path
	} else if m := scpURL.FindStringSubmatch(raw); m != nil {
		host, p = m[1], m[2]
	}
	f := strings.Split(strings.Trim(strings.TrimSuffix(strings.TrimRight(p, "/"), ".git"), "/"), "/")
	if len(f) < 2 {
		return "", "", "", false
	}
	key, slug = f[len(f)-2], f[len(f)-1]
	return strings.ToLower(host), key, slug, host != "" && bbKey.MatchString(key) && bbSlug.MatchString(slug)
}

type bbRepo struct {
	ID      int    `json:"id"`
	Slug    string `json:"slug"`
	Public  *bool  `json:"public"`
	Project struct {
		Key    string `json:"key"`
		Public bool   `json:"public"`
	} `json:"project"`
	Links struct {
		Clone []struct {
			Href string `json:"href"`
		} `json:"clone"`
	} `json:"links"`
}

// find looks for a remote of the repository that this Bitbucket serves, and
// returns where the REST API keeps it. Empty means there is none.
func (b Bitbucket) find(ctx context.Context, remotes string) (string, error) {
	home, _ := url.Parse(b.URL)
	for _, l := range strings.Split(remotes, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		host, key, slug, ok := splitRemote(f[1])
		if !ok || elsewhere[host] {
			continue
		}
		at := "projects/" + url.PathEscape(key) + "/repos/" + url.PathEscape(slug)
		if host == strings.ToLower(home.Hostname()) {
			return at, nil
		}
		// git over SSH often has a host name of its own. Bitbucket knows it.
		var r bbRepo
		if _, err := b.call(ctx, http.MethodGet, "api/1.0/"+at, nil, &r); err != nil {
			var gone *restError
			if errors.As(err, &gone) && gone.status == http.StatusNotFound {
				continue
			}
			return "", err
		}
		for _, c := range r.Links.Clone {
			if h, _, _, ok := splitRemote(c.Href); ok && h == host {
				return at, nil
			}
		}
	}
	return "", nil
}

type bbRef struct {
	ID         string `json:"id"`
	Commit     string `json:"latestCommit"`
	Repository bbRepo `json:"repository"`
}

type bbPR struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Draft       bool   `json:"draft"`
	From        bbRef  `json:"fromRef"`
	To          bbRef  `json:"toRef"`
	Author      struct {
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	} `json:"author"`
}

func (b Bitbucket) prs(ctx context.Context, at string) ([]PR, error) {
	var page struct {
		Values []bbPR `json:"values"`
	}
	if _, err := b.call(ctx, http.MethodGet, "api/1.0/"+at+"/pull-requests?state=OPEN&order=NEWEST&limit="+strconv.Itoa(maxPRs), nil, &page); err != nil {
		return nil, err
	}
	out := []PR{}
	for _, v := range page.Values {
		p := PR{Number: v.ID, Title: v.Title, Head: strings.TrimPrefix(v.From.ID, "refs/heads/"), Commit: v.From.Commit, Base: strings.TrimPrefix(v.To.ID, "refs/heads/"),
			Draft: v.Draft, Fork: v.From.Repository.ID != v.To.Repository.ID, Kind: onBitbucket, At: at, URL: b.URL + "/" + at + "/pull-requests/" + strconv.Itoa(v.ID)}
		p.Author.Login = v.Author.User.Name
		out = append(out, p)
	}
	return out, nil
}

// bb is the Bitbucket a pull request came from.
func (e *Engine) bb(p *PR) (Bitbucket, error) {
	b, ok := e.bitbucket()
	if !ok || !strings.HasPrefix(p.URL, b.URL+"/") {
		return b, errors.New("this pull request is on a Bitbucket that is no longer connected")
	}
	return b, nil
}

func (e *Engine) bbBody(ctx context.Context, p *PR) string {
	var v bbPR
	if b, err := e.bb(p); err == nil {
		b.call(ctx, http.MethodGet, fmt.Sprintf("api/1.0/%s/pull-requests/%d", p.At, p.Number), nil, &v)
	}
	return v.Description
}

func (e *Engine) bbPrivate(ctx context.Context, p *PR) bool {
	b, err := e.bb(p)
	if err != nil {
		return false
	}
	var r bbRepo
	_, err = b.call(ctx, http.MethodGet, "api/1.0/"+p.At, nil, &r)
	return err == nil && r.Public != nil && !*r.Public && !r.Project.Public
}

func (e *Engine) bbChecks(ctx context.Context, p *PR) string {
	b, err := e.bb(p)
	if err != nil {
		return ""
	}
	var page struct {
		Values []struct {
			Key, Name, State string
		} `json:"values"`
	}
	if _, err := b.call(ctx, http.MethodGet, "build-status/1.0/commits/"+url.PathEscape(p.Commit)+"?limit=60", nil, &page); err != nil {
		return ""
	}
	lines := []string{}
	for _, v := range page.Values {
		if v.Name == "" {
			v.Name = v.Key
		}
		lines = append(lines, "- "+clipText(v.Name, 120)+": "+strings.ToLower(v.State))
	}
	return strings.Join(lines, "\n")
}

type bbAnchor struct {
	Line     int    `json:"line"`
	LineType string `json:"lineType"`
	FileType string `json:"fileType"`
	Path     string `json:"path"`
	SrcPath  string `json:"srcPath,omitempty"`
}

type bbComment struct {
	Text   string    `json:"text"`
	Anchor *bbAnchor `json:"anchor,omitempty"`
}

func (e *Engine) bbComment(ctx context.Context, p *PR, c bbComment) error {
	b, err := e.bb(p)
	if err != nil {
		return err
	}
	_, err = b.call(ctx, http.MethodPost, fmt.Sprintf("api/1.0/%s/pull-requests/%d/comments", p.At, p.Number), c, nil)
	return err
}

// turnedDown is an answer that leaves no doubt that nothing was saved, for a
// reason that lies in the one comment.
func turnedDown(err error) bool {
	var r *restError
	return errors.As(err, &r) && (r.status == http.StatusBadRequest || r.status == http.StatusNotFound || r.status == http.StatusConflict)
}

// bbReason reads what Bitbucket has to say about an error.
func bbReason(raw []byte) string {
	var v struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(raw, &v) != nil || len(v.Errors) == 0 {
		return ""
	}
	return clipText(v.Errors[0].Message, 300)
}
