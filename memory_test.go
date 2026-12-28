package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryCommand(t *testing.T) {
	data, shop := t.TempDir(), filepath.Join(t.TempDir(), "shop")
	if err := os.MkdirAll(filepath.Join(shop, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(shop, "src"), 0o755)
	t.Chdir(filepath.Join(shop, "src"))
	run := func(in string, args ...string) (string, error) {
		var out bytes.Buffer
		err := memoryCommand(append(args, "-data", data), strings.NewReader(in), &out)
		return out.String(), err
	}
	must := func(in string, args ...string) string {
		out, err := run(in, args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return out
	}
	if out := must("", "add", "Refund rule", "Refunds are idempotent"); !strings.Contains(out, "Saved for shop") {
		t.Error(out)
	}
	must("Key is ghp_"+strings.Repeat("a1B2", 9), "add", "-global", "A key", "-")
	must("", "add", "-project", "bank", "Refund rule", "Refunds take a day")
	out := must("", "search", "-json", "idempotent", "refund", "-limit", "5")
	var got struct {
		Project  string
		Memories []struct{ Title, Project, Body string }
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Project != "shop" || len(got.Memories) != 2 || got.Memories[0].Project != "shop" {
		t.Error(out, err)
	}
	if out = must("", "list"); strings.Contains(out, "ghp_") || !strings.Contains(out, "every project") {
		t.Error(out)
	}
	for _, bad := range [][]string{{"search"}, {"add", "x"}, {"nope"}, {"list", "-agent", "ghost"}, {"list", "-x"}} {
		if _, err := run("", bad...); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if out := must(""); !strings.Contains(out, "devtil memory search") {
		t.Error(out)
	}
}
