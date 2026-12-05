package cli

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/heedle-ai/loom"
)

// Know before you run (roadmap 12.5): what a proposal's program may use
// of Claude and how long it may take. Tokens are facts and dollars are
// estimates: every dollar figure printed here says "at most" or "est.",
// and a model with no price gets none.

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
			out = append(out, fmt.Sprintf("  It takes about %s (est.): its long pole, %s, at each step's median time, from the %s Temporal still has.",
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
