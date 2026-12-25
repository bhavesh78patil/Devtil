package flows

import (
	"context"
	"time"
)

// Notices tell the developer that a run ended or waits for them, wherever they
// are: the desktop app and the browser wait for the next one and show it as a
// notification of the system. They are kept in memory only.

// Notice is one message.
type Notice struct {
	Seq   int64  `json:"seq"`
	Kind  string `json:"kind"` // waiting, failed or done
	Title string `json:"title"`
	Text  string `json:"text"`
	Run   string `json:"run"`
}

// Which notices the developer wants.
const (
	NotifyAll       = "all"
	NotifyAttention = "attention" // what failed or waits
	NotifyOff       = "off"
)

const keepNotices = 50

// notify adds a notice; the caller holds mu. It never quotes what an agent
// wrote: that shows on a locked screen.
func (e *Engine) notify(r *Run, kind, title, text string) {
	if n := e.settings.Notify; n == NotifyOff || (n == NotifyAttention && kind == Done) {
		return
	}
	e.seq++
	e.notices = append(e.notices, Notice{Seq: e.seq, Kind: kind, Title: r.FlowName + " " + title, Text: text, Run: r.ID})
	if len(e.notices) > keepNotices {
		e.notices = e.notices[len(e.notices)-keepNotices:]
	}
	close(e.noticed)
	e.noticed = make(chan struct{})
}

// ended tells how a run went; the caller holds mu.
func (e *Engine) ended(r *Run) {
	on := r.Workspace
	list, _ := e.code.Workspaces()
	for _, w := range list {
		if w.ID == r.Workspace {
			on = w.Name
		}
	}
	if r.PR != nil {
		on = clipText(r.PR.Title, 100)
	}
	switch r.Status {
	case Done:
		if r.Posted {
			on += ": posted on the pull request"
		}
		e.notify(r, Done, "finished", on)
	case Failed:
		why := ""
		for _, s := range r.Steps {
			if s.Status == Failed {
				why = "The step " + s.Name + " failed"
				break
			}
		}
		if why == "" {
			why = "It could not start, or not post its result"
		}
		e.notify(r, Failed, "failed", why+" · "+on)
	}
}

// Notices returns what came after seq, waiting for it up to the given time. A
// negative seq asks only for the number to go on from, so that a window that
// opens does not show what is long over.
func (e *Engine) Notices(ctx context.Context, seq int64, wait time.Duration) ([]Notice, int64) {
	stop := time.NewTimer(wait)
	defer stop.Stop()
	for {
		e.mu.Lock()
		last, more := e.seq, e.noticed
		out := []Notice{}
		if seq > last {
			seq = 0 // Devtil was restarted
		}
		for _, n := range e.notices {
			if seq >= 0 && n.Seq > seq {
				out = append(out, n)
			}
		}
		e.mu.Unlock()
		if len(out) > 0 || seq < 0 {
			return out, last
		}
		select {
		case <-more:
		case <-stop.C:
			return out, last
		case <-ctx.Done():
			return out, last
		case <-e.quit:
			return out, last
		}
	}
}
