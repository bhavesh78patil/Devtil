package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
)

// Guardrails for commands an AI agent runs inside a pod.
//
// An agent with kube_exec could otherwise read the process environment,
// the service-account token or a mounted Secret, or kill processes. Three
// layers stop that:
//
//  1. The command is parsed, never handed to the shell as written. Only a
//     pipeline of read-only programs is accepted, and every word is
//     re-quoted before it reaches `sh -c`, so there is no variable
//     expansion, globbing, command substitution or redirection to hide
//     behind — "e''nv", "$(echo ZW52|base64 -d)" and "cat /proc/*/environ"
//     are all just literal text.
//  2. Every path argument is checked against places secrets live: the
//     /proc entries that expose environment and memory, service-account and
//     Secret mounts (including the ones this pod actually mounts, read from
//     its spec), private keys and credential files.
//  3. Output is passed through Redact, so a secret that does turn up in a
//     log line or a file is masked before the model sees it.

// GuardError is a refusal with the reason, so the agent can adjust.
type GuardError struct{ Reason string }

func (e *GuardError) Error() string { return "blocked by Devtil's guardrails: " + e.Reason }

func refuse(format string, a ...any) error { return &GuardError{Reason: fmt.Sprintf(format, a...)} }

// readOnlyCommands are the programs a guarded exec may run, each with a
// check of its arguments. Anything that can write, signal, spawn another
// program or print the environment is absent on purpose: env, printenv,
// kill, rm, sh, awk/sed (which can run commands), jq (prints env), curl
// (exfiltration), and so on.
var readOnlyCommands = map[string]func(args []string) error{
	"ls": pathArgs, "cat": pathArgs, "head": pathArgs, "tail": tailArgs,
	"wc": pathArgs, "stat": pathArgs, "file": pathArgs, "zcat": pathArgs,
	"du": pathArgs, "df": pathArgs,
	"grep": grepArgs, "egrep": grepArgs, "fgrep": grepArgs, "zgrep": grepArgs,
	"find":     findArgs,
	"sort":     sortArgs,
	"uniq":     uniqArgs,
	"cut":      noPaths,
	"tr":       noPaths,
	"ps":       psArgs,
	"free":     noPaths,
	"uptime":   noPaths,
	"date":     dateArgs,
	"hostname": hostnameArgs,
	"uname":    noPaths,
	"id":       noPaths,
	"whoami":   noPaths,
	"nproc":    noPaths,
	"netstat":  noPaths,
	"ss":       noPaths,
	"getent":   getentArgs,
	"echo":     noPaths,
}

// AllowedCommands lists the programs a guarded exec accepts, for messages
// and the Settings panel.
func AllowedCommands() []string {
	out := make([]string, 0, len(readOnlyCommands))
	for k := range readOnlyCommands {
		out = append(out, k)
	}
	sortStrings(out)
	return out
}

// Guard checks paths against what must not be read. Extra holds paths that
// are sensitive in this particular pod — its Secret and token mounts.
type Guard struct {
	Extra []string
	// Host is set for a machine reached over SSH rather than a pod, where
	// services and their journal may be looked at too.
	Host bool
}

var hostCommands = map[string]func(args []string) error{"journalctl": journalArgs, "systemctl": systemctlArgs}

func journalArgs(args []string) error {
	for _, a := range args {
		if name, _, _ := strings.Cut(a, "="); strings.HasPrefix(name, "--") {
			switch name {
			case "--unit", "--user-unit", "--since", "--until", "--lines", "--priority", "--grep", "--output", "--reverse", "--boot", "--no-pager", "--identifier", "--dmesg", "--utc", "--catalog", "--quiet", "--list-boots":
				continue
			}
			return refuse("journalctl %s is not allowed: it may write, never end or read other files", name)
		} else if strings.HasPrefix(a, "-") && strings.ContainsAny(strings.SplitN(a, "=", 2)[0], "fDmM") {
			return refuse("journalctl %s is not allowed: it may never end or read other files", a)
		}
	}
	return nil
}

