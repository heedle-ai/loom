package loom_test

// What a watcher told of budgets is kept between watchers (the review of
// roadmap 12, finding B2).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/mocks"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/warp"
)

// headingOver is a store where the schedule news has used 12 cents by 4
// December 2026 and has 27 runs still due at 3 cents: heading for $0.93.
func headingOver(t *testing.T) (*warp.Store, time.Time) {
	t.Helper()
	s := newStore(t)
	for i := 0; i < 4; i++ {
		recordScheduled(t, s, "news", fmt.Sprint("n", i), time.Date(2026, 12, 1+i, 9, 0, 5, 0, time.UTC), threeCents)
	}
	return s, time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
}

// watching is a Temporal with no runs and the schedules listed gives,
// and how often it was asked about them (listing them, and describing
// each).
func watching(listed func() []loom.Schedule) (*mocks.Client, *int) {
	c := &mocks.Client{}
	c.On("ListWorkflow", mock.Anything, mock.Anything).Return((&temporalList{}).list, nil)
	looks := 0
	withSchedules(c, func() []loom.Schedule {
		looks++
		return listed()
	})
	return c, &looks
}

// brokenRecords is a store that can't be read.
type brokenRecords struct{ loom.Records }

func (brokenRecords) Resolve(context.Context, string) (warp.ID, bool, error) {
	return "", false, errors.New("the store's disk is gone")
}

// TestInv_HeadingOverBudgetIsToldOnceAcrossWatchers: a watcher with a
// ToldFile keeps the budgets it told of there, so a watcher started again
// with the same file (the next heedle up) tells none of them twice: once
// for a schedule, a month and a budget, however often it is started. A
// new budget is news again, and what is out of date leaves the file. The
// file is its owner's alone, replaced whole, and bounded; one that can't
// be read is as none, and one that can't be written costs no notice but
// says so, as an ErrForecast. A store that can't be read is an
// ErrForecast too, and a Temporal that can't be asked is not: heedle up
// says which it is. A watcher with no ToldFile writes none.
func TestInv_HeadingOverBudgetIsToldOnceAcrossWatchers(t *testing.T) {
	s, now := headingOver(t)
	listed := []loom.Schedule{daily("news", 0.50)}
	c, _ := watching(func() []loom.Schedule { return listed })
	file := filepath.Join(t.TempDir(), "told.json")
	start := func() *loom.Watcher {
		return &loom.Watcher{Client: c, Queue: "loom", Since: now, Records: s, Now: func() time.Time { return now }, ToldFile: file}
	}
	got, err := start().Check(ctx)
	if err != nil || len(got) != 1 || got[0].Schedule != "news" {
		t.Fatalf("the first watcher: %+v %v", got, err)
	}
	const key = "forecast:news/2026-12/0.50"
	b, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(b), `"`+key+`": "2026-12-04T12:00:00Z"`) {
		t.Fatalf("what it told isn't kept: %s %v", b, err)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v, want its owner's alone", fi.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(file), ".told-*")); len(left) != 0 {
		t.Errorf("a part-written file was left: %v", left)
	}
	// Started again, and again a quarter of an hour on: told once.
	for i := 0; i < 3; i++ {
		w := start()
		if again, err := w.Check(ctx); err != nil || len(again) != 0 {
			t.Fatalf("watcher %d told it again: %+v %v", i+2, again, err)
		}
		now = now.Add(loom.ForecastLook)
		if again, err := w.Check(ctx); err != nil || len(again) != 0 {
			t.Fatalf("watcher %d told it again at its second look: %+v %v", i+2, again, err)
		}
	}
	// A watcher with no file is told what the file's watchers know.
	bare := &loom.Watcher{Client: c, Queue: "loom", Since: now, Records: s, Now: func() time.Time { return now }}
	if got, err := bare.Check(ctx); err != nil || len(got) != 1 {
		t.Errorf("a watcher with no file: %+v %v", got, err)
	}
	// A new budget is news, once, and the old budget's notice is forgotten.
	listed[0] = daily("news", 0.60)
	if got, err := start().Check(ctx); err != nil || len(got) != 1 || !strings.Contains(got[0].Body, "over its $0.60 budget") {
		t.Fatalf("a new budget: %+v %v", got, err)
	}
	if got, err := start().Check(ctx); err != nil || len(got) != 0 {
		t.Fatalf("a new budget, told again: %+v %v", got, err)
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), key) || !strings.Contains(string(b), "forecast:news/2026-12/0.60") {
		t.Errorf("the file after a new budget: %s", b)
	}
	// A file that isn't one, or is too long to read: as none, and replaced.
	for name, bad := range map[string][]byte{"not JSON": []byte("{"), "too long": []byte(`{"told":{"` + strings.Repeat("x", loom.MaxToldFile) + `":"2026-12-04T12:00:00Z"}}`)} {
		if err := os.WriteFile(file, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := start().Check(ctx); err != nil || len(got) != 1 {
			t.Errorf("%s: %+v %v", name, got, err)
		}
		if got, err := start().Check(ctx); err != nil || len(got) != 0 {
			t.Errorf("%s, then started again: %+v %v", name, got, err)
		}
	}
	// A file that can't be written: the notice still, and why it may repeat.
	nowhere := start()
	nowhere.ToldFile = filepath.Join(file, "inside-a-file", "told.json")
	got, err = nowhere.Check(ctx)
	if len(got) != 1 || !errors.Is(err, loom.ErrForecast) || !strings.Contains(err.Error(), "may be told again") {
		t.Errorf("a file that can't be written: %+v %v", got, err)
	}
	// A store that can't be read is an ErrForecast; Temporal's own error isn't.
	broken := start()
	broken.Records = brokenRecords{s}
	if got, err := broken.Check(ctx); len(got) != 0 || !errors.Is(err, loom.ErrForecast) || !strings.Contains(err.Error(), "the store's disk is gone") {
		t.Errorf("a store that can't be read: %+v %v", got, err)
	}
	down := &mocks.Client{}
	down.On("ListWorkflow", mock.Anything, mock.Anything).Return(nil, errors.New("connection refused"))
	if _, err := (&loom.Watcher{Client: down, Queue: "loom", Since: now, Records: s, ToldFile: file}).Check(ctx); err == nil || errors.Is(err, loom.ErrForecast) {
		t.Errorf("Temporal down: %v", err)
	}

	// Bounded: the last MaxToldKept told are kept, of budgets' notices only.
	many := map[string]time.Time{"run:wf/r": now, "write:wf/n0/w": now}
	for i := 0; i < loom.MaxToldKept+50; i++ {
		many[fmt.Sprintf("forecast:s%04d/2026-12/1.00", i)] = now.Add(time.Duration(i) * time.Second)
	}
	if err := loom.WriteTold(file, many); err != nil {
		t.Fatal(err)
	}
	kept := loom.ReadTold(file)
	_, oldest := kept["forecast:s0049/2026-12/1.00"]
	_, newest := kept[fmt.Sprintf("forecast:s%04d/2026-12/1.00", loom.MaxToldKept+49)]
	if len(kept) != loom.MaxToldKept || oldest || !newest {
		t.Errorf("kept %d (the oldest %v, the newest %v), want the last %d told", len(kept), oldest, newest, loom.MaxToldKept)
	}
	if fi, _ := os.Stat(file); fi.Size() > loom.MaxToldFile {
		t.Errorf("a full file is %d bytes, more than is read back (%d)", fi.Size(), loom.MaxToldFile)
	}
}
