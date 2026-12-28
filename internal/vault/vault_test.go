package vault

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fake struct {
	keys map[string][]byte
	down error
	bad  bool
}

func (f *fake) name() string     { return "The test keychain" }
func (f *fake) available() error { return nil }
func (f *fake) put(id string, k []byte) ([]byte, error) {
	if f.bad {
		return nil, nil
	}
	f.keys[id] = append([]byte{}, k...)
	return nil, nil
}
func (f *fake) get(id string, _ []byte) ([]byte, error) {
	if f.down != nil {
		return nil, f.down
	}
	if f.keys[id] == nil {
		return nil, errors.New("gone")
	}
	return f.keys[id], nil
}
func (f *fake) del(id string) error { delete(f.keys, id); return nil }

const doc = `{ "z": 1.50, "a": [ {"type":"kafka","name":"kafka","username":"kafka","password":"kafka"},
  {"key":"Authorization","value":"Bearer <abc> \u00e9"}, {"key":"Accept","value":"json"} ],
  "dsn":"postgres://u:pw@h/db", "url":"https://h/x", "pem":"-----BEGIN RSA PRIVATE KEY-----\nxx", "password":"", "nextPageToken":"n1", "auth":{"type":"apikey","value":"k9"}, "big":12345678901234567890 }`

func TestVault(t *testing.T) {
	dir := t.TempDir()
	keep := &fake{keys: map[string][]byte{}}
	v := For(dir)
	v.keep = keep
	p := filepath.Join(dir, "state.json")
	os.WriteFile(p, []byte(doc), 0o600)
	apply := func() error { return v.Refile(p) }

	keep.bad = true
	if err := v.Enable(apply); err == nil || v.On() {
		t.Fatal("a keychain that loses the key was trusted")
	}
	if raw, _ := os.ReadFile(p); string(raw) != doc {
		t.Fatal("the file was touched")
	}
	keep.bad = false
	if err := v.Enable(apply); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	for _, s := range []string{"Bearer", "pw@h", "RSA", `"k9"`, `"password":"kafka"`} {
		if strings.Contains(string(raw), s) {
			t.Errorf("%s is on disk: %s", s, raw)
		}
	}
	for _, s := range []string{`"type":"kafka","name":"kafka","username":"kafka"`, `1.50`, `"value":"json"`, `"password":""`, "12345678901234567890", `"nextPageToken":"n1"`, `"https://h/x"`} {
		if !strings.Contains(string(raw), s) {
			t.Errorf("%s was changed: %s", s, raw)
		}
	}
	same := func(got []byte) bool {
		var a, b any
		return json.Unmarshal(got, &a) == nil && json.Unmarshal([]byte(doc), &b) == nil && reflect.DeepEqual(a, b)
	}
	if !same(v.OpenJSON(raw)) {
		t.Errorf("%s", v.OpenJSON(raw))
	}
	if strings.Contains(read(t, v.path), string(keep.keys[v.set.ID])) {
		t.Error("the key is in the clear")
	}

	// the keychain is locked: nothing is lost, and nothing goes out in the clear
	v.key, keep.down = nil, errors.New("locked")
	locked := v.OpenJSON(raw)
	if string(locked) != string(raw) || v.Status().Error == "" {
		t.Error("locked")
	}
	if again, err := v.SealJSON(locked); err != nil || string(again) != string(raw) {
		t.Error("saving while locked changed something", err)
	}
	if _, err := v.SealJSON([]byte(`{"password":"new"}`)); err == nil {
		t.Error("a new password was accepted without a key")
	}
	if err := v.Disable(apply); err == nil || !v.On() {
		t.Error("switched off while locked")
	}
	keep.down, v.tried = nil, time.Time{}
	if !same(v.OpenJSON(raw)) {
		t.Error("not back after unlocking")
	}

	if err := v.Disable(apply); err != nil || v.On() || len(keep.keys) != 0 || !v.Decided() {
		t.Fatal(err)
	}
	if got := read(t, p); !same([]byte(got)) || strings.Contains(got, Prefix) {
		t.Error(got)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func FuzzRewrite(f *testing.F) {
	f.Add(doc)
	f.Add(`["a",{"b":["c",[],{}],"":"d"},null,"\ud800"]`)
	f.Fuzz(func(t *testing.T, s string) {
		var a, b any
		if json.Unmarshal([]byte(s), &a) != nil {
			return
		}
		up, err := rewrite([]byte(s), func(_, x string) (string, error) { return "<" + x, nil })
		if err != nil || !json.Valid(up) {
			t.Fatalf("%q became %q", s, up)
		}
		down, _ := rewrite(up, func(_, x string) (string, error) { return x[1:], nil })
		if json.Unmarshal(down, &b) != nil || !reflect.DeepEqual(a, b) {
			t.Fatalf("%q became %q", s, down)
		}
	})
}
