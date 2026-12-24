package mcp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/codegraph"
	"github.com/bhavesh78patil/devtil/internal/kube"
	"github.com/bhavesh78patil/devtil/internal/store"
)

// Whatever a tool returns goes to a model provider. So every answer passes
// through here on its way out, on both transports, and no tool has to
// remember to do it:
//
//   - The credentials saved in Devtil never leave, in whatever form they turn
//     up: an echoed header, an error message, a query result. This cannot be
//     switched off.
//   - What merely looks like a credential is masked as well, by the name of
//     its field, column or header, or by its shape. That is a guess, and the
//     developer can switch it off (Settings, Guardrails).

const masked = "[REDACTED]"

type masker struct {
	known    *strings.Replacer
	knownAny func(string) bool
	n        int
}

// ------------------------------------------------ what Devtil itself holds

// loose are values people use everywhere, not only as a password. Masking
// them would garble every answer, and tell the reader what the password is.
func loose(v string) bool {
	if len(v) < 5 {
		return true
	}
	classes := 0
	for _, re := range []*regexp.Regexp{reLower, reUpper, reDigit, reOther} {
		if re.MatchString(v) {
			classes++
		}
	}
	return classes < 2 && len(v) < 12
}

var (
	reLower = regexp.MustCompile(`[a-z]`)
	reUpper = regexp.MustCompile(`[A-Z]`)
	reDigit = regexp.MustCompile(`[0-9]`)
	reOther = regexp.MustCompile(`[^a-zA-Z0-9]`)
	reURLPw = regexp.MustCompile(`://([^\s:/@]*):([^\s@/]+)@`)
)

func newMasker(st *store.Store, extra func() []string) *masker {
	set := map[string]bool{}
	add := func(user, v string) {
		v = strings.TrimSpace(v)
		if rest, ok := cutFold(v, "bearer "); ok {
			v = strings.TrimSpace(rest)
		}
		if v == "" {
			return
		}
		if user != "" { // the pair is worth hiding however simple the password
			set[base64.StdEncoding.EncodeToString([]byte(user+":"+v))] = true
		}
		if loose(v) {
			return
		}
		set[v] = true
		set[url.QueryEscape(v)] = true
		set[escapeQuery(v)] = true
		set[base64.StdEncoding.EncodeToString([]byte(v))] = true
		if q, err := json.Marshal(v); err == nil {
			set[strings.Trim(string(q), `"`)] = true
		}
	}
	if st != nil {
		if raw, err := st.Load(); err == nil {
			var v any
			if json.Unmarshal(raw, &v) == nil {
				collect(v, add)
			}
		}
	}
	if extra != nil {
		for _, v := range extra() {
			add("", v)
		}
	}
	list := make([]string, 0, len(set))
	for v := range set {
		list = append(list, v)
	}
	sort.Slice(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	pairs := make([]string, 0, 2*len(list))
	for _, v := range list {
		pairs = append(pairs, v, masked)
	}
	return &masker{known: strings.NewReplacer(pairs...), knownAny: func(s string) bool {
		for _, v := range list {
			if strings.Contains(s, v) {
				return true
			}
		}
		return false
	}}
}

func cutFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// collect finds the credentials in the UI's state by the names of their
// fields, so a tool added later is covered without being listed here.
func collect(v any, add func(user, secret string)) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			collect(e, add)
		}
	case string:
		for _, m := range reURLPw.FindAllStringSubmatch(x, -1) {
			add(m[1], m[2])
			if p, err := url.QueryUnescape(m[2]); err == nil {
				add(m[1], p)
			}
		}
	case map[string]any:
		user := ""
		for _, k := range []string{"username", "user", "sshUser"} {
			if s, _ := x[k].(string); s != "" {
				user = s
				break
			}
		}
		if t, _ := x["type"].(string); t == "apikey" {
			if s, _ := x["value"].(string); s != "" {
				add("", s)
			}
		}
		if name, val, ok := pair(x); ok && secretName(name) {
			if s, _ := x[val].(string); s != "" {
				add("", s)
			}
		}
		for k, e := range x {
			if s, ok := e.(string); ok && secretName(k) {
				add(user, s)
			}
			collect(e, add)
		}
	}
}

// --------------------------------------------------- what looks like one

