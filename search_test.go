package loom_test

import (
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/heedle-ai/draft"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/shuttle/plan"
	"github.com/heedle-ai/warp"
)

// said records a run of program whose steps output outs, at a time i
// minutes on, and gives its commit.
func said(t *testing.T, s *warp.Store, i int, program string, outs map[string]string) warp.ID {
	t.Helper()
	return must((&loom.Recorder{Store: s}).Record(ctx, loom.RecordInput{
		Program: program, Plan: must(loom.Compile(ctx, draft.DefaultRegistry(), program)), Result: plan.Result{Outputs: outs},
		Ref: loom.DefaultRef, WorkflowID: fmt.Sprintf("wf-%d", i), RunID: fmt.Sprintf("run-%d", i), At: time.Unix(1700000000+int64(i)*60, 0),
	}))
}

// storeState is every ref of a store and how many objects it holds.
func storeState(t *testing.T, s *warp.Store) string {
	t.Helper()
	var b strings.Builder
	for _, args := range [][]string{{"for-each-ref", "--format=%(refname) %(objectname)"}, {"count-objects", "-v"}} {
		out, err := exec.Command("git", append([]string{"--git-dir", s.Dir()}, args...)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.HasPrefix(line, "size") {
				b.WriteString(line + "\n")
			}
		}
	}
	return b.String()
}

