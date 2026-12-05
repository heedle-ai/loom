package loom_test

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/mocks"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
	"github.com/heedle-ai/warp"
)

// TestInv_RunsDueAreTheSchedulesOwnTimes: the runs a schedule still has
// are counted from its own times: a cron expression's, in its own time
// zone, strictly after now and before the end, each field read as
// Temporal's schedules read it (a day of the month and a day of the week
// both required, 7 a Sunday, N/STEP from N on), a time the clocks skip
// not counted and one they repeat counted once; an interval's on from
// its next run as Temporal lists it. A schedule whose times can't be
// counted is an error, never a guess. (Roadmap 12.5.)
func TestInv_RunsDueAreTheSchedulesOwnTimes(t *testing.T) {
	lisbon, _ := time.LoadLocation("Europe/Lisbon")
	ny, _ := time.LoadLocation("America/New_York")
	utc := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, time.UTC) }
	jan := utc(2027, 1, 1, 0, 0)
	for _, tc := range []struct {
		name     string
		spec     loom.ScheduleSpec
		next     []time.Time
		now, end time.Time
		want     int
	}{
		// Saturday 5 December 2026: the weekdays left are 7-11, 14-18, 21-25 and 28-31.
		{"weekdays at 9 in Lisbon", loom.ScheduleSpec{Cron: "0 9 * * 1-5", TimeZone: "Europe/Lisbon"}, nil, utc(2026, 12, 5, 19, 0), time.Date(2027, 1, 1, 0, 0, 0, 0, lisbon), 19},
		{"every day at 9, none yet today", loom.ScheduleSpec{Cron: "0 9 * * *"}, nil, utc(2026, 12, 10, 8, 59), jan, 22},
		{"a time that is now isn't still due", loom.ScheduleSpec{Cron: "0 9 * * *"}, nil, utc(2026, 12, 10, 9, 0), jan, 21},
		{"a time at the end is next month's", loom.ScheduleSpec{Cron: "0 0 * * *"}, nil, utc(2026, 12, 30, 12, 0), jan, 1},
		{"every quarter of an hour", loom.ScheduleSpec{Cron: "*/15 * * * *"}, nil, utc(2026, 12, 31, 22, 7), jan, 7},
		{"N/STEP runs from N on: 3:05, 3:30, 3:55", loom.ScheduleSpec{Cron: "5/25 3 * * *"}, nil, utc(2026, 12, 30, 0, 0), jan, 6},
		{"lists and ranges", loom.ScheduleSpec{Cron: "0,30 8-10 * * *"}, nil, utc(2026, 12, 31, 8, 15), jan, 5},
		// The 13th and a Friday: both, as Temporal reads it. December's 13th is a Sunday.
		{"Friday the 13th, in a month without one", loom.ScheduleSpec{Cron: "0 12 13 * 5"}, nil, utc(2026, 12, 1, 0, 0), jan, 0},
		{"Friday the 13th, in November 2026", loom.ScheduleSpec{Cron: "0 12 13 * 5"}, nil, utc(2026, 11, 1, 0, 0), utc(2026, 12, 1, 0, 0), 1},
		{"7 is Sunday", loom.ScheduleSpec{Cron: "0 0 * * 7"}, nil, utc(2026, 12, 5, 12, 0), jan, 4},
		{"0 is Sunday too", loom.ScheduleSpec{Cron: "0 0 * * 0"}, nil, utc(2026, 12, 5, 12, 0), jan, 4},
		{"only in the months it names", loom.ScheduleSpec{Cron: "0 9 * 1 *"}, nil, utc(2026, 12, 5, 12, 0), jan, 0},
		// New York's clocks skip 2:30 on 8 March 2026 and repeat 1:30 on 1 November.
		{"a time the clocks skip", loom.ScheduleSpec{Cron: "30 2 * * *", TimeZone: "America/New_York"}, nil, time.Date(2026, 3, 7, 12, 0, 0, 0, ny), time.Date(2026, 3, 9, 12, 0, 0, 0, ny), 1},
		{"a time the clocks repeat", loom.ScheduleSpec{Cron: "30 1 * * *", TimeZone: "America/New_York"}, nil, time.Date(2026, 10, 31, 12, 0, 0, 0, ny), time.Date(2026, 11, 2, 12, 0, 0, 0, ny), 2},
		// An interval, on from its next run: +3h, +27h, +51h.
		{"every day, on from its next run", loom.ScheduleSpec{Every: 24 * time.Hour}, []time.Time{utc(2026, 12, 28, 15, 0)}, utc(2026, 12, 28, 12, 0), utc(2026, 12, 31, 13, 0), 3},
		{"a next run that has passed is counted on from", loom.ScheduleSpec{Every: 24 * time.Hour}, []time.Time{utc(2026, 12, 20, 15, 0)}, utc(2026, 12, 28, 12, 0), utc(2026, 12, 31, 13, 0), 3},
		{"its next run is next month's", loom.ScheduleSpec{Every: 168 * time.Hour}, []time.Time{utc(2027, 1, 2, 0, 0)}, utc(2026, 12, 28, 12, 0), jan, 0},
		{"every hour to the end", loom.ScheduleSpec{Every: time.Hour}, []time.Time{utc(2026, 12, 31, 20, 30)}, utc(2026, 12, 31, 20, 0), jan, 4},
	} {
		got, err := loom.RunsDue(tc.spec, tc.next, tc.now, tc.end)
		if err != nil || got != tc.want {
			t.Errorf("%s: %d (%v), want %d", tc.name, got, err, tc.want)
		}
	}
	for name, tc := range map[string]struct {
		spec     loom.ScheduleSpec
		next     []time.Time
		now, end time.Time
	}{
		"an interval with no next run known": {loom.ScheduleSpec{Every: time.Hour}, nil, utc(2026, 12, 5, 0, 0), jan},
		"no times at all":                    {loom.ScheduleSpec{}, nil, utc(2026, 12, 5, 0, 0), jan},
		"a cron that isn't one":              {loom.ScheduleSpec{Cron: "@daily"}, nil, utc(2026, 12, 5, 0, 0), jan},
		"a time zone that isn't one":         {loom.ScheduleSpec{Cron: "0 9 * * *", TimeZone: "Mars/Olympus"}, nil, utc(2026, 12, 5, 0, 0), jan},
		"further than a month":               {loom.ScheduleSpec{Cron: "0 9 * * *"}, nil, utc(2026, 10, 5, 0, 0), jan},
	} {
		if n, err := loom.RunsDue(tc.spec, tc.next, tc.now, tc.end); err == nil || n != 0 {
			t.Errorf("%s: %d, and no error", name, n)
		}
	}
}

