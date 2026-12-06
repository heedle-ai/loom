package loom_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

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
	// A merge is no run of its own: its record holds its first parent's
	// run again, under the merge's own run ID, and is never listed.
	h := newHist(t)
	one := h.ask(loom.DefaultRef, "one", "an azulejo, first")
	h.branch(loom.DefaultRef, "refs/loom/side")
	h.ask("refs/loom/side", "side", "an azulejo, on the side")
	three := h.ask(loom.DefaultRef, "three", "an azulejo, third")
	merged, err := h.merge(loom.DefaultRef, "refs/loom/side", "")
	if err != nil || h.head(loom.DefaultRef) != merged.Commit || merged.Commit == three {
		t.Fatalf("merge: %+v %v", merged, err)
	}
	for _, find := range []func(context.Context, loom.SearchStore, string, string, loom.SearchOptions) (loom.Found, error){loom.Search, loom.SearchByWalking} {
		f, err := find(ctx, h.s, loom.DefaultRef, "azulejo", loom.SearchOptions{})
		var got []warp.ID
		for _, hit := range f.Hits {
			got = append(got, hit.Commit)
		}
		slices.Sort(got)
		want := []warp.ID{one, three}
		slices.Sort(want)
		if err != nil || !reflect.DeepEqual(got, want) || f.Looked != 2 {
			t.Errorf("after a merge: found %v of %d records, %v; want the two runs %v, never the merge %s", got, f.Looked, err, want, merged.Commit)
		}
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

// run is one record for imported: a program and what its steps said.
type run struct {
	program string
	outs    map[string]string
}

// imported records n runs on DefaultRef in one git process (git
// fast-import), run i a minute after run i-1, as Record lays a record out:
// program.draft, outputs/<node>, and the workflow's and run's trailers. It
// gives their commits, oldest first. (Record costs a dozen git processes
// a run, too many for a history as long as a search looks back.)
func imported(t *testing.T, s *warp.Store, n int, runs func(i int) run) []warp.ID {
	t.Helper()
	var in bytes.Buffer
	blobs := map[string]int{} // each content's mark: content many runs share is sent once
	blob := func(content string) int {
		if _, ok := blobs[content]; !ok {
			blobs[content] = 1<<20 + len(blobs)
			fmt.Fprintf(&in, "blob\nmark :%d\ndata %d\n%s\n", blobs[content], len(content), content)
		}
		return blobs[content]
	}
	for i := 0; i < n; i++ {
		r := runs(i)
		program := blob(r.program)
		outs := map[string]int{}
		for node, out := range r.outs {
			outs[node] = blob(out)
		}
		msg := fmt.Sprintf("run-%d\n\n%s: wf-%d\n%s: run-%d\n", i, loom.TrailerWorkflow, i, loom.TrailerRun, i)
		fmt.Fprintf(&in, "commit %s\nmark :%d\ncommitter loom <loom@heedle.ai> %d +0000\ndata %d\n%s\n", loom.DefaultRef, i+1, 1700000000+60*i, len(msg), msg)
		if i > 0 {
			fmt.Fprintf(&in, "from :%d\n", i)
		}
		fmt.Fprintf(&in, "deleteall\nM 100644 :%d program.draft\n", program)
		for node, mark := range outs {
			fmt.Fprintf(&in, "M 100644 :%d outputs/%s\n", mark, node)
		}
	}
	cmd := exec.Command("git", "--git-dir", s.Dir(), "fast-import", "--quiet")
	cmd.Stdin = &in
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import: %v\n%s", err, out)
	}
	out, err := exec.Command("git", "--git-dir", s.Dir(), "rev-list", "--reverse", loom.DefaultRef).Output()
	if err != nil {
		t.Fatal(err)
	}
	var ids []warp.ID
	for _, id := range strings.Fields(string(out)) {
		ids = append(ids, warp.ID(id))
	}
	if len(ids) != n {
		t.Fatalf("imported %d records, want %d", len(ids), n)
	}
	return ids
}

