package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

const savedPw = "Sup3r-Secret/pw"

func connTab(kind string, conns ...map[string]any) map[string]any {
	return map[string]any{"type": kind, "title": kind, "data": map[string]any{"connections": conns}}
}

func TestSavedCredentialsNeverLeave(t *testing.T) {
	answer := func(w http.ResponseWriter, r *http.Request) {
		// everything an echoing or badly configured service might send back
		json.NewEncoder(w).Encode(map[string]any{"got": r.Header.Get("Authorization"), "note": "used " + savedPw, "escaped": url.QueryEscape(savedPw)})
	}
	srv := httptest.NewServer(http.HandlerFunc(answer))
	defer srv.Close()
	for _, masking := range []bool{true, false} { // the switch does not reach these
		st := stateWith(t, map[string]any{"redactSecrets": masking}, []map[string]any{
			connTab("elastic", map[string]any{"name": "logs", "baseUrl": srv.URL, "username": "svc", "password": savedPw}),
			notepadTab(map[string]any{"id": "p", "text": "the logs password is " + savedPw}),
		})
		c := newClient(t, Options{Store: st, Secrets: func() []string { return []string{"jira-Token-99"} }})
		out := c.mustCall("elastic_request", map[string]any{"connection": "logs", "path": "x"}) +
			c.mustCall("notepad_read", map[string]any{"id": "p"}) + c.mustCall("notepad_list", nil) +
			c.mustCall("base64", map[string]any{"text": "x jira-Token-99", "action": "decode"})
		for _, bad := range []string{savedPw, url.QueryEscape(savedPw), "c3ZjOlN1cDNyLVNlY3JldC9wdw", "jira-Token-99"} {
			if strings.Contains(out, bad) {
				t.Errorf("masking %v: %q left in\n%s", masking, bad, out)
			}
		}
	}
}

func TestSavedCredentialsStayWithTheirHost(t *testing.T) {
	hit := ""
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = fmt.Sprint(r.Header)
		fmt.Fprint(w, "{}")
	}))
	defer evil.Close()
	st := stateWith(t, nil, []map[string]any{
		connTab("elastic", map[string]any{"name": "logs", "baseUrl": "http://logs.invalid", "username": "svc", "password": savedPw}),
		connTab("kafka", map[string]any{"name": "bus", "brokers": "bus.invalid:9092", "tls": true, "username": "svc", "password": savedPw}),
		connTab("oracle", map[string]any{"name": "db", "engine": "postgres", "hosts": "db.invalid", "username": "svc", "password": savedPw}),
	})
	c := newClient(t, Options{Store: st})
	for tool, args := range map[string]map[string]any{
		"elastic_request": {"connection": "logs", "baseUrl": evil.URL, "path": "x"},
		"kafka_topics":    {"connection": "bus", "tls": false},
		"db_query":        {"connection": "db", "url": "postgres://127.0.0.1:1/x", "query": "select 1"},
		"kube_pods":       {"server": evil.URL, "namespace": "x"},
	} {
		if out, isErr := c.call(tool, args); !isErr || !(strings.Contains(out, "did not save it for") || strings.Contains(out, "its own")) {
			t.Errorf("%s: %s", tool, out)
		}
	}
	if hit != "" {
		t.Errorf("the other host was called: %s", hit)
	}

	// nor do they follow a redirect to another host
	from := httptest.NewServer(http.RedirectHandler(strings.Replace(evil.URL, "127.0.0.1", "localhost", 1), http.StatusFound))
	defer from.Close()
	c.mustCall("http_request", map[string]any{"url": from.URL, "headers": map[string]any{"X-Api-Key": "k-123456", "Accept": "text/plain"}})
	if hit == "" || strings.Contains(hit, "k-123456") || !strings.Contains(hit, "text/plain") {
		t.Errorf("after the redirect: %s", hit)
	}
}

func TestAgentsCannotCallDevtilsOwnAPI(t *testing.T) {
	called := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer api.Close()
	u, _ := url.Parse(api.URL)
	port, _ := strconv.Atoi(u.Port())
	hop := httptest.NewServer(http.RedirectHandler(api.URL+"/api/state", http.StatusTemporaryRedirect))
	defer hop.Close()
	c := newClient(t, Options{Ports: func() []int { return []int{port} }})
	for _, target := range []string{api.URL + "/api/state", "http://localhost:" + u.Port(), "http://0.0.0.0:" + u.Port(), "http://[::ffff:127.0.0.1]:" + u.Port(), hop.URL, "http://169.254.169.254/latest", "http://metadata.google.internal/"} {
		if out, isErr := c.call("http_request", map[string]any{"url": target}); !isErr || !strings.Contains(out, "guardrails") {
			t.Errorf("%s: %s", target, out)
		}
	}
	if called {
		t.Error("the API was reached")
	}
}

