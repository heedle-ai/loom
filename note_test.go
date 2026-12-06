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

// TestInv_AWordForClaudeGivesNoCode: a word for Claude is held to more
// than a memory is, because it is written beside a sign-in: a code given
// in it (digits after "code", or before it), a card's security code with
// no "is" or colon, and a sign-in written as a name and what follows it
// are refused, without being repeated; a word that only speaks of a code
// or a sign-in goes. (Review of roadmap 12.3, finding 7: "the code is
// 482913" and "cvv 123" went to Claude and the record, though LOOM-1232
// said a code is refused.)
func TestInv_AWordForClaudeGivesNoCode(t *testing.T) {
	for _, bad := range []string{
		"the code is 482913", "code 4829", "Code: 12345678", "use code 482 913 from my phone", "482913 is the code", "otp 482913", "the one-time code was 7731, entered",
		"cvv 123", "CVC 1234", "cvv2: 123", "login: ada / Tr0ub4dor&3", "username: ada | hunter2", "user=ada/hunter2",
	} {
		err := loom.CheckNote(bad)
		if err == nil {
			t.Errorf("%q went through", bad)
			continue
		}
		if strings.Contains(err.Error(), bad) || strings.Contains(err.Error(), "4829") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the refusal repeats the word: %v", err)
		}
	}
	for _, ok := range []string{
		"I entered the code myself", "signed in with the code from my phone; carry on", "the promo code field is optional", "sign in is done, carry on from the basket",
		"login: done", "pick the 2026 plan, not the 2025 one", "use the second address, number 1200", "the security code box can stay empty", "postcode is in the second box",
	} {
		if err := loom.CheckNote(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	// A memory's rule is unchanged: only a word for Claude is held to this.
	if why := loom.LooksSecret("the code is 482913"); why != "" {
		t.Errorf("LooksSecret changed for memories: %q", why)
	}
}
