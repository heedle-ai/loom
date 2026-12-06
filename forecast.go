package loom

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/heedle-ai/warp"
)

// Where the month is heading (roadmap 12.5). A schedule's budget is
// checked only when its next run starts, so the first a person hears of
// it is the pause. A Forecast says earlier: what the schedule has used
// this month, how many runs it still has this month by its own times,
// and where the month ends if each costs this month's median run.
//
// It is arithmetic on what records and the usage ledger hold, with the
// clock given: the same records, the same schedule and the same clock
// give the same figures. It only reads, and it decides nothing: the
// budget check (Recorder.Budget) never looks at a forecast, and a
// schedule is paused only by what it has used, never by where it is
// heading.

// Forecast is where a schedule's month is heading: the calendar month
// now is in, in the schedule's time zone (UTC for one that runs every so
// often), as its budget counts it.
//
// Spent is what its runs this month used, estimated, exactly as the
// budget check adds it up: its records, plus its calls no record holds.
// It is nil if that can't be priced, and an upper bound (SpentAtMost) if
// some step can only be bounded. Runs is how many of its runs are
// recorded this month, and PerRun their median estimate. Due is how many
// runs it still has this month (RunsDue); none while it is paused.
// Projected is Spent + Due × PerRun, an estimate: nil whenever any part
// of it isn't one (Why says which), since a figure that is partly a
// guess or a bound would look like neither. Over is whether Projected is
// at or over Budget.
type Forecast struct {
	Schedule    string   `json:"schedule"`
	Month       string   `json:"month"` // YYYY-MM
	Zone        string   `json:"zone"`
	Budget      float64  `json:"budget"`
	Spent       *float64 `json:"spent"`
	SpentAtMost bool     `json:"spentAtMost,omitempty"`
	Runs        int      `json:"runs"`
	PerRun      *float64 `json:"perRun"`
	Due         int      `json:"due"`
	Paused      bool     `json:"paused,omitempty"`
	Projected   *float64 `json:"projected"`
	Over        bool     `json:"over"`
	Why         string   `json:"why,omitempty"`
}

// cronSet is the values a cron field names, within lo to hi: field has
// passed checkCronField, so it is a list of *, N and N-M, each perhaps
// with /STEP. As Temporal reads it, N/STEP is every STEP from N to hi.
func cronSet(field string, lo, hi int) []bool {
	set := make([]bool, hi+1)
	for _, item := range strings.Split(field, ",") {
		base, step, stepped := strings.Cut(item, "/")
		every := 1
		if stepped {
			every, _ = strconv.Atoi(step)
		}
		from, to := lo, hi
		if a, b, ranged := strings.Cut(base, "-"); ranged {
			from, _ = strconv.Atoi(a)
			to, _ = strconv.Atoi(b)
		} else if base != "*" {
			if from, _ = strconv.Atoi(base); !stepped {
				to = from
			}
		}
		for v := from; v >= lo && v <= to && v <= hi && every > 0; v += every {
			set[v] = true
		}
	}
	return set
}

// maxDue is the longest stretch RunsDue counts over: a month, with room.
const maxDue = 32 * 24 * time.Hour

// RunsDue counts the runs a schedule has after now and before end, from
// its own times.
//
// Cron times are counted from the expression and its time zone, as
// Temporal's schedules read them: a time counts when its minute, hour,
// day of the month, month and day of the week (0 or 7 Sunday) are each
// among those its field names, all five (a day of the month and a day of
// the week are both required, not either); a time the clocks skip that
// day isn't one, and a time they repeat is one. An interval is counted
// on from next, the schedule's next run as Temporal lists it, since an
// interval counts from when the schedule was made; with no next run
// known it can't be counted.
//
// It counts times, not what will happen at them: a run still going when
// the next is due skips it, and a paused schedule runs at none.
func RunsDue(spec ScheduleSpec, next []time.Time, now, end time.Time) (int, error) {
	if err := spec.Check(); err != nil {
		return 0, err
	}
	if end.Sub(now) > maxDue {
		return 0, errors.New("loom: runs are counted to a month's end, no further")
	}
	if spec.Every != 0 {
		if len(next) == 0 {
			return 0, errors.New("its next run isn't known")
		}
		first := next[0]
		if !first.After(now) {
			first = first.Add((now.Sub(first)/spec.Every + 1) * spec.Every)
		}
		if !first.Before(end) {
			return 0, nil
		}
		return 1 + int(end.Add(-time.Nanosecond).Sub(first)/spec.Every), nil
	}
	times, err := cronTimes(spec, now, end)
	return len(times), err
}

