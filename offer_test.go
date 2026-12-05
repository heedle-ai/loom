package loom_test

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/heedle-ai/draft"
	"github.com/heedle-ai/draft/registry"
	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/treadle"
)

// skilled is a writer whose worker has echo and n skills, skill-00 to
// skill-(n-1), each described by about(i); it gives the commands as a
// worker does (loom.Commands, a skill by its own description).
func skilled(a pirn.Asker, n int, about func(i int) string) (loom.Writer, []loom.Command) {
	reg := draft.DefaultRegistry()
	known := map[string]loom.Command{"echo": loom.BuiltinCommands["echo"]}
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("skill-%02d", i)
		reg.MustRegister(registry.BuiltinSpec{Name: name, AgentID: treadle.ActivityName, Backends: []registry.Backend{registry.BackendTemporal},
			ArgSchema: registry.ArgSchema{Variadic: true, VariadicType: registry.StringT}})
		known[name] = loom.Command{Args: "(" + name + ` "arg" ...)`, About: "A skill: " + about(i)}
	}
	cmds := loom.Commands(reg, known)
	return loom.Writer{Asker: a, Commands: func(context.Context) (*registry.Registry, []loom.Command, error) { return reg, cmds, nil }}, cmds
}

// listed is the commands source as it was before skills were ever left
// out: every command, its call and what it does.
func listed(cmds []loom.Command) string {
	var b strings.Builder
	for _, c := range cmds {
		fmt.Fprintf(&b, "%s\n  %s\n", c.Args, c.About)
	}
	return b.String()
}

