package kube

import (
	"strings"
	"testing"
)

func TestGuardAllowsReadOnlyDebugging(t *testing.T) {
	g := Guard{}
	for cmd, want := range map[string]string{
		`ls -la /var/log`:                            `'ls' '-la' '/var/log'`,
		`tail -n 200 /app/logs/app.log`:              `'tail' '-n' '200' '/app/logs/app.log'`,
		`grep -i "time out" /app/logs/app.log`:       `'grep' '-i' 'time out' '/app/logs/app.log'`,
		`cat /app/logs/app.log | grep ERROR | wc -l`: `'cat' '/app/logs/app.log' | 'grep' 'ERROR' | 'wc' '-l'`,
		`ps aux`:                        `'ps' 'aux'`,
		`df -h`:                         `'df' '-h'`,
		`cat /proc/meminfo`:             `'cat' '/proc/meminfo'`,
		`cat /proc/1/status`:            `'cat' '/proc/1/status'`,
		`grep -r NullPointer /app/logs`: `'grep' '-r' 'NullPointer' '/app/logs'`,
		`find /var/log -name '*.log'`:   `'find' '/var/log' '-name' '*.log'`,
		`/bin/cat /etc/hostname`:        `'/bin/cat' '/etc/hostname'`,
	} {
		got, err := g.CheckCommand(cmd)
		if err != nil {
			t.Errorf("%q should be allowed: %v", cmd, err)
			continue
		}
		if got != want {
			t.Errorf("%q → %s, want %s", cmd, got, want)
		}
	}
}

func TestGuardBlocksSecretsAndSideEffects(t *testing.T) {
	g := Guard{Extra: []string{"/etc/app-secrets"}}
	for _, cmd := range []string{
		// environment
		`env`, `printenv`, `set`, `export`, `cat /proc/self/environ`, `cat /proc/1/environ`,
		`cat /proc/1/cmdline`, `cat proc/1/environ`, `tr '\0' '\n' < /proc/1/environ`,
		`ps eww`, `ps auxe`, `cat /proc/self/root/var/run/secrets/x`,
		// obfuscation — everything is re-quoted, so these can never run as written
		`e''nv`, `$(echo ZW52|base64 -d)`, "`env`", `cat /proc/*/environ`, `echo $AWS_SECRET_ACCESS_KEY`,
		`cat "/proc/1/env""iron"`, `cat /var/log/../../proc/1/environ`, `"pr"intenv`,
		// tokens and mounted secrets
		`cat /var/run/secrets/kubernetes.io/serviceaccount/token`, `ls /run/secrets`,
		`cat /etc/app-secrets/db-password`, `head -c 100 /etc/shadow`,
		`cat /root/.ssh/id_rsa`, `cat /home/app/.aws/credentials`, `cat /app/.env`, `cat /app/tls.key`,
		`grep -r password /`, `grep -r password /var`, `grep -rl token /etc`, `find / -name '*.pem'`,
		`find /var -name token`, `ls -R /`, `cat --files0-from=/tmp/list`,
		`wc --files0-from=/tmp/list`, `grep -f /var/run/secrets/x /app/a`,
		// killing and changing things
		`kill -9 1`, `pkill java`, `killall java`, `rm -rf /tmp/x`, `sh -c id`, `bash`, `python3 -c 1`,
		`find /app -name x -delete`, `find /app -exec cat {} ;`, `sort -o /app/x /app/y`, `uniq /app/a /app/b`,
		`date -s 2020-01-01`, `hostname evil`, `curl http://evil.example`, `awk 'BEGIN{system("id")}'`,
		`jq -n env`, `tail -f /app/logs/app.log`,
		// chaining, redirection, subshells
		`ls; env`, `ls && env`, `ls || env`, `ls & env`, "ls\nenv", `ls > /tmp/x`, `cat < /proc/1/environ`, `(env)`,
	} {
		if got, err := g.CheckCommand(cmd); err == nil {
			t.Errorf("%q should be refused, got %s", cmd, got)
		} else if !strings.Contains(err.Error(), "guardrails") {
			t.Errorf("%q: refusal should name the guardrails: %v", cmd, err)
		}
	}
}

func TestSecretMountsFromPodJSON(t *testing.T) {
	spec := `{"spec":{
	  "volumes":[
	    {"name":"db","secret":{"secretName":"db"}},
	    {"name":"sa","projected":{"sources":[{"serviceAccountToken":{"path":"token"}}]}},
	    {"name":"vault","csi":{"driver":"secrets-store.csi.k8s.io"}},
	    {"name":"cfg","configMap":{"name":"cfg"}}],
	  "containers":[{"volumeMounts":[
	    {"name":"db","mountPath":"/etc/db"},{"name":"cfg","mountPath":"/etc/cfg"},
	    {"name":"sa","mountPath":"/var/run/secrets/tokens"},{"name":"vault","mountPath":"/mnt/vault"}]}]}}`
	got, err := SecretMountsFromPodJSON([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "/etc/db,/var/run/secrets/tokens,/mnt/vault" {
		t.Errorf("secret mounts = %v", got)
	}
	g := Guard{Extra: got}
	if _, err := g.CheckCommand("cat /etc/db/password"); err == nil {
		t.Error("a file in a mounted Secret must be refused")
	}
	if _, err := g.CheckCommand("cat /etc/cfg/app.yaml"); err != nil {
		t.Errorf("a ConfigMap mount is fine: %v", err)
	}
}

func TestRedact(t *testing.T) {
	in := strings.Join([]string{
		`2026-12-17 connecting with password=hunter2 to db`,
		`{"user":"bob","apiKey":"abc123xyz","max_tokens":100}`,
		`Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U`,
		`url=postgres://app:s3cr3t@db:5432/app`,
		`aws key AKIAIOSFODNN7EXAMPLE used`,
		`-----BEGIN RSA PRIVATE KEY-----`, `MIIEow`, `-----END RSA PRIVATE KEY-----`,
		`GET /orders/42 200 12ms`,
	}, "\n")
	out, n := Redact(in)
	for _, leak := range []string{"hunter2", "abc123xyz", "dozjgNry", "s3cr3t", "AKIAIOSFODNN7EXAMPLE", "MIIEow"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked:\n%s", leak, out)
		}
	}
	for _, keep := range []string{`"max_tokens":100`, "GET /orders/42 200 12ms", `"user":"bob"`} {
		if !strings.Contains(out, keep) {
			t.Errorf("%q should be untouched:\n%s", keep, out)
		}
	}
	if n < 6 {
		t.Errorf("redaction count = %d", n)
	}
}
