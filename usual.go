package loom

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/heedle-ai/shuttle/plan"
	"github.com/heedle-ai/warp"
)

// Usually (roadmap 12.5): what a program's last recorded runs used of
// Claude and how long they took, as medians, said before its next run.
// Tokens are what the records say; dollars are estimates with the
// worker's prices, and a run with a step that can't be priced leaves the
// program with no dollar figure. Records hold no times, so times come
// from Temporal's history of each run, for as long as Temporal keeps it,
// and the estimate says how many runs they are from. Medians are plain
// arithmetic: nothing is learned or fitted, and the same records, the
// same histories and the same prices give the same figures.

// MaxEstimateRuns is how many of a program's last recorded runs an
// estimate reads.
const MaxEstimateRuns = 20

// Estimate is what a program may use of Claude and how long it may take,
// said before it runs: Most, from its steps' own limits, and Usual, from
// its last recorded runs, if it has any on the ref asked about.
type Estimate struct {
	Most  Most   `json:"atMost"`
	Usual *Usual `json:"usually,omitempty"`
	// PricesError says your prices file couldn't be used, so the
	// built-in prices were; Problem says why Usual couldn't be read.
	PricesError string `json:"pricesError,omitempty"`
	Problem     string `json:"problem,omitempty"`
}

// Usual is the medians of a program's last recorded runs: Runs of them,
// the newest, at most MaxEstimateRuns, recorded from From to To.
//
// Tokens is the median input and the median output of the Counted runs,
// those whose every Claude step has its counts; nil if there is none. USD
// is their median estimate, nil unless every one of them could be priced
// whole (Why says what couldn't): a step with no price, or one that can
// only be bounded, has no estimate, so neither has the program. Each is
// what a run's record holds: its steps' last attempts. Attempts that
// were tried again are in the usage ledger and on the Costs page, not
// here.
//
// Replayed is how many of the runs had an act step replay its whole
// script, asking Claude nothing. Time is from Temporal, if it still has
// any of the runs; NoTime says why not.
type Usual struct {
	Runs     int         `json:"runs"`
	Counted  int         `json:"counted"`
	From     time.Time   `json:"from"`
	To       time.Time   `json:"to"`
	Tokens   *Tokens     `json:"tokens"`
	USD      *float64    `json:"usd"`
	Why      string      `json:"why,omitempty"`
	Replayed int         `json:"replayed"`
	Steps    []StepUsual `json:"steps"` // every step, in plan order
	Time     *UsualTime  `json:"time"`
	NoTime   string      `json:"noTime,omitempty"`
	AsOf     string      `json:"asOf"`
	Source   string      `json:"source"`
}

// StepUsual is one step's medians. Kind is empty for a step that asks
// Claude nothing, which has only a time. Tokens and USD are over the
// runs that have the step's counts (USD only if each could be priced);
// Replayed is how many runs replayed it whole; Ms is its median time in
// milliseconds, from being scheduled to done, retries and waiting
// included, over the runs Temporal still has.
type StepUsual struct {
	Node     string   `json:"node"`
	Kind     string   `json:"kind,omitempty"`
	Tokens   *Tokens  `json:"tokens,omitempty"`
	USD      *float64 `json:"usd,omitempty"`
	Replayed int      `json:"replayed,omitempty"`
	Ms       *int64   `json:"ms,omitempty"`
}

// UsualTime is how long a run of the program usually takes, in
// milliseconds: what shuttle's Workflow takes when each step takes its
// median time (shuttle's RunTime). Workflow runs a plan layer by layer
// and waits for a whole layer of steps before the next, so that is each
// layer's slowest step, one after another: Ms is their medians added up,
// and Path those steps, in order (a layer none of whose steps has a time
// is left out). It is from the Runs of the runs read that Temporal still
// has.
//
// It is not the plan's long pole (shuttle's CriticalPath), which a run is
// never shorter than and can be several times longer than. And it counts
// the plan's steps only: loom's own before and after them (the budget
// check, the record) aren't in it.
type UsualTime struct {
	Runs int      `json:"runs"`
	Ms   int64    `json:"ms"`
	Path []string `json:"path"`
}

// ProgramRuns is the usage of the last recorded runs of program (its
// WorkflowID) on ref, newest first, at most max of them: the records
// naming the program (TrailerProgram), as a step finds its program's last
// script (LastScript), within MaxScriptWalk records of the ref's head. A
// merge is no run of its own. Only those runs' records are read; one
// that can't be read is a run with a step that has no counts.
func ProgramRuns(ctx context.Context, s Records, ref, program string, max int) ([]RunUsage, error) {
	if program == "" || max < 1 {
		return nil, fmt.Errorf("%w: no program to find the runs of", warp.ErrInvalid)
	}
	head, ok, err := s.Resolve(ctx, ref)
	if err != nil || !ok {
		return nil, err
	}
	log, err := s.Log(ctx, head, MaxScriptWalk)
	if err != nil {
		return nil, err
	}
	var out []RunUsage
	for _, c := range log {
		if len(out) == max {
			break
		}
		if trailer(c.Trailers, TrailerProgram) != program || len(c.Parents) > 1 {
			continue // another program's run, or a merge (its files are its first parent's run)
		}
		u, ok, err := RecordUsage(ctx, s, c)
		if errors.Is(err, warp.ErrInvalid) {
			// Usage nobody knows: never counted as none (as RunsBetween).
			u, ok = RunUsage{Commit: c.ID, Workflow: u.Workflow, Run: u.Run, Schedule: u.Schedule, At: c.Time,
				Usage: Usage{Steps: []StepUsage{{Node: "record", Kind: "record", Missing: "its record can't be read: " + err.Error()}}}}, true
		} else if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, u)
		}
	}
	return out, nil
}