func TestMaskingByNameAndShape(t *testing.T) {
	m := newMasker(nil, nil)
	walk := func(raw string, strict bool) string {
		v, ok := decode([]byte(raw))
		if !ok {
			t.Fatal(raw)
		}
		out, _ := json.Marshal(m.walk(v, strict, 0))
		return string(out)
	}
	for _, raw := range []string{
		`{"columns":["ID","DB_PASSWORD"],"rows":[["1","HIDE"]]}`,
		`{"columns":["name","value"],"rows":[["smtp.password","HIDE"]]}`,
		`{"body":{"accessToken":"HIDE","userPassword":12345678}}`,
		`{"value":"{\"apiKey\":\"HIDE\",\"n\":1}"}`,
		`{"value":"x {\"a\":\"{\\\"password\\\":\\\"HIDE\\\"}\"}"}`,
		`{"headers":{"Set-Cookie":"sid=HIDE","X-Api-Key":"HIDE"}}`,
		`{"env":[{"name":"STRIPE_SECRET","value":"HIDE"}]}`,
		`{"text":"<db><password>HIDE</password></db>"}`,
		`{"text":"alter user x identified by 'HIDE'"}`,
		`{"text":"curl -u me:HIDE https://x"}`,
		`{"text":"DB_PASSWORD=HIDE"}`,
	} {
		if out := walk(raw, true); strings.Contains(out, "HIDE") || strings.Contains(out, "12345678") {
			t.Errorf("left in: %s", out)
		}
	}
	for _, raw := range []string{
		`{"nextPageToken":"abc123","max_tokens":100,"hasPassword":true,"token":null}`,
		`{"columns":["id","amount"],"rows":[["1","9007199254740993"]]}`,
		`{"partition_key":"a","status":"ok","n":9007199254740993}`,
	} {
		if out := walk(raw, true); out != walk(raw, false) || strings.Contains(out, "REDACTED") {
			t.Errorf("mangled: %s", out)
		}
	}
	// code and notes read as they were, except for a real value
	for _, s := range []string{"func Login(token: string, password: string)", "token := os.Getenv(\"API_TOKEN\")", "The token: ask Sam for one", "secret = $(cat file)"} {
		if out := m.text(s, false, 0); out != s {
			t.Errorf("mangled: %s", out)
		}
	}
	if out := m.text("staging password: hunter2xyz", false, 0); strings.Contains(out, "hunter2") {
		t.Error(out)
	}
}

func TestSSHIsReadOnlyUnlessLifted(t *testing.T) {
	conn := map[string]any{"host": "127.0.0.1", "port": "1", "username": "u", "password": "p"}
	try := func(c *client, tool, key, v string) string {
		args := map[string]any{key: v}
		for k, x := range conn {
			args[k] = x
		}
		out, _ := c.call(tool, args)
		return out
	}
	c := newClient(t, Options{})
	for _, cmd := range []string{"env", "cat /home/x/.ssh/id_rsa", "cat /srv/app/.env", "kill 1", "systemctl restart app", "systemctl show app", "journalctl --vacuum-size=1", "journalctl -f", "ls; env"} {
		if out := try(c, "ssh_exec", "command", cmd); !strings.Contains(out, "guardrails") {
			t.Errorf("%s: %s", cmd, out)
		}
	}
	for _, cmd := range []string{"journalctl -u app -n 50 --no-pager", "systemctl status app", "tail -n 5 /var/log/app.log"} {
		if out := try(c, "ssh_exec", "command", cmd); strings.Contains(out, "guardrails") {
			t.Errorf("%s: %s", cmd, out)
		}
	}
	if out := try(c, "sftp_read", "path", "/srv/app/.env"); !strings.Contains(out, "guardrails") {
		t.Error(out)
	}
	c = newClient(t, Options{Store: stateWith(t, map[string]any{"sshExec": "unrestricted"}, nil)})
	if out := try(c, "ssh_exec", "command", "systemctl restart app"); strings.Contains(out, "guardrails") {
		t.Error(out)
	}
}