// TestInv_SearchIsBounded: a search takes a query of 1 to MaxSearchQuery
// bytes of text, answers at most MaxSearchResults runs, looks at most
// MaxSearchWalk records back, reads at most MaxSearchRead of the records
// git found, no output over MaxSearchOutput and at most MaxSearchBytes in
// all, and says in Stopped each time one of these, or one of git's own
// bounds, stopped it early; Looked is then how many of the latest records
// the answer covers. (Roadmap 12.4.)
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
	// A query of as many words as fit, each a word for git, is still one
	// git can take.
	if find, ok := loom.Needles(strings.Repeat("i ", loom.MaxSearchQuery/2)); !ok || len(find) > warp.MaxGrepWords {
		t.Errorf("needles: %d, %v", len(find), ok)
	}
	var many []string
	for i := 0; len(strings.Join(many, " ")) < loom.MaxSearchQuery-4; i++ {
		many = append(many, fmt.Sprintf("%c%c", 'a'+i/26, 'a'+i%26))
	}
	if find, ok := loom.Needles(strings.Join(many, " ") + " ik"); !ok || len(find) != len(many)+5 || len(find) > warp.MaxGrepWords {
		t.Errorf("the most needles a query makes: %d for %d words, %v", len(find), len(many)+1, ok)
	}

	// One record more than a search walks. The oldest holds the only
	// "zeppelin"; the next, the last a search reaches, the only
	// "dirigible"; one holds the only "leviathan", in an output over the
	// bound; the rest say "tram".
	n := loom.MaxSearchWalk + 1
	commits := imported(t, s, n, func(i int) run {
		switch i {
		case 0:
			return run{`(echo "old")`, map[string]string{"n0": "a zeppelin, long ago"}}
		case 1:
			return run{`(echo "old")`, map[string]string{"n0": "a dirigible, nearly as long ago"}}
		case n - 10:
			return run{`(echo "big")`, map[string]string{"n0": strings.Repeat("x ", loom.MaxSearchOutput/2) + "leviathan"}}
		}
		return run{`(echo "x")`, map[string]string{"n0": fmt.Sprintf("tram %d", i)}}
	})
	walk := fmt.Sprintf("Only the latest %d records of this history were searched.", loom.MaxSearchWalk)
	f, err := loom.Search(ctx, s, loom.DefaultRef, "zeppelin", loom.SearchOptions{})
	if err != nil || len(f.Hits) != 0 || f.Looked != loom.MaxSearchWalk || !reflect.DeepEqual(f.Stopped, []string{walk}) {
		t.Errorf("zeppelin, past the walk: %+v %v", f, err)
	}
	// Git finds the one record that says it, however far back it is.
	f, err = loom.Search(ctx, s, loom.DefaultRef, "Dirigible", loom.SearchOptions{})
	if err != nil || len(f.Hits) != 1 || f.Hits[0].Commit != commits[1] || f.Hits[0].Run != "run-1" || f.Looked != loom.MaxSearchWalk || !reflect.DeepEqual(f.Stopped, []string{walk}) {
		t.Errorf("dirigible, the last record of the walk: %+v %v", f, err)
	}
	f, err = loom.Search(ctx, s, loom.DefaultRef, "leviathan", loom.SearchOptions{})
	if err != nil || len(f.Hits) != 0 || !reflect.DeepEqual(f.Stopped, []string{walk, "1 outputs over 256 KiB weren't searched."}) {
		t.Errorf("leviathan, in an output over the bound: %+v %v", f.Stopped, err)
	}
	// More records say "tram" than a search reads: it reads the latest
	// MaxSearchRead of them, lists the best MaxSearchResults, and says both.
	f, err = loom.Search(ctx, s, loom.DefaultRef, "tram", loom.SearchOptions{})
	looked := loom.MaxSearchRead + 1 // the record with the big output is among them, and says no "tram"
	if err != nil || len(f.Hits) != loom.MaxSearchResults || f.Looked != looked || !reflect.DeepEqual(f.Stopped, []string{
		fmt.Sprintf("Only the latest %d records were searched: %d of them could hold the words, as many as a search reads.", looked, loom.MaxSearchRead),
		fmt.Sprintf("Only the best %d runs are listed; more matched.", loom.MaxSearchResults)}) {
		t.Errorf("tram: %d hits, looked at %d, stopped %q, %v", len(f.Hits), f.Looked, f.Stopped, err)
	}
	for _, h := range f.Hits {
		if !slices.Contains(commits[n-looked:], h.Commit) {
			t.Errorf("tram found %s, which is past what it read", h.Run)
		}
	}
	// A word git can't find for it (no ASCII letter or digit): the latest
	// MaxSearchRead records are read, as every search did before.
	f, err = loom.Search(ctx, s, loom.DefaultRef, "трамвай", loom.SearchOptions{})
	if err != nil || len(f.Hits) != 0 || f.Looked != loom.MaxSearchRead || len(f.Stopped) != 2 ||
		f.Stopped[0] != fmt.Sprintf("Only the latest %d records were searched: %d of them could hold the words, as many as a search reads.", loom.MaxSearchRead, loom.MaxSearchRead) {
		t.Errorf("a word git can't find: looked at %d, stopped %q, %v", f.Looked, f.Stopped, err)
	}

	// A hostile record: more files that hold the word than git's answer
	// may name. The search stops there and says so; it is found, and so
	// is what is newer, never what is older.
	hostile := newStore(t)
	commits = imported(t, hostile, 6, func(i int) run {
		outs := map[string]string{"n0": fmt.Sprintf("kraken %d", i)}
		if i == 3 {
			for f := 0; f <= warp.MaxGrepOutput/250; f++ {
				outs[fmt.Sprintf("%0250d", f)] = "kraken"
			}
		}
		return run{`(echo "x")`, outs}
	})
	f, err = loom.Search(ctx, hostile, loom.DefaultRef, "kraken", loom.SearchOptions{})
	if err != nil || len(f.Hits) != 3 || f.Looked != 3 || !reflect.DeepEqual(f.Stopped, []string{"Only the latest 3 records were searched: git stopped there, at the most it answers or the longest it may take."}) {
		t.Errorf("a hostile record: %d hits, looked at %d, stopped %q, %v", len(f.Hits), f.Looked, f.Stopped, err)
	}
	for _, h := range f.Hits {
		if !slices.Contains(commits[3:], h.Commit) {
			t.Errorf("found %s past where git stopped", h.Run)
		}
	}

	// A history whose records hold more than a search reads: it stops, and
	// says after how many.
	fat := newStore(t)
	each := loom.MaxSearchOutput - 1024
	n = loom.MaxSearchBytes/each + 6
	imported(t, fat, n, func(i int) run {
		return run{`(echo "x")`, map[string]string{"n0": fmt.Sprintf("needle %d ", i) + strings.Repeat("pad ", each/4)}}
	})
	f, err = loom.Search(ctx, fat, loom.DefaultRef, "needle", loom.SearchOptions{})
	if err != nil || f.Looked >= n || f.Looked < n-12 || len(f.Hits) != f.Looked ||
		!reflect.DeepEqual(f.Stopped, []string{fmt.Sprintf("Only the latest %d records were searched: they hold the 8 MiB a search reads.", f.Looked)}) {
		t.Errorf("a fat history: looked at %d of %d, %d hits, stopped %q, %v", f.Looked, n, len(f.Hits), f.Stopped, err)
	}
}