// median is the middle of xs: for an even number of them, the mean of
// the middle two, halves rounded toward zero. xs must not be empty; it
// is left as it was.
func median(xs []int64) int64 {
	s := append([]int64(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	if n := len(s); n%2 == 0 {
		return s[n/2-1] + (s[n/2]-s[n/2-1])/2
	}
	return s[len(s)/2]
}

// medianUSD is median for dollars.
func medianUSD(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

// UsualOf is the medians of runs, the last recorded runs of the program
// whose plan is p (ProgramRuns; there must be at least one), priced with
// prices, with times, each one run's steps' durations by node, for the
// runs that have them. It is a pure function of them.
func UsualOf(p plan.Plan, runs []RunUsage, times []map[string]time.Duration, prices Prices) Usual {
	u := Usual{Runs: len(runs), Steps: []StepUsual{}, AsOf: prices.AsOf, Source: prices.Source}
	var in, out []int64
	var usd []float64
	unpriced, why := 0, ""
	for i, r := range runs {
		if i == 0 || r.At.After(u.To) {
			u.To = r.At
		}
		if i == 0 || r.At.Before(u.From) {
			u.From = r.At
		}
		for _, s := range r.Usage.Steps {
			if s.Replayed == "all" {
				u.Replayed++
				break
			}
		}
		if len(r.Usage.Missing()) > 0 {
			continue
		}
		u.Counted++
		t := r.Usage.Total()
		in, out = append(in, t.Input), append(out, t.Output)
		if c := Cost(r.Usage, prices); c.Complete {
			usd = append(usd, c.USD)
		} else {
			if unpriced++; why == "" {
				why = c.Unpriced[0].Why
			}
		}
	}
	if u.Counted > 0 {
		u.Tokens = &Tokens{Input: median(in), Output: median(out)}
	}
	switch {
	case u.Counted == 0:
		u.Why = "none of these runs has every step's counts"
	case unpriced > 0:
		u.Why = fmt.Sprintf("%d of these runs have a step with no estimate (%s)", unpriced, why)
	default:
		m := medianUSD(usd)
		u.USD = &m
	}

	d := map[plan.NodeID]time.Duration{}
	for _, n := range p.Nodes {
		s := StepUsual{Node: string(n.ID), Kind: claudeKinds[n.Activity]}
		if s.Kind != "" {
			var in, out []int64
			var usd []float64
			priced := true
			for _, r := range runs {
				for _, st := range r.Usage.Steps {
					if st.Node != s.Node || st.Missing != "" {
						continue
					}
					if st.Replayed == "all" {
						s.Replayed++
					}
					in, out = append(in, st.Tokens.Input), append(out, st.Tokens.Output)
					if c := Cost(Usage{Steps: []StepUsage{st}}, prices); c.Complete {
						usd = append(usd, c.USD)
					} else {
						priced = false
					}
				}
			}
			if len(in) > 0 {
				s.Tokens = &Tokens{Input: median(in), Output: median(out)}
				if priced {
					m := medianUSD(usd)
					s.USD = &m
				}
			}
		}
		var took []int64
		for _, t := range times {
			if x, ok := t[s.Node]; ok && x >= 0 {
				took = append(took, int64(x))
			}
		}
		if len(took) > 0 {
			m := time.Duration(median(took))
			ms := m.Milliseconds()
			s.Ms, d[n.ID] = &ms, m
		}
		u.Steps = append(u.Steps, s)
	}
	if len(times) > 0 {
		waits, total, err := p.RunTime(d)
		if err != nil {
			u.NoTime = "no time: " + err.Error()
			return u
		}
		t := &UsualTime{Runs: len(times), Ms: total.Milliseconds(), Path: []string{}}
		for _, id := range waits {
			if _, ok := d[id]; ok {
				t.Path = append(t.Path, string(id))
			}
		}
		if len(t.Path) == 0 {
			u.NoTime = "no time: Temporal's histories of these runs have none of this plan's steps"
			return u
		}
		u.Time = t
	}
	return u
}

// Times reads how long a recorded run's steps took. Records hold no
// times; Temporal's history of the run does (TemporalTimes), for as long
// as Temporal keeps it.
type Times interface {
	// StepTimes is how long each step of the run took, by node: from
	// being scheduled to done, retries and waiting for a worker
	// included. ok is false if the run's history is no longer there.
	StepTimes(ctx context.Context, workflowID, runID string) (took map[string]time.Duration, ok bool, err error)
}

// TemporalTimes is Times from Temporal: the run's own history names its
// plan's execution (its child workflow), whose history has when each
// step was scheduled and when it completed.
type TemporalTimes struct{ Client client.Client }

// StepTimes reads the run's history and its plan's.
func (t TemporalTimes) StepTimes(ctx context.Context, workflowID, runID string) (map[string]time.Duration, bool, error) {
	var child *commonpb.WorkflowExecution
	gone, err := t.events(ctx, workflowID, runID, func(e *historypb.HistoryEvent) {
		if a := e.GetChildWorkflowExecutionStartedEventAttributes(); a != nil && a.GetWorkflowType().GetName() == plan.WorkflowName {
			child = a.GetWorkflowExecution()
		}
	})
	if err != nil || gone || child == nil {
		return nil, false, err
	}
	type scheduled struct {
		node string
		at   time.Time
	}
	steps := map[int64]scheduled{}
	took := map[string]time.Duration{}
	gone, err = t.events(ctx, child.GetWorkflowId(), child.GetRunId(), func(e *historypb.HistoryEvent) {
		if a := e.GetActivityTaskScheduledEventAttributes(); a != nil {
			var in plan.Input
			if converter.GetDefaultDataConverter().FromPayloads(a.GetInput(), &in) == nil && in.NodeID != "" {
				steps[e.GetEventId()] = scheduled{in.NodeID, e.GetEventTime().AsTime()}
			}
		}
		if a := e.GetActivityTaskCompletedEventAttributes(); a != nil {
			if s, ok := steps[a.GetScheduledEventId()]; ok {
				if d := e.GetEventTime().AsTime().Sub(s.at); d >= 0 {
					took[s.node] = d
				}
			}
		}
	})
	if err != nil || gone || len(took) == 0 {
		return nil, false, err
	}
	return took, true, nil
}

// events reads every event of an execution's history in order; gone is
// true if Temporal no longer has it.
func (t TemporalTimes) events(ctx context.Context, workflowID, runID string, each func(*historypb.HistoryEvent)) (gone bool, err error) {
	it := t.Client.GetWorkflowHistory(ctx, workflowID, runID, false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for it.HasNext() {
		e, err := it.Next()
		var nf *serviceerror.NotFound
		if errors.As(err, &nf) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		each(e)
	}
	return false, nil
}

// Estimator makes estimates from a store's records: a worker's, for the
// front door's proposals, or drawdown's, for its pages. It only reads.
type Estimator struct {
	Records Records
	// Times, if set, reads the runs' times; without it an estimate has
	// none, and says so.
	Times Times
	// Model is the model the worker's Claude steps ask (pirn's default
	// if empty), and PricesFile your prices file, if any (ReadPrices).
	Model      string
	PricesFile string
}

// Estimate is what a run of in may use and take: the most its steps can
// use, and, if the same program (in's WorkflowID: the same program, plan
// and ref) has recorded runs on in's ref, what the last of them usually
// did, reading at most MaxEstimateRuns of their records. Most is there
// even with an error, which is why Usual couldn't be read.
func (e Estimator) Estimate(ctx context.Context, in RunInput) (Estimate, error) {
	prices, perr := ReadPrices(e.PricesFile)
	est := Estimate{Most: MostOf(in.Plan, e.Model, prices)}
	if perr != nil {
		est.PricesError = perr.Error()
	}
	if e.Records == nil {
		return est, nil
	}
	if in.Ref == "" {
		in.Ref = DefaultRef
	}
	if err := warp.CheckRef(ctx, in.Ref); err != nil {
		return est, err
	}
	program, err := WorkflowID(ctx, in)
	if err != nil {
		return est, err
	}
	runs, err := ProgramRuns(ctx, e.Records, in.Ref, program, MaxEstimateRuns)
	if err != nil || len(runs) == 0 {
		return est, err
	}
	var times []map[string]time.Duration
	noTime := ""
	if e.Times == nil {
		noTime = "records hold no times, and this heedle can't ask Temporal for them"
	}
	for _, r := range runs {
		if e.Times == nil {
			break
		}
		took, ok, err := e.Times.StepTimes(ctx, r.Workflow, r.Run)
		if ctx.Err() != nil {
			return est, ctx.Err()
		}
		if err != nil {
			// Not a time made up from what there is: none, and why.
			times, noTime = nil, "records hold no times, and Temporal can't be asked for them now: "+err.Error()
			break
		}
		if ok {
			times = append(times, took)
		}
	}
	if e.Times != nil && noTime == "" && len(times) == 0 {
		noTime = "records hold no times, and Temporal no longer has these runs"
	}
	u := UsualOf(in.Plan, runs, times, prices)
	if u.Time == nil && u.NoTime == "" {
		u.NoTime = noTime
	}
	est.Usual = &u
	return est, nil
}