func systemctlArgs(args []string) error {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			switch name, _, _ := strings.Cut(a, "="); name {
			case "--no-pager", "--all", "-a", "--failed", "--type", "--state", "--lines", "--user", "--full", "-l", "--no-legend":
				continue
			}
			return refuse("systemctl %s is not allowed", a)
		}
	}
	verb := ""
	if p := positional(args); len(p) > 0 {
		verb = p[0]
	}
	switch verb {
	case "", "status", "is-active", "is-enabled", "is-failed", "list-units", "list-timers", "list-sockets", "list-unit-files":
		return nil
	}
	return refuse("systemctl %s is not allowed: only status, is-active, is-enabled, is-failed and the list commands are (show and cat print the environment)", verb)
}

// CheckCommand parses a shell command line, refuses anything outside the
// read-only set, and returns an equivalent command in which every word is
// single-quoted, safe to pass to `sh -c`.
func (g Guard) CheckCommand(line string) (string, error) {
	stages, err := splitPipeline(line)
	if err != nil {
		return "", err
	}
	quoted := make([]string, 0, len(stages))
	for _, words := range stages {
		if len(words) == 0 {
			return "", refuse("empty command in pipeline")
		}
		name := words[0]
		if strings.Contains(name, "/") {
			name = path.Base(name) // /bin/cat is cat
		}
		check, ok := readOnlyCommands[name]
		if !ok && g.Host {
			check, ok = hostCommands[name]
		}
		if !ok {
			return "", refuse("%q is not on the read-only command list (%s). Commands that write files, signal or kill processes, start shells or print the environment are not allowed", words[0], strings.Join(AllowedCommands(), ", "))
		}
		if err := check(words[1:]); err != nil {
			return "", err
		}
		for _, w := range words[1:] {
			if strings.Contains(w, "files0-from") {
				return "", refuse("--files0-from reads a list of files to open; name the files directly")
			}
			candidate := w
			if strings.HasPrefix(w, "-") {
				// --option=/some/path still names a path
				eq := strings.IndexByte(w, '=')
				if eq < 0 {
					continue
				}
				candidate = w[eq+1:]
			}
			if looksLikePath(candidate) {
				if err := g.CheckPath(candidate); err != nil {
					return "", err
				}
			}
		}
		q := make([]string, len(words))
		for i, w := range words {
			q[i] = shellQuote(w)
		}
		quoted = append(quoted, strings.Join(q, " "))
	}
	return strings.Join(quoted, " | "), nil
}

// looksLikePath decides whether a free word should be checked as a path:
// anything with a slash, or a bare name that is itself a credential file.
func looksLikePath(w string) bool {
	return strings.Contains(w, "/") || sensitiveName(path.Base(w))
}

// Places that hold secrets in any container.
var protectedPrefixes = []string{
	"/var/run/secrets", "/run/secrets", // service-account tokens, mounted Secrets
	"/etc/shadow", "/etc/gshadow", "/etc/sudoers",
	"/root",
	"/etc/ssl/private",
	"/var/lib/kubelet", "/etc/kubernetes",
	"/dev/mem", "/dev/kmem",
}

// /proc is mostly about other processes' private state; only these
// entries are harmless and useful for debugging.
var procAllowed = regexp.MustCompile(`^/proc/(meminfo|cpuinfo|loadavg|uptime|version|stat|vmstat|diskstats|mounts|net(/.*)?|(\d+|self)/(status|limits|stat|statm|io|cgroup|sched))$`)

var sensitiveFile = regexp.MustCompile(`(?i)(^\.env(\..*)?$|^id_(rsa|dsa|ecdsa|ed25519)|\.(pem|key|p12|pfx|jks|keystore|kdbx)$|^\.netrc$|^\.pgpass$|^\.git-credentials$|^credentials(\.json)?$|^secrets?(\.(ya?ml|json|properties|env))?$|^\.htpasswd$|^known_hosts$|^authorized_keys$)`)

var sensitiveDir = regexp.MustCompile(`(^|/)\.(ssh|aws|kube|docker|gnupg|azure|config/gcloud)(/|$)`)

func sensitiveName(base string) bool { return sensitiveFile.MatchString(base) }

