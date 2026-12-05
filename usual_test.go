package loom_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/api/common/v1"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/history/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/mocks"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
	"github.com/heedle-ai/warp"
)

// recordRun records one run of src on ref, as a run named run of workflow
// wf recorded at at, with outs its steps' outputs.
func recordRun(t *testing.T, s *warp.Store, src, ref, wf, run string, at time.Time, outs map[string]string) warp.ID {
	t.Helper()
	p := must(loom.Compile(ctx, claudeRegistry(t), src))
	id, err := (&loom.Recorder{Store: s}).Record(ctx, loom.RecordInput{Program: src, Plan: p, Result: plan.Result{Outputs: outs},
		Ref: ref, WorkflowID: wf, RunID: run, At: at})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// answer is an ask step's output with these counts.
func answer(model string, in, out int64) string {
	return jsonOf(pirn.Answer{Pirn: 1, Model: model, Text: "ok", InputTokens: in, OutputTokens: out})
}

// agentAnswer is an agent step's output with these counts over turns.
func agentAnswer(model string, in, out int64, turns int) string {
	return jsonOf(pirn.AgentResult{Answer: pirn.Answer{Pirn: 1, Model: model, InputTokens: in, OutputTokens: out}, Agent: 1, Turns: turns})
}

// estimate is the estimate of src on ref from s, with times.
func estimate(t *testing.T, s loom.Records, times loom.Times, src, ref string) loom.Estimate {
	t.Helper()
	p := must(loom.Compile(ctx, claudeRegistry(t), src))
	e, err := loom.Estimator{Records: s, Times: times}.Estimate(ctx, loom.RunInput{Program: src, Plan: p, Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

const usualProgram = `(pipe (par (ask "the news") (agent "tidy it")) (echo "done"))`

var dec1 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// TestInv_UsualIsTheMedianOfTheLastRuns: for a program that has run, the
// estimate has the medians of its recorded runs, the program's whole and
// step by step: tokens exactly as the records hold them (for an even
// number of runs, the mean of the middle two), dollars with the price
// table, marked with its date. Runs of another program, runs on another
// ref and merges aren't counted, and a program with no recorded run has
// no "usually" at all, only "at most". (Roadmap 12.5.)
func TestInv_UsualIsTheMedianOfTheLastRuns(t *testing.T) {
	s := newStore(t)
	if e := estimate(t, s, nil, usualProgram, loom.DefaultRef); e.Usual != nil || e.Most.Requests != 3+3*pirn.MaxTurns {
		t.Fatalf("before any run: %+v", e)
	}
	// Five runs: the ask reads 1,000 to 5,000 tokens, the agent 10 times that.
	for i, n := range []int64{3000, 1000, 5000, 2000, 4000} {
		recordRun(t, s, usualProgram, loom.DefaultRef, "wf", fmt.Sprint("r", i), dec1.Add(time.Duration(i)*time.Hour), map[string]string{
			"n0": answer("claude-sonnet-5-5", n, n/10), "n1": agentAnswer("claude-sonnet-5-5", 10*n, n, 4), "n2": "done"})
	}
	// Another program, another ref, and a merge: none of them this program's runs.
	recordRun(t, s, `(ask "something else")`, loom.DefaultRef, "wf2", "other", dec1.Add(9*time.Hour), map[string]string{"n0": answer("claude-sonnet-5-5", 900000, 900000)})
	recordRun(t, s, usualProgram, "refs/loom/elsewhere", "wf3", "elsewhere", dec1.Add(9*time.Hour), map[string]string{
		"n0": answer("claude-sonnet-5-5", 900000, 900000), "n1": agentAnswer("claude-sonnet-5-5", 900000, 900000, 4), "n2": "done"})

	e := estimate(t, s, nil, usualProgram, loom.DefaultRef)
	u := e.Usual
	if u == nil || u.Runs != 5 || u.Counted != 5 || !u.From.Equal(dec1) || !u.To.Equal(dec1.Add(4*time.Hour)) || u.Replayed != 0 {
		t.Fatalf("usual %+v", u)
	}
	// The median run: 3,000 + 30,000 in, 300 + 3,000 out, at $2 and $10 a million.
	if *u.Tokens != (loom.Tokens{Input: 33000, Output: 3300}) || u.USD == nil || math.Abs(*u.USD-(33000*2+3300*10)/1e6) > 1e-9 || u.Why != "" {
		t.Errorf("the program: %+v %v %q", u.Tokens, u.USD, u.Why)
	}
	if len(u.Steps) != 3 || u.Steps[0].Node != "n0" || u.Steps[0].Kind != "ask" || *u.Steps[0].Tokens != (loom.Tokens{Input: 3000, Output: 300}) ||
		u.Steps[1].Kind != "agent" || *u.Steps[1].Tokens != (loom.Tokens{Input: 30000, Output: 3000}) || math.Abs(*u.Steps[1].USD-0.09) > 1e-9 ||
		u.Steps[2].Kind != "" || u.Steps[2].Tokens != nil || u.Steps[2].USD != nil {
		t.Errorf("steps %s", jsonOf(u.Steps))
	}
	if u.AsOf != loom.BuiltinPrices().AsOf || u.Source == "" {
		t.Errorf("no date on the estimate: %+v", u)
	}
	// A sixth run: the median is the mean of the middle two (3,000 and 4,000).
	recordRun(t, s, usualProgram, loom.DefaultRef, "wf", "r5", dec1.Add(5*time.Hour), map[string]string{
		"n0": answer("claude-sonnet-5-5", 6000, 600), "n1": agentAnswer("claude-sonnet-5-5", 60000, 6000, 4), "n2": "done"})
	if u := estimate(t, s, nil, usualProgram, loom.DefaultRef).Usual; u.Runs != 6 || *u.Steps[0].Tokens != (loom.Tokens{Input: 3500, Output: 350}) {
		t.Errorf("six runs: %+v", u.Steps[0].Tokens)
	}
	// The other ref has its own run of the same program, and only that.
	if u := estimate(t, s, nil, usualProgram, "refs/loom/elsewhere").Usual; u == nil || u.Runs != 1 || u.Tokens.Input != 1800000 {
		t.Errorf("the other ref: %+v", u)
	}
	// A ref that isn't one is refused, with the most still there.
	p := must(loom.Compile(ctx, claudeRegistry(t), usualProgram))
	if e, err := (loom.Estimator{Records: s}).Estimate(ctx, loom.RunInput{Program: usualProgram, Plan: p, Ref: "not a ref"}); err == nil || e.Usual != nil || e.Most.Requests == 0 {
		t.Errorf("a ref that isn't one: %+v %v", e, err)
	}
}

// counting counts what is read of a store's records.
type counting struct {
	loom.Records
	trees, blobs int
}

func (c *counting) Tree(ctx context.Context, id warp.ID) ([]warp.Entry, error) {
	c.trees++
	return c.Records.Tree(ctx, id)
}

func (c *counting) Blob(ctx context.Context, id warp.ID) ([]byte, error) {
	c.blobs++
	return c.Records.Blob(ctx, id)
}

func (c *counting) Blobs(ctx context.Context, ids []warp.ID) ([][]byte, error) {
	c.blobs += len(ids)
	return c.Records.Blobs(ctx, ids)
}

// TestInv_EstimatesReadAtMostTwentyRuns: an estimate reads the records
// of at most the last 20 runs of its program (MaxEstimateRuns), however
// many there are and whatever else is on the ref: with 25 runs, the 5
// oldest, which would move every median, aren't read at all, and no
// other program's record is opened. (Roadmap 12.5.)
func TestInv_EstimatesReadAtMostTwentyRuns(t *testing.T) {
	s := newStore(t)
	src := `(ask "the news")`
	for i := 0; i < 25; i++ {
		n := int64(1000)
		if i < 5 {
			n = 900000 // the oldest five
		}
		recordRun(t, s, src, loom.DefaultRef, "wf", fmt.Sprint("r", i), dec1.Add(time.Duration(i)*time.Hour), map[string]string{"n0": answer("claude-sonnet-5-5", n, n)})
		recordRun(t, s, `(ask "another")`, loom.DefaultRef, "wf2", fmt.Sprint("o", i), dec1.Add(time.Duration(i)*time.Hour+time.Minute), map[string]string{"n0": answer("claude-sonnet-5-5", 7, 7)})
	}
	c := &counting{Records: s}
	u := estimate(t, c, nil, src, loom.DefaultRef).Usual
	if loom.MaxEstimateRuns != 20 || u.Runs != 20 || !u.From.Equal(dec1.Add(5*time.Hour)) || *u.Tokens != (loom.Tokens{Input: 1000, Output: 1000}) {
		t.Fatalf("usual %+v of %d", u, loom.MaxEstimateRuns)
	}
	// A record is a tree, its plan, its outputs' tree and one output here.
	if c.trees != 2*20 || c.blobs != 2*20 {
		t.Errorf("read %d trees and %d blobs for 20 runs of one step", c.trees, c.blobs)
	}
	runs, err := loom.ProgramRuns(ctx, s, loom.DefaultRef, must(loom.WorkflowID(ctx, loom.RunInput{Program: src, Plan: must(loom.Compile(ctx, claudeRegistry(t), src)), Ref: loom.DefaultRef})), 3)
	if err != nil || len(runs) != 3 || runs[0].Run != "r24" || runs[2].Run != "r22" {
		t.Errorf("the last three, newest first: %+v %v", runs, err)
	}
	if _, err := loom.ProgramRuns(ctx, s, loom.DefaultRef, "", 3); err == nil {
		t.Error("no program named, and no error")
	}
}

// TestInv_UsualHasNoFigureWithoutAPrice: if one of a program's last runs
// used a model with no price, the program has no "usually" in dollars
// (null, never 0, and never the median of the runs that could be
// priced), saying why; its tokens are still given. A run with a step
// that has no counts, or whose record can't be read, isn't counted
// (never as zero), and the estimate says how many were. With no run
// counted there are no figures at all. (Roadmap 12.5; as
// TestInv_NoPriceNoDollars.)
func TestInv_UsualHasNoFigureWithoutAPrice(t *testing.T) {
	s := newStore(t)
	src := `(pipe (ask "the news") (ask "sum it up"))`
	recordRun(t, s, src, loom.DefaultRef, "wf", "r0", dec1, map[string]string{"n0": answer("claude-sonnet-5-5", 1000, 100), "n1": answer("claude-sonnet-5-5", 2000, 200)})
	recordRun(t, s, src, loom.DefaultRef, "wf", "r1", dec1.Add(time.Hour), map[string]string{"n0": answer("claude-sonnet-5-5", 1000, 100), "n1": answer("claude-mythos-5-1", 2000, 200)})
	recordRun(t, s, src, loom.DefaultRef, "wf", "r2", dec1.Add(2*time.Hour), map[string]string{"n0": answer("claude-sonnet-5-5", 1000, 100), "n1": "no counts here"})
	u := estimate(t, s, nil, src, loom.DefaultRef).Usual
	if u.Runs != 3 || u.Counted != 2 || u.USD != nil || !strings.Contains(u.Why, "1 of these runs have a step with no estimate (no price for claude-mythos-5-1)") ||
		*u.Tokens != (loom.Tokens{Input: 3000, Output: 300}) {
		t.Fatalf("usual %s", jsonOf(u))
	}
	// The first step was priced in every run; the second wasn't in one.
	if u.Steps[0].USD == nil || math.Abs(*u.Steps[0].USD-0.003) > 1e-9 || u.Steps[1].USD != nil || *u.Steps[1].Tokens != (loom.Tokens{Input: 2000, Output: 200}) {
		t.Errorf("steps %s", jsonOf(u.Steps))
	}
	if b := jsonOf(u); !strings.Contains(b, `"usd":null`) {
		t.Errorf("no price must be null, never 0: %s", b)
	}
	// A record that can't be read, and a run with no counts: neither is
	// counted, so nothing is.
	bare := newStore(t)
	src1 := `(ask "the news")`
	recordRun(t, bare, src1, loom.DefaultRef, "wf", "r0", dec1, map[string]string{"n0": "plain text"})
	program := must(loom.WorkflowID(ctx, loom.RunInput{Program: src1, Plan: must(loom.Compile(ctx, claudeRegistry(t), src1)), Ref: loom.DefaultRef}))
	head := headOf(t, bare)
	empty := must(bare.PutTree(ctx, nil))
	bad := must(bare.Commit(ctx, warp.CommitSpec{Tree: empty, Parents: []warp.ID{head}, Message: "run x", Author: warp.Signature{Name: "loom", Email: "loom@heedle.ai", When: dec1.Add(time.Hour)},
		Trailers: []warp.Trailer{{Key: loom.TrailerRun, Value: "r1"}, {Key: loom.TrailerProgram, Value: program}}}))
	if err := bare.Advance(ctx, loom.DefaultRef, head, bad); err != nil {
		t.Fatal(err)
	}
	u = estimate(t, bare, nil, src1, loom.DefaultRef).Usual
	if u.Runs != 2 || u.Counted != 0 || u.Tokens != nil || u.USD != nil || u.Why == "" || u.Steps[0].Tokens != nil {
		t.Errorf("nothing counted: %s", jsonOf(u))
	}
}

// TestInv_UsualSaysHowManyReplayed: an act step that replayed its whole
// script asked Claude nothing, so its tokens are 0 and the medians say
// so; the estimate says in how many of the runs it replayed, for the
// step and for the program. A step that handed part to Claude isn't
// counted as replayed. (Roadmap 12.5, 9.9.)
func TestInv_UsualSaysHowManyReplayed(t *testing.T) {
	s := newStore(t)
	src := `(act "book" "https://book.example.org/")`
	act := func(in, out int64, steps, replayed int, handedOver bool) string {
		r := pirn.ActResult{Answer: pirn.Answer{Pirn: 1, Model: "claude-sonnet-5-5", InputTokens: in, OutputTokens: out}, Act: 1, Turns: 3}
		b, _ := json.Marshal(r)
		var m map[string]any
		json.Unmarshal(b, &m)
		if steps > 0 {
			m["replay"] = map[string]any{"steps": steps, "replayed": replayed, "handedOver": handedOver}
		}
		return jsonOf(m)
	}
	recordRun(t, s, src, loom.DefaultRef, "wf", "r0", dec1, map[string]string{"n0": act(9000, 800, 0, 0, false)})                 // Claude did it
	recordRun(t, s, src, loom.DefaultRef, "wf", "r1", dec1.Add(time.Hour), map[string]string{"n0": act(0, 0, 4, 4, false)})       // replayed whole
	recordRun(t, s, src, loom.DefaultRef, "wf", "r2", dec1.Add(2*time.Hour), map[string]string{"n0": act(0, 0, 4, 4, false)})     // replayed whole
	recordRun(t, s, src, loom.DefaultRef, "wf", "r3", dec1.Add(3*time.Hour), map[string]string{"n0": act(3000, 200, 4, 2, true)}) // handed over
	recordRun(t, s, src, loom.DefaultRef, "wf", "r4", dec1.Add(4*time.Hour), map[string]string{"n0": act(0, 0, 4, 4, false)})     // replayed whole
	u := estimate(t, s, nil, src, loom.DefaultRef).Usual
	if u.Runs != 5 || u.Replayed != 3 || u.Steps[0].Replayed != 3 || *u.Tokens != (loom.Tokens{}) || u.USD == nil || *u.USD != 0 {
		t.Errorf("usual %s", jsonOf(u))
	}
}

// stepTimes stands in for Temporal's histories: the times of the runs
// it still has, by run ID.
type stepTimes struct {
	took  map[string]map[string]time.Duration
	err   error
	asked []string
}

func (f *stepTimes) StepTimes(_ context.Context, wf, run string) (map[string]time.Duration, bool, error) {
	f.asked = append(f.asked, wf+"/"+run)
	if f.err != nil {
		return nil, false, f.err
	}
	t, ok := f.took[run]
	return t, ok, nil
}

// TestInv_TimesComeOnlyFromTemporal: records hold no times, so an
// estimate's times are only what Temporal still has of the runs' own
// histories: each step's median over those runs, and for the program the
// plan's long pole at those medians (shuttle's CriticalPath), saying how
// many runs it is from. With no history left, with Temporal unreachable,
// or with nobody to ask, there is no time at all, and the estimate says
// why: one is never worked out from when records were made. (Roadmap
// 12.5.)
func TestInv_TimesComeOnlyFromTemporal(t *testing.T) {
	s := newStore(t)
	for i := 0; i < 5; i++ {
		// Recorded a day apart: nothing to do with how long a run takes.
		recordRun(t, s, usualProgram, loom.DefaultRef, "wf", fmt.Sprint("r", i), dec1.AddDate(0, 0, i), map[string]string{
			"n0": answer("claude-sonnet-5-5", 1000, 100), "n1": agentAnswer("claude-sonnet-5-5", 10000, 1000, 4), "n2": "done"})
	}
	sec := time.Second
	have := &stepTimes{took: map[string]map[string]time.Duration{
		"r4": {"n0": 2 * sec, "n1": 90 * sec, "n2": 100 * time.Millisecond},
		"r3": {"n0": 4 * sec, "n1": 70 * sec, "n2": 300 * time.Millisecond},
		"r2": {"n0": 3 * sec, "n1": 80 * sec, "n2": 200 * time.Millisecond},
	}}
	u := estimate(t, s, have, usualProgram, loom.DefaultRef).Usual
	if u.Time == nil || u.Time.Runs != 3 || u.NoTime != "" || len(have.asked) != 5 || have.asked[0] != "wf/r4" {
		t.Fatalf("time %+v %q, asked %v", u.Time, u.NoTime, have.asked)
	}
	// n0 beside n1, then n2: the long pole is n1, n2 at their medians.
	if u.Time.Ms != 80200 || !reflect.DeepEqual(u.Time.Path, []string{"n1", "n2"}) || *u.Steps[0].Ms != 3000 || *u.Steps[1].Ms != 80000 || *u.Steps[2].Ms != 200 {
		t.Errorf("time %+v, steps %s", u.Time, jsonOf(u.Steps))
	}
	p := must(loom.Compile(ctx, claudeRegistry(t), usualProgram))
	if path, length, err := p.CriticalPath(map[plan.NodeID]time.Duration{"n0": 3 * sec, "n1": 80 * sec, "n2": 200 * time.Millisecond}); err != nil || length.Milliseconds() != u.Time.Ms || len(path) != len(u.Time.Path) {
		t.Errorf("not shuttle's long pole: %v %s %v", path, length, err)
	}
	for name, tc := range map[string]struct {
		times loom.Times
		want  string
	}{
		"no history left": {&stepTimes{}, "records hold no times, and Temporal no longer has these runs"},
		"unreachable":     {&stepTimes{err: errors.New("connection refused")}, "records hold no times, and Temporal can't be asked for them now: connection refused"},
		"nobody to ask":   {nil, "records hold no times, and this heedle can't ask Temporal for them"},
	} {
		u := estimate(t, s, tc.times, usualProgram, loom.DefaultRef).Usual
		if u.Time != nil || u.NoTime != tc.want || u.Steps[0].Ms != nil || u.Steps[1].Ms != nil || u.Tokens == nil {
			t.Errorf("%s: time %+v, %q, steps %s", name, u.Time, u.NoTime, jsonOf(u.Steps))
		}
	}
	// An error stops the asking: Temporal isn't asked 20 times while down.
	down := &stepTimes{err: errors.New("connection refused")}
	estimate(t, s, down, usualProgram, loom.DefaultRef)
	if len(down.asked) != 1 {
		t.Errorf("asked %d times while down", len(down.asked))
	}
}

// history stands in for a workflow's history in Temporal.
type history1 struct {
	es  []*history.HistoryEvent
	err error
}

func (h *history1) HasNext() bool { return len(h.es) > 0 || h.err != nil }
func (h *history1) Next() (*history.HistoryEvent, error) {
	if len(h.es) == 0 {
		err := h.err
		h.err = nil
		return nil, err
	}
	e := h.es[0]
	h.es = h.es[1:]
	return e, nil
}

// TestInv_TemporalTimesReadTheRunsHistory: a run's step times are read
// from Temporal's own history: the run's names its plan's execution,
// whose history has when each step was scheduled and when it completed;
// a step's time is from the one to the other, retries included. A step
// that never completed has no time, an activity that isn't a plan step
// is skipped, and a run Temporal no longer has (either history gone)
// has none: not an error, and never a guess. (Roadmap 12.5.)
func TestInv_TemporalTimesReadTheRunsHistory(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := func(ms int) *timestamppb.Timestamp {
		return timestamppb.New(t0.Add(time.Duration(ms) * time.Millisecond))
	}
	scheduled := func(id int64, input any, ms int) *history.HistoryEvent {
		p, err := converter.GetDefaultDataConverter().ToPayloads(input)
		if err != nil {
			t.Fatal(err)
		}
		return &history.HistoryEvent{EventId: id, EventTime: at(ms), EventType: enums.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED,
			Attributes: &history.HistoryEvent_ActivityTaskScheduledEventAttributes{ActivityTaskScheduledEventAttributes: &history.ActivityTaskScheduledEventAttributes{Input: p}}}
	}
	completed := func(sched int64, ms int) *history.HistoryEvent {
		return &history.HistoryEvent{EventTime: at(ms), EventType: enums.EVENT_TYPE_ACTIVITY_TASK_COMPLETED,
			Attributes: &history.HistoryEvent_ActivityTaskCompletedEventAttributes{ActivityTaskCompletedEventAttributes: &history.ActivityTaskCompletedEventAttributes{ScheduledEventId: sched}}}
	}
	parent := func() *history1 {
		return &history1{es: []*history.HistoryEvent{
			scheduled(3, loom.BudgetInput{Schedule: "news"}, 0), completed(3, 5), // the run's own activities aren't plan steps
			{EventTime: at(10), EventType: enums.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_STARTED,
				Attributes: &history.HistoryEvent_ChildWorkflowExecutionStartedEventAttributes{ChildWorkflowExecutionStartedEventAttributes: &history.ChildWorkflowExecutionStartedEventAttributes{
					WorkflowType: &common.WorkflowType{Name: plan.WorkflowName}, WorkflowExecution: &common.WorkflowExecution{WorkflowId: "wf/plan", RunId: "child-run"}}}},
		}}
	}
	child := &history1{es: []*history.HistoryEvent{
		scheduled(5, plan.Input{NodeID: "n0"}, 100),
		scheduled(6, plan.Input{NodeID: "n1"}, 100),
		scheduled(7, "not a plan input", 100),
		completed(5, 2100), // 2 s
		completed(7, 2200),
		scheduled(8, plan.Input{NodeID: "n2"}, 2300),
		completed(6, 90100), // 90 s, its retries included
		// n2 never completed.
	}}
	c := &mocks.Client{}
	all := enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT
	c.On("GetWorkflowHistory", mock.Anything, "wf", "run", false, all).Return(parent()).Once()
	c.On("GetWorkflowHistory", mock.Anything, "wf/plan", "child-run", false, all).Return(child).Once()
	took, ok, err := loom.TemporalTimes{Client: c}.StepTimes(ctx, "wf", "run")
	if err != nil || !ok || !reflect.DeepEqual(took, map[string]time.Duration{"n0": 2 * time.Second, "n1": 90 * time.Second}) {
		t.Fatalf("%v %v %v", took, ok, err)
	}
	gone := func() *history1 { return &history1{err: serviceerror.NewNotFound("workflow execution not found")} }
	// The run's history gone; then the run's there but its plan's gone.
	c.On("GetWorkflowHistory", mock.Anything, "old", "run", false, all).Return(gone()).Once()
	c.On("GetWorkflowHistory", mock.Anything, "wf", "run", false, all).Return(parent()).Once()
	c.On("GetWorkflowHistory", mock.Anything, "wf/plan", "child-run", false, all).Return(gone()).Once()
	for _, wf := range []string{"old", "wf"} {
		if took, ok, err := (loom.TemporalTimes{Client: c}).StepTimes(ctx, wf, "run"); err != nil || ok || took != nil {
			t.Errorf("%s, no longer there: %v %v %v", wf, took, ok, err)
		}
	}
	// Temporal failing is an error, never "no times".
	c.On("GetWorkflowHistory", mock.Anything, "down", "run", false, all).Return(&history1{err: errors.New("connection refused")}).Once()
	if _, ok, err := (loom.TemporalTimes{Client: c}).StepTimes(ctx, "down", "run"); err == nil || ok {
		t.Errorf("Temporal down: %v %v", ok, err)
	}
}

// TestInv_EstimatesAreAFunctionOfTheRecords: the same records, the same
// histories and the same prices give the same figures, byte for byte,
// however often they are asked for, and reading them changes nothing in
// the store. Runs of other programs and on other refs change nothing
// either. An estimate has no clock: nothing in it depends on when it is
// made. (Roadmap 12.5.)
func TestInv_EstimatesAreAFunctionOfTheRecords(t *testing.T) {
	s := newStore(t)
	for i, n := range []int64{3000, 1000, 5000, 2000} {
		recordRun(t, s, usualProgram, loom.DefaultRef, "wf", fmt.Sprint("r", i), dec1.Add(time.Duration(i)*time.Hour), map[string]string{
			"n0": answer("claude-sonnet-5-5", n, n/10), "n1": agentAnswer("claude-haiku-5-5", 10*n, n, 4), "n2": "done"})
	}
	times := &stepTimes{took: map[string]map[string]time.Duration{"r3": {"n0": time.Second, "n1": time.Minute}, "r1": {"n0": 3 * time.Second, "n1": 2 * time.Minute}}}
	refs := func() string { return fmt.Sprint(must(s.Refs(ctx, "refs/"))) }
	before := refs()
	first := jsonOf(estimate(t, s, times, usualProgram, loom.DefaultRef))
	for i := 0; i < 3; i++ {
		if again := jsonOf(estimate(t, s, times, usualProgram, loom.DefaultRef)); again != first {
			t.Fatalf("the same records gave\n%s\nthen\n%s", first, again)
		}
	}
	if refs() != before {
		t.Errorf("estimating moved a ref: %s, then %s", before, refs())
	}
	recordRun(t, s, `(ask "something else")`, loom.DefaultRef, "wf2", "other", dec1.Add(9*time.Hour), map[string]string{"n0": answer("claude-sonnet-5-5", 900000, 900000)})
	recordRun(t, s, usualProgram, "refs/loom/elsewhere", "wf3", "elsewhere", dec1.Add(9*time.Hour), map[string]string{"n0": answer("claude-sonnet-5-5", 9, 9), "n1": "x", "n2": "done"})
	if again := jsonOf(estimate(t, s, times, usualProgram, loom.DefaultRef)); again != first {
		t.Errorf("another program's run, or another ref's, changed the figures:\n%s\nthen\n%s", first, again)
	}
	if !strings.Contains(first, `"usually"`) || !strings.Contains(first, `"atMost"`) {
		t.Errorf("an estimate has both figures: %s", first)
	}
}

// TestInv_EstimatesSayWhatTheyAreNot: the wiki says plainly what the
// figures are not: "at most" bounds what Claude writes, not what it
// reads, and is never the whole cost of a run; "usually" is never the
// median of only the runs that could be priced, and leaves out attempts
// that were tried again; times aren't in records and are never worked
// out from them; and a run can take longer than its long pole. (Roadmap
// 12.5.)
func TestInv_EstimatesSayWhatTheyAreNot(t *testing.T) {
	b, err := os.ReadFile("docs/wiki/How-It-Works.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"**It bounds what Claude writes, not what it reads.**",
		"`OutputUSD` is never the whole cost of a run",
		"shown only as \"at most\", never as an estimate",
		"never the median of the runs that happened to be priced",
		"Attempts that were tried again, and runs that failed, are in the usage ledger and on the Costs page, not in \"usually\"",
		"**Times aren't in records.**",
		"one is never worked out from when records were made",
		"A run can take longer than its long pole",
		"nothing is learned or fitted",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("How-It-Works doesn't say %q", want)
		}
	}
}
