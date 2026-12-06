package loom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/heedle-ai/sley"
	"github.com/heedle-ai/warp"
)

// Search past runs (roadmap 12.4): find the runs on a history by what
// their steps said. Git finds: one git grep over the records (warp's
// Grep) says which of them hold the query's words, in each one's
// program.draft and outputs/, where a person's details are placeholders
// already. Only those are read, and sley's Rank (BM25) orders them. A
// search only reads, and it is bounded: it says when it stopped early.
const (
	// MaxSearchQuery bounds a query, in bytes.
	MaxSearchQuery = 200
	// MaxSearchResults bounds how many runs one search answers with.
	MaxSearchResults = 50
	// MaxSearchWalk bounds how many records back on a ref a search looks:
	// as many as git searches at once.
	MaxSearchWalk = warp.MaxGrepCommits
	// MaxSearchRead bounds how many of the records git found a search
	// reads and ranks, the latest first: reading costs two git processes a
	// record, finding doesn't.
	MaxSearchRead = 500
	// MaxSearchOutput bounds one output a search reads: a bigger one (a
	// step's screenshots, say) is left out, and the search says so.
	MaxSearchOutput = 256 << 10
	// MaxSearchBytes bounds everything one search reads of the records and
	// ranks: each record's program and outputs count, whether or not
	// another record holds the same ones. It is under what sley's Rank
	// takes (MaxRankBytes), so Rank never refuses a search.
	MaxSearchBytes = 8 << 20
	// searchSnippet is how much of what a step said a hit shows, in runes.
	searchSnippet = 160
)

// SearchStore is what a search needs of a store: a *warp.Store, or
// drawdown's read-only view of one. It has no way to write.
type SearchStore interface {
	Resolve(ctx context.Context, ref string) (warp.ID, bool, error)
	Log(ctx context.Context, from warp.ID, limit int) ([]warp.CommitInfo, error)
	Files(ctx context.Context, tree warp.ID) ([]warp.File, error)
	Blobs(ctx context.Context, ids []warp.ID) ([][]byte, error)
	Grep(ctx context.Context, commits []warp.ID, words, paths []string) (held []warp.ID, searched int, err error)
}

// RunHit is a run a search found.
type RunHit struct {
	Commit   warp.ID   `json:"commit"`
	Workflow string    `json:"workflow"`
	Run      string    `json:"run"`
	At       time.Time `json:"at"`
	Program  string    `json:"program"`
	Score    float64   `json:"score"` // sley's BM25: higher is better
	// Step is the node whose output holds the most of the query's words
	// ("" when the program holds more), and Said a line of it around the
	// first of them.
	Step string `json:"step,omitempty"`
	Said string `json:"said"`
}

// Found is a search's answer: the runs, best first, how many records it
// searched (the latest ones: every run among them that holds a word of
// the query was read and ranked), and, a sentence each, where it stopped
// early.
type Found struct {
	Query   string   `json:"query"`
	Hits    []RunHit `json:"hits"`
	Looked  int      `json:"looked"`
	Stopped []string `json:"stopped,omitempty"`
}

// SearchCache keeps, between searches, which files each record holds: a
// record's tree never changes, so a later search lists only records it
// hasn't seen. The zero value is ready; nil is no cache.
type SearchCache struct {
	mu    sync.Mutex
	files map[warp.ID][]warp.File
}

// SearchOptions say how to search. The zero value searches each run's
// program and steps, keeping nothing.
type SearchOptions struct {
	// Cache, if set, saves a later search listing the same records again.
	Cache *SearchCache
	// StepsOnly matches only what steps said, not the program's own text
	// (for a caller that searches programs itself, as drawdown does).
	StepsOnly bool
}

