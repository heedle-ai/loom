package cli

import (
	"context"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/client"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/warp"
)

// Know before you run (roadmap 12.5): what a proposal's program may use
// of Claude and how long it may take, and where each budgeted schedule's
// month is heading. Tokens are facts and dollars are estimates: every
// dollar figure printed here says "at most" or "est.", and a model with
// no price gets none.

// atMostUSD is a bound in dollars, rounded up to the cent: never under.
func atMostUSD(v float64) string {
	return fmt.Sprintf("$%.2f", math.Ceil(v*100-1e-9)/100)
}

// count is n with thousands separated.
func count(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// took is a time in milliseconds, for people.
func took(ms int64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%d ms", ms)
	case ms < 60000:
		return fmt.Sprintf("%.1f s", float64(ms)/1000)
	}
	s := (ms + 500) / 1000
	return fmt.Sprintf("%d min %d s", s/60, s%60)
}

func howMany(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// EstimateLines says an estimate in lines: "at most", from the steps'
// own limits, then "usually", from the program's last recorded runs,
// step by step, and the price table's date.
func EstimateLines(e loom.Estimate) []string {
	var out []string
	m := e.Most
	switch {
	case m.Requests == 0 && m.Why != "":
		out = append(out, "At most: no limit: "+m.Why+".")
	case m.Requests == 0:
		out = append(out, "At most: nothing. It asks Claude nothing.")
	default:
		line := fmt.Sprintf("At most: %s to Claude, which can write %s tokens", howMany(m.Requests, "request", "requests"), count(m.Output))
		if m.OutputUSD != nil {
			line += fmt.Sprintf(": at most %s of %s output", atMostUSD(*m.OutputUSD), m.Model)
			if m.Yours {
				line += " (your price)"
			}
			line += "."
		} else {
			line += ". No dollar figure: " + m.Why + "."
		}
		out = append(out, line, "  What Claude reads has no limit of the program's, so this is not a limit on the whole cost.")
	}
	u := e.Usual
	switch {
	case u == nil && e.Problem != "":
		out = append(out, "Usually: can't be read: "+e.Problem)
	case u == nil:
		out = append(out, "Usually: nothing to go on yet. No run of this program is recorded on this history.")
	default:
		line := fmt.Sprintf("Usually (the median of its last %s, %s to %s): ", howMany(u.Runs, "run", "runs"), u.From.Format(time.DateOnly), u.To.Format(time.DateOnly))
		switch {
		case u.Tokens == nil:
			line += "no figures: " + u.Why + "."
		case u.USD != nil:
			line += fmt.Sprintf("%s tokens in and %s out, %s est. a run.", count(u.Tokens.Input), count(u.Tokens.Output), usd(*u.USD))
		default:
			line += fmt.Sprintf("%s tokens in and %s out; no estimate: %s.", count(u.Tokens.Input), count(u.Tokens.Output), u.Why)
		}
		out = append(out, line)
		if n := u.Runs - u.Counted; n > 0 && u.Tokens != nil {
			out = append(out, fmt.Sprintf("  %s left out: a step with no counts.", howMany(n, "run", "runs")))
		}
		if t := u.Time; t != nil {
			out = append(out, fmt.Sprintf("  It takes about %s (est.): the slowest step of each layer, %s, at its median time, from the %s Temporal still has.",
				took(t.Ms), strings.Join(t.Path, " then "), howMany(t.Runs, "run", "runs")))
		} else {
			out = append(out, "  No time: "+u.NoTime+".")
		}
		if u.Replayed > 0 {
			out = append(out, fmt.Sprintf("  In %s an act step replayed its form without Claude.", howMany(u.Replayed, "run", "runs")))
		}
		for _, s := range u.Steps {
			if s.Kind == "" && s.Ms == nil {
				continue
			}
			cols := []string{"  " + s.Node, s.Kind}
			if s.Kind == "" {
				cols[1] = "-"
			}
			switch {
			case s.Kind == "":
			case s.Tokens == nil:
				cols = append(cols, "no counts")
			case s.USD != nil:
				cols = append(cols, fmt.Sprintf("%s in, %s out, %s est.", count(s.Tokens.Input), count(s.Tokens.Output), usd(*s.USD)))
			default:
				cols = append(cols, fmt.Sprintf("%s in, %s out, no estimate", count(s.Tokens.Input), count(s.Tokens.Output)))
			}
			if s.Ms != nil {
				cols = append(cols, took(*s.Ms))
			}
			if s.Replayed > 0 {
				cols = append(cols, fmt.Sprintf("replayed in %d", s.Replayed))
			}
			out = append(out, strings.Join(cols, "  "))
		}
	}
	out = append(out, fmt.Sprintf("  Prices as of %s, %s; heedle never sees your bill.", m.AsOf, m.Source))
	if e.PricesError != "" {
		out = append(out, "  "+e.PricesError)
	}
	return out
}

// printEstimate prints a proposal's estimate, if the worker gave one.
func printEstimate(out io.Writer, e *loom.Estimate) {
	if e == nil {
		return
	}
	fmt.Fprintln(out)
	for _, line := range EstimateLines(*e) {
		fmt.Fprintln(out, printable(line))
	}
}

// ForecastLine says where a schedule's month is heading, in one line.
func ForecastLine(f loom.Forecast) string {
	month := f.Month
	if t, err := time.Parse("2006-01", f.Month); err == nil {
		month = t.Format("January 2006")
	}
	spent := "no estimate so far"
	switch {
	case f.Spent != nil && f.SpentAtMost:
		spent = "at most " + atMostUSD(*f.Spent) + " est. so far"
	case f.Spent != nil:
		spent = usd(*f.Spent) + " est. so far"
	}
	line := fmt.Sprintf("%s: %s in %s (%s), %s recorded", f.Schedule, spent, month, f.Zone, howMany(f.Runs, "run", "runs"))
	switch {
	case f.Projected == nil:
		return line + fmt.Sprintf("; no projection: %s; budget $%.2f", f.Why, f.Budget)
	case f.Paused:
		line += "; paused, so no run is due"
	case f.Due == 0:
		line += "; no run still due this month"
	default:
		line += fmt.Sprintf("; %s still due; at this month's median of %s est. a run, the month would end near %s est.", howMany(f.Due, "run", "runs"), usd(*f.PerRun), usd(*f.Projected))
	}
	if f.Over {
		return line + fmt.Sprintf(": over its $%.2f budget", f.Budget)
	}
	return line + fmt.Sprintf(": within its $%.2f budget", f.Budget)
}

// schedulesWithin is how long loom costs waits for Temporal's schedules.
const schedulesWithin = 3 * time.Second

// listSchedules asks Temporal for the queue's schedules; a variable for tests.
var listSchedules = func(ctx context.Context, address, queue string) ([]loom.Schedule, error) {
	c, err := client.NewLazyClient(client.Options{HostPort: address})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, schedulesWithin)
	defer cancel()
	return loom.Schedules(ctx, c, queue)
}