// cronTimes are the times spec's cron expression names after now and
// before end, in its time zone, in order. spec has passed Check.
func cronTimes(spec ScheduleSpec, now, end time.Time) ([]time.Time, error) {
	loc := time.UTC
	if spec.TimeZone != "" {
		var err error
		if loc, err = time.LoadLocation(spec.TimeZone); err != nil {
			return nil, err
		}
	}
	var sets [5][]bool
	for i, f := range strings.Fields(spec.Cron) {
		sets[i] = cronSet(f, cronRanges[i][0], cronRanges[i][1])
	}
	var out []time.Time
	first := now.In(loc)
	// Day by day, at noon, so a day the clocks change on is still one day.
	for day := time.Date(first.Year(), first.Month(), first.Day(), 12, 0, 0, 0, loc); day.Before(end.Add(13 * time.Hour)); day = day.AddDate(0, 0, 1) {
		weekday := int(day.Weekday())
		if !sets[3][int(day.Month())] || !sets[2][day.Day()] || !(sets[4][weekday] || (weekday == 0 && sets[4][7])) {
			continue
		}
		for h := 0; h < 24; h++ {
			for m := 0; m < 60 && sets[1][h]; m++ {
				if !sets[0][m] {
					continue
				}
				t := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, loc)
				if t.Hour() == h && t.Minute() == m && t.After(now) && t.Before(end) {
					out = append(out, t)
				}
			}
		}
	}
	return out, nil
}

// ForecastOf is where sc's month is heading at now, from the records and
// usage ledger of s, priced with prices. It adds up the month exactly as
// the budget check does (RunsBetween and ExtrasBetween of the schedule,
// then Cost), reads nothing else, and writes nothing. sc is the schedule
// as Schedules lists it, with a budget.
func ForecastOf(ctx context.Context, s Records, sc Schedule, prices Prices, now time.Time) (Forecast, error) {
	f := Forecast{Schedule: sc.Name, Zone: "UTC", Paused: sc.Paused}
	if sc.Budget != nil {
		f.Budget = sc.Budget.USD
	}
	loc := time.UTC
	if sc.Spec.TimeZone != "" {
		l, err := time.LoadLocation(sc.Spec.TimeZone)
		if err != nil {
			f.Month, f.Why = now.UTC().Format("2006-01"), "its time zone "+strconv.Quote(sc.Spec.TimeZone)+" isn't known here"
			return f, nil
		}
		loc, f.Zone = l, sc.Spec.TimeZone
	}
	start, end := MonthOf(now, loc)
	f.Month = start.Format("2006-01")
	ref := sc.Ref
	if ref == "" {
		ref = DefaultRef
	}
	if err := warp.CheckRef(ctx, ref); err != nil {
		f.Why = "its runs' ref " + strconv.Quote(ref) + " isn't one"
		return f, nil
	}
	runs, err := RunsBetween(ctx, s, ref, start, end, sc.Name)
	if errors.Is(err, ErrTooManyRuns) {
		f.Why = err.Error()
		return f, nil
	}
	if err != nil {
		return f, err
	}
	extras, err := ExtrasBetween(ctx, s, start, end, sc.Name)
	if err != nil {
		return f, err
	}
	var u Usage
	var each []float64
	for _, run := range runs {
		u = u.Add(run.Usage)
		if c := Cost(run.Usage, prices); c.Complete {
			each = append(each, c.USD)
		}
	}
	for _, x := range extras {
		u = u.Add(x.Usage)
	}
	f.Runs = len(runs)
	c := Cost(u, prices)
	most, bounded := c.AtMost()
	switch {
	case !bounded:
		x := c.Unpriced[0]
		for _, y := range c.Unpriced {
			if y.AtMost == nil {
				x = y
				break
			}
		}
		f.Why = fmt.Sprintf("%d of its steps this month have no estimate (step %s: %s)", len(c.Unpriced), x.Node, x.Why)
		return f, nil
	case !c.Complete:
		// What the budget counts, a bound: nothing to project an estimate from.
		f.Spent, f.SpentAtMost = &most, true
		f.Why = fmt.Sprintf("%d of its steps this month can only be bounded, so there is no estimate to project", len(c.Unpriced))
		return f, nil
	}
	f.Spent = &c.USD
	if len(each) > 0 {
		m := medianUSD(each)
		f.PerRun = &m
	}
	if !sc.Paused {
		if f.Due, err = RunsDue(sc.Spec, sc.Next, now, end); err != nil {
			f.Why = "its runs still due can't be counted: " + strings.TrimPrefix(err.Error(), "loom: ")
			return f, nil
		}
	}
	projected := c.USD
	if f.Due > 0 {
		if f.PerRun == nil {
			f.Why = "no run of it is recorded this month yet, so there is nothing to project from"
			return f, nil
		}
		projected += float64(f.Due) * *f.PerRun
	}
	f.Projected, f.Over = &projected, projected >= f.Budget
	return f, nil
}

