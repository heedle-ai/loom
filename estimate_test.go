package loom_test

import (
	"encoding/json"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
)

// TestInv_MostIsTheStepsOwnLimits: the most a program's Claude steps can
// use is read from their own limits and nothing else: how often Temporal
// may try each (its plan options), one request for an ask and
// pirn.MaxTurns for an agent, act or skill step, each answered with at
// most pirn.MaxTokens tokens, priced at the worker's model's output
// price (the higher of the two, for a model priced by prompt size,
// whichever your prices file made higher). A step that asks Claude
// nothing isn't counted, whatever its arguments look like; a plan with
// none can use nothing; and a step Temporal may try without limit has no
// bound at all. (Roadmap 12.5.)
func TestInv_MostIsTheStepsOwnLimits(t *testing.T) {
	reg := claudeRegistry(t)
	src := `(pipe (par (ask "plan Lisbon") (agent "find tiles") (act "book" "https://book.example.org/") (trip "3 days")) (echo "{\"pirn\":1,\"model\":\"claude-opus-5-5\",\"turns\":99}"))`
	p := must(loom.Compile(ctx, reg, src))
	prices := loom.BuiltinPrices()
	m := loom.MostOf(p, "", prices)
	want := []loom.StepMost{
		{Node: "n0", Kind: "ask", Attempts: 3, Turns: 1, Requests: 3, Output: 3 * pirn.MaxTokens},
		{Node: "n1", Kind: "agent", Attempts: 3, Turns: pirn.MaxTurns, Requests: 3 * pirn.MaxTurns, Output: 3 * pirn.MaxTurns * pirn.MaxTokens},
		{Node: "n2", Kind: "act", Attempts: 1, Turns: pirn.MaxTurns, Requests: pirn.MaxTurns, Output: pirn.MaxTurns * pirn.MaxTokens},
		{Node: "n3", Kind: "skill", Attempts: 3, Turns: pirn.MaxTurns, Requests: 3 * pirn.MaxTurns, Output: 3 * pirn.MaxTurns * pirn.MaxTokens},
	}
	requests := 3 + 7*pirn.MaxTurns
	if !reflect.DeepEqual(m.Steps, want) || m.Requests != requests || m.Output != int64(requests)*pirn.MaxTokens {
		t.Fatalf("steps %+v, %d requests, %d output tokens", m.Steps, m.Requests, m.Output)
	}
	// claude-sonnet-5-5 writes at $10 a million tokens.
	if m.Model != pirn.DefaultModel || m.OutputUSD == nil || math.Abs(*m.OutputUSD-float64(m.Output)*10/1e6) > 1e-9 || m.Why != "" || m.Yours || m.AsOf != prices.AsOf || m.Source != prices.Source {
		t.Errorf("priced %+v", m)
	}

	// The plan's own options decide the attempts.
	one := p
	one.Defaults.MaxAttempts = 1
	if got := loom.MostOf(one, "", prices); got.Requests != 1+3*pirn.MaxTurns {
		t.Errorf("one attempt each: %d requests", got.Requests)
	}
	// Claude Haiku 5.5 is priced by prompt size: every request at the
	// higher output price ($2.50 above 100,000 tokens, $0.50 below).
	if got := loom.MostOf(p, "claude-haiku-5-5", prices); got.OutputUSD == nil || math.Abs(*got.OutputUSD-float64(got.Output)*2.5/1e6) > 1e-9 {
		t.Errorf("haiku: %+v", got)
	}
	// Your prices with the tiers the wrong way round: still the higher.
	backwards := loom.BuiltinPrices()
	backwards.Models["claude-haiku-5-5"] = loom.Price{Input: 1, Output: 5, UpTo: 100000, Above: &loom.Price{Input: 0.1, Output: 0.5}}
	backwards.Yours = []string{"claude-haiku-5-5"}
	if got := loom.MostOf(p, "claude-haiku-5-5", backwards); got.OutputUSD == nil || math.Abs(*got.OutputUSD-float64(got.Output)*5/1e6) > 1e-9 || !got.Yours {
		t.Errorf("backwards tiers: %+v", got)
	}
	// A plan that asks Claude nothing can use nothing, whatever the model.
	echo := must(loom.Compile(ctx, reg, `(pipe (echo "a") echo)`))
	if got := loom.MostOf(echo, "claude-mythos-5-1", prices); len(got.Steps) != 0 || got.Requests != 0 || got.Output != 0 || got.OutputUSD == nil || *got.OutputUSD != 0 || got.Why != "" {
		t.Errorf("no Claude step: %+v", got)
	}
	// Temporal reads "no limit" as "try for ever": then nothing is bounded.
	was := plan.DefaultOptions.MaxAttempts
	plan.DefaultOptions.MaxAttempts = 0
	defer func() { plan.DefaultOptions.MaxAttempts = was }()
	if got := loom.MostOf(p, "", prices); got.OutputUSD != nil || got.Requests != 0 || got.Output != 0 || !strings.Contains(got.Why, "step n0 may be tried any number of times") {
		t.Errorf("no limit on attempts: %+v", got)
	}
}