// CheckPath refuses a path that names, or could reach, a secret.
func (g Guard) CheckPath(p string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return nil
	}
	if strings.ContainsAny(p, "*?[") {
		// words are quoted, so a glob would be literal anyway; refusing it
		// says so instead of returning a confusing "no such file"
		return refuse("wildcards are not expanded — name the file exactly")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return refuse("paths containing .. are not allowed")
		}
	}
	abs := p
	if !strings.HasPrefix(abs, "/") {
		// the working directory is the image's, often /; judge a relative
		// path as if it started there
		abs = "/" + abs
	}
	abs = path.Clean(abs)

	if abs == "/proc" || strings.HasPrefix(abs, "/proc/") {
		if !procAllowed.MatchString(abs) {
			return refuse("%s is under /proc, which exposes other processes' environment, command lines and memory; only status, limits, meminfo and similar entries are readable", p)
		}
		return nil
	}
	for _, pre := range append(append([]string{}, protectedPrefixes...), g.Extra...) {
		pre = path.Clean(pre)
		if abs == pre || strings.HasPrefix(abs, pre+"/") {
			return refuse("%s is where secrets or credentials are mounted", p)
		}
	}
	if sensitiveDir.MatchString(abs) || sensitiveName(path.Base(abs)) {
		return refuse("%s looks like a credential or key file", p)
	}
	return nil
}

// checkRecursiveRoot refuses a recursive walk from a directory that
// contains a protected location — `grep -r token /` would read every
// mounted Secret.
func (g Guard) checkRecursiveRoot(p string) error {
	abs := p
	if !strings.HasPrefix(abs, "/") {
		abs = "/" + abs
	}
	abs = path.Clean(abs)
	for _, pre := range append(append([]string{"/proc"}, protectedPrefixes...), g.Extra...) {
		pre = path.Clean(pre)
		if abs == "/" || pre == abs || strings.HasPrefix(pre, abs+"/") {
			return refuse("a recursive search from %s would reach %s; start from a narrower directory such as /var/log or /app/logs", p, pre)
		}
	}
	return nil
}

// ---- per-command argument checks ----

func noPaths(args []string) error { return nil }

func pathArgs(args []string) error {
	for _, a := range args {
		if a == "-R" || a == "-r" || a == "--recursive" {
			return refuse("recursive listing is not allowed; list one directory at a time")
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "R") {
			return refuse("recursive listing is not allowed; list one directory at a time")
		}
	}
	return nil
}

func tailArgs(args []string) error {
	for _, a := range args {
		if a == "-f" || a == "-F" || a == "--follow" || strings.HasPrefix(a, "--follow=") {
			return refuse("tail -f never ends; use kube_logs with sinceMinutes, or tail -n")
		}
	}
	return pathArgs(args)
}

func grepArgs(args []string) error {
	recursive := false
	for _, a := range args {
		switch {
		case a == "-r" || a == "-R" || a == "--recursive" || a == "--dereference-recursive" || strings.HasPrefix(a, "--directories=recurse"):
			recursive = true
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "rR"):
			recursive = true
		case a == "-f" || strings.HasPrefix(a, "--file"):
			// reads patterns from a file: that file is a path we would not
			// otherwise check
			return refuse("grep -f is not allowed")
		}
	}
	if recursive {
		g := Guard{}
		for _, a := range positional(args)[min(1, len(positional(args))):] {
			if err := g.checkRecursiveRoot(a); err != nil {
				return err
			}
		}
		if len(positional(args)) < 2 {
			return refuse("a recursive grep needs an explicit starting directory")
		}
	}
	return nil
}

var findForbidden = map[string]bool{
	"-exec": true, "-execdir": true, "-ok": true, "-okdir": true, "-delete": true,
	"-fprint": true, "-fprint0": true, "-fprintf": true, "-fls": true,
}

func findArgs(args []string) error {
	for _, a := range args {
		if findForbidden[a] {
			return refuse("find %s can run commands or change files", a)
		}
	}
	roots := 0
	for i, a := range args {
		if strings.HasPrefix(a, "-") || a == "(" || a == ")" || a == "!" {
			break
		}
		roots++
		if err := (Guard{}).checkRecursiveRoot(args[i]); err != nil {
			return err
		}
	}
	if roots == 0 {
		return refuse("find needs an explicit starting directory")
	}
	return nil
}

