//go:build !windows

package flows

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSpendingLimits(t *testing.T) {
	w := newWorld(t)
	w.claude(`echo ok`) // $0.50 a call
	f := w.save(Flow{MaxCost: 1, Steps: []Step{{ID: "a", Task: "x"}, {ID: "b", Task: "x", After: []string{"a"}}, {ID: "c", Task: "x", After: []string{"b"}}}})
	r := w.run(f, "", nil)
	if r.Steps[1].Status != Done || r.Steps[2].Status != Failed || !strings.Contains(r.Steps[2].Error, "limit of $1.00") {
		t.Fatalf("%+v", r)
	}
	if args := read(t, filepath.Join(w.bin, "args")); strings.Count(args, "claude") != 0 || !strings.Contains(args, "--max-budget-usd 1.00") || !strings.Contains(args, "--max-budget-usd 0.50") {
		t.Error(args)
	}
	set := w.e.Settings()
	set.MaxDayCost = 1.2
	if err := w.e.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	f.MaxCost = 0
	f = w.save(f)
	if r = w.run(f, "", nil); r.Steps[0].Status != Done || !strings.Contains(r.Steps[1].Error, "today's spending limit") {
		t.Errorf("%+v", r)
	}
	if _, err := w.e.Start(f.ID, "manual", "", "", nil); err == nil || !strings.Contains(err.Error(), "limit of $1.20") {
		t.Error(err)
	}
	if w.e.take(f, time.Now()) {
		t.Error("a trigger fired past the limit")
	}
	// one that does not tell counts for what the developer says
	set.MaxDayCost, set.CallCost = 0, 0.25
	w.e.SaveSettings(set)
	w.program("gemini", `cat >/dev/null; echo hello`)
	g := w.save(Flow{CLI: "gemini", Steps: []Step{{ID: "a", Task: "x"}}})
	if r = w.run(g, "", nil); r.Steps[0].Cost != 0.25 || !r.Steps[0].Estimated {
		t.Errorf("%+v", r)
	}
	if s := w.e.Spending()["month"]; s.Cost != 1.75 || s.Calls != 4 || s.Assumed != 0.25 || s.Unknown != 0 {
		t.Errorf("%+v", s)
	}
	set.MaxDayCost = -1
	if w.e.SaveSettings(set) == nil {
		t.Error("a negative limit was saved")
	}
}