// recordScheduled records a run schedule started at at, whose ask step
// answered out.
func recordScheduled(t *testing.T, s *warp.Store, schedule, run string, at time.Time, out pirn.Answer) {
	t.Helper()
	src := `(pipe (ask "the news") echo)`
	p := must(loom.Compile(ctx, claudeRegistry(t), src))
	if _, err := (&loom.Recorder{Store: s}).Record(ctx, loom.RecordInput{Program: src, Plan: p, Result: plan.Result{Outputs: map[string]string{"n0": jsonOf(out), "n1": "news"}},
		Ref: loom.DefaultRef, WorkflowID: "loom-news-" + run, RunID: run, At: at, Schedule: schedule}); err != nil {
		t.Fatal(err)
	}
}

// daily is a schedule that runs every day at 9:00 UTC, with a budget.
func daily(name string, usd float64) loom.Schedule {
	return loom.Schedule{Name: name, Ref: loom.DefaultRef, Spec: loom.ScheduleSpec{Cron: "0 9 * * *"}, Budget: &loom.Budget{USD: usd}}
}

func near(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-9 }

// TestInv_ForecastIsSpentPlusDueAtTheMedian: where a schedule's month is
// heading is what it has used this month, as its budget counts it (its
// records and its calls no record holds), plus the runs still due this
// month by its own times, each at this month's median run: all three
// given, the projection an estimate, over or within the budget. The
// month is the schedule's own time zone's. A paused schedule has no run
// due; one with no run recorded this month has nothing to project from,
// and says so. (Roadmap 12.5.)
func TestInv_ForecastIsSpentPlusDueAtTheMedian(t *testing.T) {
	s := newStore(t)
	prices := loom.BuiltinPrices()
	// Ten runs, 1 to 10 December, at 3, 3, 3, 3, 3, 3, 3, 6, 6 and 9 cents: the median is 3.
	for i := 0; i < 10; i++ {
		out := threeCents
		if i >= 7 {
			out.InputTokens *= 2
			out.OutputTokens *= 2
		}
		if i == 9 {
			out.InputTokens, out.OutputTokens = 30000, 3000
		}
		recordScheduled(t, s, "news", fmt.Sprint("r", i), time.Date(2026, 12, 1+i, 9, 0, 5, 0, time.UTC), out)
	}
	// And last month's, another schedule's, and one by hand: not this month's of news.
	recordScheduled(t, s, "news", "nov", time.Date(2026, 11, 30, 9, 0, 5, 0, time.UTC), threeCents)
	recordScheduled(t, s, "digest", "d0", time.Date(2026, 12, 3, 9, 0, 5, 0, time.UTC), threeCents)
	recordScheduled(t, s, "", "hand", time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), threeCents)
	// A run of news that failed, with no record: the ledger has its call (one cent and a half).
	failedAt := time.Date(2026, 12, 4, 9, 0, 1, 0, time.UTC)
	for _, e := range []loom.LedgerEntry{
		{Kind: loom.LedgerRun, At: failedAt, Workflow: "loom-news-failed", Run: "f", Schedule: "news"},
		{Kind: loom.LedgerAttempt, At: failedAt, Workflow: "loom-news-failed/plan", Run: "fp", Activity: "1", Node: "n0", Step: "ask", Attempt: 1, Failed: true, Schedule: "news",
			Calls: []pirn.Call{{Model: "claude-sonnet-5-5", Input: 5000, Output: 500}}},
	} {
		if err := loom.WriteLedger(ctx, s, e); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	f, err := loom.ForecastOf(ctx, s, daily("news", 0.50), prices, now)
	if err != nil {
		t.Fatal(err)
	}
	// 7×3 + 2×6 + 9 cents recorded, 1.5 in the ledger; 21 runs due, 11 to 31 December.
	spent := 0.21 + 0.12 + 0.09 + 0.015
	if f.Schedule != "news" || f.Month != "2026-12" || f.Zone != "UTC" || f.Budget != 0.50 || !near(f.Spent, spent) || f.SpentAtMost || f.Runs != 10 || !near(f.PerRun, 0.03) ||
		f.Due != 21 || !near(f.Projected, spent+21*0.03) || !f.Over || f.Why != "" {
		t.Fatalf("forecast %s", jsonOf(f))
	}
	if f, _ := loom.ForecastOf(ctx, s, daily("news", 2), prices, now); !near(f.Projected, spent+21*0.03) || f.Over {
		t.Errorf("a $2 budget: %s", jsonOf(f))
	}
	// Paused: no run is due, so the month ends where it is.
	paused := daily("news", 0.50)
	paused.Paused = true
	if f, _ := loom.ForecastOf(ctx, s, paused, prices, now); f.Due != 0 || !f.Paused || !near(f.Projected, spent) || f.Over {
		t.Errorf("paused: %s", jsonOf(f))
	}
	// In New York it is still November on 1 December at 02:00 UTC: one run
	// (the 30th's) spent this month, and a day's run still due.
	ny := daily("news", 0.50)
	ny.Spec.TimeZone = "America/New_York"
	if f, _ := loom.ForecastOf(ctx, s, ny, prices, time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)); f.Month != "2026-11" || f.Zone != "America/New_York" || f.Runs != 1 || !near(f.Spent, 0.03) || f.Due != 0 {
		t.Errorf("New York's November: %s", jsonOf(f))
	}
	// No run recorded this month: nothing to project from.
	if f, _ := loom.ForecastOf(ctx, s, daily("weekly", 1), prices, now); f.Projected != nil || f.Over || f.Runs != 0 || !near(f.Spent, 0) || f.Due != 21 ||
		f.Why != "no run of it is recorded this month yet, so there is nothing to project from" {
		t.Errorf("no runs yet: %s", jsonOf(f))
	}
	// An interval with no next run known can't be counted.
	hourly := loom.Schedule{Name: "news", Ref: loom.DefaultRef, Spec: loom.ScheduleSpec{Every: time.Hour}, Budget: &loom.Budget{USD: 0.5}}
	if f, _ := loom.ForecastOf(ctx, s, hourly, prices, now); f.Projected != nil || !strings.Contains(f.Why, "its runs still due can't be counted: its next run isn't known") {
		t.Errorf("no next run: %s", jsonOf(f))
	}
	// Only schedules with a budget have a forecast.
	fs, err := loom.Forecasts(ctx, s, []loom.Schedule{daily("news", 0.50), {Name: "free", Spec: loom.ScheduleSpec{Cron: "0 9 * * *"}}, daily("digest", 5)}, prices, now)
	if err != nil || len(fs) != 2 || fs[0].Schedule != "news" || fs[1].Schedule != "digest" || fs[1].Runs != 1 {
		t.Errorf("forecasts %s %v", jsonOf(fs), err)
	}
}

