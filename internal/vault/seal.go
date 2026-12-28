package vault

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Only the credentials in a document are encrypted, each in its place, and not
// the document as a whole. Should the key ever be lost, with a keychain that
// was reset for instance, passwords have to be entered again, and nothing else
// is gone.

// Prefix starts every encrypted value.
const Prefix = "devtil-sealed:1:"

// Sealed reports whether a value is still encrypted, because its key could not
// be had.
func Sealed(s string) bool { return strings.HasPrefix(s, Prefix) }

var reURLPassword = regexp.MustCompile(`://[^\s:/@]*:[^\s@/]+@`)

// places collects where in a document credentials are.
func places(v any, at string, out map[string]bool) {
	secret := func(k string, e any) {
		if s, ok := e.(string); ok && s != "" {
			out[at+"/"+esc(k)] = true
		}
	}
	switch x := v.(type) {
	case string:
		if reURLPassword.MatchString(x) || strings.Contains(x, "PRIVATE KEY-----") {
			out[at] = true
		}
	case []any:
		for i, e := range x {
			places(e, at+"/"+strconv.Itoa(i), out)
		}
	case map[string]any:
		if t, _ := x["type"].(string); t == "apikey" {
			secret("value", x["value"])
		}
		if name, val, ok := Pair(x); ok && SecretName(name) {
			secret(val, x[val])
		}
		for k, e := range x {
			if SecretName(k) {
				secret(k, e)
			}
			places(e, at+"/"+esc(k), out)
		}
	}
}

func esc(k string) string { return strconv.Itoa(len(k)) + ":" + k }

// rewrite passes every string value of a document through fn, and leaves all
// the rest as it was to the byte: the order of keys, numbers, spaces.
func rewrite(raw []byte, fn func(at, s string) (string, error)) ([]byte, error) {
	type level struct {
		array bool
		n     int
		key   string
		inKey bool
	}
	var out bytes.Buffer
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	stack := []*level{}
	paths := []string{""}
	copied := 0
	for {
		from := int(d.InputOffset())
		t, err := d.Token()
		if err != nil {
			break // the end: the document was checked before
		}
		to := int(d.InputOffset())
		var top *level
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if x, ok := t.(json.Delim); ok && (x == '}' || x == ']') {
			stack, paths = stack[:len(stack)-1], paths[:len(paths)-1]
			continue
		}
		at := ""
		if top != nil {
			if !top.array && top.inKey {
				top.key, top.inKey = t.(string), false
				continue
			}
			if top.array {
				at = paths[len(paths)-1] + "/" + strconv.Itoa(top.n)
				top.n++
			} else {
				at = paths[len(paths)-1] + "/" + esc(top.key)
				top.inKey = true
			}
		}
		switch x := t.(type) {
		case json.Delim:
			stack, paths = append(stack, &level{array: x == '[', inKey: x == '{'}), append(paths, at)
		case string:
			s, err := fn(at, x)
			if err != nil {
				return nil, err
			}
			if s == x {
				continue
			}
			start := from + bytes.IndexByte(raw[from:to], '"') // only spaces, a colon or a comma come before it
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(s); err != nil {
				return nil, err
			}
			out.Write(raw[copied:start])
			out.Write(bytes.TrimRight(b.Bytes(), "\n"))
			copied = to
		}
	}
	if copied == 0 {
		return raw, nil
	}
	out.Write(raw[copied:])
	return out.Bytes(), nil
}

// SealJSON encrypts the credentials in a document. While the vault is off it
// opens those that are encrypted instead.
func (v *Vault) SealJSON(raw []byte) ([]byte, error) {
	if !v.On() {
		return v.OpenJSON(raw), nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var doc any
	if err := d.Decode(&doc); err != nil {
		return nil, err
	}
	where := map[string]bool{}
	places(doc, "", where)
	if len(where) == 0 {
		return raw, nil
	}
	return rewrite(raw, func(at, s string) (string, error) {
		if !where[at] || Sealed(s) {
			return s, nil
		}
		return v.seal(s)
	})
}

// OpenJSON decrypts what it can. What it has no key for stays as it is, and
// survives being saved again.
func (v *Vault) OpenJSON(raw []byte) []byte {
	if !bytes.Contains(raw, []byte(Prefix)) {
		return raw
	}
	out, err := rewrite(raw, func(_, s string) (string, error) {
		if Sealed(s) {
			if p, err := v.open(s); err == nil {
				return p, nil
			}
		}
		return s, nil
	})
	if err != nil {
		return raw
	}
	return out
}