// TestInv_SearchOfRepeatedOutputsIsBounded: runs that repeat an output
// (a schedule that fetches the same page every hour) are one blob in the
// store but a document each to rank, so each record's text counts against
// MaxSearchBytes whether or not another record holds the same: the search
// answers, stops with its sentence, and allocates no more than a few
// times its bound. (Review of roadmap 12, A1: 500 runs of one 40 KiB page
// made every search fail, "these records are more than a search can
// rank"; with eight shared 250 KiB outputs a run, one search allocated
// 4,259 MiB before failing.)
func TestInv_SearchOfRepeatedOutputsIsBounded(t *testing.T) {
	stoppedAt := func(f loom.Found) string {
		return fmt.Sprintf("Only the latest %d records were searched: they hold the 8 MiB a search reads.", f.Looked)
	}
	// The same 40 KiB page, 500 times.
	s := newStore(t)
	page := strings.Repeat("the weather in lisbon today ", (40<<10)/28)
	imported(t, s, 500, func(i int) run {
		return run{fmt.Sprintf(`(fetch "https://example.com/%d")`, i), map[string]string{"n0": page}}
	})
	for _, opt := range []loom.SearchOptions{{}, {StepsOnly: true}, {Cache: &loom.SearchCache{}}} {
		f, err := loom.Search(ctx, s, loom.DefaultRef, "lisbon", opt)
		if err != nil || len(f.Hits) != loom.MaxSearchResults || f.Looked < 150 || f.Looked > loom.MaxSearchBytes/len(page) ||
			len(f.Stopped) != 2 || f.Stopped[0] != stoppedAt(f) {
			t.Errorf("the same page 500 times (%+v): %d hits, looked at %d, stopped %q, %v", opt, len(f.Hits), f.Looked, f.Stopped, err)
		}
	}
	// A word no record says is still answered, with nothing.
	if f, err := loom.Search(ctx, s, loom.DefaultRef, "zeppelin", loom.SearchOptions{}); err != nil || len(f.Hits) != 0 || f.Looked != 500 || len(f.Stopped) != 0 {
		t.Errorf("zeppelin: %+v %v", f, err)
	}
	// Eight outputs of 250 KiB a run, the same in every run: 2 MiB in the
	// store, 1000 MiB if every record's copy were built.
	s = newStore(t)
	big := strings.Repeat("the weather in lisbon today ", (250<<10)/28)
	imported(t, s, 500, func(i int) run {
		outs := map[string]string{}
		for k := 0; k < 8; k++ {
			outs[fmt.Sprintf("n%d", k)] = big
		}
		return run{fmt.Sprintf(`(fetch "https://example.com/%d")`, i), outs}
	})
	for _, find := range []func(context.Context, loom.SearchStore, string, string, loom.SearchOptions) (loom.Found, error){loom.Search, loom.SearchByWalking} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		f, err := find(ctx, s, loom.DefaultRef, "lisbon", loom.SearchOptions{})
		runtime.ReadMemStats(&after)
		if err != nil || len(f.Hits) != f.Looked || f.Looked < 2 || f.Looked > 4 || len(f.Stopped) != 1 || f.Stopped[0] != stoppedAt(f) {
			t.Errorf("eight shared outputs a run: %d hits, looked at %d, stopped %q, %v", len(f.Hits), f.Looked, f.Stopped, err)
		}
		// (All it allocates while it works, not what it holds at once:
		// some 18 times what it reads, for the words and lines it cuts.)
		if mib := (after.TotalAlloc - before.TotalAlloc) >> 20; mib > 32*loom.MaxSearchBytes>>20 {
			t.Errorf("one search allocated %d MiB; it reads at most %d", mib, loom.MaxSearchBytes>>20)
		}
	}
	// What an answer says can be three times its bytes (in JSON, each
	// byte that isn't text reads as U+FFFD): still counted, still answered.
	s = newStore(t)
	noise := strings.Repeat("\xff", 200<<10)
	imported(t, s, 60, func(i int) run {
		return run{`(echo "x")`, map[string]string{"n0": fmt.Sprintf(`{"text":"%s lisbon %d"}`, noise, i)}}
	})
	if f, err := loom.Search(ctx, s, loom.DefaultRef, "lisbon", loom.SearchOptions{}); err != nil || len(f.Hits) != f.Looked || f.Looked < 10 || f.Looked > 14 || len(f.Stopped) != 1 || f.Stopped[0] != stoppedAt(f) {
		t.Errorf("answers that aren't text: %d hits, looked at %d, stopped %q, %v", len(f.Hits), f.Looked, f.Stopped, err)
	}
}