// TestInv_ForecastsHaveNoFigureWithoutAPrice: a schedule whose month has
// a step with no price, or no counts, has no spend and no projection
// (null, never 0), saying why as its budget's note would; one whose
// month has a step that can only be bounded has its spend as that bound,
// marked so, and no projection, since a bound isn't an estimate. Neither
// is told as heading over. (Roadmap 12.5; as TestInv_NoPriceNoDollars.)
func TestInv_ForecastsHaveNoFigureWithoutAPrice(t *testing.T) {
	prices := loom.BuiltinPrices()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := newStore(t)
	recordScheduled(t, s, "news", "r0", time.Date(2026, 12, 1, 9, 0, 5, 0, time.UTC), threeCents)
	recordScheduled(t, s, "news", "r1", time.Date(2026, 12, 2, 9, 0, 5, 0, time.UTC), pirn.Answer{Pirn: 1, Model: "claude-mythos-5-1", Text: "x", InputTokens: 9000, OutputTokens: 700})
	f, err := loom.ForecastOf(ctx, s, daily("news", 0.01), prices, now)
	if err != nil || f.Spent != nil || f.Projected != nil || f.PerRun != nil || f.Over || !strings.Contains(f.Why, "1 of its steps this month have no estimate (step n0: no price for claude-mythos-5-1)") {
		t.Fatalf("no price: %s %v", jsonOf(f), err)
	}
	if b := jsonOf(f); !strings.Contains(b, `"spent":null`) || !strings.Contains(b, `"projected":null`) {
		t.Errorf("no price must be null, never 0: %s", b)
	}
	if n, ok := f.Notice(); ok {
		t.Errorf("told of a projection there isn't: %+v", n)
	}
	// A Haiku 5.5 agent step of several requests past 100,000 tokens: at most $0.10.
	bounded := newStore(t)
	src := `(agent "tidy")`
	haiku := jsonOf(pirn.AgentResult{Answer: pirn.Answer{Pirn: 1, Model: "claude-haiku-5-5", Text: "x", InputTokens: 150000, OutputTokens: 10000}, Agent: 1, Turns: 9})
	if _, err := (&loom.Recorder{Store: bounded}).Record(ctx, loom.RecordInput{Program: src, Plan: must(loom.Compile(ctx, claudeRegistry(t), src)), Result: plan.Result{Outputs: map[string]string{"n0": haiku}},
		Ref: loom.DefaultRef, WorkflowID: "loom-tidy-1", RunID: "t1", At: time.Date(2026, 12, 1, 9, 0, 5, 0, time.UTC), Schedule: "tidy"}); err != nil {
		t.Fatal(err)
	}
	f, err = loom.ForecastOf(ctx, bounded, daily("tidy", 0.05), prices, now)
	if err != nil || !near(f.Spent, 0.10) || !f.SpentAtMost || f.Projected != nil || f.Over || !strings.Contains(f.Why, "can only be bounded") {
		t.Errorf("bounded: %s %v", jsonOf(f), err)
	}
	if _, ok := f.Notice(); ok {
		t.Error("told of a projection from a bound")
	}
}

