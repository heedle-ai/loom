package loom

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// CheckNote says why a word a person leaves Claude when they hand a
// step's browser back (pirn's Wheel.HandBackWith, roadmap 12.3) mustn't
// go, or nil. The word is sent to Claude and kept in the run's record, so
// it is held to a memory's rule (CheckMemoryText): one line of plain text
// of at most MaxMemoryText characters, nothing invisible in it, and
// nothing that looks like a secret, a card number or a password
// (LooksSecret); and, more than a memory, no code given in it and no
// sign-in written out (noteShapes). The error never repeats the word. A worker gives it to
// its pirn.Wheels (CheckNote), where every such word passes.
func CheckNote(text string) error {
	t := strings.TrimSpace(text)
	switch {
	case t == "":
		return errors.New("a word for Claude can't be empty")
	case !utf8.ValidString(t):
		return errors.New("a word for Claude must be text")
	case utf8.RuneCountInString(t) > MaxMemoryText:
		return fmt.Errorf("a word for Claude is at most %d characters", MaxMemoryText)
	case hiddenText(t):
		return errors.New("a word for Claude is one line of plain text, with nothing invisible in it")
	}
	why := LooksSecret(t)
	for _, s := range noteShapes {
		if why == "" && s.re.MatchString(t) {
			why = s.what
		}
	}
	if why != "" {
		return fmt.Errorf("that looks like %s, and a word for Claude is sent to Claude and kept in the record: type it into the page yourself instead", why)
	}
	return nil
}

// noteShapes are what a word for Claude is refused for on top of what a
// memory is (LooksSecret): it is written beside a sign-in, where "the
// code is 482913" is a one-time code, not a door's. A code given: four to
// eight digits, in one run or spaced, after "code" or "OTP" in the same
// clause, or before it; a card's security code after its name, with or
// without "is"; and a sign-in written out as a name and what follows it
// ("login: ada / …"). A word that only speaks of a code goes. (Review of
// roadmap 12, finding 7.)
var noteShapes = []struct {
	re   *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`(?i)\b(code|otp)\b[^.;!?\d]{0,24}\d(?:[ -]?\d){3,7}\b`), "a code"},
	{regexp.MustCompile(`(?i)\b\d(?:[ -]?\d){3,7}\b[^.;!?\d]{0,24}\b(code|otp)\b`), "a code"},
	{regexp.MustCompile(`(?i)\b(cvv2?|cvc2?)\W{0,3}\d{3,4}\b`), "a PIN or card code"},
	{regexp.MustCompile(`(?i)\b(log-?in|user ?name|user|credentials?)\s*[:=]\s*[^\s/|]+\s*[/|]\s*\S`), "a password"},
}