// countedStore is a store that counts the records a search lists the files of
// and the searches it has git make.
type countedStore struct {
	*warp.Store
	files, greps int
}

func (c *countedStore) Files(ctx context.Context, tree warp.ID) ([]warp.File, error) {
	c.files++
	return c.Store.Files(ctx, tree)
}

func (c *countedStore) Grep(ctx context.Context, commits []warp.ID, words, paths []string) ([]warp.ID, int, error) {
	c.greps++
	return c.Store.Grep(ctx, commits, words, paths)
}

// TestInv_SearchReadsOnlyWhatGitFound: git finds, in one Grep over the
// whole walk, and a search then reads only the records it found: what a
// search costs grows with the records that hold its words, not with the
// history. (Roadmap 12.4: finding read every record, two git processes
// each, so a search stopped at 500 records.)
func TestInv_SearchReadsOnlyWhatGitFound(t *testing.T) {
	s := newStore(t)
	n := loom.MaxSearchWalk
	commits := imported(t, s, n, func(i int) run {
		said := fmt.Sprintf("tram %d", i)
		if i == 7 || i == n/2 {
			said = "the Dirigible lands"
		}
		return run{fmt.Sprintf(`(echo "%d")`, i%5), map[string]string{"n0": said}}
	})
	c := &countedStore{Store: s}
	real := countGit(t)
	f, err := loom.Search(ctx, c, loom.DefaultRef, "dirigible zeppelin", loom.SearchOptions{})
	processes := real()
	if err != nil || len(f.Hits) != 2 || f.Looked != n || len(f.Stopped) != 0 || !slices.Contains([]warp.ID{commits[7], commits[n/2]}, f.Hits[0].Commit) {
		t.Fatalf("found %+v %v", f, err)
	}
	if c.greps != 1 || c.files != 2 {
		t.Errorf("%d records: git searched %d times and %d records were read; want 1 and 2", n, c.greps, c.files)
	}
	// Resolve (3), Log (2), Grep (2), Files of two records (2 each), Blobs (1).
	if processes > 12 {
		t.Errorf("a search of %d records ran git %d times", n, processes)
	}
	// Nothing found: nothing read.
	*c = countedStore{Store: s}
	if f, err := loom.Search(ctx, c, loom.DefaultRef, "zeppelin", loom.SearchOptions{}); err != nil || len(f.Hits) != 0 || f.Looked != n || c.greps != 1 || c.files != 0 {
		t.Errorf("nothing to find: %+v %v, %d searches, %d records read", f, err, c.greps, c.files)
	}
}

