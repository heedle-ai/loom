package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heedle-ai/draft"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
	"github.com/heedle-ai/warp"
)

// dollarLinesAreMarked fails for every line of out with a dollar figure
// that says neither "at most" nor "est.".
func dollarLinesAreMarked(t *testing.T, out string) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "$") && !strings.Contains(line, "at most") && !strings.Contains(line, "est.") {
			t.Errorf("a dollar figure that says neither \"at most\" nor \"est.\": %q", line)
		}
	}
}

// TestInv_AskPrintsTheEstimate: heedle ask prints, under a proposal,
// what its program may use before it runs: "at most", from its steps'
// limits, saying it bounds what Claude writes and not the whole cost;
// and "usually", the medians of its last runs with the time a run takes
// and step by step, or that there is nothing to go on yet. Every line
// with a dollar figure says "at most" or "est.", a bound is rounded up,
// and a model with no price gets no dollar figure at all. A proposal
// from a worker that gave no estimate prints none. (Roadmap 12.5.)
func TestInv_AskPrintsTheEstimate(t *testing.T) {
	pl := plan.Plan{Nodes: []plan.Node{{ID: "n0", Activity: "Ask"}, {ID: "n1", Activity: "Agent", Requires: []plan.NodeID{"n0"}}}}
	usd := func(v float64) *float64 { return &v }
	ms := func(v int64) *int64 { return &v }
	most := loom.Most{Model: "claude-sonnet-5-5", Requests: 93, Output: 380928, OutputUSD: usd(3.80928), AsOf: "2026-11-05", Source: "https://platform.claude.com/docs/en/about-claude/pricing",
		Steps: []loom.StepMost{{Node: "n0", Kind: "ask", Attempts: 3, Turns: 1, Requests: 3, Output: 12288}, {Node: "n1", Kind: "agent", Attempts: 3, Turns: 30, Requests: 90, Output: 368640}}}
	from, to := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	usual := &loom.Usual{Runs: 12, Counted: 11, From: from, To: to, Tokens: &loom.Tokens{Input: 33000, Output: 3300}, USD: usd(0.099), Replayed: 2, AsOf: "2026-11-05",
		Steps: []loom.StepUsual{{Node: "n0", Kind: "ask", Tokens: &loom.Tokens{Input: 3000, Output: 300}, USD: usd(0.009), Ms: ms(2100)},
			{Node: "n1", Kind: "agent", Tokens: &loom.Tokens{Input: 30000, Output: 3000}, USD: usd(0.09), Ms: ms(80000), Replayed: 2}, {Node: "n2", Ms: ms(40)}, {Node: "n3"}},
		Time: &loom.UsualTime{Runs: 3, Ms: 82100, Path: []string{"n0", "n1"}}}
	var out bytes.Buffer
	printProposal(&out, loom.Proposal{Summary: "The news, tidied.", Program: "(pipe (ask \"news\") (agent \"tidy\"))\n", Plan: &pl, Estimate: &loom.Estimate{Most: most, Usual: usual}})
	got := out.String()
	for _, want := range []string{
		"At most: 93 requests to Claude, which can write 380,928 tokens: at most $3.81 of claude-sonnet-5-5 output.",
		"What Claude reads has no limit of the program's, so this is not a limit on the whole cost.",
		"Usually (the median of its last 12 runs, 2026-11-20 to 2026-12-04): 33,000 tokens in and 3,300 out, $0.10 est. a run.",
		"1 run left out: a step with no counts.",
		"It takes about 1 min 22 s (est.): the slowest step of each layer, n0 then n1, at its median time, from the 3 runs Temporal still has.",
		"In 2 runs an act step replayed its form without Claude.",
		"n0  ask  3,000 in, 300 out, $0.01 est.  2.1 s",
		"n1  agent  30,000 in, 3,000 out, $0.09 est.  1 min 20 s  replayed in 2",
		"n2  -  40 ms",
		"Prices as of 2026-11-05, https://platform.claude.com/docs/en/about-claude/pricing; heedle never sees your bill.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "n3") {
		t.Errorf("a step with nothing to say has a line:\n%s", got)
	}
	dollarLinesAreMarked(t, got)
	// The wiki shows exactly these lines.
	wiki, err := os.ReadFile("../docs/wiki/How-It-Works.md")
	if err != nil {
		t.Fatal(err)
	}
	if shown := strings.Join(EstimateLines(loom.Estimate{Most: most, Usual: usual}), "\n"); !strings.Contains(string(wiki), "```text\n"+shown+"\n```") {
		t.Errorf("the wiki's How-It-Works doesn't show what loom ask prints:\n%s", shown)
	}

	// No price, no runs, no times: no dollar figure anywhere.
	out.Reset()
	bare := loom.Most{Model: "claude-mythos-5-1", Requests: 3, Output: 12288, Why: "no price for claude-mythos-5-1", AsOf: "2026-11-05", Source: "s"}
	printProposal(&out, loom.Proposal{Summary: "s", Program: "(ask \"news\")\n", Plan: &pl, Estimate: &loom.Estimate{Most: bare}})
	if got := out.String(); strings.Contains(got, "$") || !strings.Contains(got, "At most: 3 requests to Claude, which can write 12,288 tokens. No dollar figure: no price for claude-mythos-5-1.") ||
		!strings.Contains(got, "Usually: nothing to go on yet. No run of this program is recorded on this history.") {
		t.Errorf("no price, no runs:\n%s", got)
	}
	out.Reset()
	unpriced := *usual
	unpriced.USD, unpriced.Why, unpriced.Time, unpriced.NoTime = nil, "2 of these runs have a step with no estimate (no price for claude-mythos-5-1)", nil, "records hold no times, and Temporal no longer has these runs"
	unpriced.Steps = []loom.StepUsual{{Node: "n0", Kind: "ask", Tokens: &loom.Tokens{Input: 3000, Output: 300}}, {Node: "n1", Kind: "agent"}}
	printProposal(&out, loom.Proposal{Summary: "s", Program: "(ask \"news\")\n", Plan: &pl, Estimate: &loom.Estimate{Most: bare, Usual: &unpriced}})
	got = out.String()
	for _, want := range []string{"33,000 tokens in and 3,300 out; no estimate: 2 of these runs have a step with no estimate (no price for claude-mythos-5-1).",
		"No time: records hold no times, and Temporal no longer has these runs.", "n0  ask  3,000 in, 300 out, no estimate", "n1  agent  no counts"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "$") {
		t.Errorf("a dollar figure with no price:\n%s", got)
	}
	// A bound is rounded up to the cent, never under; one that can't be
	// read says why; nothing asked of Claude says so.
	for want, e := range map[string]loom.Estimate{
		"at most $0.02 of claude-sonnet-5-5 output (your price).":                                         {Most: loom.Most{Model: "claude-sonnet-5-5", Requests: 1, Output: 4096, OutputUSD: usd(0.010001), Yours: true}},
		"Usually: can't be read: the store can't be read":                                                 {Most: most, Problem: "the store can't be read"},
		"At most: nothing. It asks Claude nothing.":                                                       {Most: loom.Most{Model: "m", OutputUSD: usd(0)}},
		"At most: no limit: step n0 may be tried any number of times, so nothing bounds what it can use.": {Most: loom.Most{Model: "m", Why: "step n0 may be tried any number of times, so nothing bounds what it can use"}},
	} {
		if got := strings.Join(EstimateLines(e), "\n"); !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	// No estimate from the worker: nothing printed about one.
	out.Reset()
	printProposal(&out, loom.Proposal{Summary: "s", Program: "(ask \"news\")\n", Plan: &pl})
	if strings.Contains(out.String(), "At most") || strings.Contains(out.String(), "Usually") {
		t.Errorf("an estimate nobody gave:\n%s", out.String())
	}
}

// TestInv_TheWorkerEstimates: loom worker's front door estimates each
// proposal from its own store, model and prices, with Temporal's times,
// and heedle ask names the history it would run on. (Roadmap 12.5.)
func TestInv_TheWorkerEstimates(t *testing.T) {
	src, err := os.ReadFile("cli.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"writer.Estimate = loom.Estimator{Records: s, Times: loom.TemporalTimes{Client: c}, Model: *askModel, PricesFile: *pricesFile}.Estimate",
		"TimeZone: localZone(), Ref: *ref})",
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("cli.go has no %q", want)
		}
	}
}

