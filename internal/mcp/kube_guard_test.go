package mcp

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeKubectl puts a kubectl on PATH that logs its arguments and answers
// like a cluster whose pod mounts a Secret at /etc/db.
func fakeKubectl(t *testing.T) (callLog string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script kubectl stub")
	}
	dir := t.TempDir()
	callLog = filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
echo "$@" >> "` + callLog + `"
case "$1" in
  get) printf '%s' '{"spec":{"volumes":[{"name":"db","secret":{"secretName":"db"}}],"containers":[{"volumeMounts":[{"name":"db","mountPath":"/etc/db"}]}]}}' ;;
  exec) printf 'connected password=hunter2\nok\n' ;;
  logs) printf '2026-12-17T10:00:00Z login ok token=abcdef123456\n2026-12-17T10:00:01Z GET /orders 200\n' ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return callLog
}

func calls(t *testing.T, log string) string {
	raw, _ := os.ReadFile(log)
	return string(raw)
}

func TestKubeExecIsReadOnlyByDefault(t *testing.T) {
	log := fakeKubectl(t)
	c := newClient(t, Options{Store: stateWith(t, map[string]any{}, nil)})
	exec := func(cmd string) (string, bool) {
		return c.call("kube_exec", map[string]any{"namespace": "shop", "pod": "api-1", "command": cmd})
	}

	for _, cmd := range []string{"env", "cat /proc/1/environ", "cat /etc/db/password", "kill 1", "ls; env", "e''nv"} {
		text, isErr := exec(cmd)
		if !isErr || !strings.Contains(text, "guardrails") {
			t.Errorf("%q should be refused by the guard, got %q", cmd, text)
		}
	}
	if strings.Contains(calls(t, log), "exec") {
		t.Fatalf("a refused command must never reach the pod:\n%s", calls(t, log))
	}

	out := c.mustCall("kube_exec", map[string]any{"namespace": "shop", "pod": "api-1", "command": "tail -n 50 /app/app.log | grep ERROR"})
	if strings.Contains(out, "hunter2") || !strings.Contains(out, "[REDACTED]") {
		t.Errorf("output should be redacted: %s", out)
	}
	if !strings.Contains(out, `"guard": "readonly"`) {
		t.Errorf("result should say which guard applied: %s", out)
	}
	if !strings.Contains(calls(t, log), "exec api-1 -n shop -- sh -c 'tail' '-n' '50' '/app/app.log' | 'grep' 'ERROR'") {
		t.Errorf("the pod should receive the re-quoted command:\n%s", calls(t, log))
	}
}

func TestKubeLogsGuardAndRedaction(t *testing.T) {
	fakeKubectl(t)
	c := newClient(t, Options{Store: stateWith(t, map[string]any{}, nil)})

	out := c.mustCall("kube_logs", map[string]any{"namespace": "shop", "pods": []any{"api-1"}})
	if strings.Contains(out, "abcdef123456") || !strings.Contains(out, "GET /orders 200") {
		t.Errorf("log lines should be redacted but otherwise intact: %s", out)
	}
	for _, p := range []string{"/proc/1/environ", "/etc/db/password", "/var/run/secrets/kubernetes.io/serviceaccount/token"} {
		text, isErr := c.call("kube_logs", map[string]any{"namespace": "shop", "pods": []any{"api-1"}, "source": "file", "filePath": p})
		if !isErr || !strings.Contains(text, "guardrails") {
			t.Errorf("reading %s as a log file should be refused, got %q", p, text)
		}
	}
	c.mustCall("kube_logs", map[string]any{"namespace": "shop", "pods": []any{"api-1"}, "source": "file", "filePath": "/app/app.log"})
}

func TestKubeExecUnrestrictedIsOptInAndNeverForProduction(t *testing.T) {
	log := fakeKubectl(t)
	off := false
	c := newClient(t, Options{Store: stateWith(t, map[string]any{"kubeExec": "unrestricted", "redactSecrets": off}, nil)})
	out := c.mustCall("kube_exec", map[string]any{"namespace": "shop", "pod": "api-1", "command": "env | sort"})
	if !strings.Contains(out, "hunter2") || !strings.Contains(out, `"guard": "unrestricted"`) {
		t.Errorf("unrestricted with redaction off should pass through: %s", out)
	}
	if !strings.Contains(calls(t, log), "sh -c env | sort") {
		t.Errorf("unrestricted runs the command as written:\n%s", calls(t, log))
	}

	p := Policy{KubeExec: KubeExecUnrestricted}
	if p.kubeExecGuarded("staging") || !p.kubeExecGuarded("production") || !p.kubeExecGuarded("PRODUCTION") {
		t.Error("a production connection must always be guarded")
	}
	if !(Policy{}).kubeExecGuarded("") || !(Policy{}).redactSecrets() {
		t.Error("guard and redaction must default on")
	}
}
