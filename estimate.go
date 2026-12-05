package loom

import (
	"fmt"
	"math"
	"slices"

	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
)

// Know before you run (roadmap 12.5): what a program may use of Claude,
// said before it runs. Most is the most its Claude steps can use, from
// their own limits and the worker's prices; it needs no run. Plain
// arithmetic on what the plan and the price table say: nothing is asked
// of Anthropic, and nothing is learned or fitted.

// Most is the most a plan's Claude steps can use, from their own limits:
// how often Temporal may try each step (its MaxAttempts), how many
// requests one try may make (one for an ask; pirn.MaxTurns for an agent,
// act or skill step), and how many tokens Claude may write in answer to
// each (pirn.MaxTokens).
//
// What Claude reads has no limit of the step's own: a request may be as
// long as its model takes, which neither the plan nor the price table
// says. So only what Claude writes is bounded here, and OutputUSD bounds
// the cost of that part alone, at the worker's model's output price (the
// higher of the two, for a model priced by prompt size). It is never the
// whole cost of a run, and it is shown only as "at most", never as an
// estimate. A model with no price has no figure: Why says so.
type Most struct {
	Model string     `json:"model"` // the worker's model, which every Claude step asks
	Steps []StepMost `json:"steps"` // each Claude step, in plan order
	// Requests is how many requests to Claude all steps may make, every
	// attempt counted, and Output how many tokens Claude may write in
	// answer to them.
	Requests int   `json:"requests"`
	Output   int64 `json:"outputTokens"`
	// OutputUSD is the most Output can cost; nil if that can't be said.
	OutputUSD *float64 `json:"outputUSD"`
	Why       string   `json:"why,omitempty"`   // why there is no figure
	Yours     bool     `json:"yours,omitempty"` // the price is from your prices file
	AsOf      string   `json:"asOf"`
	Source    string   `json:"source"`
}

// StepMost is one Claude step's limits: Attempts times Turns requests,
// each answered with at most pirn.MaxTokens tokens.
type StepMost struct {
	Node     string `json:"node"`
	Kind     string `json:"kind"`     // ask, agent, act or skill
	Attempts int    `json:"attempts"` // how often Temporal may try the step
	Turns    int    `json:"turns"`    // requests one try may make
	Requests int    `json:"requests"`
	Output   int64  `json:"outputTokens"`
}

// MostOf is the most p's Claude steps can use on a worker whose steps ask
// model (pirn's default if empty), priced with prices. It is a pure
// function of the plan, the model and the price table; a plan with no
// Claude step can use nothing, whatever the model.
func MostOf(p plan.Plan, model string, prices Prices) Most {
	if model == "" {
		model = pirn.DefaultModel
	}
	m := Most{Model: model, Steps: []StepMost{}, AsOf: prices.AsOf, Source: prices.Source}
	for _, n := range p.Nodes {
		kind, ok := claudeKinds[n.Activity]
		if !ok {
			continue
		}
		s := StepMost{Node: string(n.ID), Kind: kind, Attempts: int(p.OptionsFor(n).MaxAttempts), Turns: 1}
		if kind != "ask" {
			s.Turns = pirn.MaxTurns
		}
		if s.Attempts < 1 {
			// Temporal reads no limit as "try for ever": nothing bounds it.
			return Most{Model: model, Steps: []StepMost{}, AsOf: prices.AsOf, Source: prices.Source,
				Why: fmt.Sprintf("step %s may be tried any number of times, so nothing bounds what it can use", n.ID)}
		}
		s.Requests = s.Attempts * s.Turns
		s.Output = int64(s.Requests) * pirn.MaxTokens
		m.Steps = append(m.Steps, s)
		m.Requests += s.Requests
		m.Output += s.Output
	}
	price, priced := prices.Models[model]
	switch {
	case len(m.Steps) == 0:
		zero := 0.0
		m.OutputUSD = &zero // it asks Claude nothing
	case !priced:
		m.Why = "no price for " + model
	default:
		// Every request at the higher of the model's two prices,
		// whichever your prices file made higher, as Cost bounds a step
		// priced by prompt size.
		out := price.Output
		if price.Above != nil {
			out = math.Max(out, price.Above.Output)
		}
		usd := float64(m.Output) * out / 1e6
		m.OutputUSD = &usd
		m.Yours = slices.Contains(prices.Yours, model)
	}
	return m
}