// countGit puts a git on PATH that logs each run before running the real
// one, and returns how many runs there have been since.
func countGit(t *testing.T) func() int {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "runs")
	script := fmt.Sprintf("#!/bin/sh\necho run >> %q\nexec %q \"$@\"\n", log, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), "run")
	}
}

// TestInv_SearchFindsWhatWalkingFound: on a history within the old bound
// (500 records), a search that has git find answers with the same runs as
// the search before it, which read every record: the same commits, each
// with the same step and line, whatever the words' case, in any script,
// beside punctuation or inside JSON; and when every record could hold the
// words, the same answer exactly, scores and order too. What differs is
// only the scores, and so sometimes the order, when git narrowed the
// records: Rank scores a run against the records it is given, which are
// now the ones git found. The only letters outside ASCII that lower-case
// into it are the two a search has git look for by name. (Roadmap 12.4.)
func TestInv_SearchFindsWhatWalkingFound(t *testing.T) {
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if l := unicode.ToLower(r); l < 0x80 && r != 'İ' && r != 'K' {
			t.Errorf("%U lower-cases to %q: a search must have git look for it too", r, l)
		}
	}
	said := []string{
		"The best azulejo museums: tiles in Lisbon, and more tiles\nat the National Tile Museum.",
		"Weather in Porto this week.",
		`{"pirn":1,"model":"claude-sonnet-5-5","text":"Lisbon is sunny on Friday.\nTILES everywhere.","inputTokens":4,"outputTokens":2}`,
		`{"reed":1,"url":"https://tiles.example/shop","title":"Tile shop","text":"Opening hours","allowed":["tiles.example"]}`,
		"LISBON BY TRAM",
		"snake_tiles and kebab-tiles, (tiles), tiles2go",
		"Un ÉLAN nouveau, un café crème",
		"İstanbul and Kadıköy by ferry; ISTANBUL in capitals",
		"Water boils at 373 K, or 100 degrees",
		`{"text":"café in İstanbul, 300 K"}`,
		"Трамвай в Лиссабоне. ΑΘΗΝΑ. 東京タワー",
		"bin\x00ary bytes \xff\xfe then tiles",
		"nothing to report",
		"kiwi bike milk kitchen wiki",
		"",
	}
	s := newStore(t)
	n := 60
	imported(t, s, n, func(i int) run {
		outs := map[string]string{"n0": said[i%len(said)]}
		if i%3 == 0 {
			outs["n1"] = fmt.Sprintf("step two of run %d", i)
		}
		program := fmt.Sprintf(`(pipe (echo "q%d") echo)`, i%4)
		if i%10 == 0 {
			program = `(pipe (echo "find trams in Lisbon") echo)`
		}
		return run{program, outs}
	})
	narrowed, whole, walked := 0, 0, &loom.SearchCache{}
	for _, q := range []string{
		"tiles", "Tiles in LISBON", "lisbon", "tile", "museum museums", "porto", "sunny friday", "shop", "example", "claude sonnet", "inputTokens",
		"tram", "trams", "snake", "kebab", "tiles2go", "2go", "élan", "ÉLAN", "elan", "café", "cafe", "crème", "istanbul", "İstanbul", "ISTANBUL", "kadıköy",
		"k", "373 k", "300", "i", "ferry", "трамвай", "ТРАМВАЙ", "лиссабоне", "αθηνα", "東京タワー", "bytes", "binary", "ary", "report", "kiwi", "bike milk",
		"kitchen wiki", "find", "q1", "step two", "run 17", "17", "zeppelin", "u0130stanbul", "u00e9", "n0", "outputs", "0", "3",
	} {
		for _, opt := range []loom.SearchOptions{{}, {StepsOnly: true}} {
			// (Walking with a cache answers as without, and lists each
			// record's files once for all these searches.)
			opt.Cache = walked
			was, err := loom.SearchByWalking(ctx, s, loom.DefaultRef, q, opt)
			if err != nil {
				t.Fatal(err)
			}
			opt.Cache = nil
			c := &countedStore{Store: s}
			now, err := loom.Search(ctx, c, loom.DefaultRef, q, opt)
			if err != nil {
				t.Fatal(err)
			}
			if len(was.Hits) >= loom.MaxSearchResults {
				t.Fatalf("%q matches %d runs: the comparison needs every one listed", q, len(was.Hits))
			}
			if c.files == n || c.greps == 0 {
				// Every record could hold the words: the same answer exactly.
				whole++
				if !reflect.DeepEqual(now, was) {
					t.Errorf("%q (%+v): the answer changed:\n%+v\n%+v", q, opt, was, now)
				}
				continue
			}
			narrowed++
			if now.Looked != was.Looked || !reflect.DeepEqual(now.Stopped, was.Stopped) || len(now.Hits) != len(was.Hits) {
				t.Errorf("%q (%+v): %d hits of %d records, stopped %q; walking found %d of %d, stopped %q", q, opt, len(now.Hits), now.Looked, now.Stopped, len(was.Hits), was.Looked, was.Stopped)
				continue
			}
			old := map[warp.ID]loom.RunHit{}
			for _, h := range was.Hits {
				old[h.Commit] = h
			}
			for i, h := range now.Hits {
				w, ok := old[h.Commit]
				if w.Score, h.Score = 0, 0; !ok || !reflect.DeepEqual(h, w) {
					t.Errorf("%q (%+v): found %+v; walking found %+v", q, opt, h, w)
				}
				// Rank's order: best first, equal scores by commit.
				if i > 0 {
					if a, b := now.Hits[i-1], now.Hits[i]; a.Score < b.Score || a.Score == b.Score && a.Commit > b.Commit {
						t.Errorf("%q: hits out of order at %d", q, i)
					}
				}
			}
		}
	}
	if narrowed < 40 || whole < 10 {
		t.Fatalf("git narrowed %d searches and left %d whole: the comparison would be vacuous", narrowed, whole)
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
	reads := map[string]bool{"Resolve": true, "Log": true, "Files": true, "Blobs": true, "Grep": true}
	for i := 0; i < st.NumMethod(); i++ {
		if !reads[st.Method(i).Name] {
			t.Errorf("SearchStore has %s, which isn't a known read", st.Method(i).Name)
		}
	}
}
