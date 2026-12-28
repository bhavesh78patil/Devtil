//go:build !windows

package flows

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestNotices(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	_, last := w.e.Notices(ctx, -1, time.Second)
	got := make(chan []Notice, 1)
	go func() { n, _ := w.e.Notices(ctx, last, 20*time.Second); got <- n }()
	w.claude(`echo the-secret-plan`)
	f := w.save(Flow{Steps: []Step{{ID: "a", Name: "Build", Task: "x", Approve: true}}})
	r, err := w.e.Start(f.ID, "manual", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	n := <-got
	if len(n) != 1 || n[0].Kind != Waiting || n[0].Run != r.ID || !strings.Contains(n[0].Text, "Build") {
		t.Fatalf("%+v", n)
	}
	if err := w.e.Decide(r.ID, "a", true); err != nil {
		t.Fatal(err)
	}
	w.wait(r.ID, func(r Run) bool { return r.over() })
	n, last = w.e.Notices(ctx, n[0].Seq, 5*time.Second)
	if len(n) != 1 || n[0].Kind != Done || strings.Contains(n[0].Text, "secret") {
		t.Fatalf("%+v", n)
	}
	set := w.e.Settings()
	set.Notify = NotifyAttention
	w.e.SaveSettings(set)
	f.Steps[0].Approve = false
	w.run(w.save(f), "", nil)
	w.claude(`exit 1`)
	w.program("claude", `exit 1`)
	w.run(f, "", nil)
	if n, _ = w.e.Notices(ctx, last, time.Second); len(n) != 1 || n[0].Kind != Failed {
		t.Errorf("%+v", n)
	}
	// a window that was open before Devtil was restarted
	if n, _ = w.e.Notices(ctx, 999, 0); len(n) != 3 {
		t.Errorf("%+v", n)
	}
}