// TestInv_ProjectionsNeverChangeBudgets: a forecast decides nothing. A
// schedule heading far over its budget still runs while what it has used
// is under it, and is paused exactly when what it has used reaches it,
// as before; working out a forecast, and its notice, asks nothing of the
// schedule, pauses nothing and moves no ref. The forecast's spend is the
// budget check's own sum: it is at or over the budget exactly when the
// check pauses. And the budget check's code doesn't know forecasts
// exist. (Roadmap 12.5 guard: budgets are still checked before each
// run, from records and the ledger only.)
func TestInv_ProjectionsNeverChangeBudgets(t *testing.T) {
	s := newStore(t)
	sc := &schedules{budget: map[string]loom.ScheduleBudget{"news": {Budget: loom.Budget{USD: 0.10}}}}
	prices := loom.BuiltinPrices()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	refs := func() string { return fmt.Sprint(must(s.Refs(ctx, "refs/"))) }
	// The budget check itself, as a scheduled run makes it before anything else.
	check := func(now time.Time) string {
		return must((&loom.Recorder{Store: s, Schedules: sc}).Budget(ctx, loom.BudgetInput{Schedule: "news", Ref: loom.DefaultRef, At: now}))
	}
	for i := 0; i < 5; i++ {
		now := at.AddDate(0, 0, i)
		// Before the run: where the month is heading.
		before, asked := refs(), sc.asked
		f, err := loom.ForecastOf(ctx, s, daily("news", 0.10), prices, now)
		if err != nil {
			t.Fatal(err)
		}
		_, told := f.Notice()
		if refs() != before || sc.asked != asked || sc.budget["news"].Paused {
			t.Fatalf("run %d: a forecast changed something: refs %v, the schedule asked %d times, paused %v", i, refs() != before, sc.asked-asked, sc.budget["news"].Paused)
		}
		// 3 cents a run: the fifth run finds 12 cents used, over 10.
		note := check(now)
		spent, paused := 0.03*float64(i), note != ""
		if !near(f.Spent, spent) || paused != (spent >= 0.10) || paused != (*f.Spent >= f.Budget) || paused != sc.budget["news"].Paused {
			t.Fatalf("run %d: the forecast says %s used, the budget check %q", i, jsonOf(f.Spent), note)
		}
		// From the second run on it is heading over (30 runs at 3 cents),
		// and told so, and still it runs until it gets there.
		if i >= 1 && i <= 3 && (!f.Over || !told || paused) {
			t.Errorf("run %d: heading over (%v, told %v), and stopped early (%v)", i, f.Over, told, paused)
		}
		if i == 4 && (told || !f.Over) {
			t.Errorf("at its budget already: the pause says so, not a forecast (%v, told %v)", f.Over, told)
		}
		if !paused {
			recordScheduled(t, s, "news", fmt.Sprint("r", i), now.Add(5*time.Second), threeCents)
		}
	}
	// A whole scheduled run, heading over but under its budget, runs.
	whole := newStore(t)
	recordScheduled(t, whole, "news", "r0", at.Add(5*time.Second), threeCents)
	heading := must(loom.ForecastOf(ctx, whole, daily("news", 0.10), prices, at.Add(time.Hour)))
	res, err, steps := budgetRun(t, whole, &schedules{budget: map[string]loom.ScheduleBudget{"news": {Budget: loom.Budget{USD: 0.10}}}}, "news", at.Add(time.Hour), threeCents)
	if !heading.Over || err != nil || res.Skipped != "" || steps != 1 || res.Commit == "" {
		t.Errorf("heading over (%v), and the run: %+v %v, %d steps", heading.Over, res, err, steps)
	}
	for _, file := range []string{"budget.go", "loom.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"Forecast", "RunsDue", "Projected", "Estimat", "MostOf", "Usual"} {
			if strings.Contains(string(src), word) {
				t.Errorf("%s mentions %s: a budget is checked from records and the ledger only", file, word)
			}
		}
	}
}