// TestLaw_FewSkillsLeaveThePromptAsItWas: with MaxOfferedSkills skills or
// fewer, what the front door sends Claude is byte for byte what it sent
// before skills were ever chosen: the same instruction and the same
// sources, the commands source listing every command and skill, with a
// conversation or without; and the proposal names no offered skills.
// Choosing is the identity at or under the bound. (Soundness law 23;
// roadmap 12.4.)
func TestLaw_FewSkillsLeaveThePromptAsItWas(t *testing.T) {
	rng := rand.New(rand.NewSource(124))
	words := []string{"tiles", "Lisbon", "skill-03", "weather", "book", "a", "train", "skill", "azulejo", "every", "Monday"}
	good := reply(`"summary": "Hi.", "program": "(echo \"hi\")"`)
	for _, n := range []int{0, 1, 7, loom.MaxOfferedSkills - 1, loom.MaxOfferedSkills} {
		for trial := 0; trial < 12; trial++ {
			var req []string
			for i := rng.Intn(8) + 1; i > 0; i-- {
				req = append(req, words[rng.Intn(len(words))])
			}
			in := loom.AskRequest{Request: strings.Join(req, " "), Today: "2026-12-05", TimeZone: "Europe/Lisbon"}
			var conv string
			if trial%2 == 1 {
				in.Earlier = []loom.Turn{{Request: "find tiles", Summary: "I'll hunt tiles.", Program: `(skill-03 "tiles")`}}
				conv = "Turn 1. Asked: find tiles\nProposed: I'll hunt tiles.\n(skill-03 \"tiles\")\n"
			}
			a := &scripted{replies: []string{good}}
			w, cmds := skilled(a, n, func(i int) string { return fmt.Sprintf("Does thing %d with tiles.", i) })
			p, err := w.Ask(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			want := pirn.Question{
				Instruction: "You are heedle's front door: a person asks for something, and you propose how heedle will do it with the listed commands and skills" +
					" (a conversation so far, if any, is a source: this request may refine it).\n\n" + loom.MemoryNote + "\n\nToday is 2026-12-05, in the time zone Europe/Lisbon" +
					".\n\nThe request:\n\n" + in.Request + "\n\n" + loom.AskFormat,
				Sources: []pirn.Source{{ID: "language", Text: loom.Language}, {ID: "commands", Text: listed(cmds)}},
			}
			if conv != "" {
				want.Sources = append(want.Sources, pirn.Source{ID: "conversation", Text: conv})
			}
			if len(a.asked) != 1 || !reflect.DeepEqual(a.asked[0], want) {
				t.Fatalf("%d skills, %q: the question changed:\n got %+v\nwant %+v", n, in.Request, a.asked, want)
			}
			if p.Offered != nil || strings.Count(a.asked[0].Sources[1].Text, "A skill: ") != n {
				t.Fatalf("%d skills: offered %v", n, p.Offered)
			}
		}
	}
}

// TestInv_ManySkillsOfferTheOnesThatFit: with more than MaxOfferedSkills
// skills, a request is sent with exactly that many, the ones whose name
// and description match the request and the conversation best, and every
// command that isn't a skill; nothing else of the question changes; the
// proposal names the skills offered, the same ones for the same request;
// and a program may still use a skill that wasn't offered: the choice is
// only what Claude is shown. (Roadmap 12.4.)
func TestInv_ManySkillsOfferTheOnesThatFit(t *testing.T) {
	n := loom.MaxOfferedSkills + 15
	about := func(i int) string {
		switch i {
		case 41:
			return "Finds azulejo tiles in a city's museums."
		case 37:
			return "Books a train between two cities."
		}
		return fmt.Sprintf("Files report number %d.", i)
	}
	good := reply(`"summary": "Hi.", "program": "(echo \"hi\")"`)
	ask := func(in loom.AskRequest, replies ...string) (loom.Proposal, []pirn.Question, []loom.Command) {
		a := &scripted{replies: append(replies, good)[:max(1, len(replies))]}
		w, cmds := skilled(a, n, about)
		p, err := w.Ask(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return p, a.asked, cmds
	}
	p, asked, cmds := ask(loom.AskRequest{Request: "Where are the best azulejo tiles in Lisbon?"})
	src := asked[0].Sources[1]
	if src.ID != "commands" || strings.Count(src.Text, "A skill: ") != loom.MaxOfferedSkills || !strings.Contains(src.Text, loom.BuiltinCommands["echo"].About) {
		t.Fatalf("the commands source: %s", src.Text)
	}
	if len(p.Offered) != loom.MaxOfferedSkills || !sort.StringsAreSorted(p.Offered) || !strings.Contains(strings.Join(p.Offered, " "), "skill-41") {
		t.Fatalf("offered %v", p.Offered)
	}
	// Exactly the offered skills are listed, in the commands' own order,
	// each as it always was.
	var want []loom.Command
	for _, c := range cmds {
		if !strings.HasPrefix(c.Name, "skill-") || strings.Contains(" "+strings.Join(p.Offered, " ")+" ", " "+c.Name+" ") {
			want = append(want, c)
		}
	}
	if src.Text != listed(want) {
		t.Errorf("the listing isn't the commands and the offered skills:\n%s", src.Text)
	}
	// Only one skill matches: the rest are the first by name, so the far
	// ones are left out unless they match.
	if strings.Contains(src.Text, "skill-37") || strings.Contains(src.Text, "skill-44") || !strings.Contains(src.Text, "skill-00") || !strings.Contains(src.Text, "skill-28") || strings.Contains(src.Text, "skill-29") {
		t.Errorf("the wrong skills were offered: %v", p.Offered)
	}
	// The rest of the question is as ever.
	if len(asked[0].Sources) != 2 || asked[0].Sources[0] != (pirn.Source{ID: "language", Text: loom.Language}) || !strings.Contains(asked[0].Instruction, "Where are the best azulejo tiles in Lisbon?") {
		t.Errorf("the question: %+v", asked[0])
	}
	// The same request, the same skills.
	for i := 0; i < 3; i++ {
		again, _, _ := ask(loom.AskRequest{Request: "Where are the best azulejo tiles in Lisbon?"})
		if !reflect.DeepEqual(again.Offered, p.Offered) {
			t.Fatalf("offered changed: %v, %v", p.Offered, again.Offered)
		}
	}
	// The conversation counts: a refinement keeps the skill its earlier
	// program used, and a train finds the train skill.
	refined, asked, _ := ask(loom.AskRequest{Request: "make it four days", Earlier: []loom.Turn{{Request: "plan", Summary: "By rail.", Program: `(skill-44 "Lisbon")`}}})
	if !strings.Contains(strings.Join(refined.Offered, " "), "skill-44") || !strings.Contains(asked[0].Sources[1].Text, `(skill-44 "arg" ...)`) {
		t.Errorf("a refinement lost its skill: %v", refined.Offered)
	}
	if train, _, _ := ask(loom.AskRequest{Request: "Book me a train to Porto"}); !strings.Contains(strings.Join(train.Offered, " "), "skill-37") {
		t.Errorf("train: %v", train.Offered)
	}
	// A skill that wasn't offered still compiles; and a retry is sent the
	// same skills as the first ask.
	far, asked, _ := ask(loom.AskRequest{Request: "Where are the best azulejo tiles in Lisbon?"},
		reply(`"summary": "s", "program": "(skil-43 \"x\")"`), reply(`"summary": "s", "program": "(skill-43 \"x\")"`))
	if far.Attempts != 2 || far.Plan == nil || far.Program != "(skill-43 \"x\")\n" || strings.Contains(strings.Join(far.Offered, " "), "skill-43") {
		t.Errorf("a skill that wasn't offered: %+v", far)
	}
	if asked[1].Sources[1] != asked[0].Sources[1] || !strings.Contains(asked[1].Sources[2].Text, `did you mean skill-43, `) {
		t.Errorf("the retry: %+v", asked[1].Sources)
	}
}