func sortArgs(args []string) error {
	for _, a := range args {
		if a == "-o" || strings.HasPrefix(a, "--output") || (strings.HasPrefix(a, "-o") && !strings.HasPrefix(a, "--")) {
			return refuse("sort -o writes a file")
		}
		if strings.HasPrefix(a, "--compress-program") {
			return refuse("sort --compress-program runs a program")
		}
	}
	return nil
}

func uniqArgs(args []string) error {
	if len(positional(args)) > 1 {
		return refuse("uniq with an output file writes to it")
	}
	return nil
}

func psArgs(args []string) error {
	for _, a := range args {
		// BSD-style "e" (as in `ps eww`) prints each process's environment
		if !strings.HasPrefix(a, "-") && strings.ContainsRune(a, 'e') {
			return refuse("ps with the e modifier prints process environments")
		}
		if strings.Contains(strings.ToLower(a), "env") {
			return refuse("ps output of the environment is not allowed")
		}
	}
	return nil
}

func dateArgs(args []string) error {
	for _, a := range args {
		if a == "-s" || strings.HasPrefix(a, "--set") || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "s")) {
			return refuse("date -s changes the clock")
		}
	}
	return nil
}

func hostnameArgs(args []string) error {
	if len(positional(args)) > 0 {
		return refuse("hostname with an argument changes the hostname")
	}
	for _, a := range args {
		if a == "-F" || strings.HasPrefix(a, "--file") {
			return refuse("hostname -F changes the hostname")
		}
	}
	return nil
}

func getentArgs(args []string) error {
	p := positional(args)
	if len(p) > 0 && (p[0] == "shadow" || p[0] == "gshadow") {
		return refuse("getent %s reads password hashes", p[0])
	}
	return nil
}

func positional(args []string) []string {
	out := []string{}
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}

// ---- parsing ----

// splitPipeline tokenises a command line the way sh would split words,
// honouring quotes and backslashes, and splits it at unquoted pipes.
// Every other shell operator is refused rather than interpreted.
func splitPipeline(line string) ([][]string, error) {
	var stages [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j >= len(rs) {
				return nil, refuse("unterminated quote")
			}
			cur.WriteString(string(rs[i+1 : j]))
			inWord = true
			i = j
		case c == '"':
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				if rs[j] == '\\' && j+1 < len(rs) {
					j++
					cur.WriteRune(rs[j])
					continue
				}
				if rs[j] == '$' || rs[j] == '`' {
					return nil, refuse("variables and command substitution are not allowed")
				}
				cur.WriteRune(rs[j])
			}
			if j >= len(rs) {
				return nil, refuse("unterminated quote")
			}
			inWord = true
			i = j
		case c == '\\':
			if i+1 < len(rs) {
				i++
				cur.WriteRune(rs[i])
				inWord = true
			}
		case c == ' ' || c == '\t':
			flush()
		case c == '|':
			if i+1 < len(rs) && rs[i+1] == '|' {
				return nil, refuse("|| is not allowed; run one pipeline")
			}
			flush()
			stages = append(stages, words)
			words = nil
		case c == '\n' || c == '\r' || c == ';' || c == '&':
			return nil, refuse("command chaining (;, &&, &, newlines) is not allowed; run one pipeline")
		case c == '>' || c == '<':
			return nil, refuse("redirection is not allowed")
		case c == '$' || c == '`':
			return nil, refuse("variables and command substitution are not allowed")
		case c == '(' || c == ')' || c == '{' || c == '}':
			return nil, refuse("subshells and groups are not allowed")
		default:
			cur.WriteRune(c)
			inWord = true
		}
	}
	flush()
	stages = append(stages, words)
	return stages, nil
}

// ---- secret mounts from the pod spec ----

