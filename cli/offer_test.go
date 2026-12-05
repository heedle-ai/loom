package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/heedle-ai/loom"
)

// TestInv_AskSaysWhichSkillsWereOffered: loom ask prints the skills Claude
// was offered when the worker sent only the ones that fit, and nothing of
// the kind when it sent them all. (Roadmap 12.4.)
func TestInv_AskSaysWhichSkillsWereOffered(t *testing.T) {
	var out bytes.Buffer
	printProposal(&out, loom.Proposal{Summary: "Tiles.", Program: "(tile-hunt \"Lisbon\")\n", Offered: []string{"tile-hunt", "trip-planner"}})
	if got := out.String(); !strings.Contains(got, "\nClaude was offered the 2 skills that fit this request best, not all of them: tile-hunt, trip-planner\n") {
		t.Errorf("%s", got)
	}
	out.Reset()
	printProposal(&out, loom.Proposal{Summary: "Tiles.", Program: "(tile-hunt \"Lisbon\")\n"})
	if got := out.String(); strings.Contains(got, "offered") {
		t.Errorf("%s", got)
	}
}