// TestInv_SearchFindsRunsByWhatStepsSaid: a search finds the runs whose
// steps' outputs, or whose program, hold words of the query, whatever
// their case or order, best first by sley's Rank, each with the step that
// said it and a line around the word; an answer's or a page's JSON is
// searched by its text, never its model or its other fields; a merge is
// never a run of its own; and the same search gives the same answer.
// (Roadmap 12.4.)
func TestInv_SearchFindsRunsByWhatStepsSaid(t *testing.T) {
	s := newStore(t)
	two := `(par (echo "a") (echo "b"))`
	tiles := said(t, s, 1, two, map[string]string{"n0": "Weather in Porto this week.", "n1": "The best azulejo museums: tiles in Lisbon, and more tiles\nat the National Tile Museum."})
	answer := said(t, s, 2, `(echo "ask")`, map[string]string{"n0": `{"pirn":1,"model":"claude-sonnet-5-5","text":"Lisbon is sunny on Friday.","inputTokens":4,"outputTokens":2}`})
	page := said(t, s, 3, `(echo "page")`, map[string]string{"n0": `{"reed":1,"url":"https://tiles.example/","title":"Tile shop","text":"Opening hours","allowed":["tiles.example"]}`})
	onlyProgram := said(t, s, 4, `(echo "find trams in Lisbon")`, map[string]string{"n0": "nothing to report"})
	said(t, s, 5, `(echo "x")`, map[string]string{"n0": "unrelated"})

	f, err := loom.Search(ctx, s, loom.DefaultRef, "  Tiles in LISBON ", loom.SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Query != "Tiles in LISBON" || f.Looked != 5 || len(f.Stopped) != 0 {
		t.Errorf("found %+v", f)
	}
	var commits []warp.ID
	for i, h := range f.Hits {
		commits = append(commits, h.Commit)
		if i > 0 && h.Score > f.Hits[i-1].Score || h.Score <= 0 {
			t.Errorf("hits out of order: %+v", f.Hits)
		}
	}
	// The run that says both words, twice, is first; every run holding
	// one of them follows ("in" is a word too); the unrelated one never.
	if len(commits) != 4 || commits[0] != tiles {
		t.Fatalf("hits %v, want four with %s first", commits, tiles)
	}
	first := f.Hits[0]
	if first.Workflow != "wf-1" || first.Run != "run-1" || first.Program != two || first.Step != "n1" || !first.At.Equal(time.Unix(1700000060, 0)) ||
		first.Said != "The best azulejo museums: tiles in Lisbon, and more tiles at the National Tile Museum." {
		t.Errorf("the first hit: %+v", first)
	}
	byCommit := map[warp.ID]loom.RunHit{}
	for _, h := range f.Hits {
		byCommit[h.Commit] = h
	}
	if h := byCommit[answer]; h.Step != "n0" || h.Said != "Lisbon is sunny on Friday." {
		t.Errorf("an answer is searched by its text: %+v", h)
	}
	if h := byCommit[onlyProgram]; h.Step != "" || h.Said != `(echo "find trams in Lisbon")` {
		t.Errorf("a program that says it: %+v", h)
	}
	// A page by its title and address; an answer never by its model or fields.
	if f, _ := loom.Search(ctx, s, loom.DefaultRef, "shop", loom.SearchOptions{}); len(f.Hits) != 1 || f.Hits[0].Commit != page || f.Hits[0].Said != "Tile shop https://tiles.example/ Opening hours" {
		t.Errorf("a page: %+v", f.Hits)
	}
	for _, q := range []string{"claude", "sonnet", "inputTokens", "pirn", "allowed", "reed"} {
		if f, _ := loom.Search(ctx, s, loom.DefaultRef, q, loom.SearchOptions{}); len(f.Hits) != 0 {
			t.Errorf("%q found %+v", q, f.Hits)
		}
	}
	// A long output is shown around the word, cut with ….
	long := said(t, s, 6, `(echo "long")`, map[string]string{"n0": strings.Repeat("lorem ipsum ", 60) + "then the azulejos shine " + strings.Repeat("dolor sit ", 60)})
	f, _ = loom.Search(ctx, s, loom.DefaultRef, "azulejos", loom.SearchOptions{})
	if len(f.Hits) != 1 || f.Hits[0].Commit != long || !strings.HasPrefix(f.Hits[0].Said, "…") || !strings.HasSuffix(f.Hits[0].Said, "…") ||
		!strings.Contains(f.Hits[0].Said, "ipsum then the azulejos shine dolor") || len([]rune(f.Hits[0].Said)) > 170 {
		t.Errorf("a long output: %+v", f.Hits)
	}
	// Nothing to find; another history; no history at all.
	for _, q := range []string{"zeppelin", "!!!", "…"} {
		if f, err := loom.Search(ctx, s, loom.DefaultRef, q, loom.SearchOptions{}); err != nil || f.Hits == nil || len(f.Hits) != 0 {
			t.Errorf("%q: %+v %v", q, f, err)
		}
	}
	if f, err := loom.Search(ctx, s, "refs/loom/other", "lisbon", loom.SearchOptions{}); err != nil || len(f.Hits) != 0 || f.Looked != 0 {
		t.Errorf("another history: %+v %v", f, err)
	}
	// Steps only: the program's own words find nothing, the steps' still do.
	if f, _ := loom.Search(ctx, s, loom.DefaultRef, "trams", loom.SearchOptions{StepsOnly: true}); len(f.Hits) != 0 {
		t.Errorf("steps only found a program: %+v", f.Hits)
	}
	if f, _ := loom.Search(ctx, s, loom.DefaultRef, "sunny", loom.SearchOptions{StepsOnly: true}); len(f.Hits) != 1 || f.Hits[0].Step != "n0" || f.Hits[0].Program != `(echo "ask")` {
		t.Errorf("steps only: %+v", f.Hits)
	}
	// The same search, the same answer: again, and with a cache, cold and warm.
	want, _ := loom.Search(ctx, s, loom.DefaultRef, "tiles in lisbon", loom.SearchOptions{})
	cache := &loom.SearchCache{}
	for i := 0; i < 3; i++ {
		for _, c := range []*loom.SearchCache{nil, cache} {
			if got, err := loom.Search(ctx, s, loom.DefaultRef, "tiles in lisbon", loom.SearchOptions{Cache: c}); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("the search changed:\n%+v\n%+v %v", want, got, err)
			}
		}
	}
}