// heading prints, after loom costs' table, where the month is heading for
// each schedule with a budget: only when the month asked for is the one
// now is in. Schedules and their budgets are Temporal's, so without it
// this says so, and the costs above stand as they are.
func heading(ctx context.Context, out io.Writer, store, month, zone, pricesFile, address, queue string, now time.Time) error {
	loc := time.UTC
	if zone != "" {
		var err error
		if loc, err = time.LoadLocation(zone); err != nil {
			return err
		}
	}
	if month != "" && month != now.In(loc).Format("2006-01") {
		return nil // another month: it is going nowhere
	}
	ss, err := listSchedules(ctx, address, queue)
	if err != nil {
		fmt.Fprintf(out, "where the month is heading: schedules and their budgets are Temporal's, which can't be asked at %s now\n", address)
		return nil
	}
	s, err := warp.Open(ctx, store)
	if err != nil {
		return err
	}
	prices, _ := loom.ReadPrices(pricesFile) // a file that can't be used: costs has said so
	fs, err := loom.Forecasts(ctx, s, ss, prices, now)
	if err != nil {
		return err
	}
	if len(fs) == 0 {
		return nil // no schedule has a budget
	}
	fmt.Fprintln(out, "where the month is heading, for each schedule with a budget (each in its own time zone):")
	for _, f := range fs {
		fmt.Fprintln(out, "  "+printable(ForecastLine(f)))
	}
	return nil
}
