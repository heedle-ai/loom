package loom

import (
	"context"
	"time"

	"github.com/heedle-ai/shuttle/plan"

	"github.com/heedle-ai/warp"
)

// CheckUnion exposes the merge's postcondition to tests.
var CheckUnion = checkUnion

// RerunOptions exposes the options re-runs start with.
var RerunOptions = rerunOptions

// ReadIndex exposes a record's beliefs index: question -> run ID.
func ReadIndex(ctx context.Context, s History, commit warp.ID) (map[string]string, error) {
	idx, err := readIndex(ctx, s, commit)
	return idx.runs, err
}

// SetHashBlob replaces how Counted hashes an output, until the test ends.
func SetHashBlob(f func(context.Context, []byte) (warp.ID, error)) func() {
	old := hashBlob
	hashBlob = f
	return func() { hashBlob = old }
}

// SetNoteRecorded replaces how Record notes a record, until the test ends.
func SetNoteRecorded(f func(context.Context, *warp.Store, string, string, string, time.Time, plan.Plan, map[string]string) error) func() {
	old := noteRecorded
	noteRecorded = f
	return func() { noteRecorded = old }
}

// LastTry exposes when Record gives up noting a record.
var LastTry = lastTry

// ReadTold and WriteTold expose how a Watcher keeps the budget notices it
// has told in its ToldFile.
var (
	ReadTold  = readTold
	WriteTold = writeTold
)

// ClaudeKinds exposes which activities are Claude steps, and of what kind.
var ClaudeKinds = claudeKinds

// SearchByWalking is Search as it found before warp could grep: every
// record read, none found by git.
func SearchByWalking(ctx context.Context, s SearchStore, ref, query string, opt SearchOptions) (Found, error) {
	return search(ctx, s, ref, query, opt, false)
}

// Needles exposes what a search has git look for.
func Needles(query string) ([]string, bool) {
	words := map[string]bool{}
	for _, w := range searchWords(query) {
		words[w] = true
	}
	return needles(words)
}