// TestInv_SearchIsBounded: a search takes a query of 1 to MaxSearchQuery
// bytes of text, answers at most MaxSearchResults runs, looks at most
// MaxSearchWalk records back, reads no output over MaxSearchOutput and at
// most MaxSearchBytes in all, and says in Stopped each time one of these
// stopped it early. (Roadmap 12.4.)
func TestInv_SearchIsBounded(t *testing.T) {
	s := newStore(t)
	for _, bad := range []string{"", "   ", strings.Repeat("a", loom.MaxSearchQuery+1), "tiles \xff"} {
		if _, err := loom.Search(ctx, s, loom.DefaultRef, bad, loom.SearchOptions{}); !errors.Is(err, warp.ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := loom.Search(ctx, s, loom.DefaultRef, strings.Repeat("a", loom.MaxSearchQuery), loom.SearchOptions{}); err != nil {
		t.Errorf("a query at the bound: %v", err)
	}
	// One record past the walk, and it holds the only "zeppelin"; an output
	// over the bound holds the only "leviathan".
	said(t, s, 0, `(echo "old")`, map[string]string{"n0": "a zeppelin, long ago"})
	said(t, s, 1, `(echo "big")`, map[string]string{"n0": strings.Repeat("x ", loom.MaxSearchOutput/2) + "leviathan"})
	for i := 2; i <= loom.MaxSearchWalk; i++ {
		said(t, s, i, `(echo "x")`, map[string]string{"n0": fmt.Sprintf("tram %d", i)})
	}
	f, err := loom.Search(ctx, s, loom.DefaultRef, "tram", loom.SearchOptions{})
	walk := fmt.Sprintf("Only the latest %d records of this history were searched.", loom.MaxSearchWalk)
	if err != nil || len(f.Hits) != loom.MaxSearchResults || f.Looked != loom.MaxSearchWalk ||
		!reflect.DeepEqual(f.Stopped, []string{walk, "1 outputs over 256 KiB weren't searched.", fmt.Sprintf("Only the best %d runs are listed; more matched.", loom.MaxSearchResults)}) {
		t.Fatalf("tram: %d hits, looked at %d, stopped %q, %v", len(f.Hits), f.Looked, f.Stopped, err)
	}
	for _, q := range []string{"zeppelin", "leviathan"} {
		if f, err := loom.Search(ctx, s, loom.DefaultRef, q, loom.SearchOptions{}); err != nil || len(f.Hits) != 0 || f.Stopped[0] != walk {
			t.Errorf("%s was found past a bound: %+v %v", q, f.Hits, err)
		}
	}
	// A history whose records hold more than a search reads: it stops, and
	// says after how many.
	fat := newStore(t)
	each := loom.MaxSearchOutput - 1024
	n := loom.MaxSearchBytes/each + 6
	for i := 0; i < n; i++ {
		said(t, fat, i, `(echo "x")`, map[string]string{"n0": fmt.Sprintf("needle %d ", i) + strings.Repeat("pad ", each/4)})
	}
	f, err = loom.Search(ctx, fat, loom.DefaultRef, "needle", loom.SearchOptions{})
	if err != nil || f.Looked >= n || f.Looked < n-12 || len(f.Hits) != f.Looked ||
		!reflect.DeepEqual(f.Stopped, []string{fmt.Sprintf("Only the latest %d records were searched: they hold the 8 MiB a search reads.", f.Looked)}) {
		t.Errorf("a fat history: looked at %d of %d, %d hits, stopped %q, %v", f.Looked, n, len(f.Hits), f.Stopped, err)
	}
}

// TestInv_SearchChangesNothing: searching moves no ref and writes no
// object, with a cache or without; and what a search has of a store
// (SearchStore) has no way to write. (Roadmap 12.4.)
func TestInv_SearchChangesNothing(t *testing.T) {
	s := newStore(t)
	for i := 0; i < 6; i++ {
		said(t, s, i, `(echo "x")`, map[string]string{"n0": fmt.Sprintf("tiles in Lisbon, part %d", i)})
	}
	before := storeState(t, s)
	if !strings.Contains(before, loom.DefaultRef) {
		t.Fatalf("nothing recorded: %s", before)
	}
	cache := &loom.SearchCache{}
	found := 0
	for _, q := range []string{"tiles", "lisbon part", "x", "nothing", "echo", strings.Repeat("y", loom.MaxSearchQuery)} {
		for _, c := range []*loom.SearchCache{nil, cache, cache} {
			f, err := loom.Search(ctx, s, loom.DefaultRef, q, loom.SearchOptions{Cache: c})
			if err != nil {
				t.Fatal(err)
			}
			found += len(f.Hits)
		}
	}
	if found < 30 {
		t.Fatalf("the searches found %d runs: the check would be vacuous", found)
	}
	if after := storeState(t, s); after != before {
		t.Errorf("searching changed the store:\n%s\n%s", before, after)
	}
	st := reflect.TypeOf((*loom.SearchStore)(nil)).Elem()
	reads := map[string]bool{"Resolve": true, "Log": true, "Files": true, "Blobs": true}
	for i := 0; i < st.NumMethod(); i++ {
		if !reads[st.Method(i).Name] {
			t.Errorf("SearchStore has %s, which isn't a known read", st.Method(i).Name)
		}
	}
}
