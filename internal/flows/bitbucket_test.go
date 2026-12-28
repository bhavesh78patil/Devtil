//go:build !windows

package flows

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type fakeBB struct {
	*httptest.Server
	mu       sync.Mutex
	prs      string
	public   bool
	refuse   string
	comments []bbComment
}

func newBB(t *testing.T, e *Engine) *fakeBB {
	f := &fakeBB{}
	repo := func() string {
		return fmt.Sprintf(`{"id":1,"slug":"shop","public":%v,"project":{"key":"PAY","public":false},"links":{"clone":[{"href":"ssh://git@git.corp.test:7999/pay/shop.git"}]}}`, f.public)
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer bb-token-1" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"errors":[{"message":"Authentication failed"}]}`)
			return
		}
		w.Header().Set("X-AUSERNAME", "sam%40corp")
		p, ok := strings.CutPrefix(r.URL.Path, "/stash/rest/")
		const at = "api/1.0/projects/pay/repos/shop"
		switch {
		case !ok:
			http.Redirect(w, r, "/login", 302)
		case p == "api/1.0/application-properties":
			fmt.Fprint(w, `{"version":"8.19.1"}`)
		case p == at:
			fmt.Fprint(w, repo())
		case p == at+"/pull-requests":
			fmt.Fprint(w, `{"isLastPage":true,"values":[`+f.prs+`]}`)
		case r.Method == "GET" && strings.HasPrefix(p, at+"/pull-requests/"):
			fmt.Fprint(w, f.prs)
		case strings.HasPrefix(p, "build-status/1.0/commits/"):
			fmt.Fprint(w, `{"values":[{"key":"b1","name":"Jenkins","state":"FAILED"}]}`)
		case r.Method == "POST" && p == at+"/pull-requests/7/comments":
			var c bbComment
			json.NewDecoder(r.Body).Decode(&c)
			if f.refuse != "" && c.Anchor != nil && strings.Contains(c.Text, f.refuse) {
				w.WriteHeader(409)
				return
			}
			f.comments = append(f.comments, c)
			w.WriteHeader(201)
			fmt.Fprint(w, `{"id":1}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestBitbucketConnection(t *testing.T) {
	w := newWorld(t)
	f := newBB(t, w.e)
	if err := w.e.SaveBitbucket(Bitbucket{URL: f.URL + "/stash/projects/PAY/repos/shop/pull-requests", Token: "wrong"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.e.TestBitbucket(context.Background()); err == nil || !strings.Contains(err.Error(), "refused the sign-in") {
		t.Error(err)
	}
	w.e.SaveBitbucket(Bitbucket{URL: f.URL + "/stash", Token: "bb-token-1"})
	if who, err := w.e.TestBitbucket(context.Background()); who != "sam@corp" || err != nil {
		t.Error(who, err)
	}
	st := w.e.Bitbucket()
	if raw, _ := json.Marshal(st); strings.Contains(string(raw), "bb-token-1") || st.URL != f.URL+"/stash" {
		t.Errorf("%s", raw)
	}
	if w.e.SaveBitbucket(Bitbucket{URL: "https://evil.example"}) == nil || w.e.SaveBitbucket(Bitbucket{URL: "https://bitbucket.org/x", Token: "x"}) == nil {
		t.Error("accepted")
	}
	if got := w.e.Secrets(); len(got) != 1 || got[0] != "bb-token-1" {
		t.Error(got)
	}
	for raw, want := range map[string]string{
		"ssh://git@bb.corp:7999/~sam/my.repo.git": "bb.corp ~sam my.repo", "https://sam@bb.corp/stash/scm/pay/shop.git": "bb.corp pay shop",
		"git@bb.corp:pay/shop.git": "bb.corp pay shop", "https://bb.corp/scm/pay/..": "", "/tmp/repo": "",
	} {
		host, k, s, ok := splitRemote(raw)
		if got := strings.TrimSpace(host + " " + k + " " + s); ok != (want != "") || (ok && got != want) {
			t.Errorf("%s: %q", raw, got)
		}
	}
}

func TestBitbucketReviewEndToEnd(t *testing.T) {
	w := newWorld(t)
	f := newBB(t, w.e)
	fakeJira(t, w.e, "PAY")
	w.e.Mask = func(s string) string { return strings.ReplaceAll(s, "saved-password", "[REDACTED]") }
	w.e.SaveBitbucket(Bitbucket{URL: f.URL + "/stash", Token: "bb-token-1"})

	bare := t.TempDir()
	sh(t, bare, "git", "init", "-q", "--bare")
	sh(t, w.repo, "git", "remote", "add", "company", "ssh://git@git.corp.test:7999/pay/shop.git")
	sh(t, w.repo, "git", "config", "url."+bare+".insteadOf", "ssh://git@git.corp.test:7999/pay/shop.git")
	sh(t, w.repo, "git", "checkout", "-qb", "develop", "main")
	write(t, filepath.Join(w.repo, "old.go"), "package x\n\nfunc One() {}\n\nfunc Two() {}\n\nfunc Three() {}\n")
	sh(t, w.repo, "git", "add", "-A")
	sh(t, w.repo, "git", "commit", "-qm", "develop")
	sh(t, w.repo, "git", "checkout", "-qb", "feat/pay-12")
	sh(t, w.repo, "git", "mv", "old.go", "new.go")
	write(t, filepath.Join(w.repo, "new.go"), "package x\n\nfunc One() {}\n\nfunc Two(n int) {}\n\nfunc Three() {}\n")
	sh(t, w.repo, "git", "commit", "-qam", "change")
	head := sh(t, w.repo, "git", "rev-parse", "HEAD")
	sh(t, w.repo, "git", "push", "-q", bare, "main", "develop", "feat/pay-12", "main:refs/pull-requests/7/from")
	sh(t, w.repo, "git", "checkout", "-q", "main")
	sh(t, w.repo, "git", "branch", "-qD", "feat/pay-12", "develop")
	pr := func(from int) string {
		return fmt.Sprintf(`{"id":7,"title":"Partial refunds","description":"Uses saved-password.","fromRef":{"id":"refs/heads/feat/pay-12","latestCommit":%q,"repository":{"id":%d}},"toRef":{"id":"refs/heads/develop","repository":{"id":1}},"author":{"user":{"name":"sam"}}}`, head, from)
	}
	f.prs = pr(1)
	f.refuse = "Refused here"

	w.program("devin", `for P; do :; done; printf '%s' "$P" > "`+w.bin+`/prompt"; cat <<'X'
Verdict.
`+"```devtil"+`
{"comments":[{"path":"new.go","line":5,"severity":"must","title":"On the line","body":"b","suggestion":"func Two(n int64) {}"},{"path":"new.go","line":3,"severity":"nit","title":"Untouched line","body":"b"},{"path":"new.go","line":4,"endLine":6,"severity":"nit","title":"Refused here","body":"b"}]}
`+"```"+`
X`)
	flow := w.save(Flow{CLI: "devin", PostToPR: true, Steps: []Step{{ID: "a", Task: "Review", Ticket: true, Impact: true, Diff: true}}})
	list, err := w.e.OpenPRs(context.Background(), flow.ID)
	if err != nil || len(list) != 1 || list[0].Base != "develop" || list[0].Fork {
		t.Fatal(list, err)
	}
	r := w.run(flow, "", &list[0])
	if r.Status != Done || !r.Posted || r.Commit != head || len(r.Tickets) != 1 {
		t.Fatalf("%+v", r)
	}
	raw, _ := os.ReadFile(filepath.Join(w.bin, "prompt"))
	for _, want := range []string{"company/develop", "Jenkins: failed", "never more than was paid", "Two(n int)"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the prompt lacks %q", want)
		}
	}
	if strings.Contains(string(raw), "saved-password") {
		t.Error("a saved credential went to the provider")
	}
	if len(f.comments) != 2 {
		t.Fatalf("%+v", f.comments)
	}
	a, sum := f.comments[0], f.comments[1]
	if a.Anchor == nil || *a.Anchor != (bbAnchor{Line: 5, LineType: "ADDED", FileType: "TO", Path: "new.go", SrcPath: "old.go"}) || !strings.Contains(a.Text, "```suggestion") {
		t.Errorf("%+v %+v", a, a.Anchor)
	}
	if sum.Anchor != nil || !strings.Contains(sum.Text, "Verdict") || !strings.Contains(sum.Text, "Untouched line") || !strings.Contains(sum.Text, "Refused here") || strings.Contains(sum.Text, "On the line") {
		t.Errorf("%s", sum.Text)
	}

	// again: nothing is said twice
	f.comments = nil
	w.run(flow, "", &list[0])
	if len(f.comments) != 1 || !strings.Contains(f.comments[0].Text, "earlier reviews: 3") {
		t.Errorf("%+v", f.comments)
	}

	// a fork's commits come from a ref that may be out of date
	f.prs = pr(2)
	list, _ = w.e.OpenPRs(context.Background(), flow.ID)
	if r = w.run(flow, "", &list[0]); !list[0].Fork || r.Status != Failed || !strings.Contains(r.Error, "latest commits") {
		t.Errorf("%+v", r)
	}
	f.prs, f.public = pr(1), true
	list, _ = w.e.OpenPRs(context.Background(), flow.ID)
	if r = w.run(flow, "", &list[0]); !strings.Contains(r.NoTicket, "public") {
		t.Errorf("%+v", r)
	}
}
