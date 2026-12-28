package codegraph

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// develop gains a caller of a function that the branch changes: git merges
// that without a word.
func TestCompareSeesWhatADiffCannot(t *testing.T) {
	dir := t.TempDir()
	put := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) {
		t.Helper()
		if _, err := git(dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	put("go.mod", "module x\n")
	put("pay/pay.go", "package pay\n\nfunc Charge(id string) error { return nil }\n\nfunc Refund(id string) error { return nil }\n\nfunc Same() {}\n")
	put("pay/pay_test.go", "package pay\n\nimport \"testing\"\n\nfunc TestRefund(t *testing.T) {}\n")
	put("old/old.go", "package old\n\nimport \"x/pay\"\n\nfunc Old() { pay.Refund(\"1\") }\n")
	run("init", "-q", "-b", "develop")
	run("add", "-A")
	run("commit", "-qm", "one")
	run("checkout", "-qb", "feature")
	put("pay/pay.go", "package pay\n\nfunc Charge(id string, cents int) error { return nil }\n\nfunc Same() { println() }\n")
	put("pay/pay_test.go", "package pay\n")
	run("commit", "-qam", "two")
	run("checkout", "-q", "develop")
	put("cart/cart.go", "package cart\n\nimport \"x/pay\"\n\nfunc Buy() { pay.Charge(\"1\") }\n")
	run("add", "-A")
	run("commit", "-qm", "three")

	s := Open(t.TempDir())
	w, err := s.Add("p", []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Compare(w, "feature", "develop")
	if err != nil {
		t.Fatal(err)
	}
	if c.Behind != 1 || len(c.Contracts) != 2 || len(c.TestsRemoved) != 1 || len(c.BothChanged) != 0 {
		t.Fatalf("%+v", c)
	}
	if x := c.Contracts[0]; x.Symbol != "Charge" || len(x.New) != 1 || !strings.HasPrefix(x.New[0], "cart/cart.go:") || !strings.Contains(x.After, "cents") {
		t.Errorf("the new caller: %+v", x)
	}
	if x := c.Contracts[1]; x.Symbol != "Refund" || x.After != "" || len(x.Callers) != 1 || len(x.New) != 0 {
		t.Errorf("the removed function: %+v", x)
	}
	if md := c.Markdown(); !strings.Contains(md, "cart/cart.go") || !strings.Contains(md, "TestRefund") {
		t.Error(md)
	}
}