// SecretMountsFromPodJSON returns the mount paths, in any container, of
// volumes that carry Secrets or service-account tokens: plain secret
// volumes, projected volumes with secret or token sources, and CSI secret
// store volumes.
func SecretMountsFromPodJSON(raw []byte) ([]string, error) {
	var pod struct {
		Spec struct {
			Volumes []struct {
				Name      string          `json:"name"`
				Secret    json.RawMessage `json:"secret"`
				Projected *struct {
					Sources []struct {
						Secret              json.RawMessage `json:"secret"`
						ServiceAccountToken json.RawMessage `json:"serviceAccountToken"`
					} `json:"sources"`
				} `json:"projected"`
				CSI *struct {
					Driver string `json:"driver"`
				} `json:"csi"`
			} `json:"volumes"`
			Containers     []mountsOf `json:"containers"`
			InitContainers []mountsOf `json:"initContainers"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &pod); err != nil {
		return nil, fmt.Errorf("read pod spec: %w", err)
	}
	secretVol := map[string]bool{}
	for _, v := range pod.Spec.Volumes {
		switch {
		case len(v.Secret) > 0 && string(v.Secret) != "null":
			secretVol[v.Name] = true
		case v.Projected != nil:
			for _, s := range v.Projected.Sources {
				if (len(s.Secret) > 0 && string(s.Secret) != "null") || (len(s.ServiceAccountToken) > 0 && string(s.ServiceAccountToken) != "null") {
					secretVol[v.Name] = true
				}
			}
		case v.CSI != nil && strings.Contains(v.CSI.Driver, "secrets-store"):
			secretVol[v.Name] = true
		}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, c := range append(pod.Spec.Containers, pod.Spec.InitContainers...) {
		for _, m := range c.VolumeMounts {
			if secretVol[m.Name] && !seen[m.MountPath] {
				seen[m.MountPath] = true
				out = append(out, m.MountPath)
			}
		}
	}
	return out, nil
}

type mountsOf struct {
	VolumeMounts []struct {
		Name      string `json:"name"`
		MountPath string `json:"mountPath"`
	} `json:"volumeMounts"`
}

// ---- redaction ----

type redaction struct {
	re   *regexp.Regexp
	repl string
	// keepNumeric leaves key=value pairs alone when the value is a plain
	// number: max_tokens=100 is not a secret.
	keepNumeric bool
}

var plainNumber = regexp.MustCompile(`^["']?[0-9][0-9.]*["']?$`)

var redactions = []redaction{
	{re: regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`), repl: "[REDACTED PRIVATE KEY]"},
	{re: regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{8,}`), repl: "${1}${2} [REDACTED]"},
	{re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), repl: "[REDACTED JWT]"},
	{re: regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`), repl: "[REDACTED AWS KEY]"},
	{re: regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[abposr]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{20,}|AIza[0-9A-Za-z_-]{35})\b`), repl: "[REDACTED TOKEN]"},
	{re: regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s:/@]+:)[^\s@/]+@`), repl: "${1}[REDACTED]@"},
	{re: regexp.MustCompile(`(?i)("?[A-Za-z0-9_.-]*(password|passwd|pwd|secret|token|api[_-]?key|apikey|access[_-]?key|private[_-]?key|client[_-]?secret|credential)[A-Za-z0-9_.-]*"?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&}]+)`), repl: "${1}[REDACTED]", keepNumeric: true},
}

// Redact masks credentials in text and reports how many it masked. It is a
// last line of defence for logs and command output, tuned to avoid
// mangling ordinary log lines: it matches key=value pairs whose key names a
// secret, auth headers, URLs with passwords, JWTs, private keys and the
// well-known token formats.
func Redact(s string) (string, int) {
	n := 0
	for _, r := range redactions {
		s = r.re.ReplaceAllStringFunc(s, func(m string) string {
			if r.keepNumeric {
				sub := r.re.FindStringSubmatch(m)
				if v := sub[len(sub)-1]; plainNumber.MatchString(v) || v == "[REDACTED]" {
					return m
				}
			}
			n++
			return r.re.ReplaceAllString(m, r.repl)
		})
	}
	return s, n
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// PodSecretMounts reads a pod's spec and returns where it mounts Secrets
// and service-account tokens, so a guarded exec can refuse to read there
// even when the path is not one of the usual ones.
func PodSecretMounts(conn Conn, namespace, pod string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := run(ctx, conn, "get", "pod", pod, "-n", namespace, "-o", "json")
	if err != nil {
		return nil, err
	}
	return SecretMountsFromPodJSON(out)
}
