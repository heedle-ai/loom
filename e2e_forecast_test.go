package loom_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/shuttle/plan"
)

// TestE2E_ForecastsOnARealServer: on a real Temporal dev server, the
// times loom counts for a cron schedule are Temporal's own: for a dozen
// expressions (ranges, lists, steps, N/STEP, both a day of the month and
// a day of the week, 7 for Sunday, months, time zones), the next times
// Temporal says each schedule will run, within a month, are exactly the
// first of those loom counts. And a schedule with a budget, run once, is
// listed by Schedules with what a forecast needs: its month's spend, its
// runs still due and the month's projected end; the watcher tells once
// that it is heading over, and the schedule isn't paused by that. CI's
// e2e job runs it with LOOM_E2E=1. (Roadmap 12.5.)
func TestE2E_ForecastsOnARealServer(t *testing.T) {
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
	const queue = "e2e-forecast"
	s := newStore(t)
	reg := claudeRegistry(t)
	w := worker.New(c, queue, worker.Options{})
	loom.RegisterWith(w, &loom.Checker{Registry: reg}, &loom.Recorder{Store: s, Schedules: loom.TemporalSchedules{Client: c}})
	w.RegisterActivityWithOptions(func(context.Context, plan.Input) (string, error) { return jsonOf(threeCents), nil }, activity.RegisterOptions{Name: pirn.ActivityName})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	src := `(ask "the news")`
	in := loom.RunInput{Program: src, Plan: must(loom.Compile(c0, reg, src))}

	// Temporal's own next times, against loom's count.
	month := 31 * 24 * time.Hour
	compared := 0
	for name, spec := range map[string]loom.ScheduleSpec{
		"daily":       {Cron: "30 6 * * *"},
		"weekdays":    {Cron: "0 9 * * 1-5", TimeZone: "Europe/Lisbon"},
		"weekend":     {Cron: "*/20 8-10 * * 6,7", TimeZone: "America/New_York"},
		"sunday0":     {Cron: "15 7 * * 0", TimeZone: "Asia/Tokyo"},
		"monthly":     {Cron: "15 14 1 * *", TimeZone: "Asia/Tokyo"},
		"friday13":    {Cron: "0 12 13 * 5"},
		"dom-and-dow": {Cron: "0 8 1-7 * 1"},
		"from-n":      {Cron: "5/25 3 * * *"},
		"range-step":  {Cron: "0 1-23/7 * * *"},
		"lists":       {Cron: "0,30 4,16 2,12,22 * *"},
		"months":      {Cron: "0 0 * 1,6,12 3"},
		"kolkata":     {Cron: "45 23 * * 2-4", TimeZone: "Asia/Kolkata"},
	} {
		if err := loom.CreateSchedule(c0, c, queue, "t-"+name, in, spec); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d, err := c.ScheduleClient().GetHandle(c0, loom.SchedulePrefix+"t-"+name).Describe(c0)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		mine, err := loom.CronTimes(spec, now, now.Add(month))
		if err != nil {
			t.Fatal(err)
		}
		var theirs []time.Time
		for _, at := range d.Info.NextActionTimes {
			if at.After(now) && at.Before(now.Add(month)) {
				theirs = append(theirs, at)
			}
		}
		// Temporal lists its next few; within the month they are loom's first.
		if len(theirs) > len(mine) || (len(theirs) < len(d.Info.NextActionTimes)-1 && len(theirs) != len(mine)) {
			t.Errorf("%s (%s %s): Temporal has %d times this month, loom counts %d: %v, %v", name, spec.Cron, spec.TimeZone, len(theirs), len(mine), theirs, mine)
			continue
		}
		for i, at := range theirs {
			if !at.Equal(mine[i]) {
				t.Errorf("%s (%s %s): Temporal's time %d is %s, loom's %s", name, spec.Cron, spec.TimeZone, i, at.UTC(), mine[i].UTC())
				break
			}
			compared++
		}
		if n, err := loom.RunsDue(spec, nil, now, now.Add(month)); err != nil || n != len(mine) {
			t.Errorf("%s: RunsDue %d (%v), of %d times", name, n, err, len(mine))
		}
		if err := loom.ScheduleAction(c0, c, "t-"+name, "delete"); err != nil {
			t.Fatal(err)
		}
	}

	// Temporal lists up to ten next times a schedule: the comparison is no empty one.
	if compared < 50 {
		t.Errorf("only %d of Temporal's times were there to compare", compared)
	}
	t.Logf("%d of Temporal's next times are loom's", compared)

	// A schedule with a budget, run once: three cents of five.
	spec := loom.ScheduleSpec{Cron: "0 9 * * *"}
	if err := loom.CreateScheduleWithBudget(c0, c, queue, "news", in, spec, loom.Budget{USD: 0.05}); err != nil {
		t.Fatal(err)
	}
	if err := loom.ScheduleAction(c0, c, "news", "run"); err != nil {
		t.Fatal(err)
	}
	h := c.ScheduleClient().GetHandle(c0, loom.SchedulePrefix+"news")
	for {
		d, err := h.Describe(c0)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Info.RecentActions) > 0 {
			a := d.Info.RecentActions[0].StartWorkflowResult
			if err := c.GetWorkflow(c0, a.WorkflowID, a.FirstExecutionRunID).Get(c0, nil); err != nil {
				t.Fatal(err)
			}
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Schedules lists it, with its budget and next run, once Temporal's list catches up.
	var news loom.Schedule
	for news.Budget == nil {
		ss, err := loom.Schedules(c0, c, queue)
		if err != nil {
			t.Fatal(err)
		}
		for _, sc := range ss {
			if sc.Name == "news" && sc.Budget != nil && len(sc.Next) > 0 {
				news = sc
			}
		}
		if c0.Err() != nil {
			t.Fatal("Schedules never listed news with its budget and next run")
		}
		time.Sleep(200 * time.Millisecond)
	}
	now := time.Now()
	_, end := loom.MonthOf(now, time.UTC)
	f, err := loom.ForecastOf(c0, s, news, loom.BuiltinPrices(), now)
	if err != nil {
		t.Fatal(err)
	}
	due := must(loom.RunsDue(spec, nil, now, end))
	if f.Runs != 1 || !near(f.Spent, 0.03) || !near(f.PerRun, 0.03) || f.Due != due || !near(f.Projected, 0.03+float64(due)*0.03) || f.Over != (due > 0) || f.Budget != 0.05 {
		t.Fatalf("forecast %s, with %d runs due", jsonOf(f), due)
	}
	// Its next run, as Temporal lists it, is one of those still due, unless the month is over.
	if due > 0 && !news.Next[0].Before(end) || due == 0 && news.Next[0].Before(end) {
		t.Errorf("Temporal's next run is %s; loom counts %d still due before %s", news.Next[0], due, end)
	}
	// The watcher tells of it once, and nothing is paused by a forecast.
	watcher := &loom.Watcher{Client: c, Queue: queue, Since: time.Now().Add(-time.Minute), Records: s}
	heading := func() int {
		n := 0
		for _, x := range must(watcher.Check(c0)) {
			if strings.HasSuffix(x.Title, "is heading over its budget") && x.Schedule == "news" {
				n++
			}
		}
		return n
	}
	want := 0
	if due > 0 {
		want = 1
	}
	if got := heading(); got != want {
		t.Errorf("told %d times that news is heading over, want %d (%d runs due)", got, want, due)
	}
	if got := heading(); got != 0 {
		t.Errorf("told again: %d", got)
	}
	if d, err := h.Describe(c0); err != nil || d.Schedule.State.Paused {
		t.Errorf("a forecast paused the schedule: %+v %v", d.Schedule.State, err)
	}
}