// searchFiles are the files of a record a search reads: its program and
// its steps' outputs, small enough; skipped counts outputs that aren't.
func (c *SearchCache) searchFiles(ctx context.Context, s SearchStore, tree warp.ID) ([]warp.File, error) {
	if c != nil {
		c.mu.Lock()
		fs, ok := c.files[tree]
		c.mu.Unlock()
		if ok {
			return fs, nil
		}
	}
	all, err := s.Files(ctx, tree)
	if err != nil {
		return nil, err
	}
	var fs []warp.File
	for _, f := range all {
		if f.Path == "program.draft" || strings.HasPrefix(f.Path, "outputs/") && strings.Count(f.Path, "/") == 1 {
			fs = append(fs, f)
		}
	}
	if c != nil {
		c.mu.Lock()
		if c.files == nil {
			c.files = map[warp.ID][]warp.File{}
		}
		c.files[tree] = fs
		c.mu.Unlock()
	}
	return fs, nil
}

// keep forgets every record but those of trees.
func (c *SearchCache) keep(trees map[warp.ID]bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for t := range c.files {
		if !trees[t] {
			delete(c.files, t)
		}
	}
}

// searchWords are text's words as sley's Rank reads them: its runs of
// letters and digits, lower-cased.
func searchWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// said is what an output says, for searching: a step's own words. A JSON
// object with a string "text" (Claude's answer, a page's text) is that
// text, with its "title" and "url" if it has them; anything else is the
// output as it is. So an answer's model and token counts, and a
// screenshot's bytes, are never matched.
func said(out []byte) string {
	if len(out) > 0 && out[0] == '{' {
		var v struct {
			Title, URL, Text *string
		}
		if json.Unmarshal(out, &v) == nil && v.Text != nil {
			var parts []string
			for _, p := range []*string{v.Title, v.URL, v.Text} {
				if p != nil && *p != "" {
					parts = append(parts, *p)
				}
			}
			return strings.Join(parts, "\n")
		}
	}
	return strings.ToValidUTF8(string(out), "�")
}

// around is a line of text around its first word that is one of words:
// white space as single spaces, at most searchSnippet runes, with … where
// it was cut. ok is false if text holds none of them.
func around(text string, words map[string]bool) (line string, ok bool) {
	runes := []rune(strings.Join(strings.Fields(text), " "))
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	start := -1
	for i := 0; i < len(runes) && start < 0; {
		j := i
		for j < len(runes) && isWord(runes[j]) {
			j++
		}
		if j > i && words[strings.ToLower(string(runes[i:j]))] {
			start = i
		}
		i = max(j, i+1)
	}
	if start < 0 {
		return "", false
	}
	// A window of searchSnippet runes, a quarter of it before the word,
	// moved back to the text's end if the text ends inside it.
	from := max(0, min(start-searchSnippet/4, len(runes)-searchSnippet))
	to := min(len(runes), from+searchSnippet)
	lead, tail := "", ""
	if from > 0 {
		lead = "…"
	}
	if to < len(runes) {
		tail = "…"
	}
	return lead + string(runes[from:to]) + tail, true
}

// needles are the strings to give git so that it finds every record a
// word of words could be in: for each word, its longest run of ASCII
// letters and digits, which git matches whatever its case. (git, in the
// C locale, folds only ASCII; Rank folds every letter, so "ÉLAN" is found
// by the "lan" of "élan".) Two letters outside ASCII lower-case into it,
// the dotted capital İ to i and the Kelvin sign to k
// (TestInv_SearchFindsWhatWalkingFound checks there are no others), so a
// run with an i or a k also looks for those, as they are and as JSON
// writes them. ok is false if some word has no such run: then git can't
// narrow the records, and each is read.
func needles(words map[string]bool) (find []string, ok bool) {
	set := map[string]bool{}
	for w := range words {
		best, start := "", 0
		for i := 0; i <= len(w); i++ {
			if i < len(w) && ('a' <= w[i] && w[i] <= 'z' || '0' <= w[i] && w[i] <= '9') {
				continue
			}
			if i-start > len(best) {
				best = w[start:i]
			}
			start = i + 1
		}
		if best == "" {
			return nil, false
		}
		set[best] = true
		if strings.Contains(best, "i") {
			set["\u0130"], set[`\u0130`] = true, true
		}
		if strings.Contains(best, "k") {
			set["\u212a"], set[`\u212a`] = true, true
		}
	}
	for n := range set {
		find = append(find, n)
	}
	sort.Strings(find)
	return find, true
}