// TestInv_CostsSayWhereTheMonthIsHeading: after the month's table, heedle
// costs says where each schedule with a budget is heading: what it has
// used so far, its runs recorded and still due, and the month's end at
// this month's median run, over or within its budget, every dollar
// figure an estimate. A schedule that can't be projected says why, with
// no made-up figure; one with no budget isn't listed. It is only for the
// month now is in; and when Temporal, which has the schedules and their
// budgets, can't be asked, it says so and the costs stand. (Roadmap
// 12.5.)
func TestInv_CostsSayWhereTheMonthIsHeading(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "store.git")
	s, err := warp.Init(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	reg := draft.DefaultRegistry()
	reg.MustRegister(pirn.BuiltinSpec())
	src := `(ask "news")`
	p, err := loom.Compile(ctx, reg, src)
	if err != nil {
		t.Fatal(err)
	}
	record := func(schedule, model, run string, day int) {
		b, _ := json.Marshal(pirn.Answer{Pirn: 1, Model: model, InputTokens: 10000, OutputTokens: 1000})
		if _, err := (&loom.Recorder{Store: s}).Record(ctx, loom.RecordInput{Program: src, Plan: p, Result: plan.Result{Outputs: map[string]string{"n0": string(b)}},
			Ref: loom.DefaultRef, WorkflowID: "wf-" + run, RunID: run, At: time.Date(2026, 12, day, 9, 0, 5, 0, time.UTC), Schedule: schedule}); err != nil {
			t.Fatal(err)
		}
	}
	for d := 1; d <= 4; d++ {
		record("news", "claude-sonnet-5-5", fmt.Sprint("n", d), d)
	}
	record("digest", "claude-sonnet-5-5", "d1", 2)
	record("odd", "claude-mythos-5-1", "o1", 3)
	record("free", "claude-sonnet-5-5", "f1", 3)
	daily := func(name string, usd float64) loom.Schedule {
		sc := loom.Schedule{Name: name, Ref: loom.DefaultRef, Spec: loom.ScheduleSpec{Cron: "0 9 * * *"}}
		if usd > 0 {
			sc.Budget = &loom.Budget{USD: usd}
		}
		return sc
	}
	lisbon := daily("digest", 5)
	lisbon.Spec = loom.ScheduleSpec{Cron: "0 9 * * 1", TimeZone: "Europe/Lisbon"}
	was := listSchedules
	defer func() { listSchedules = was }()
	var asked []string
	listSchedules = func(_ context.Context, address, queue string) ([]loom.Schedule, error) {
		asked = append(asked, address+" "+queue)
		return []loom.Schedule{daily("news", 0.50), lisbon, daily("odd", 1), daily("free", 0), daily("idle", 2)}, nil
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	if err := heading(ctx, &out, dir, "", "", "", "temporal:7233", "loom", now); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"where the month is heading, for each schedule with a budget (each in its own time zone):",
		"  news: $0.12 est. so far in December 2026 (UTC), 4 runs recorded; 27 runs still due; at this month's median of $0.03 est. a run, the month would end near $0.93 est.: over its $0.50 budget",
		"  digest: $0.03 est. so far in December 2026 (Europe/Lisbon), 1 run recorded; 4 runs still due; at this month's median of $0.03 est. a run, the month would end near $0.15 est.: within its $5.00 budget",
		"  odd: no estimate so far in December 2026 (UTC), 1 run recorded; no projection: 1 of its steps this month have no estimate (step n0: no price for claude-mythos-5-1); budget $1.00",
		"  idle: $0.00 est. so far in December 2026 (UTC), 0 runs recorded; no projection: no run of it is recorded this month yet, so there is nothing to project from; budget $2.00",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	// The wiki shows exactly these lines.
	if wiki, err := os.ReadFile("../docs/wiki/How-It-Works.md"); err != nil || !strings.Contains(string(wiki), "```text\n"+got+"```") {
		t.Errorf("the wiki's How-It-Works doesn't show what loom costs prints (%v):\n%s", err, got)
	}
	if strings.Contains(got, "free") || len(asked) != 1 || asked[0] != "temporal:7233 loom" {
		t.Errorf("a schedule with no budget, or Temporal asked %v:\n%s", asked, got)
	}
	// Every dollar figure is an estimate, or the budget, which says so.
	for _, line := range strings.Split(got, "\n") {
		for i := strings.Index(line, "$"); i >= 0 && i < len(line); {
			after := line[i:min(len(line), i+14)]
			if !strings.Contains(after, "est.") && !strings.Contains(after, "budget") && !strings.HasSuffix(line[:i], "budget ") {
				t.Errorf("a dollar figure that is neither an estimate nor the budget: %q", line)
			}
			next := strings.Index(line[i+1:], "$")
			if next < 0 {
				break
			}
			i += 1 + next
		}
	}
	// A paused schedule, and one at the end of its month.
	paused := daily("news", 0.50)
	paused.Paused = true
	for want, f := range map[string]loom.Forecast{
		"news: $0.12 est. so far in December 2026 (UTC), 4 runs recorded; paused, so no run is due: within its $0.50 budget":        must(loom.ForecastOf(ctx, s, paused, loom.BuiltinPrices(), now)),
		"news: $0.12 est. so far in December 2026 (UTC), 4 runs recorded; no run still due this month: within its $0.50 budget":     must(loom.ForecastOf(ctx, s, daily("news", 0.50), loom.BuiltinPrices(), time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))),
		"tidy: at most $0.11 est. so far in December 2026 (UTC), 2 runs recorded; no projection: can only be bounded; budget $0.05": {Schedule: "tidy", Month: "2026-12", Zone: "UTC", Budget: 0.05, Spent: ptr(0.1001), SpentAtMost: true, Runs: 2, Why: "can only be bounded"},
	} {
		if got := ForecastLine(f); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	// Another month than now's has no heading; this month's has, in the zone asked for.
	out.Reset()
	if err := heading(ctx, &out, dir, "2026-11", "", "", "temporal:7233", "loom", now); err != nil || out.Len() != 0 || len(asked) != 1 {
		t.Errorf("November, asked in December: %v %q, Temporal asked %d times", err, out.String(), len(asked))
	}
	if err := heading(ctx, &out, dir, "2026-12", "Asia/Tokyo", "", "temporal:7233", "loom", now); err != nil || !strings.Contains(out.String(), "news: $0.12 est. so far") {
		t.Errorf("this month, named: %v %q", err, out.String())
	}
	// Temporal can't be asked: said, and no error; the costs stand.
	listSchedules = func(context.Context, string, string) ([]loom.Schedule, error) {
		return nil, errors.New("connection refused")
	}
	out.Reset()
	if err := heading(ctx, &out, dir, "", "", "", "temporal:7233", "loom", now); err != nil ||
		out.String() != "where the month is heading: schedules and their budgets are Temporal's, which can't be asked at temporal:7233 now\n" {
		t.Errorf("Temporal down: %v %q", err, out.String())
	}
	// The command itself still prints the month's costs then.
	out.Reset()
	if err := run(ctx, []string{"costs", "-store", dir, "-month", now.Format("2006-01"), "-address", "temporal:7233"}, &out); err != nil || !strings.Contains(out.String(), "news") {
		t.Errorf("costs: %v\n%s", err, out.String())
	}
	if src, err := os.ReadFile("cli.go"); err != nil || !strings.Contains(string(src), "return heading(ctx, out, *store, *month, *tz, *pricesFile, *address, *queue, now)") {
		t.Errorf("loom costs doesn't say where the month is heading (%v)", err)
	}
}

func ptr(v float64) *float64 { return &v }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
