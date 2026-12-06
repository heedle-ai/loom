package loom_test

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/heedle-ai/draft/registry"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
)

// TestE2E_EstimatesOnARealServer: on a real Temporal dev server, a
// program run three times has an estimate whose times are read from
// Temporal's own histories of those runs (each run's history names its
// plan's execution, though all three share a workflow ID): every step
// has a median time, the step that takes 300 ms takes at least that, and
// the program's time is its steps', one after another. Asked through the front
// door, a proposal carries its estimate from the worker: "at most"
// before its program has run, and "usually", with times, once it has, on
// the history the request names. A run Temporal never had has no times,
// and that is no error. CI's e2e job runs it with LOOM_E2E=1. (Roadmap
// 12.5.)
func TestE2E_EstimatesOnARealServer(t *testing.T) {
	if os.Getenv("LOOM_E2E") != "1" {
		t.Skip("set LOOM_E2E=1 to run against a real Temporal server")
	}
	c0, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	srv, err := testsuite.StartDevServer(c0, testsuite.DevServerOptions{LogLevel: "error"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := srv.Client()
	const queue = "e2e-estimates"
	s := newStore(t)
	reg := claudeRegistry(t)
	w := worker.New(c, queue, worker.Options{})
	loom.Register(w, s, reg)
	w.RegisterActivityWithOptions(func(context.Context, plan.Input) (string, error) {
		time.Sleep(300 * time.Millisecond)
		return answer("claude-sonnet-5-5", 1000, 100), nil
	}, activity.RegisterOptions{Name: pirn.ActivityName})
	front := loom.Writer{Asker: &scripted{replies: []string{reply(`"summary": "The news.", "program": "(ask \"the news\")"`)}},
		Commands: func(context.Context) (*registry.Registry, []loom.Command, error) {
			return reg, loom.Commands(reg, loom.BuiltinCommands), nil
		},
		Estimate: loom.Estimator{Records: s, Times: loom.TemporalTimes{Client: c}}.Estimate}
	loom.RegisterAsk(w, front)
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer w.Stop()

	src := `(pipe (ask "the news") (echo "done"))`
	in := loom.RunInput{Program: src, Plan: must(loom.Compile(c0, reg, src)), Ref: loom.DefaultRef}
	for i := 0; i < 3; i++ {
		run, err := loom.Submit(c0, c, queue, in)
		if err != nil {
			t.Fatal(err)
		}
		var res loom.RunResult
		if err := run.Get(c0, &res); err != nil {
			t.Fatal(err)
		}
	}
	times := loom.TemporalTimes{Client: c}
	e, err := loom.Estimator{Records: s, Times: times}.Estimate(c0, in)
	if err != nil {
		t.Fatal(err)
	}
	u := e.Usual
	if u == nil || u.Runs != 3 || u.Counted != 3 || *u.Tokens != (loom.Tokens{Input: 1000, Output: 100}) || u.USD == nil {
		t.Fatalf("usual %s", jsonOf(u))
	}
	if u.Time == nil || u.Time.Runs != 3 || !reflect.DeepEqual(u.Time.Path, []string{"n0", "n1"}) || u.NoTime != "" {
		t.Fatalf("time %+v, %q", u.Time, u.NoTime)
	}
	ask, echo := u.Steps[0].Ms, u.Steps[1].Ms
	if ask == nil || echo == nil || *ask < 300 || *ask > 60000 || u.Time.Ms < *ask || u.Time.Ms > *ask+*echo+1 {
		t.Errorf("steps %s, the program %d ms", jsonOf(u.Steps), u.Time.Ms)
	}
	// Through the front door: a proposal carries its estimate from the
	// worker, and once its program has run, what it usually does, with
	// Temporal's times.
	trips := "refs/loom/trips"
	var p loom.Proposal
	for i := 0; i < 2; i++ {
		if p, err = loom.Ask(c0, c, queue, loom.AskRequest{Request: "the news", Ref: trips}); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			break
		}
		if p.Estimate == nil || p.Estimate.Most.Requests != 3 || p.Estimate.Usual != nil {
			t.Fatalf("a proposal before any run: %s", jsonOf(p.Estimate))
		}
		for n := 0; n < 2; n++ {
			run, err := loom.Submit(c0, c, queue, loom.RunInput{Program: p.Program, Plan: *p.Plan, Ref: trips})
			if err != nil {
				t.Fatal(err)
			}
			if err := run.Get(c0, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if u := p.Estimate.Usual; u == nil || u.Runs != 2 || u.Time == nil || u.Time.Runs != 2 || *u.Steps[0].Ms < 300 {
		t.Errorf("the proposal after two runs: %s", jsonOf(p.Estimate))
	}
	// A run Temporal doesn't have: no times, and no error.
	if took, ok, err := times.StepTimes(c0, "loom-never-ran", "0199a0a0-0000-7000-8000-000000000000"); err != nil || ok || took != nil {
		t.Errorf("a run Temporal never had: %v %v %v", took, ok, err)
	}
}
