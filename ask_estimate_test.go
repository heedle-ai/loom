package loom_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/heedle-ai/draft/registry"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
)

// TestInv_ProposalsSayWhatTheyMayUse: a proposal with a program comes
// with what it may use, from the worker (Writer.Estimate): at most, from
// its steps' limits, and usually, from the runs of exactly that program
// recorded on the ref the request names (the default one if it names
// none). A proposal with no program has none, nor has any on a worker
// that doesn't estimate. An estimate that can't be read doesn't fail the
// proposal: it carries why, with "at most" still there. A ref that isn't
// one is refused before Claude is asked. (Roadmap 12.5.)
func TestInv_ProposalsSayWhatTheyMayUse(t *testing.T) {
	s := newStore(t)
	reg := claudeRegistry(t)
	commands := func(context.Context) (*registry.Registry, []loom.Command, error) {
		return reg, loom.Commands(reg, loom.BuiltinCommands), nil
	}
	news := reply(`"summary": "The news.", "program": "(ask \"the news\")"`)
	front := func(answer string) loom.Writer {
		return loom.Writer{Asker: &scripted{replies: []string{answer}}, Commands: commands, Estimate: loom.Estimator{Records: s}.Estimate}
	}
	p, err := front(news).Ask(ctx, loom.AskRequest{Request: "the news"})
	if err != nil || p.Estimate == nil || p.Estimate.Most.Requests != 3 || p.Estimate.Most.OutputUSD == nil || p.Estimate.Usual != nil || p.Estimate.Problem != "" {
		t.Fatalf("before any run: %s %v", jsonOf(p.Estimate), err)
	}
	// Run the proposal twice on a history of its own, as -then run would.
	const trips = "refs/loom/trips"
	for i := 0; i < 2; i++ {
		if _, err := (&loom.Recorder{Store: s}).Record(ctx, loom.RecordInput{Program: p.Program, Plan: *p.Plan, Result: plan.Result{Outputs: map[string]string{"n0": answer("claude-sonnet-5-5", 1000, 100)}},
			Ref: trips, WorkflowID: "wf", RunID: fmt.Sprint("r", i), At: dec1.Add(time.Duration(i) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	p, err = front(news).Ask(ctx, loom.AskRequest{Request: "the news", Ref: trips})
	if err != nil || p.Estimate == nil || p.Estimate.Usual == nil || p.Estimate.Usual.Runs != 2 || *p.Estimate.Usual.Tokens != (loom.Tokens{Input: 1000, Output: 100}) {
		t.Fatalf("on its history: %s %v", jsonOf(p.Estimate), err)
	}
	if p, err := front(news).Ask(ctx, loom.AskRequest{Request: "the news"}); err != nil || p.Estimate == nil || p.Estimate.Usual != nil {
		t.Errorf("on the default history, where it never ran: %s %v", jsonOf(p.Estimate), err)
	}
	// No program, no estimate.
	if p, err := front(reply(`"summary": "Nothing books flights.", "skill": "Books flights."`)).Ask(ctx, loom.AskRequest{Request: "book a flight"}); err != nil || p.Estimate != nil {
		t.Errorf("a skill to create: %s %v", jsonOf(p.Estimate), err)
	}
	// A worker that doesn't estimate.
	bare := front(news)
	bare.Estimate = nil
	if p, err := bare.Ask(ctx, loom.AskRequest{Request: "the news"}); err != nil || p.Estimate != nil {
		t.Errorf("no estimator: %s %v", jsonOf(p.Estimate), err)
	}
	// An estimate that can't be read: the proposal stands, and says why.
	broken := front(news)
	broken.Estimate = func(_ context.Context, in loom.RunInput) (loom.Estimate, error) {
		return loom.Estimate{Most: loom.MostOf(in.Plan, "", loom.BuiltinPrices())}, errors.New("the store can't be read")
	}
	if p, err := broken.Ask(ctx, loom.AskRequest{Request: "the news"}); err != nil || p.Program == "" || p.Estimate == nil || p.Estimate.Problem != "the store can't be read" || p.Estimate.Most.Requests != 3 {
		t.Errorf("a broken estimator: %s %v", jsonOf(p.Estimate), err)
	}
	// A ref that isn't one: refused, and Claude isn't asked.
	none := &scripted{replies: []string{news}}
	w := front(news)
	w.Asker = none
	if _, err := w.Ask(ctx, loom.AskRequest{Request: "the news", Ref: "not a ref"}); !errors.Is(err, pirn.ErrInvalid) || len(none.asked) != 0 {
		t.Errorf("a ref that isn't one: %v (asked %d)", err, len(none.asked))
	}
}