// Forecasts is ForecastOf for each of schedules that has a budget, in
// their order.
func Forecasts(ctx context.Context, s Records, schedules []Schedule, prices Prices, now time.Time) ([]Forecast, error) {
	out := []Forecast{}
	for _, sc := range schedules {
		if sc.Budget == nil || sc.Budget.USD <= 0 {
			continue
		}
		f, err := ForecastOf(ctx, s, sc, prices, now)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// noticeKey names what a watcher tells of f once: the schedule, the
// month and the budget, so a new month, or a new budget, is news again.
func (f Forecast) noticeKey() string {
	return fmt.Sprintf("forecast:%s/%s/%.2f", f.Schedule, f.Month, f.Budget)
}

// Notice is what to tell of f, if its month is heading over its budget
// and isn't there yet: a schedule already at its budget pauses at its
// next run and says so itself, and a paused one is going nowhere.
func (f Forecast) Notice() (Notice, bool) {
	if !f.Over || f.Projected == nil || f.Spent == nil || f.PerRun == nil || f.Paused || f.Due == 0 || *f.Spent >= f.Budget {
		return Notice{}, false
	}
	month := f.Month
	if t, err := time.Parse("2006-01", f.Month); err == nil {
		month = t.Format("January 2006")
	}
	runs := "runs"
	if f.Due == 1 {
		runs = "run"
	}
	return Notice{Key: f.noticeKey(), Schedule: f.Schedule,
		Title: "heedle: " + f.Schedule + " is heading over its budget",
		Body: fmt.Sprintf("At this month's median of %s est. a run, with %d %s still due, %s would end near %s est., over its $%.2f budget. It has used %s est. so far, and pauses when it gets there.",
			dollars(*f.PerRun), f.Due, runs, month, dollars(*f.Projected), f.Budget, dollars(*f.Spent))}, true
}

// dollars is an estimate to the cent, or below one.
func dollars(v float64) string {
	if v > 0 && v < 0.005 {
		return "<$0.01"
	}
	return fmt.Sprintf("$%.2f", math.Round(v*100)/100)
}

// ForecastLook is how often a Watcher works out where budgets are
// heading: it reads every budgeted schedule's month.
const ForecastLook = 15 * time.Minute

// clock is the watcher's clock.
func (w *Watcher) clock() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// ErrForecast: a watcher couldn't work out where budgets are heading, or
// couldn't keep what it told of them, though Temporal answered. Check's
// other errors are Temporal's.
var ErrForecast = errors.New("loom: where budgets are heading")

// forecasts tells, once for each schedule, month and budget, of a
// schedule on the watcher's queue whose month is heading over its budget
// (Forecast.Notice): once however often the watcher is started again, if
// it has a ToldFile. It looks at most every ForecastLook, and only if the
// watcher has Records. It reads Temporal's schedules and the store, and
// changes neither: a forecast never pauses a schedule. An error that
// isn't Temporal's is an ErrForecast.
func (w *Watcher) forecasts(ctx context.Context) ([]Notice, error) {
	now := w.clock()
	if w.Records == nil || (!w.forecastAt.IsZero() && now.Sub(w.forecastAt) < ForecastLook) {
		return nil, nil
	}
	w.forecastAt = now
	ss, err := Schedules(ctx, w.Client, w.Queue)
	if err != nil {
		return nil, err
	}
	prices, _ := ReadPrices(w.PricesFile) // a file that can't be used: the built-in prices, as everywhere
	fs, err := Forecasts(ctx, w.Records, ss, prices, now)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrForecast, err)
	}
	if w.ToldFile != "" && !w.toldRead {
		// What a watcher before this one told. Read only now, with the
		// schedules and their months in hand, so nothing is told twice
		// and what is out of date is forgotten below.
		for k, at := range readTold(w.ToldFile) {
			if _, ok := w.told[k]; !ok {
				w.told[k] = at
			}
		}
		w.toldRead = true
	}
	var out []Notice
	current := map[string]bool{}
	changed := false
	for _, f := range fs {
		current[f.noticeKey()] = true
		n, ok := f.Notice()
		if _, told := w.told[n.Key]; !ok || told {
			continue
		}
		w.told[n.Key] = now
		out, changed = append(out, n), true
	}
	// Last month's, a changed budget's and a deleted schedule's are forgotten.
	for k := range w.told {
		if strings.HasPrefix(k, "forecast:") && !current[k] {
			delete(w.told, k)
			changed = true
		}
	}
	if w.ToldFile != "" && (changed || w.toldUnkept) {
		// The notices are told whether or not they can be kept: a file
		// that can't be written costs a second telling after a restart,
		// never a notice.
		if err := writeTold(w.ToldFile, w.told); err != nil {
			w.toldUnkept = true
			return out, fmt.Errorf("%w: what was told can't be kept, so it may be told again when this starts again: %w", ErrForecast, err)
		}
		w.toldUnkept = false
	}
	return out, nil
}