var (
	reCamel   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	reNoAlnum = regexp.MustCompile(`[^a-z0-9]+`)
	reSecret  = regexp.MustCompile(`(?:password|passwd|passphrase|passcode|secret|token|apikey|secretkey|privatekey|accesskey|accesskeyid|credentials?|authorization|cookie|connectionstring|jwt)$|(?:^|_)(?:pass|pwd|pin|otp|cvv)$`)
	rePaging  = regexp.MustCompile(`(?:page|next|cursor|continuation|scroll|sync|resume)_?token$`)
	reSuffix  = regexp.MustCompile(`_(?:hash|value|enc|encrypted|b64|base64|plain|old|new|[0-9]+)$`)
	// notes and comments are prose: "the token: ask Sam" is not a leak
	reProse = regexp.MustCompile("(?i)((?:password|passwd|pwd|passphrase|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)s?[\"'`*]*\\s*(?:[:=]|is\\b)\\s*[\"'`*]*)([^\\s\"'`,;<>(){}\\[\\]]{6,})(\\(?)")
	reWord  = regexp.MustCompile(`(?i)password|passwd|secret|token|key|credential|^[a-z_]\w*(?:\.[a-z_]\w*)+$`)
	reExtra = []struct {
		re   *regexp.Regexp
		repl string
	}{
		// JSON inside a JSON string
		{regexp.MustCompile(`(?i)((?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)[\w.-]*\\+"\s*:\s*\\+")[^"\\]+`), "${1}" + masked},
		{regexp.MustCompile(`(?i)(<([\w.:-]*(?:password|passwd|pwd|secret|token|api[_-]?key|credential))(?:\s[^>]*)?>)[^<]+(</)`), "${1}" + masked + "${3}"},
		{regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{16,}`), "${1}" + masked},
		{regexp.MustCompile(`(?i)\b((?:set-)?cookie\s*:\s*)[^\r\n]+`), "${1}" + masked},
		{regexp.MustCompile(`(?i)\b(identified\s+by\s+(?:values\s+)?)('[^']*'|"[^"]*"|\S+)`), "${1}" + masked},
		{regexp.MustCompile(`(\s(?:-u|--user)[ =]["']?[^\s:"']+:)[^\s"']+`), "${1}" + masked},
	}
)

// secretName reports whether something by this name holds a credential.
func secretName(name string) bool {
	if len(name) > 200 {
		return false
	}
	n := strings.Trim(reNoAlnum.ReplaceAllString(strings.ToLower(reCamel.ReplaceAllString(name, "${1}_${2}")), "_"), "_")
	n = reSuffix.ReplaceAllString(n, "")
	if rePaging.MatchString(n) {
		return false
	}
	return reSecret.MatchString(n) || reSecret.MatchString(strings.ReplaceAll(n, "_", ""))
}

// pair recognises {"name": "DB_PASSWORD", "value": "…"} and its relatives.
func pair(m map[string]any) (name, valueKey string, ok bool) {
	for _, k := range []string{"name", "key", "k", "Name", "Key"} {
		if s, is := m[k].(string); is {
			name = s
			break
		}
	}
	for _, k := range []string{"value", "v", "val", "Value"} {
		if _, is := m[k]; is && name != "" {
			return name, k, true
		}
	}
	return "", "", false
}

func done(s string) bool {
	return s == "" || strings.HasPrefix(strings.ToUpper(s), "[REDACTED")
}

func (m *masker) secret(v any) any {
	switch x := v.(type) {
	case string:
		if done(x) {
			return x
		}
	case json.Number:
	case []any:
		for i := range x {
			x[i] = m.secret(x[i])
		}
		return x
	default: // nothing there, a yes or no, or an object with names of its own
		return m.walk(v, true, 0)
	}
	m.n++
	return masked
}

func (m *masker) saved(s string) string {
	if m.knownAny(s) {
		m.n++
		return m.known.Replace(s)
	}
	return s
}

// text masks one string. Prose needs a value that looks the part.
func (m *masker) text(s string, strict bool, depth int) string {
	if strict && depth < 4 {
		if t := strings.TrimSpace(s); len(t) > 1 && (t[0] == '{' || t[0] == '[') {
			if v, ok := decode([]byte(t)); ok {
				before := m.n
				if v = m.walk(v, strict, depth+1); m.n > before {
					var b bytes.Buffer
					enc := json.NewEncoder(&b)
					enc.SetEscapeHTML(false)
					if enc.Encode(v) == nil {
						s = strings.TrimSpace(b.String())
					}
				}
				return s
			}
		}
	}
	s = m.saved(s)
	if t := codegraph.MaskSecrets(s); t != s {
		m.n, s = m.n+1, t
	}
	if strict {
		for _, x := range reExtra {
			if t := x.re.ReplaceAllString(s, x.repl); t != s {
				m.n, s = m.n+1, t
			}
		}
		t, n := kube.Redact(s)
		m.n += n
		return t
	}
	return reProse.ReplaceAllStringFunc(s, func(hit string) string {
		p := reProse.FindStringSubmatch(hit)
		v := p[2]
		// a call, or another variable: code, not a value
		if p[3] != "" || reWord.MatchString(v) || done(v) || strings.ContainsAny(v[:1], "$%/.") || strings.Contains(v, "://") || !(reDigit.MatchString(v) && (reLower.MatchString(v) || reUpper.MatchString(v)) || strings.ContainsAny(v, "!@#$%^&*")) {
			return hit
		}
		m.n++
		return p[1] + masked
	})
}

func (m *masker) walk(v any, strict bool, depth int) any {
	switch x := v.(type) {
	case string:
		return m.text(x, strict, depth)
	case []any:
		for i := range x {
			x[i] = m.walk(x[i], strict, depth)
		}
	case map[string]any:
		if strict {
			m.grid(x)
			if name, val, ok := pair(x); ok && secretName(name) {
				x[val] = m.secret(x[val])
			}
		}
		for k, e := range x {
			if strict && secretName(k) {
				x[k] = m.secret(e)
			} else {
				x[k] = m.walk(e, strict, depth)
			}
		}
	}
	return v
}

// grid masks a query result: whole columns by their name, and in a table of
// settings the values of the rows that name a credential.
func (m *masker) grid(x map[string]any) {
	cols, ok := x["columns"].([]any)
	rows, ok2 := x["rows"].([]any)
	if !ok || !ok2 {
		return
	}
	hide, val := map[int]bool{}, -1
	for i, c := range cols {
		s, _ := c.(string)
		hide[i] = secretName(s)
		if l := strings.ToLower(s); l == "value" || l == "val" || l == "v" || strings.HasSuffix(l, "_value") {
			val = i
		}
	}
	for _, r := range rows {
		row, _ := r.([]any)
		named := false
		for i, c := range row {
			s, _ := c.(string)
			named = named || (i != val && len(s) < 100 && !strings.Contains(s, " ") && secretName(s))
		}
		for i := range row {
			if hide[i] || (named && i == val) {
				row[i] = m.secret(row[i])
			}
		}
	}
}

func decode(raw []byte) (any, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil || d.More() {
		return nil, false
	}
	return v, true
}

// value masks any result, and returns it as it was if there is nothing to
// hide.
func (m *masker) value(v any, f func(any) any) any {
	if s, ok := v.(string); ok {
		return f(s)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	d, ok := decode(raw)
	if !ok {
		return v
	}
	before := m.n
	if d = f(d); m.n == before {
		return v
	}
	return d
}

// onlySaved leaves everything alone but Devtil's own credentials.
func (m *masker) onlySaved(v any) any {
	switch x := v.(type) {
	case string:
		return m.saved(x)
	case []any:
		for i := range x {
			x[i] = m.onlySaved(x[i])
		}
	case map[string]any:
		for k, e := range x {
			x[k] = m.onlySaved(e)
		}
	}
	return v
}

// strictGroups answer with data from real systems.
var strictGroups = map[string]bool{"http": true, "kafka": true, "db": true, "elastic": true, "kube": true, "ssh": true, "workspace": true}

func (s *Server) masker() *masker { return newMasker(s.store, s.secrets) }

// Mask takes credentials out of a text on its way to a provider by another
// road than a tool's answer.
func (s *Server) Mask(text string) string {
	m := s.masker()
	if !s.loadPolicy().redactSecrets() {
		return m.saved(text)
	}
	return m.text(text, false, 0)
}

// clean is what a tool's answer or error goes through. The offline text tools
// only give back what they were handed, so guessing would just break them.
func (s *Server) clean(tool string, p Policy, v any) (any, int) {
	m := s.masker()
	group := groupOfTool[tool]
	out := m.value(v, func(x any) any {
		if !p.redactSecrets() || group == "text" {
			return m.onlySaved(x)
		}
		return m.walk(x, strictGroups[group], 0)
	})
	return out, m.n
}
