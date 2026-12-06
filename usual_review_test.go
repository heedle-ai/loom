package loom_test

// Guards from the independent review of roadmap 12 (findings B3 and B6).

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/shuttle/plan"
)

// TestInv_TheTimeIsWhatARunTakes: "It takes about" is what shuttle's
// Workflow takes when each step takes its median time (shuttle's
// RunTime, whose own law runs the real Workflow): the slowest step of
// each layer, one layer after another, since Workflow waits for a whole
// layer before the next. It is not the plan's long pole, which this
// program's run takes nearly twice: two pipelines side by side, one slow
// first and one slow last. A step with no time in any run takes none and
// isn't named, and if no step of the plan has one there is no time.
func TestInv_TheTimeIsWhatARunTakes(t *testing.T) {
	const crossed = `(par (pipe (ask "a slow question") (echo "b")) (pipe (echo "c") (ask "a slow answer")))`
	p := must(loom.Compile(ctx, claudeRegistry(t), crossed))
	layers := must(p.Layers())
	if len(p.Nodes) != 4 || len(layers) != 2 || len(layers[0]) != 2 {
		t.Fatalf("not two pipelines side by side: %+v", p.Nodes)
	}
	// a and d are the asks, b and c the echoes, whatever draft named them.
	var a, b, c, d string
	for _, n := range p.Nodes {
		id, ask, first := string(n.ID), n.Activity != plan.EchoName, len(n.Requires) == 0
		switch {
		case ask && first:
			a = id
		case !ask && !first:
			b = id
		case !ask && first:
			c = id
		default:
			d = id
		}
	}
	s := newStore(t)
	sec := time.Second
	have := &stepTimes{took: map[string]map[string]time.Duration{}}
	for i := 0; i < 3; i++ {
		run := fmt.Sprint("r", i)
		recordRun(t, s, crossed, loom.DefaultRef, "wf", run, dec1.AddDate(0, 0, i), map[string]string{
			a: answer("claude-sonnet-5-5", 1000, 100), b: "b", c: "c", d: answer("claude-sonnet-5-5", 1000, 100)})
		have.took[run] = map[string]time.Duration{a: 10 * sec, b: sec, c: sec, d: 10 * sec}
	}
	u := estimate(t, s, have, crossed, loom.DefaultRef).Usual
	if u == nil || u.Time == nil || u.Time.Runs != 3 || u.Time.Ms != 20000 || !reflect.DeepEqual(u.Time.Path, []string{a, d}) {
		t.Fatalf("time %+v (%q), want 20 s waiting for %s then %s", u.Time, u.NoTime, a, d)
	}
	took := map[plan.NodeID]time.Duration{plan.NodeID(a): 10 * sec, plan.NodeID(b): sec, plan.NodeID(c): sec, plan.NodeID(d): 10 * sec}
	_, run, err := p.RunTime(took)
	_, pole, perr := p.CriticalPath(took)
	if err != nil || perr != nil || run.Milliseconds() != u.Time.Ms || pole != 11*sec {
		t.Errorf("shuttle's RunTime is %s (%v) and its long pole %s (%v); the estimate says %d ms", run, err, pole, perr, u.Time.Ms)
	}
	// The second layer's steps have no time in any run: they take none, and aren't named.
	for _, took := range have.took {
		delete(took, b)
		delete(took, d)
	}
	if u := estimate(t, s, have, crossed, loom.DefaultRef).Usual; u.Time == nil || u.Time.Ms != 10000 || !reflect.DeepEqual(u.Time.Path, []string{a}) {
		t.Errorf("only the first layer timed: %+v (%q)", u.Time, u.NoTime)
	}
	// Histories that name none of the plan's steps: no time, and why.
	for run := range have.took {
		have.took[run] = map[string]time.Duration{"another-plans-step": sec}
	}
	if u := estimate(t, s, have, crossed, loom.DefaultRef).Usual; u.Time != nil || u.NoTime != "no time: Temporal's histories of these runs have none of this plan's steps" {
		t.Errorf("no step of the plan timed: %+v, %q", u.Time, u.NoTime)
	}
}

// failsLater is Temporal answering for the first runs asked about, then
// failing.
type failsLater struct {
	stepTimes
	after int
}

func (f *failsLater) StepTimes(c context.Context, wf, run string) (map[string]time.Duration, bool, error) {
	if len(f.asked) >= f.after {
		f.asked = append(f.asked, wf+"/"+run)
		return nil, false, errors.New("connection refused")
	}
	return f.stepTimes.StepTimes(c, wf, run)
}

// TestInv_NoTimeWhenTemporalFailsPartWay: if Temporal fails while the
// runs' times are being read, after it answered for some of them, the
// estimate has no time at all and says why: never a time made up from the
// runs it happened to answer for. It stops asking at the failure. (The
// review of roadmap 12, B6: only a failure at the first run was tested.)
func TestInv_NoTimeWhenTemporalFailsPartWay(t *testing.T) {
	s := newStore(t)
	sec := time.Second
	took := map[string]map[string]time.Duration{}
	for i := 0; i < 5; i++ {
		run := fmt.Sprint("r", i)
		recordRun(t, s, usualProgram, loom.DefaultRef, "wf", run, dec1.AddDate(0, 0, i), map[string]string{
			"n0": answer("claude-sonnet-5-5", 1000, 100), "n1": agentAnswer("claude-sonnet-5-5", 10000, 1000, 4), "n2": "done"})
		took[run] = map[string]time.Duration{"n0": 2 * sec, "n1": 90 * sec, "n2": sec}
	}
	for after := 0; after < 5; after++ {
		f := &failsLater{stepTimes: stepTimes{took: took}, after: after}
		u := estimate(t, s, f, usualProgram, loom.DefaultRef).Usual
		if u == nil || u.Time != nil || u.NoTime != "records hold no times, and Temporal can't be asked for them now: connection refused" {
			t.Fatalf("Temporal failed after answering for %d runs: time %+v, %q", after, u.Time, u.NoTime)
		}
		for _, st := range u.Steps {
			if st.Ms != nil {
				t.Errorf("Temporal failed after answering for %d runs: step %s has a time, %d ms", after, st.Node, *st.Ms)
			}
		}
		if len(f.asked) != after+1 {
			t.Errorf("Temporal failed after answering for %d runs, and was asked %d times; want it left alone after the failure", after, len(f.asked))
		}
		if u.Tokens == nil || u.Runs != 5 {
			t.Errorf("the runs' usage must still be there: %+v", u)
		}
	}
	// Answering for every run, the same Temporal gives a time.
	if u := estimate(t, s, &failsLater{stepTimes: stepTimes{took: took}, after: 5}, usualProgram, loom.DefaultRef).Usual; u.Time == nil || u.Time.Runs != 5 {
		t.Errorf("Temporal answered for every run: %+v, %q", u.Time, u.NoTime)
	}
}
