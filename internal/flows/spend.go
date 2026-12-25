package flows

import (
	"context"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/bhavesh78patil/devtil/internal/logging"
)

// Spending is counted per day, in dollars. Claude Code says what a call cost.
// The other CLIs do not, so for those the developer can set what a call counts
// for; without that they count for nothing, which the UI points out.

// Spend is what the calls of a day cost.
type Spend struct {
	Cost    float64 `json:"cost"`
	Calls   int     `json:"calls"`
	Unknown int     `json:"unknown,omitempty"` // calls that did not say, and count for nothing
	Assumed float64 `json:"assumed,omitempty"` // the part of Cost that is the developer's estimate
}

func (s *Spend) add(o Spend) {
	s.Cost += o.Cost
	s.Calls += o.Calls
	s.Unknown += o.Unknown
	s.Assumed += o.Assumed
}

func (e *Engine) spendFile() string { return filepath.Join(e.dir, "spend.json") }

// spent adds up a day and its month; the caller holds mu.
func (e *Engine) spent(now time.Time) (day, month Spend) {
	d := now.Format(time.DateOnly)
	for k, s := range e.spend {
		if k == d {
			day = s
		}
		if strings.HasPrefix(k, d[:7]) {
			month.add(s)
		}
	}
	return day, month
}

// Spending is today's and this month's.
func (e *Engine) Spending() map[string]Spend {
	e.mu.Lock()
	defer e.mu.Unlock()
	day, month := e.spent(time.Now())
	return map[string]Spend{"today": day, "month": month}
}

// overLimit says why nothing more may start, or nil; the caller holds mu.
func (e *Engine) overLimit(now time.Time) error {
	day, month := e.spent(now)
	if l := e.settings.MaxDayCost; l > 0 && day.Cost >= l {
		return fmt.Errorf("today's spending limit of $%.2f is reached", l)
	}
	if l := e.settings.MaxMonthCost; l > 0 && month.Cost >= l {
		return fmt.Errorf("this month's spending limit of $%.2f is reached", l)
	}
	return nil
}

// budget is what one more call of a run may cost, or 0 for no limit.
func (x *execution) budget() (float64, error) {
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.overLimit(time.Now()); err != nil {
		return 0, err
	}
	left := math.Inf(1)
	day, month := e.spent(time.Now())
	if l := e.settings.MaxDayCost; l > 0 {
		left = min(left, l-day.Cost)
	}
	if l := e.settings.MaxMonthCost; l > 0 {
		left = min(left, l-month.Cost)
	}
	limit := x.a.flow.MaxCost
	if limit <= 0 {
		limit = e.settings.MaxRunCost
	}
	if limit > 0 {
		used := 0.0
		for _, s := range x.a.run.Steps {
			used += s.Cost
		}
		if used >= limit {
			return 0, fmt.Errorf("this run's spending limit of $%.2f is reached", limit)
		}
		left = min(left, limit-used)
	}
	if math.IsInf(left, 1) {
		return 0, nil
	}
	return left, nil
}

// ask calls a CLI for a step, within the limits, and counts what it cost.
func (x *execution) ask(ctx context.Context, i int, s Step, t tool, bin string, c call, args string, log io.Writer) (result, error) {
	e := x.e
	left, err := x.budget()
	if err != nil {
		return result{}, err
	}
	c.budget = left
	limit, cancel := context.WithTimeout(ctx, time.Duration(s.Timeout)*time.Minute)
	defer cancel()
	res, err := e.invoke(limit, t, bin, c, log)
	e.mu.Lock()
	sp := Spend{Calls: 1, Cost: res.cost}
	if !res.priced {
		if a := e.settings.CallCost; a > 0 {
			sp.Cost, sp.Assumed = a, a
		} else {
			sp.Unknown = 1
		}
	}
	now := time.Now()
	day := e.spend[now.Format(time.DateOnly)]
	day.add(sp)
	e.spend[now.Format(time.DateOnly)] = day
	old := now.AddDate(0, 0, -70).Format(time.DateOnly)
	for k := range e.spend {
		if k < old {
			delete(e.spend, k)
		}
	}
	if werr := writeJSON(e.spendFile(), e.spend); werr != nil {
		logging.Logf("flows: could not save what was spent: %v", werr)
	}
	st := &x.a.run.Steps[i]
	st.Cost += sp.Cost
	st.Estimated = st.Estimated || sp.Assumed > 0
	e.persist(x.a.run)
	e.mu.Unlock()
	e.record(x.a.run, s.Name, "ran "+t.label, args, err)
	return res, err
}
