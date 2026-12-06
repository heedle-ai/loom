package loom

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// What a watcher told of budgets, kept between watchers (the review of
// roadmap 12, B2): a Watcher remembers what it told only while it runs,
// so every heedle up told again of a schedule still heading over its
// budget. With a ToldFile it keeps the keys of those notices (the
// schedule, the month and the budget: Forecast.noticeKey) in a small JSON
// file, and a watcher started again reads them before it tells anything.
//
// Only budgets' notices are kept. A run that ended before a watcher
// started isn't news to it (Watcher.Since), and a write, a form or a
// wheel that still waits is worth telling again.

// MaxToldKept bounds how many notices a ToldFile keeps, the last told
// first, and MaxToldFile how many bytes of one are read. A watcher keeps
// one for each schedule heading over its budget this month, and forgets
// last month's, a changed budget's and a deleted schedule's, so the file
// is far smaller unless a queue has more such schedules than this.
const (
	MaxToldKept = 1000
	MaxToldFile = 1 << 20
)

// toldFile is a ToldFile's JSON.
type toldFile struct {
	// Told is when each notice was told, by its key.
	Told map[string]time.Time `json:"told"`
}

// readTold is the budget notices path says were told: none if it isn't
// there, is longer than MaxToldFile or isn't a ToldFile, since a file
// that can't be used must never stop a watcher. It is written again at
// the next look that changes anything.
func readTold(path string) map[string]time.Time {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxToldFile+1))
	if err != nil || len(b) > MaxToldFile {
		return nil
	}
	var t toldFile
	if json.Unmarshal(b, &t) != nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, k := range newestTold(t.Told) {
		out[k] = t.Told[k]
	}
	return out
}

// newestTold is the keys of told's budget notices, the last told first
// (equal times by key), at most MaxToldKept of them.
func newestTold(told map[string]time.Time) []string {
	var keys []string
	for k := range told {
		if strings.HasPrefix(k, "forecast:") {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if a, b := told[keys[i]], told[keys[j]]; !a.Equal(b) {
			return a.After(b)
		}
		return keys[i] < keys[j]
	})
	if len(keys) > MaxToldKept {
		keys = keys[:MaxToldKept]
	}
	return keys
}

// writeTold keeps told's budget notices in path, replacing it whole: it
// is written beside itself and renamed, so a reader sees the old file or
// the new one, never part of one. Only its owner can read it.
func writeTold(path string, told map[string]time.Time) error {
	t := toldFile{Told: map[string]time.Time{}}
	for _, k := range newestTold(told) {
		t.Told[k] = told[k].UTC()
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".told-*.json") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