// TestInv_ForecastsAreAFunctionOfRecordsAndTheClock: the same records,
// the same schedule and the same clock give the same forecast, byte for
// byte, however often it is asked for; only the clock given moves it
// (a day later, one run fewer is due), never the clock on the wall.
// (Roadmap 12.5 guard.)
func TestInv_ForecastsAreAFunctionOfRecordsAndTheClock(t *testing.T) {
	s := newStore(t)
	for i := 0; i < 4; i++ {
		recordScheduled(t, s, "news", fmt.Sprint("r", i), time.Date(2026, 12, 1+i, 9, 0, 5, 0, time.UTC), threeCents)
	}
	prices := loom.BuiltinPrices()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	first := jsonOf(must(loom.Forecasts(ctx, s, []loom.Schedule{daily("news", 0.50)}, prices, now)))
	for i := 0; i < 3; i++ {
		if again := jsonOf(must(loom.Forecasts(ctx, s, []loom.Schedule{daily("news", 0.50)}, prices, now))); again != first {
			t.Fatalf("the same records and clock gave\n%s\nthen\n%s", first, again)
		}
	}
	later := must(loom.ForecastOf(ctx, s, daily("news", 0.50), prices, now.AddDate(0, 0, 1)))
	if later.Due != 20 || !near(later.Projected, 0.12+20*0.03) {
		t.Errorf("a day later: %s", jsonOf(later))
	}
	// Long after the month, on the same records: that month's forecast is nobody's now.
	if f := must(loom.ForecastOf(ctx, s, daily("news", 0.50), prices, now.AddDate(0, 2, 0))); f.Month != "2027-02" || f.Runs != 0 || !near(f.Spent, 0) {
		t.Errorf("two months later: %s", jsonOf(f))
	}
}

