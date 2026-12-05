package loom_test

import (
	"strings"
	"testing"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
)

// TestInv_AWordForClaudeIsHeldToAMemorysRule: the word a person leaves
// Claude at hand back is refused if it looks like a secret (a password, a
// key, a card number, a code), has anything invisible in it, is more than
// one line or longer than a memory may be; an ordinary line goes. The
// refusal never repeats the word. pirn bounds it the same (MaxNote).
// (Roadmap 12.3.)
func TestInv_AWordForClaudeIsHeldToAMemorysRule(t *testing.T) {
	for _, ok := range []string{"signed in; use the second address", "I picked the Saturday slot", "Done, carry on from the summary page.", "The site is slow today: wait for the table."} {
		if err := loom.CheckNote(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "   ", "the password is hunter2", "pw: Fluffy123", "ada@example.org / hunter2", "sk-ant-api03-" + strings.Repeat("a", 30), "my card is 4111 1111 1111 1111",
		"door code: 4821", "the PIN is 1234", "token " + strings.Repeat("a1B2", 8), "two\nlines", "zero\u200bwidth", "over\u202eride", strings.Repeat("a", loom.MaxMemoryText+1), "\xff\xfe",
	} {
		err := loom.CheckNote(bad)
		if err == nil {
			t.Errorf("%q went through", bad)
			continue
		}
		if w := strings.TrimSpace(bad); len(w) > 3 && strings.Contains(err.Error(), w) {
			t.Errorf("the refusal repeats the word: %v", err)
		}
	}
	if err := loom.CheckNote("the password is hunter2"); err == nil || !strings.Contains(err.Error(), "a password") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a password: %v", err)
	}
	if pirn.MaxNote != loom.MaxMemoryText {
		t.Errorf("pirn bounds a word at %d characters, a memory is %d", pirn.MaxNote, loom.MaxMemoryText)
	}
}
