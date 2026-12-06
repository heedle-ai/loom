package loom_test

// Guards from the independent review of roadmap 12 (finding B6): rules of
// forecasts and their notice that could be removed with every test still
// passing. (headingOver and watching are told_test.go's.)

import (
	"math"
	"testing"
	"time"

	"github.com/heedle-ai/loom"
)

// TestInv_WatcherLooksAtMostEveryForecastLook: however often a watcher
// checks, it works out where budgets are heading (reading Temporal's
// schedules and every budgeted schedule's month) at most every
// ForecastLook: not a second before, even with news to tell, and then at
// once.
func TestInv_WatcherLooksAtMostEveryForecastLook(t *testing.T) {
	s, now := headingOver(t)
	listed := []loom.Schedule{daily("news", 0.50)}
	c, looks := watching(func() []loom.Schedule { return listed })
	w := &loom.Watcher{Client: c, Queue: "loom", Since: now, Records: s, Now: func() time.Time { return now }}
	if got, err := w.Check(ctx); err != nil || len(got) != 1 || *looks == 0 {
		t.Fatalf("the first look: %+v %v, Temporal asked %d times", got, err, *looks)
	}
	first := *looks
	// A new budget it is heading over: news, but not before the next look.
	listed[0] = daily("news", 0.60)
	for _, after := range []time.Duration{0, time.Second, loom.ForecastLook / 2, loom.ForecastLook - time.Nanosecond} {
		now = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC).Add(after)
		if got, err := w.Check(ctx); err != nil || len(got) != 0 || *looks != first {
			t.Fatalf("%s after its look: %+v %v, and Temporal asked %d times more; want nothing, and nothing asked", after, got, err, *looks-first)
		}
	}
	now = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC).Add(loom.ForecastLook)
	if got, err := w.Check(ctx); err != nil || len(got) != 1 || *looks != 2*first {
		t.Fatalf("a ForecastLook after its look: %+v %v, and Temporal asked %d times more; want the news, and a second look", got, err, *looks-first)
	}
	if loom.ForecastLook < 5*time.Minute {
		t.Errorf("ForecastLook is %s: every look reads every budgeted schedule's month", loom.ForecastLook)
	}
}

// TestInv_OverIsAtTheBudgetOrPast: a month projected to end exactly at
// its budget is heading over it, as a budget stops a run that would
// start with the month at or over it; one projected the least bit under
// isn't. A schedule heading exactly there, not there yet, is told of.
func TestInv_OverIsAtTheBudgetOrPast(t *testing.T) {
	s, now := headingOver(t)
	prices := loom.BuiltinPrices()
	sc := daily("news", 100)
	f, err := loom.ForecastOf(ctx, s, sc, prices, now)
	if err != nil || f.Projected == nil || f.Over || f.Due != 27 {
		t.Fatalf("%+v %v", f, err)
	}
	end := *f.Projected
	for _, tc := range []struct {
		name   string
		budget float64
		over   bool
	}{
		{"exactly at the budget", end, true},
		{"the least bit under it", math.Nextafter(end, math.Inf(1)), false},
		{"the least bit over it", math.Nextafter(end, 0), true},
	} {
		sc.Budget.USD = tc.budget
		f, err := loom.ForecastOf(ctx, s, sc, prices, now)
		if err != nil || f.Projected == nil || *f.Projected != end || f.Over != tc.over {
			t.Errorf("%s: over %v (%+v, %v), want %v", tc.name, f.Over, f, err, tc.over)
		}
		if _, told := f.Notice(); told != tc.over {
			t.Errorf("%s: told %v, want %v", tc.name, told, tc.over)
		}
	}
}

// TestInv_AnIntervalRunAtTheMonthsEndIsNextMonths: an interval's run due
// at the very instant the month ends is next month's, as a cron time
// there is: runs are counted after now and before the end.
func TestInv_AnIntervalRunAtTheMonthsEndIsNextMonths(t *testing.T) {
	utc := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, time.UTC) }
	jan := utc(2027, 1, 1, 0, 0)
	for _, tc := range []struct {
		name  string
		every time.Duration
		next  time.Time
		now   time.Time
		want  int
	}{
		// 20:00, 21:00, 22:00, 23:00; the one at 0:00 is January's.
		{"every hour, on the hour", time.Hour, utc(2026, 12, 31, 20, 0), utc(2026, 12, 31, 19, 30), 4},
		{"every day, at midnight", 24 * time.Hour, utc(2026, 12, 30, 0, 0), utc(2026, 12, 29, 12, 0), 2},
		{"its only run left is at the end", 24 * time.Hour, jan, utc(2026, 12, 31, 12, 0), 0},
		{"one nanosecond before the end is this month's", time.Hour, jan.Add(-time.Hour - time.Nanosecond), utc(2026, 12, 31, 22, 0), 2},
	} {
		got, err := loom.RunsDue(loom.ScheduleSpec{Every: tc.every}, []time.Time{tc.next}, tc.now, jan)
		if err != nil || got != tc.want {
			t.Errorf("%s: %d (%v), want %d", tc.name, got, err, tc.want)
		}
	}
	// The same times as a cron expression: the two agree.
	if got, err := loom.RunsDue(loom.ScheduleSpec{Cron: "0 * * * *"}, nil, utc(2026, 12, 31, 19, 30), jan); err != nil || got != 4 {
		t.Errorf("the same times by cron: %d (%v), want 4", got, err)
	}
}