// scheduleList stands in for Temporal's list of schedules.
type scheduleList struct{ es []*client.ScheduleListEntry }

func (l *scheduleList) HasNext() bool { return len(l.es) > 0 }
func (l *scheduleList) Next() (*client.ScheduleListEntry, error) {
	e := l.es[0]
	l.es = l.es[1:]
	return e, nil
}

// withSchedules makes c list ss, as Temporal would list and describe them
// for loom.Schedules; get gives what it lists each time it is asked.
func withSchedules(c *mocks.Client, get func() []loom.Schedule) {
	dc := converter.GetDefaultDataConverter()
	sc := &mocks.ScheduleClient{}
	sc.On("List", mock.Anything, mock.Anything).Return(func(context.Context, client.ScheduleListOptions) (client.ScheduleListIterator, error) {
		l := &scheduleList{}
		for _, s := range get() {
			memo := &commonpb.Memo{Fields: map[string]*commonpb.Payload{}}
			for k, v := range map[string]string{"program": s.Program, "ref": s.Ref, "every": s.Spec.Every.String(), "cron": s.Spec.Cron, "timeZone": s.Spec.TimeZone, "queue": "loom"} {
				memo.Fields[k], _ = dc.ToPayload(v)
			}
			l.es = append(l.es, &client.ScheduleListEntry{ID: loom.SchedulePrefix + s.Name, Paused: s.Paused, Note: s.Note, NextActionTimes: s.Next, Memo: memo})
		}
		return l, nil
	})
	sc.On("GetHandle", mock.Anything, mock.Anything).Return(func(_ context.Context, id string) client.ScheduleHandle {
		h := &mocks.ScheduleHandle{}
		for _, s := range get() {
			if loom.SchedulePrefix+s.Name != id {
				continue
			}
			memo := map[string]any{}
			if s.Budget != nil {
				memo[loom.MemoBudget] = fmt.Sprintf("%.2f", s.Budget.USD)
			}
			h.On("Describe", mock.Anything).Return(&client.ScheduleDescription{Schedule: client.Schedule{Action: &client.ScheduleWorkflowAction{Memo: memo},
				Spec: &client.ScheduleSpec{TimeZoneName: s.Spec.TimeZone}, State: &client.ScheduleState{Paused: s.Paused, Note: s.Note}}}, nil)
		}
		return h
	})
	c.On("ScheduleClient").Return(sc)
}