// Search finds the runs recorded on ref whose program or steps' outputs
// hold words of query, best first (sley.Rank), at most MaxSearchResults.
// Git finds them (warp's Grep) among the latest MaxSearchWalk records;
// Search reads the latest MaxSearchRead of those it found, no output over
// MaxSearchOutput and at most MaxSearchBytes in all, and says in Stopped
// each time one of those stopped it early. A query that is empty, over
// MaxSearchQuery bytes or not UTF-8 text is refused (warp.ErrInvalid).
// Nothing is written.
func Search(ctx context.Context, s SearchStore, ref, query string, opt SearchOptions) (Found, error) {
	return search(ctx, s, ref, query, opt, true)
}

// search is Search. Without git it finds as Search did before warp could
// grep, by reading every record (the latest MaxSearchRead): what a search
// falls back to for a word git can't find, and what
// TestInv_SearchFindsWhatWalkingFound compares Search with.
func search(ctx context.Context, s SearchStore, ref, query string, opt SearchOptions, git bool) (Found, error) {
	cache := opt.Cache
	query = strings.TrimSpace(query)
	if query == "" || len(query) > MaxSearchQuery || !utf8.ValidString(query) {
		return Found{}, fmt.Errorf("%w: a search is 1 to %d bytes of text", warp.ErrInvalid, MaxSearchQuery)
	}
	found := Found{Query: query, Hits: []RunHit{}}
	words := map[string]bool{}
	for _, w := range searchWords(query) {
		words[w] = true
	}
	if len(words) == 0 {
		return found, nil // nothing but punctuation: no word to find
	}
	head, ok, err := s.Resolve(ctx, ref)
	if err != nil || !ok {
		return found, err
	}
	log, err := s.Log(ctx, head, MaxSearchWalk)
	if err != nil {
		return found, err
	}
	// early is why only the latest found.Looked records were searched, if
	// a bound stopped the search before the history's end: the last bound
	// to stop it is the nearest.
	early := ""
	if len(log) == MaxSearchWalk && len(log[len(log)-1].Parents) > 0 {
		early = fmt.Sprintf("Only the latest %d records of this history were searched.", MaxSearchWalk)
	}
	// The runs, newest first, and which of them to read: those git finds
	// a word in, or each of them if git can't say.
	var runs []warp.CommitInfo
	place := map[warp.ID]int{} // each run's place in runs
	trees := map[warp.ID]bool{}
	for _, c := range log {
		trees[c.Tree] = true
		if trailer(c.Trailers, TrailerRun) == "" || trailer(c.Trailers, TrailerMerge) != "" {
			continue // not a run, or a merge, whose files are its first parent's run
		}
		place[c.ID] = len(runs)
		runs = append(runs, c)
	}
	cache.keep(trees)
	found.Looked = len(runs)
	read := runs
	if find, ok := needles(words); git && ok && len(runs) > 0 {
		ids := make([]warp.ID, len(runs))
		for i, c := range runs {
			ids[i] = c.ID
		}
		paths := []string{"program.draft", "outputs"}
		if opt.StepsOnly {
			paths = paths[1:]
		}
		held, searched, err := s.Grep(ctx, ids, find, paths)
		if err != nil {
			return found, err
		}
		if searched < len(runs) {
			found.Looked = searched
			early = fmt.Sprintf("Only the latest %d records were searched: git stopped there, at the most it answers or the longest it may take.", searched)
		}
		read = make([]warp.CommitInfo, len(held))
		for i, id := range held {
			read[i] = runs[place[id]]
		}
	}
	// Which blobs to read: each of those records' program and outputs,
	// newest first, until the bounds.
	type part struct {
		node string // "" for the program
		blob warp.ID
	}
	type record struct {
		commit warp.CommitInfo
		parts  []part
	}
	var recs []record
	var ids []warp.ID
	at := map[warp.ID]int{} // blob -> index in ids
	total, big := int64(0), 0
	const fat = "Only the latest %d records were searched: they hold the %d MiB a search reads."
walk:
	for _, c := range read {
		if len(recs) == MaxSearchRead {
			found.Looked = place[c.ID]
			early = fmt.Sprintf("Only the latest %d records were searched: %d of them could hold the words, as many as a search reads.", found.Looked, MaxSearchRead)
			break
		}
		files, err := cache.searchFiles(ctx, s, c.Tree)
		if err != nil {
			return found, err
		}
		rec := record{commit: c}
		for _, f := range files {
			if f.Size > MaxSearchOutput {
				big++
				continue
			}
			// Every record's files count, the ones it shares with another
			// record too: each record's text is ranked on its own.
			if total+f.Size > MaxSearchBytes {
				found.Looked = place[c.ID]
				early = fmt.Sprintf(fat, found.Looked, MaxSearchBytes>>20)
				break walk
			}
			total += f.Size
			if _, seen := at[f.ID]; !seen {
				at[f.ID] = len(ids)
				ids = append(ids, f.ID)
			}
			rec.parts = append(rec.parts, part{node: strings.TrimPrefix(strings.TrimPrefix(f.Path, "program.draft"), "outputs/"), blob: f.ID})
		}
		recs = append(recs, rec)
	}
	blobs, err := s.Blobs(ctx, ids)
	if err != nil {
		return found, err
	}
	texts := make([]string, len(blobs)) // what each blob says
	for i, b := range blobs {
		texts[i] = said(b)
	}
	// Each record's document is its own copy of what its steps said, so
	// the text is counted again as the documents are built (what an output
	// says can be longer than the output: in an answer's JSON, a byte that
	// isn't text reads as three), and the search stops at the record that would pass the bound.
	docs := make([]sley.Doc, 0, len(recs))
	byCommit := map[string]record{}
	ranked := 0
	for _, r := range recs {
		size := 0
		for _, p := range r.parts {
			if p.node != "" || !opt.StepsOnly {
				size += len(texts[at[p.blob]]) + 1
			}
		}
		if ranked+size > MaxSearchBytes {
			found.Looked = place[r.commit.ID]
			early = fmt.Sprintf(fat, found.Looked, MaxSearchBytes>>20)
			break
		}
		ranked += size
		var b strings.Builder
		b.Grow(size)
		for _, p := range r.parts {
			if p.node == "" && opt.StepsOnly {
				continue
			}
			b.WriteString(texts[at[p.blob]])
			b.WriteByte('\n')
		}
		docs = append(docs, sley.Doc{ID: string(r.commit.ID), Text: b.String()})
		byCommit[string(r.commit.ID)] = r
	}
	if early != "" {
		found.Stopped = append(found.Stopped, early)
	}
	if big > 0 {
		found.Stopped = append(found.Stopped, fmt.Sprintf("%d outputs over %d KiB weren't searched.", big, MaxSearchOutput>>10))
	}
	hits, err := sley.Rank(query, docs, MaxSearchResults+1)
	if errors.Is(err, sley.ErrTooBig) {
		return found, fmt.Errorf("%w: these records are more than a search can rank", warp.ErrInvalid)
	}
	if err != nil {
		return found, err
	}
	if len(hits) > MaxSearchResults {
		found.Stopped = append(found.Stopped, fmt.Sprintf("Only the best %d runs are listed; more matched.", MaxSearchResults))
		hits = hits[:MaxSearchResults]
	}
	for _, h := range hits {
		r := byCommit[h.ID]
		hit := RunHit{Commit: r.commit.ID, Workflow: trailer(r.commit.Trailers, TrailerWorkflow), Run: trailer(r.commit.Trailers, TrailerRun), At: r.commit.Time, Score: h.Score}
		// What it shows: the step that said the most of the query's words
		// (the first such, in node order), before the program.
		parts := append([]part(nil), r.parts...)
		sort.SliceStable(parts, func(i, j int) bool { return parts[i].node != "" && parts[j].node == "" })
		most := 0
		for _, p := range parts {
			text := texts[at[p.blob]]
			if p.node == "" {
				hit.Program = text
			}
			if p.node == "" && opt.StepsOnly {
				continue
			}
			holds := map[string]bool{}
			for _, w := range searchWords(text) {
				if words[w] {
					holds[w] = true
				}
			}
			if len(holds) > most {
				most = len(holds)
				hit.Step = p.node
				hit.Said, _ = around(text, words)
			}
		}
		found.Hits = append(found.Hits, hit)
	}
	return found, nil
}
