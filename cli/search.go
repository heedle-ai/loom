package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/warp"
)

// search prints the runs on ref whose steps said words of query (roadmap
// 12.4; loom.Search): each with its commit, when it was recorded and its
// workflow and run, its program's first line, and a line of what the step
// said. It only reads the store.
func search(ctx context.Context, out io.Writer, store, ref, query string) error {
	s, err := warp.Open(ctx, store)
	if err != nil {
		return err
	}
	found, err := loom.Search(ctx, s, ref, query, loom.SearchOptions{})
	if errors.Is(err, warp.ErrInvalid) {
		return fmt.Errorf("search: %s", strings.TrimPrefix(err.Error(), warp.ErrInvalid.Error()+": "))
	}
	if err != nil {
		return err
	}
	for _, h := range found.Hits {
		line, _, _ := strings.Cut(strings.TrimSpace(h.Program), "\n")
		fmt.Fprintf(out, "%.12s  %s  %s %s\n  %s\n", h.Commit, h.At.UTC().Format("2006-01-02 15:04"), h.Workflow, h.Run, printable(line))
		if h.Step != "" {
			fmt.Fprintf(out, "  %s: %s\n", h.Step, printable(h.Said))
		}
	}
	if len(found.Hits) == 0 {
		fmt.Fprintf(out, "no run among the latest %d records on %s says that\n", found.Looked, ref)
	}
	for _, why := range found.Stopped {
		fmt.Fprintln(out, why)
	}
	return nil
}