// TestInv_MostHasNoFigureWithoutAPrice: a worker whose model has no
// price gets no dollar figure for the most its steps can use (null,
// never 0), saying why; the requests and tokens, which are the steps'
// limits and need no price, are still there. With your price for the
// model there is a figure, marked yours. (Roadmap 12.5; as
// TestInv_NoPriceNoDollars.)
func TestInv_MostHasNoFigureWithoutAPrice(t *testing.T) {
	p := must(loom.Compile(ctx, claudeRegistry(t), `(pipe (ask "a") (agent "b"))`))
	m := loom.MostOf(p, "claude-mythos-5-1", loom.BuiltinPrices())
	if m.OutputUSD != nil || m.Why != "no price for claude-mythos-5-1" || m.Requests != 3+3*pirn.MaxTurns || m.Output != int64(m.Requests)*pirn.MaxTokens {
		t.Fatalf("%+v", m)
	}
	b, _ := json.Marshal(m)
	if !strings.Contains(string(b), `"outputUSD":null`) {
		t.Errorf("no price must be null, never 0: %s", b)
	}
	yours := loom.BuiltinPrices()
	yours.Models["claude-mythos-5-1"] = loom.Price{Input: 30, Output: 150}
	yours.Yours = []string{"claude-mythos-5-1"}
	if m := loom.MostOf(p, "claude-mythos-5-1", yours); m.OutputUSD == nil || math.Abs(*m.OutputUSD-float64(m.Output)*150/1e6) > 1e-9 || !m.Yours || m.Why != "" {
		t.Errorf("your price: %+v", m)
	}
}

// TestLaw_MostBoundsEveryRun: "at most" is a bound and a homomorphism.
// most(f ; g) = most(f) + most(g) = most(f ⊗ g) in requests, tokens and
// dollars, and a step that asks Claude nothing is the unit. And whatever
// a run does within its steps' limits (any number of attempts up to
// each step's own, any number of turns up to pirn.MaxTurns, any answer
// up to pirn.MaxTokens), every call counted, as records and the usage
// ledger count them, Claude answers no more requests and writes no more
// tokens than most says, and those tokens cost no more, at either of a
// model's prices. Checked on 300 random programs with three price
// tables. (Soundness law 24; roadmap 12.5.)
func TestLaw_MostBoundsEveryRun(t *testing.T) {
	reg := lawRegistry(t)
	r := rand.New(rand.NewSource(125))
	backwards := loom.BuiltinPrices()
	backwards.Models["claude-haiku-5-5"] = loom.Price{Input: 1, Output: 5, UpTo: 100000, Above: &loom.Price{Input: 0.1, Output: 0.5}}
	tables := []struct {
		model  string
		prices loom.Prices
	}{{"claude-sonnet-5-5", loom.BuiltinPrices()}, {"claude-haiku-5-5", loom.BuiltinPrices()}, {"claude-haiku-5-5", backwards}}
	compile := func(src string) plan.Plan {
		t.Helper()
		p, err := loom.Compile(ctx, reg, src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		return p
	}
	for i := 0; i < 300; i++ {
		tb := tables[i%len(tables)]
		most := func(src string) loom.Most { return loom.MostOf(compile(src), tb.model, tb.prices) }
		f, g := randomProgram(r, 3), randomProgram(r, 3)
		mf, mg := most(f), most(g)
		for _, src := range []string{"(pipe " + f + " " + g + ")", "(par " + f + " " + g + ")"} {
			got := most(src)
			if got.Requests != mf.Requests+mg.Requests || got.Output != mf.Output+mg.Output || math.Abs(*got.OutputUSD-*mf.OutputUSD-*mg.OutputUSD) > 1e-9 || len(got.Steps) != len(mf.Steps)+len(mg.Steps) {
				t.Fatalf("most(%s) = %+v, want most(f) + most(g) = %+v + %+v", src, got, mf, mg)
			}
		}
		if got := most("(pipe " + f + ` (echo "u"))`); got.Requests != mf.Requests || got.Output != mf.Output || *got.OutputUSD != *mf.OutputUSD {
			t.Fatalf("unit: most(f ; echo) = %+v, most(f) = %+v", got, mf)
		}

		// A run within the limits, every attempt's calls counted.
		p := compile(f)
		var u loom.Usage
		requests := 0
		for _, s := range mf.Steps {
			for attempt := 1 + r.Intn(s.Attempts); attempt > 0; attempt-- {
				turns := 1 + r.Intn(s.Turns)
				var out int64
				for turn := 0; turn < turns; turn++ {
					out += int64(r.Intn(pirn.MaxTokens + 1))
				}
				if r.Intn(4) == 0 {
					turns, out = s.Turns, int64(s.Turns)*pirn.MaxTokens // all of it
				}
				requests += turns
				// Only what Claude wrote: what it read has no limit of the step's.
				u = u.Add(loom.Usage{Steps: []loom.StepUsage{{Node: s.Node, Kind: s.Kind, Model: tb.model, Tokens: loom.Tokens{Output: out}, Requests: turns}}})
			}
		}
		if len(mf.Steps) != len(loom.UsageOf(p, fakeRun(p)).Steps) {
			t.Fatalf("%s: most has %d Claude steps, its usage %d", f, len(mf.Steps), len(loom.UsageOf(p, fakeRun(p)).Steps))
		}
		if requests > mf.Requests || u.Total().Output > mf.Output {
			t.Fatalf("%s: a run within its limits made %d requests and wrote %d tokens, over the most, %d and %d", f, requests, u.Total().Output, mf.Requests, mf.Output)
		}
		// At either of the model's prices: every answer below the size
		// its price changes at, or every one above.
		for _, tier := range []string{"below", "above"} {
			price := tb.prices.Models[tb.model]
			if tier == "above" && price.Above != nil {
				price = *price.Above
			}
			if usd := float64(u.Total().Output) * price.Output / 1e6; usd > *mf.OutputUSD+1e-9 {
				t.Fatalf("%s: what a run wrote costs $%f %s, over the most, $%f", f, usd, tier, *mf.OutputUSD)
			}
		}
	}
	if m := loom.MostOf(compile(`(echo "unit")`), "", loom.BuiltinPrices()); m.Requests != 0 || m.Output != 0 || *m.OutputUSD != 0 {
		t.Fatalf("echo can use %+v", m)
	}
}
