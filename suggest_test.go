package loom_test

import (
	"strings"
	"testing"

	"github.com/heedle-ai/loom"
)

// TestInv_RetriesCarryDidYouMean: a program whose command is misspelt
// goes back to Claude with the compiler's suggestion (draft's "did you
// mean"), from the front door and from the program writer, so the first
// retry can fix the typo; a name close to nothing goes back as it always
// did. (Roadmap 12.4.)
func TestInv_RetriesCarryDidYouMean(t *testing.T) {
	typo := reply(`"summary": "I'll say hi.", "program": "(pipe (echo \"hi\") ecoh)"`)
	good := reply(`"summary": "I'll say hi.", "program": "(pipe (echo \"hi\") echo)"`)
	a := &scripted{replies: []string{typo, good}}
	p, err := writer(a).Ask(ctx, loom.AskRequest{Request: "Say hi, twice."})
	if err != nil || p.Attempts != 2 || p.Program != "(pipe (echo \"hi\") echo)\n" || p.Plan == nil {
		t.Fatalf("proposal %+v %v", p, err)
	}
	if len(a.asked) != 2 {
		t.Fatalf("Claude was asked %d times, want 2", len(a.asked))
	}
	retry := a.asked[1].Sources[len(a.asked[1].Sources)-1]
	if retry.ID != "previous-attempt" || !strings.Contains(retry.Text, `the program doesn't compile: block 0: stage 1: unknown builtin "ecoh": did you mean echo? (known: echo)`) {
		t.Errorf("the front door's retry doesn't carry the suggestion: %+v", retry)
	}
	// The first ask has no such source: the suggestion is only the compiler's.
	for _, s := range a.asked[0].Sources {
		if strings.Contains(s.Text, "did you mean") {
			t.Errorf("the first ask already says did you mean: %+v", s)
		}
	}

	// A name close to nothing: no suggestion, the message as before.
	far := &scripted{replies: []string{reply(`"summary": "s", "program": "(shout \"hi\")"`), good}}
	if _, err := writer(far).Ask(ctx, loom.AskRequest{Request: "Shout hi."}); err != nil {
		t.Fatal(err)
	}
	retry = far.asked[1].Sources[len(far.asked[1].Sources)-1]
	if !strings.Contains(retry.Text, `unknown builtin "shout" (known: echo)`) || strings.Contains(retry.Text, "did you mean") {
		t.Errorf("a far name's retry: %+v", retry)
	}

	// The program writer's retry carries it too.
	w := &scripted{replies: []string{"(pipe (echo \"hi\") ecoh)", "```lisp\n(pipe (echo \"hi\") echo)\n```\n"}}
	written, err := writer(w).Write(ctx, "Say hi, twice.")
	if err != nil || written.Attempts != 2 || written.Program != "(pipe (echo \"hi\") echo)\n" {
		t.Fatalf("written %+v %v", written, err)
	}
	retry = w.asked[1].Sources[len(w.asked[1].Sources)-1]
	if retry.ID != "previous-attempt" || !strings.Contains(retry.Text, `It doesn't compile: block 0: stage 1: unknown builtin "ecoh": did you mean echo? (known: echo)`) {
		t.Errorf("the writer's retry doesn't carry the suggestion: %+v", retry)
	}
}
