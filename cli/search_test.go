package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heedle-ai/draft"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/shuttle/plan"
	"github.com/heedle-ai/warp"
)

// TestInv_SearchCommand: loom search prints the runs whose steps said the
// words, best first, each with its commit, time, workflow and run, its
// program and the step's line; says when nothing does; refuses a query
// that is empty or too long, or no store; and never creates a store.
// (Roadmap 12.4.)
func TestInv_SearchCommand(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "store.git")
	s, err := warp.Init(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	src := `(pipe (echo "museums") echo)`
	p, err := loom.Compile(ctx, draft.DefaultRegistry(), src)
	if err != nil {
		t.Fatal(err)
	}
	for i, out := range []string{"Weather in Porto.", "The best tiles in Lisbon: tiles, tiles.\x1b[31m", "Lisbon by tram."} {
		if _, err := (&loom.Recorder{Store: s}).Record(ctx, loom.RecordInput{Program: src, Plan: p, Result: plan.Result{Outputs: map[string]string{"n0": "museums", "n1": out}},
			Ref: loom.DefaultRef, WorkflowID: "wf", RunID: "run-" + string(rune('a'+i)), At: time.Date(2026, 12, 1+i, 9, 30, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := run(ctx, []string{"search", "-store", dir, "tiles in Lisbon"}, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 9 || !strings.HasSuffix(lines[0], "  2026-12-02 09:30  wf run-b") || lines[1] != `  (pipe (echo "museums") echo)` ||
		lines[2] != `  n1: The best tiles in Lisbon: tiles, tiles.\u001b[31m` || !strings.Contains(out.String(), "n1: Lisbon by tram.") || !strings.Contains(out.String(), "n1: Weather in Porto.") {
		t.Errorf("search printed:\n%s", out.String())
	}
	out.Reset()
	if err := run(ctx, []string{"search", "-store", dir, "zeppelin"}, &out); err != nil || out.String() != "no run among the latest 3 records on refs/loom/runs says that\n" {
		t.Errorf("nothing found: %v %q", err, out.String())
	}
	for _, bad := range [][]string{{"search", "-store", dir}, {"search", "tiles"}, {"search", "-store", dir, "a", "b"}, {"search", "-store", dir, "  "},
		{"search", "-store", dir, strings.Repeat("a", loom.MaxSearchQuery+1)}, {"search", "-store", filepath.Join(t.TempDir(), "none.git"), "tiles"}} {
		if err := run(ctx, bad, &out); err == nil {
			t.Errorf("%v was accepted", bad[:len(bad)-1])
		}
	}
	if err := run(ctx, []string{"search", "-store", dir, "  "}, &out); err == nil || !strings.Contains(err.Error(), "search: a search is 1 to 200 bytes of text") {
		t.Errorf("an empty query: %v", err)
	}
}
