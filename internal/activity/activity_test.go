package activity

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestLog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "activity")
	l := Open(dir)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "2001-01-01.jsonl"), []byte("{}\n"), 0o600)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() { defer wg.Done(); l.Add(Entry{Who: "a", What: "db_query", Args: strings.Repeat("x", 5000)}) }()
	}
	wg.Wait()
	Open(dir).Add(Entry{Who: "b", What: "kube_exec", On: "prod", Outcome: Refused})
	if got := l.List(Filter{}); len(got) != 51 || got[0].What != "kube_exec" || len(got[1].Args) > 1100 {
		t.Fatal(len(got))
	}
	if got := l.List(Filter{Text: "PROD kube", Outcome: Refused, Limit: 3}); len(got) != 1 {
		t.Error(got)
	}
	if _, err := os.Stat(filepath.Join(dir, "2001-01-01.jsonl")); err == nil {
		t.Error("an old file was kept")
	}
	var none *Log
	none.Add(Entry{})
	if len(none.List(Filter{})) != 0 || len(none.All()) != 0 || strings.Count(string(l.All()), "\n") != 51 {
		t.Error("nil or export")
	}
}