// TestInv_HeadingOverBudgetIsToldOnce: a watcher that can read the
// records tells, once, of a schedule whose month is heading over its
// budget: its notice names the schedule, the median run, the runs still
// due, the month's projected end and the budget, each dollar figure an
// estimate, and links to the Schedules page. It isn't told again however
// often the watcher looks, nor when the projection moves; a new month,
// or a new budget, is news again. A schedule within its budget, one
// already at it, a paused one and one with no budget aren't told of. It
// looks at most every ForecastLook, and a watcher with no records looks
// at none of this. Nothing is paused or written. (Roadmap 12.5.)
func TestInv_HeadingOverBudgetIsToldOnce(t *testing.T) {
	s := newStore(t)
	for i := 0; i < 4; i++ {
		at := time.Date(2026, 12, 1+i, 9, 0, 5, 0, time.UTC)
		recordScheduled(t, s, "news", fmt.Sprint("n", i), at, threeCents)   // heading over $0.50
		recordScheduled(t, s, "digest", fmt.Sprint("d", i), at, threeCents) // well within $5
		recordScheduled(t, s, "spent", fmt.Sprint("s", i), at, threeCents)  // at its $0.10 already
		recordScheduled(t, s, "resting", fmt.Sprint("p", i), at, threeCents)
		recordScheduled(t, s, "free", fmt.Sprint("f", i), at, threeCents)
	}
	resting := daily("resting", 0.20)
	resting.Paused = true
	listed := []loom.Schedule{daily("news", 0.50), daily("digest", 5), daily("spent", 0.10), resting, {Name: "free", Ref: loom.DefaultRef, Spec: loom.ScheduleSpec{Cron: "0 9 * * *"}}}
	c := &mocks.Client{}
	l := &temporalList{}
	c.On("ListWorkflow", mock.Anything, mock.Anything).Return(l.list, nil)
	withSchedules(c, func() []loom.Schedule { return listed })
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	refs := fmt.Sprint(must(s.Refs(ctx, "refs/")))
	w := &loom.Watcher{Client: c, Queue: "loom", Since: now, Records: s, Now: func() time.Time { return now }}
	got, err := w.Check(ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	n := got[0]
	// 12 cents used, 27 runs due (5 to 31 December) at 3 cents: $0.93.
	if n.Title != "heedle: news is heading over its budget" || n.Schedule != "news" || n.Workflow != "" ||
		n.Body != "At this month's median of $0.03 est. a run, with 27 runs still due, December 2026 would end near $0.93 est., over its $0.50 budget. It has used $0.12 est. so far, and pauses when it gets there." {
		t.Errorf("notice %+v", n)
	}
	for _, m := range strings.Split(n.Body, "$")[1:] {
		if !strings.Contains(m[:min(len(m), 12)], "est.") && !strings.Contains(m[:min(len(m), 12)], "budget") {
			t.Errorf("a dollar figure that is neither an estimate nor the budget: %q", n.Body)
		}
	}
	// Looked at again at once, and a quarter of an hour on with the
	// projection moved: told once.
	if again, _ := w.Check(ctx); len(again) != 0 {
		t.Errorf("told twice: %+v", again)
	}
	now = now.Add(loom.ForecastLook + time.Minute)
	recordScheduled(t, s, "news", "extra", time.Date(2026, 12, 4, 12, 5, 0, 0, time.UTC), threeCents)
	if again, _ := w.Check(ctx); len(again) != 0 {
		t.Errorf("told again when the projection moved: %+v", again)
	}
	// A new budget it is still heading over is news; so is a new month.
	listed[0] = daily("news", 0.60)
	now = now.Add(loom.ForecastLook + time.Minute)
	if again, _ := w.Check(ctx); len(again) != 1 || !strings.Contains(again[0].Body, "over its $0.60 budget") {
		t.Errorf("a new budget: %+v", again)
	}
	now = time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		recordScheduled(t, s, "news", fmt.Sprint("jan", i), time.Date(2027, 1, 16+i, 9, 0, 5, 0, time.UTC), pirn.Answer{Pirn: 1, Model: "claude-sonnet-5-5", Text: "x", InputTokens: 20000, OutputTokens: 2000})
	}
	refs = fmt.Sprint(must(s.Refs(ctx, "refs/")))
	if again, _ := w.Check(ctx); len(again) != 1 || !strings.Contains(again[0].Body, "January 2027 would end near") || loom.ToldOf(w) != 1 {
		t.Errorf("a new month: %+v (remembers %d)", again, loom.ToldOf(w))
	}
	if after := fmt.Sprint(must(s.Refs(ctx, "refs/"))); after != refs {
		t.Errorf("the watcher wrote to the store: %s, then %s", refs, after)
	}
	// A watcher with no records asks Temporal for no schedules.
	bare := &mocks.Client{}
	bare.On("ListWorkflow", mock.Anything, mock.Anything).Return(l.list, nil)
	if got, err := (&loom.Watcher{Client: bare, Queue: "loom", Since: now}).Check(ctx); err != nil || len(got) != 0 {
		t.Errorf("no records: %+v %v", got, err)
	}
}
